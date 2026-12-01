// Package vm executes validated Splash bytecode with explicit per-run limits.
package vm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"unicode/utf8"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/hostops"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/token"
)

type ErrorCode string

const (
	InvalidBytecode      ErrorCode = "SPLASH_VM_INVALID_BYTECODE"
	InvalidInvocation    ErrorCode = "SPLASH_VM_INVALID_INVOCATION"
	InstructionLimit     ErrorCode = "SPLASH_VM_INSTRUCTION_LIMIT"
	FrameLimit           ErrorCode = "SPLASH_VM_FRAME_LIMIT"
	AggregateSlotLimit   ErrorCode = "SPLASH_VM_AGGREGATE_SLOT_LIMIT"
	HostCallLimit        ErrorCode = "SPLASH_VM_HOST_CALL_LIMIT"
	OutputError          ErrorCode = "SPLASH_VM_OUTPUT_ERROR"
	OutputLimit          ErrorCode = "SPLASH_VM_OUTPUT_LIMIT"
	IntegerOverflow      ErrorCode = "SPLASH_RUNTIME_INTEGER_OVERFLOW"
	DivisionByZero       ErrorCode = "SPLASH_RUNTIME_DIVISION_BY_ZERO"
	AbsentOptional       ErrorCode = "SPLASH_RUNTIME_ABSENT_OPTIONAL"
	ListIndexBounds      ErrorCode = "SPLASH_RUNTIME_LIST_INDEX_OUT_OF_BOUNDS"
	EnumVariantMismatch  ErrorCode = "SPLASH_RUNTIME_ENUM_VARIANT_MISMATCH"
	SourceApprovalDenied ErrorCode = "SPLASH_VM_SOURCE_APPROVAL_DENIED"
	HostOperationDenied  ErrorCode = "SPLASH_VM_HOST_OPERATION_DENIED"
	ToolInvocationDenied ErrorCode = "SPLASH_VM_TOOL_INVOCATION_DENIED"
	HostInvalidRequest   ErrorCode = "SPLASH_VM_HOST_INVALID_REQUEST"
	HostUnavailable      ErrorCode = "SPLASH_VM_HOST_UNAVAILABLE"
	HostInvalidResponse  ErrorCode = "SPLASH_VM_HOST_INVALID_RESPONSE"
)

type Error struct {
	Code             ErrorCode
	Source           token.Position
	InstructionCount uint64
	FrameDepth       int
	Detail           string
	// HostOutcomeUnknown records a failure after dispatch without a usable receipt.
	HostOutcomeUnknown bool
}

func (e *Error) Error() string {
	if e.Source.File == "" {
		return fmt.Sprintf("%s: %s", e.Code, e.Detail)
	}
	return fmt.Sprintf("%s: %s: %s", e.Source, e.Code, e.Detail)
}

// DefaultAggregateSlots bounds logical aggregate allocation per invocation.
const DefaultAggregateSlots uint64 = 1_000_000

// Limits applies to each invocation. Zero grants none of the specified resource.
type Limits struct {
	Instructions uint64
	Frames       int
	// AggregateSlots uses DefaultAggregateSlots when nil. New copies the value.
	AggregateSlots *uint64
	// HostCalls uses Instructions when nil. New copies the value.
	HostCalls *uint64
	// OutputBytes counts completed stdout bytes, including newlines. Nil leaves it unset.
	OutputBytes *uint64
}

type Value struct {
	Kind ir.Kind
	// Retain the original kind independently of Kind, which callers can
	// change on their copy of a returned value.
	optionalKind ir.Kind

	Int       int64
	variant   uint32
	Bool      bool
	present   bool
	Text      string
	aggregate *aggregateValue
}

// Aggregate handles own immutable values and their nominal identity. A
// payload enum owns one value, with the ordinal recorded on both the value
// and its handle. Unit variants share a runtime-owned enum identity.
type aggregateValue struct {
	owner   *Runtime
	kind    ir.Kind
	variant uint32
	values  []Value
}

// Runtime owns a validated program snapshot and the host-provided output
// writer. Invocations have independent frames, stacks and resource counters.
type Runtime struct {
	program           bytecode.Program
	output            io.Writer
	maxInstructions   uint64
	maxFrames         int
	maxAggregateSlots uint64
	maxHostCalls      uint64
	maxOutputBytes    uint64
	enumIdentities    []aggregateValue
	batchTarget       *reservationBatchTarget
	// The address identifies this runtime's absent aggregate optionals.
	absentAggregate aggregateValue
}

func New(program bytecode.Program, output io.Writer, limits Limits) (*Runtime, error) {
	snapshot := bytecode.Program{
		Entry: program.Entry, Records: ir.CloneRecords(program.Records), Enums: ir.CloneEnums(program.Enums),
		Composites:            slices.Clone(program.Composites),
		Functions:             slices.Clone(program.Functions),
		HostImports:           slices.Clone(program.HostImports),
		ToolExports:           slices.Clone(program.ToolExports),
		SourceApprovalCapture: program.SourceApprovalCapture,
		SourceApprovalGates:   ir.CloneSourceApprovalGates(program.SourceApprovalGates),
	}
	for index := range snapshot.Functions {
		fn := &snapshot.Functions[index]
		fn.Params = slices.Clone(fn.Params)
		fn.Locals = slices.Clone(fn.Locals)
		fn.Code = slices.Clone(fn.Code)
	}
	if err := bytecode.Validate(snapshot); err != nil {
		result := &Error{Code: InvalidBytecode, Detail: err.Error()}
		var validation *bytecode.ValidationError
		if errors.As(err, &validation) {
			result.Source = validation.Source
			result.Detail = validation.Detail
		}
		return nil, result
	}
	maxAggregateSlots := DefaultAggregateSlots
	if limits.AggregateSlots != nil {
		maxAggregateSlots = *limits.AggregateSlots
	}
	maxHostCalls := limits.Instructions
	if limits.HostCalls != nil {
		maxHostCalls = *limits.HostCalls
	}
	maxOutputBytes := uint64(math.MaxUint64)
	if limits.OutputBytes != nil {
		maxOutputBytes = *limits.OutputBytes
	}
	runtime := &Runtime{
		program: snapshot, output: output,
		maxInstructions: limits.Instructions, maxFrames: limits.Frames, maxAggregateSlots: maxAggregateSlots,
		maxHostCalls: maxHostCalls, maxOutputBytes: maxOutputBytes,
		enumIdentities: make([]aggregateValue, len(snapshot.Enums)),
	}
	for index := range runtime.enumIdentities {
		runtime.enumIdentities[index] = aggregateValue{owner: runtime, kind: ir.EnumKind(index)}
	}
	return runtime, nil
}

type frame struct {
	function int
	pc       int
	locals   []Value
	stack    []Value
}

func (f *frame) pop() Value {
	index := len(f.stack) - 1
	value := f.stack[index]
	f.stack[index] = Value{}
	f.stack = f.stack[:index]
	return value
}

func (runtime *Runtime) RunMain() error {
	return runtime.RunMainWithHost(HostAccess{})
}

// RunMainContext runs main with empty host grants. It checks ctx before entry
// and between instructions and returns ctx.Err() when cancellation is observed.
// Synchronous output writes must return before execution can check again.
func (runtime *Runtime) RunMainContext(ctx context.Context) error {
	return runtime.RunMainWithSourceApprovalContext(ctx, SourceApprovalAccess{})
}

// RunMainWithInventory uses the given trusted binding and grant for this call.
func (runtime *Runtime) RunMainWithInventory(inventory InventoryAccess) error {
	return runtime.RunMainWithHost(HostAccess{Inventory: inventory})
}

// RunMainWithHost uses only the trusted bindings and grants provided for this call.
func (runtime *Runtime) RunMainWithHost(host HostAccess) error {
	return runtime.runMain(nil, host, nil)
}

// RunMainWithSourceApprovalContext runs main with cooperative cancellation and the
// source approval supplied for this invocation.
func (runtime *Runtime) RunMainWithSourceApprovalContext(ctx context.Context, approval SourceApprovalAccess) error {
	if ctx == nil {
		return &Error{Code: InvalidInvocation, Detail: "nil invocation context"}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return runtime.runMain(ctx, HostAccess{SourceApproval: approval}, nil)
}

func (runtime *Runtime) runMain(ctx context.Context, host HostAccess, batch *ReservationBatchDisposition) error {
	entry := runtime.program.Entry
	if entry < 0 || entry >= len(runtime.program.Functions) {
		return &Error{Code: InvalidInvocation, Detail: "program has no main entry"}
	}
	_, err := runtime.invoke(entry, nil, host, ctx, batch)
	return err
}

func (runtime *Runtime) Invoke(functionID int, args []Value) (Value, error) {
	if len(runtime.program.ToolExports) != 0 {
		return Value{}, &Error{Code: InvalidInvocation, Detail: "tool artifacts require invocation by owned export"}
	}
	return runtime.invoke(functionID, args, HostAccess{}, nil, nil)
}

func (runtime *Runtime) invoke(functionID int, args []Value, access HostAccess, ctx context.Context, batch *ReservationBatchDisposition) (Value, error) {
	if functionID < 0 || functionID >= len(runtime.program.Functions) {
		return Value{}, &Error{Code: InvalidInvocation, Detail: "unknown function"}
	}
	fn := &runtime.program.Functions[functionID]
	if err := runtime.checkArguments(fn, args); err != nil {
		return Value{}, err
	}
	return runtime.run(functionID, fn, args, access, ctx, batch)
}

func (runtime *Runtime) checkArguments(fn *bytecode.Function, args []Value) error {
	if len(args) != len(fn.Params) {
		return &Error{Code: InvalidInvocation, Source: fn.Source, Detail: "argument count does not match function signature"}
	}
	composites := runtime.program.Composites
	for index, argument := range args {
		if argument.Kind != fn.Params[index] {
			return &Error{Code: InvalidInvocation, Source: fn.Source, Detail: "argument type does not match function signature"}
		}
		payload := composites.OptionalPayload(argument.Kind)
		if payload != 0 && argument.optionalKind != argument.Kind || payload == 0 && argument.optionalKind != 0 {
			return &Error{Code: InvalidInvocation, Source: fn.Source, Detail: "argument requires a value of the expected optional type"}
		}
		if (argument.Kind == ir.String || payload == ir.String && argument.present) && !utf8.ValidString(argument.Text) {
			return &Error{Code: InvalidInvocation, Source: fn.Source, Detail: "string argument must be valid UTF-8"}
		}
		if payload >= ir.RecordBase && !argument.present {
			if argument.aggregate != &runtime.absentAggregate {
				return &Error{Code: InvalidInvocation, Source: fn.Source, Detail: "absent aggregate argument requires a value of this runtime"}
			}
			continue
		}
		aggregateKind := argument.Kind
		if payload != 0 {
			aggregateKind = payload
		}
		if (argument.aggregate != nil || aggregateKind >= ir.RecordBase) &&
			(argument.aggregate == nil || argument.aggregate.owner != runtime || argument.aggregate.kind != aggregateKind) {
			return &Error{Code: InvalidInvocation, Source: fn.Source, Detail: "record, list or enum argument requires a value of this runtime and type"}
		}
		if enum, ok := ir.EnumFor(runtime.program.Enums, argument.Kind); ok {
			if argument.variant >= enum.VariantCount {
				return &Error{Code: InvalidInvocation, Source: fn.Source, Detail: "enum argument has an invalid variant"}
			}
			payload := enum.VariantPayload(int(argument.variant))
			identity := &runtime.enumIdentities[argument.Kind-ir.EnumBase]
			if payload == 0 && argument.aggregate != identity ||
				payload != 0 && (argument.aggregate.variant != argument.variant || len(argument.aggregate.values) != 1 ||
					argument.aggregate.values[0].Kind != payload) {
				return &Error{Code: InvalidInvocation, Source: fn.Source, Detail: "enum argument payload does not match its variant"}
			}
		}
	}
	return nil
}

func (runtime *Runtime) run(functionID int, fn *bytecode.Function, args []Value, access HostAccess, ctx context.Context, batch *ReservationBatchDisposition) (_ Value, runErr error) {
	var done <-chan struct{}
	if ctx != nil {
		done = ctx.Done()
		select {
		case <-done:
			return Value{}, ctx.Err()
		default:
		}
	}
	source := access.SourceApproval
	if runtime.maxFrames < 1 {
		runtime.auditSourceApproval(source, fn.SourceApproval, SourceBudgetExhausted)
		return Value{}, &Error{Code: FrameLimit, Source: fn.Code[0].Source, Detail: "entry frame exceeds budget"}
	}

	if fn.SourceApproval != (ir.SourceDeclaration{}) {
		if runtime.maxInstructions == 0 {
			runtime.auditSourceApproval(source, fn.SourceApproval, SourceBudgetExhausted)
			return Value{}, &Error{Code: InstructionLimit, Source: fn.Code[0].Source, Detail: "instruction budget exhausted before source approval entry"}
		}
		if err := runtime.admitSourceApproval(ctx, source, fn.SourceApproval, args); err != nil {
			if fault, ok := err.(*Error); ok {
				fault.Source = fn.Source
			}
			return Value{}, err
		}
	}
	frames := []frame{makeFrame(functionID, fn, args)}
	if source.Audit != nil {
		defer func() {
			if runErr != nil {
				for i := len(frames) - 1; i >= 0; i-- {
					runtime.auditSourceApproval(source, runtime.program.Functions[frames[i].function].SourceApproval, SourceInterrupted)
				}
			}
		}()
	}
	composites := runtime.program.Composites
	remainingAggregateSlots := runtime.maxAggregateSlots
	remainingOutputBytes := runtime.maxOutputBytes
	var dispatched, hostCalls uint64
	for {
		if done != nil {
			select {
			case <-done:
				return Value{}, ctx.Err()
			default:
			}
		}
		current := &frames[len(frames)-1]
		active := &runtime.program.Functions[current.function]
		instruction := active.Code[current.pc]
		fail := func(code ErrorCode, detail string) (Value, error) {
			return Value{}, &Error{
				Code: code, Source: instruction.Source, InstructionCount: dispatched, FrameDepth: len(frames), Detail: detail,
			}
		}
		if dispatched == runtime.maxInstructions {
			if instruction.Op == bytecode.Call {
				callee := &runtime.program.Functions[instruction.Index]
				runtime.auditSourceApproval(source, callee.SourceApproval, SourceBudgetExhausted)
			}
			if instruction.Op == bytecode.HostCall {
				access.auditReservationBudget(runtime.program.HostImports[instruction.Index].Contract)
			}
			return fail(InstructionLimit, "instruction budget exhausted")
		}
		dispatched++
		current.pc++
		switch instruction.Op {
		case bytecode.Const:
			current.stack = append(current.stack, Value{Kind: instruction.Kind, Int: instruction.Int, Bool: instruction.Bool, Text: instruction.Text})
		case bytecode.EnumConst:
			identity := &runtime.enumIdentities[instruction.Kind-ir.EnumBase]
			current.stack = append(current.stack, Value{Kind: instruction.Kind, variant: uint32(instruction.Index), aggregate: identity})
		case bytecode.EnumEqual:
			right, left := current.pop(), current.pop()
			current.stack = append(current.stack, Value{Kind: ir.Bool, Bool: left.variant == right.variant})
		case bytecode.EnumIs:
			value := current.pop()
			current.stack = append(current.stack, Value{Kind: ir.Bool, Bool: value.variant == uint32(instruction.Index)})
		case bytecode.EnumPayload:
			value := current.pop()
			if value.variant != uint32(instruction.Index) {
				return fail(EnumVariantMismatch, "enum value does not have the requested payload variant")
			}
			current.stack = append(current.stack, value.aggregate.values[0])
		case bytecode.None:
			value := Value{Kind: instruction.Kind, optionalKind: instruction.Kind}
			if composites.OptionalPayload(instruction.Kind) >= ir.RecordBase {
				value.aggregate = &runtime.absentAggregate
			}
			current.stack = append(current.stack, value)
		case bytecode.Some:
			value := current.pop()
			value.Kind, value.optionalKind, value.present = instruction.Kind, instruction.Kind, true
			current.stack = append(current.stack, value)
		case bytecode.IsPresent:
			value := current.pop()
			current.stack = append(current.stack, Value{Kind: ir.Bool, Bool: value.present})
		case bytecode.Unwrap:
			value := current.pop()
			if !value.present {
				return fail(AbsentOptional, "cannot unwrap an absent optional")
			}
			value.Kind, value.optionalKind, value.present = composites.OptionalPayload(instruction.Kind), 0, false
			current.stack = append(current.stack, value)
		case bytecode.Load:
			current.stack = append(current.stack, current.locals[instruction.Index])
		case bytecode.Store:
			current.locals[instruction.Index] = current.pop()
		case bytecode.Add, bytecode.Sub, bytecode.Mul, bytecode.Div, bytecode.Mod:
			right, left := current.pop(), current.pop()
			result, code := checkedArithmetic(instruction.Op, left.Int, right.Int)
			if code == DivisionByZero {
				return fail(code, "zero divisor")
			}
			if code != "" {
				return fail(code, "signed 64-bit arithmetic overflow")
			}
			current.stack = append(current.stack, Value{Kind: ir.Int, Int: result})
		case bytecode.Neg:
			value := current.pop().Int
			if value == math.MinInt64 {
				return fail(IntegerOverflow, "signed 64-bit negation overflow")
			}
			current.stack = append(current.stack, Value{Kind: ir.Int, Int: -value})
		case bytecode.Not:
			value := !current.pop().Bool
			current.stack = append(current.stack, Value{Kind: ir.Bool, Bool: value})
		case bytecode.Eq, bytecode.Ne, bytecode.Lt, bytecode.Le, bytecode.Gt, bytecode.Ge:
			right, left := current.pop(), current.pop()
			current.stack = append(current.stack, Value{Kind: ir.Bool, Bool: compare(instruction.Op, left, right)})
		case bytecode.Print:
			if runtime.output == nil {
				return fail(OutputError, "output hook is missing")
			}
			value := printValue(current.pop())
			size := uint64(len(value)) + 1
			if size > remainingOutputBytes {
				return fail(OutputLimit, "output byte limit exceeded")
			}
			line := value + "\n"
			written, err := io.WriteString(runtime.output, line)
			if err != nil {
				return fail(OutputError, err.Error())
			}
			if written != len(line) {
				return fail(OutputError, io.ErrShortWrite.Error())
			}
			remainingOutputBytes -= size
		case bytecode.MakeRecord, bytecode.MakeList, bytecode.MakeEnum:
			count := instruction.Index
			switch instruction.Op {
			case bytecode.MakeRecord:
				record, _ := ir.RecordFor(runtime.program.Records, instruction.Kind)
				count = len(record.Fields)
			case bytecode.MakeEnum:
				count = 1
			}
			cost := uint64(count) + 1
			if cost > remainingAggregateSlots {
				return fail(AggregateSlotLimit, fmt.Sprintf("aggregate construction needs %d slots with %d remaining", cost, remainingAggregateSlots))
			}
			remainingAggregateSlots -= cost
			base := len(current.stack) - count
			values := slices.Clone(current.stack[base:])
			clear(current.stack[base:])
			value := Value{Kind: instruction.Kind, aggregate: &aggregateValue{owner: runtime, kind: instruction.Kind, values: values}}
			if instruction.Op == bytecode.MakeEnum {
				value.variant = uint32(instruction.Index)
				value.aggregate.variant = value.variant
			}
			current.stack = append(current.stack[:base], value)
		case bytecode.GetField:
			value := current.pop().aggregate.values[instruction.Index]
			current.stack = append(current.stack, value)
		case bytecode.ListAt:
			index := current.pop().Int
			items := current.pop().aggregate.values
			if index < 0 || index >= int64(len(items)) {
				return fail(ListIndexBounds, fmt.Sprintf("index %d out of bounds for list of length %d", index, len(items)))
			}
			current.stack = append(current.stack, items[index])
		case bytecode.ListLength:
			length := len(current.pop().aggregate.values)
			current.stack = append(current.stack, Value{Kind: ir.Int, Int: int64(length)})
		case bytecode.Jump:
			current.pc = instruction.Index
		case bytecode.JumpIfFalse:
			if !current.pop().Bool {
				current.pc = instruction.Index
			}
		case bytecode.HostCall:
			host := runtime.program.HostImports[instruction.Index]
			if hostCalls == runtime.maxHostCalls {
				access.auditReservationBudget(host.Contract)
				return fail(HostCallLimit, "host-call budget exhausted")
			}
			hostCalls++
			var result int64
			var present bool
			var fault *Error
			switch host.Contract {
			case hostops.InventoryReserve().Contract:
				quantity, sku := current.pop().Int, current.pop().Int
				result, fault = access.Reservation.dispatch(host.Contract, ReservationRequest{SKU: sku, Quantity: quantity})
				present = result > 0
			case hostops.InventoryReserveBatch().Contract:
				quantities, skus := current.pop(), current.pop()
				request, ok := runtime.reservationBatchRequest(skus, quantities)
				if !ok {
					auditReservation(access.ReservationBatch.Audit, host.Contract, ReservationInvalidRequest, false)
					return fail(HostInvalidRequest, "inventory.reserve_batch requires equal Int lists of 1 to 32 positive SKU and quantity pairs")
				}
				var cancelErr error
				if access.durableReservation != nil {
					result, fault, cancelErr = access.durableReservation.dispatch(ctx, host.Contract, request)
				} else {
					result, fault, cancelErr = access.ReservationBatch.dispatch(ctx, host.Contract, request, runtime.batchTarget, batch)
				}
				if cancelErr != nil {
					return Value{}, cancelErr
				}
				present = result > 0
			default:
				inventory := access.Inventory
				sku := current.pop().Int
				if sku <= 0 {
					return fail(HostInvalidRequest, "inventory.lookup requires a positive SKU")
				}
				if inventory.GrantedSKU != sku {
					return fail(HostOperationDenied, "inventory.lookup requires a grant for the requested SKU")
				}
				if !host.IsInventoryLookup() || inventory.Lookup == nil {
					return fail(HostUnavailable, "inventory.lookup adapter is unavailable")
				}
				if ctx != nil {
					if err := ctx.Err(); err != nil {
						return Value{}, err
					}
				}
				quantity, found, err := inventory.Lookup(sku)
				if ctx != nil {
					if contextErr := ctx.Err(); contextErr != nil {
						return Value{}, contextErr
					}
				}
				if err != nil {
					return fail(HostUnavailable, "inventory.lookup adapter failed")
				}
				if quantity < 0 || !found && quantity != 0 {
					return fail(HostInvalidResponse, "inventory.lookup adapter returned an invalid quantity")
				}
				result, present = quantity, found
			}
			if fault != nil {
				fault.Source, fault.InstructionCount, fault.FrameDepth = instruction.Source, dispatched, len(frames)
				return Value{}, fault
			}
			current.stack = append(current.stack, Value{
				Kind: host.Result, optionalKind: host.Result, Int: result, present: present,
			})
		case bytecode.Call:
			callee := &runtime.program.Functions[instruction.Index]
			if len(frames) >= runtime.maxFrames {
				runtime.auditSourceApproval(source, callee.SourceApproval, SourceBudgetExhausted)
				return fail(FrameLimit, "call frame exceeds budget")
			}
			base := len(current.stack) - len(callee.Params)
			if callee.SourceApproval != (ir.SourceDeclaration{}) {
				if dispatched == runtime.maxInstructions {
					runtime.auditSourceApproval(source, callee.SourceApproval, SourceBudgetExhausted)
					return fail(InstructionLimit, "instruction budget exhausted before source approval entry")
				}
				if err := runtime.admitSourceApproval(ctx, source, callee.SourceApproval, current.stack[base:]); err != nil {
					if fault, ok := err.(*Error); ok {
						fault.Source, fault.InstructionCount, fault.FrameDepth = instruction.Source, dispatched, len(frames)
					}
					return Value{}, err
				}
			}
			next := makeFrame(instruction.Index, callee, current.stack[base:])
			clear(current.stack[base:])
			current.stack = current.stack[:base]
			frames = append(frames, next)
		case bytecode.Return:
			runtime.auditSourceApproval(source, active.SourceApproval, SourceReturned)
			result := Value{Kind: ir.Void}
			if active.Result != ir.Void {
				result = current.pop()
			}
			*current = frame{}
			frames = frames[:len(frames)-1]
			if len(frames) == 0 {
				return result, nil
			}
			if result.Kind != ir.Void {
				caller := &frames[len(frames)-1]
				caller.stack = append(caller.stack, result)
			}
		}
	}
}

func makeFrame(id int, function *bytecode.Function, args []Value) frame {
	locals := make([]Value, len(function.Locals))
	copy(locals, args)
	return frame{function: id, locals: locals}
}

func checkedArithmetic(op bytecode.Op, left, right int64) (int64, ErrorCode) {
	switch op {
	case bytecode.Add:
		result := left + right
		if right > 0 && result < left || right < 0 && result > left {
			return 0, IntegerOverflow
		}
		return result, ""
	case bytecode.Sub:
		result := left - right
		if right < 0 && result < left || right > 0 && result > left {
			return 0, IntegerOverflow
		}
		return result, ""
	case bytecode.Mul:
		if left == -1 && right == math.MinInt64 || right == -1 && left == math.MinInt64 {
			return 0, IntegerOverflow
		}
		result := left * right
		if right != 0 && result/right != left {
			return 0, IntegerOverflow
		}
		return result, ""
	case bytecode.Div:
		if right == 0 {
			return 0, DivisionByZero
		}
		if left == math.MinInt64 && right == -1 {
			return 0, IntegerOverflow
		}
		return left / right, ""
	case bytecode.Mod:
		if right == 0 {
			return 0, DivisionByZero
		}
		return left % right, ""
	}
	panic("invalid arithmetic opcode after bytecode validation")
}

func compare(op bytecode.Op, left, right Value) bool {
	switch op {
	case bytecode.Eq, bytecode.Ne:
		equal := left.Int == right.Int
		if left.Kind == ir.Bool {
			equal = left.Bool == right.Bool
		}
		return equal == (op == bytecode.Eq)
	case bytecode.Lt:
		return left.Int < right.Int
	case bytecode.Le:
		return left.Int <= right.Int
	case bytecode.Gt:
		return left.Int > right.Int
	case bytecode.Ge:
		return left.Int >= right.Int
	}
	panic("invalid comparison opcode after bytecode validation")
}

func printValue(value Value) string {
	switch value.Kind {
	case ir.Int:
		return strconv.FormatInt(value.Int, 10)
	case ir.Bool:
		return strconv.FormatBool(value.Bool)
	case ir.String:
		return value.Text
	}
	panic("invalid print operand after bytecode validation")
}
