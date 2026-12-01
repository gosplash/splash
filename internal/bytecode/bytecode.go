// Package bytecode lowers validated typed IR and independently checks the
// resulting instruction stream before it can be executed.
package bytecode

import (
	"fmt"
	"slices"
	"unicode/utf8"

	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/token"
)

type Op uint8

const (
	Const Op = iota + 1
	Load
	Store
	Add
	Sub
	Mul
	Div
	Mod
	Eq
	Ne
	Lt
	Le
	Gt
	Ge
	Neg
	Not
	Call
	Print
	MakeRecord
	GetField
	Jump
	JumpIfFalse
	Return
	None
	Some
	IsPresent
	Unwrap
	MakeList
	ListAt
	ListLength
	EnumConst
	EnumEqual
	MakeEnum
	EnumIs
	EnumPayload
	HostCall
)

// Instruction uses Index for a local, function, branch target, field slot,
// or host import.
// MakeList uses it for the element count. Const specifies a primitive kind.
// Record, optional, and list operations specify the kind they operate on.
type Instruction struct {
	Op     Op
	Index  int
	Kind   ir.Kind
	Int    int64
	Bool   bool
	Text   string
	Source token.Position
}

type Function struct {
	Params         []ir.Kind
	Result         ir.Kind
	Locals         []ir.Kind // Parameter slots come first.
	Tool           ir.ToolDeclaration
	SourceApproval ir.SourceDeclaration
	Code           []Instruction
	Source         token.Position
}

type Program struct {
	Records               []ir.Record
	Enums                 []ir.Enum
	Composites            ir.CompositeTypes
	Functions             []Function
	HostImports           []ir.HostImport
	ToolExports           []ir.ToolExport
	SourceApprovalCapture string
	SourceApprovalGates   []ir.SourceApprovalGate
	Entry                 int // -1 for a program only used through direct invocation.
}

type ValidationError struct {
	Source token.Position
	Detail string
}

func (e *ValidationError) Error() string {
	if e.Source.File == "" {
		return e.Detail
	}
	return fmt.Sprintf("%s: %s", e.Source, e.Detail)
}

// Lower validates IR even when the module came from the source compiler.
func Lower(input ir.Program) (Program, error) {
	if err := ir.Validate(input); err != nil {
		return Program{}, err
	}
	result := Program{
		Entry: input.Entry, Records: ir.CloneRecords(input.Records), Enums: ir.CloneEnums(input.Enums),
		Composites:            slices.Clone(input.Composites),
		Functions:             make([]Function, len(input.Functions)),
		HostImports:           slices.Clone(input.HostImports),
		ToolExports:           slices.Clone(input.ToolExports),
		SourceApprovalCapture: input.SourceApprovalCapture,
		SourceApprovalGates:   ir.CloneSourceApprovalGates(input.SourceApprovalGates),
	}
	for index, fn := range input.Functions {
		result.Functions[index] = lowerFunction(fn)
	}
	return result, nil
}

func lowerFunction(fn ir.Function) Function {
	out := Function{
		Params: slices.Clone(fn.Params), Result: fn.Result, Locals: slices.Clone(fn.Locals),
		Source: fn.Source, Tool: fn.Tool, SourceApproval: fn.SourceApproval,
	}
	temps := make(map[int]int)
	blockStarts := make([]int, len(fn.Blocks))
	var branches []int
	for index, block := range fn.Blocks {
		blockStarts[index] = len(out.Code)
		for _, operation := range block.Ops {
			for _, argument := range operation.Args {
				out.Code = append(out.Code, Instruction{Op: Load, Index: temps[argument], Source: operation.Source})
			}
			instruction := Instruction{Op: instructionOp(operation.Op), Source: operation.Source}
			switch operation.Op {
			case ir.Load, ir.Store, ir.Call, ir.HostCall:
				instruction.Index = operation.Index
			case ir.Const:
				instruction.Kind, instruction.Int = operation.Type, operation.Int
				instruction.Bool, instruction.Text = operation.Bool, operation.Text
			case ir.EnumConst, ir.MakeEnum:
				instruction.Kind, instruction.Index = operation.Type, operation.Index
			case ir.MakeRecord, ir.None, ir.Some:
				instruction.Kind = operation.Type
			case ir.MakeList:
				instruction.Kind, instruction.Index = operation.Type, len(operation.Args)
			case ir.GetField, ir.IsPresent, ir.Unwrap, ir.ListAt, ir.ListLength, ir.EnumEqual, ir.EnumIs, ir.EnumPayload:
				instruction.Kind = out.Locals[temps[operation.Args[0]]]
				instruction.Index = operation.Index
			}
			out.Code = append(out.Code, instruction)
			if operation.Type != ir.Void {
				slot := len(out.Locals)
				temps[operation.Dest] = slot
				out.Locals = append(out.Locals, operation.Type)
				out.Code = append(out.Code, Instruction{Op: Store, Index: slot, Source: operation.Source})
			}
		}
		end := block.End
		switch end.Op {
		case ir.Jump:
			branches = append(branches, len(out.Code))
			out.Code = append(out.Code, Instruction{Op: Jump, Index: end.Target, Source: end.Source})
		case ir.Branch:
			out.Code = append(out.Code, Instruction{Op: Load, Index: temps[end.Value], Source: end.Source})
			branches = append(branches, len(out.Code), len(out.Code)+1)
			out.Code = append(out.Code,
				Instruction{Op: JumpIfFalse, Index: end.Else, Source: end.Source},
				Instruction{Op: Jump, Index: end.Target, Source: end.Source},
			)
		case ir.Return:
			if end.Value >= 0 {
				out.Code = append(out.Code, Instruction{Op: Load, Index: temps[end.Value], Source: end.Source})
			}
			out.Code = append(out.Code, Instruction{Op: Return, Source: end.Source})
		}
	}
	for _, pc := range branches {
		out.Code[pc].Index = blockStarts[out.Code[pc].Index]
	}
	return out
}

func instructionOp(op ir.Op) Op {
	return [...]Op{
		ir.Const: Const, ir.Load: Load, ir.Store: Store, ir.Add: Add, ir.Sub: Sub, ir.Mul: Mul,
		ir.Div: Div, ir.Mod: Mod, ir.Eq: Eq, ir.Ne: Ne, ir.Lt: Lt, ir.Le: Le, ir.Gt: Gt,
		ir.Ge: Ge, ir.Neg: Neg, ir.Not: Not, ir.Call: Call, ir.Print: Print,
		ir.MakeRecord: MakeRecord, ir.GetField: GetField,
		ir.None: None, ir.Some: Some, ir.IsPresent: IsPresent, ir.Unwrap: Unwrap,
		ir.MakeList: MakeList, ir.ListAt: ListAt, ir.ListLength: ListLength,
		ir.EnumConst: EnumConst, ir.EnumEqual: EnumEqual,
		ir.MakeEnum: MakeEnum, ir.EnumIs: EnumIs, ir.EnumPayload: EnumPayload,
		ir.HostCall: HostCall,
	}[op]
}

// Validate checks all instruction encodings and runs typed stack and local
// initialization analysis over every reachable control-flow edge.
func Validate(program Program) error {
	return validate(program, nil)
}

// The portable profile budgets the same type-flow checker used by the VM.
// Ordinary in-memory validation retains its existing behavior.
type flowBudget struct {
	remaining int
}

func (budget *flowBudget) spend(work int) bool {
	if work > budget.remaining {
		return false
	}
	budget.remaining -= work
	return true
}

const flowLimitDetail = "bytecode validation work limit exceeded"

func validate(program Program, budget *flowBudget) error {
	if err := ir.ValidateHostImports(program.HostImports); err != nil {
		return &ValidationError{Detail: err.Error()}
	}
	if program.Entry < -1 || program.Entry >= len(program.Functions) || len(program.Functions) == 0 {
		return &ValidationError{Detail: "invalid program entry or missing function"}
	}
	if program.Entry >= 0 {
		entry := program.Functions[program.Entry]
		if len(entry.Params) != 0 || entry.Result != ir.Void {
			return &ValidationError{Source: entry.Source, Detail: "entry function must take no parameters and return Void"}
		}
	}
	if err := program.Composites.ValidateSchemas(program.Records, program.Enums); err != nil {
		return &ValidationError{Detail: err.Error()}
	}
	if err := ir.ValidateToolExports(program.ToolExports, program.HostImports, program.Entry, len(program.Functions), func(index int) (ir.ToolDeclaration, []ir.Kind, ir.Kind) {
		fn := program.Functions[index]
		return fn.Tool, fn.Params, fn.Result
	}); err != nil {
		return &ValidationError{Detail: err.Error()}
	}
	if err := ir.ValidateSourceApprovalGates(program.SourceApprovalCapture, program.SourceApprovalGates,
		program.Entry, len(program.ToolExports), len(program.Functions), func(index int) (ir.SourceDeclaration, []ir.Kind, ir.Kind) {
			fn := program.Functions[index]
			return fn.SourceApproval, fn.Params, fn.Result
		}); err != nil {
		return &ValidationError{Detail: err.Error()}
	}
	for _, fn := range program.Functions {
		if err := validateFunctionEncoding(fn, program); err != nil {
			return err
		}
	}
	for _, fn := range program.Functions {
		if err := validateFlow(fn, program, budget); err != nil {
			return err
		}
	}
	return nil
}

func validateFunctionEncoding(fn Function, program Program) error {
	if len(fn.Code) == 0 || len(fn.Params) > len(fn.Locals) ||
		!slices.Equal(fn.Params, fn.Locals[:len(fn.Params)]) ||
		fn.Result != ir.Void && !program.Composites.IsValue(program.Records, program.Enums, fn.Result) {
		return &ValidationError{Source: fn.Source, Detail: "invalid function signature or missing code"}
	}
	for _, local := range fn.Locals {
		if !program.Composites.IsValue(program.Records, program.Enums, local) {
			return &ValidationError{Source: fn.Source, Detail: "invalid local type"}
		}
	}
	for _, instruction := range fn.Code {
		var limit int
		switch instruction.Op {
		case Const:
			if !ir.IsPrimitiveValue(instruction.Kind) || instruction.Index != 0 {
				return &ValidationError{Source: instruction.Source, Detail: "invalid constant operands"}
			}
			if instruction.Kind == ir.String && !utf8.ValidString(instruction.Text) {
				return &ValidationError{Source: instruction.Source, Detail: "string constant must be valid UTF-8"}
			}
			continue
		case EnumConst, EnumEqual, MakeEnum, EnumIs, EnumPayload:
			enum, ok := ir.EnumFor(program.Enums, instruction.Kind)
			if !ok || instruction.Int != 0 || instruction.Bool || instruction.Text != "" {
				return &ValidationError{Source: instruction.Source, Detail: "invalid enum instruction operands"}
			}
			if instruction.Op == EnumEqual {
				if instruction.Index != 0 {
					return &ValidationError{Source: instruction.Source, Detail: "invalid enum instruction operands"}
				}
				continue
			}
			if !enum.HasVariant(instruction.Index) {
				return &ValidationError{Source: instruction.Source, Detail: "invalid enum instruction operands"}
			}
			payload := enum.VariantPayload(instruction.Index)
			if instruction.Op == EnumConst && payload != 0 ||
				(instruction.Op == MakeEnum || instruction.Op == EnumPayload) && payload == 0 {
				return &ValidationError{Source: instruction.Source, Detail: "enum instruction does not match the declared payload"}
			}
			continue
		case MakeRecord, GetField:
			record, ok := ir.RecordFor(program.Records, instruction.Kind)
			if !ok || instruction.Index < 0 ||
				instruction.Op == MakeRecord && instruction.Index != 0 ||
				instruction.Op == GetField && instruction.Index >= len(record.Fields) {
				return &ValidationError{Source: instruction.Source, Detail: "invalid record instruction operands"}
			}
			continue
		case None, Some, IsPresent, Unwrap:
			if program.Composites.OptionalPayload(instruction.Kind) == 0 ||
				!program.Composites.IsValue(program.Records, program.Enums, instruction.Kind) || instruction.Index != 0 {
				return &ValidationError{Source: instruction.Source, Detail: "invalid optional instruction operands"}
			}
			continue
		case MakeList, ListAt, ListLength:
			if program.Composites.ListElement(instruction.Kind) == 0 || !program.Composites.IsValue(program.Records, program.Enums, instruction.Kind) ||
				instruction.Index < 0 || instruction.Index > ir.MaxListElements ||
				instruction.Op != MakeList && instruction.Index != 0 {
				return &ValidationError{Source: instruction.Source, Detail: "invalid list instruction operands"}
			}
			continue
		case Load, Store:
			limit = len(fn.Locals)
		case HostCall:
			if instruction.Index < 0 || instruction.Index >= len(program.HostImports) ||
				instruction.Kind != 0 || instruction.Int != 0 || instruction.Bool || instruction.Text != "" {
				return &ValidationError{Source: instruction.Source, Detail: "invalid host call operands"}
			}
			continue
		case Call:
			limit = len(program.Functions)
		case Jump, JumpIfFalse:
			limit = len(fn.Code)
		case Add, Sub, Mul, Div, Mod, Eq, Ne, Lt, Le, Gt, Ge, Neg, Not, Print, Return:
			limit = 1 // These opcodes have no index operand.
		default:
			return &ValidationError{Source: instruction.Source, Detail: "unknown bytecode opcode"}
		}
		if instruction.Index < 0 || instruction.Index >= limit || instruction.Kind != 0 {
			return &ValidationError{Source: instruction.Source, Detail: "invalid instruction operand"}
		}
	}
	return nil
}

type flowState struct {
	stack       []ir.Kind
	initialized []bool
}

func validateFlow(fn Function, program Program, budget *flowBudget) error {
	// Encoding validation has already checked every branch target. A block
	// starts at the entry, a branch target, or just after a control transfer.
	leaders := make([]bool, len(fn.Code))
	leaders[0] = true
	for pc, instruction := range fn.Code {
		switch instruction.Op {
		case Jump, JumpIfFalse:
			leaders[instruction.Index] = true
		case Return:
		default:
			continue
		}
		if pc+1 < len(fn.Code) {
			leaders[pc+1] = true
		}
	}

	initial := flowState{initialized: make([]bool, len(fn.Locals))}
	for index := range fn.Params {
		initial.initialized[index] = true
	}
	states := map[int]*flowState{0: &initial}
	queue := []int{0}
	for len(queue) > 0 {
		pc := queue[0]
		queue = queue[1:]
		prev := states[pc]
		if budget != nil && !budget.spend(1+len(prev.stack)+len(prev.initialized)) {
			return &ValidationError{Source: fn.Code[pc].Source, Detail: flowLimitDetail}
		}
		next := flowState{stack: slices.Clone(prev.stack), initialized: slices.Clone(prev.initialized)}
		// Advance one working state through the block. Only entries need
		// snapshots for joins and the fixed-point worklist.
		for {
			// A typed operation may scan or copy stack operands.
			if budget != nil && !budget.spend(1+len(next.stack)) {
				return &ValidationError{Source: fn.Code[pc].Source, Detail: flowLimitDetail}
			}
			if err := next.apply(&fn, program, fn.Code[pc]); err != nil {
				return err
			}
			if pc+1 == len(fn.Code) || leaders[pc+1] {
				break
			}
			pc++
		}
		instruction := fn.Code[pc]
		if instruction.Op == Return {
			continue
		}
		successors := [2]int{pc + 1}
		count := 1
		switch instruction.Op {
		case Jump:
			successors[0] = instruction.Index
		case JumpIfFalse:
			successors[1] = instruction.Index
			count = 2
		}
		for _, target := range successors[:count] {
			if budget != nil && !budget.spend(1+len(next.stack)+len(next.initialized)) {
				return &ValidationError{Source: instruction.Source, Detail: flowLimitDetail}
			}
			if target >= len(fn.Code) {
				return &ValidationError{Source: instruction.Source, Detail: "control flow falls through the end of the function"}
			}
			joined := states[target]
			if joined == nil {
				state := flowState{stack: slices.Clone(next.stack), initialized: slices.Clone(next.initialized)}
				states[target] = &state
				queue = append(queue, target)
				continue
			}
			if !slices.Equal(joined.stack, next.stack) {
				return &ValidationError{Source: fn.Code[target].Source, Detail: "stack shape differs across control-flow paths"}
			}
			changed := false
			for index, initialized := range next.initialized {
				if joined.initialized[index] && !initialized {
					joined.initialized[index] = false
					changed = true
				}
			}
			if changed {
				queue = append(queue, target)
			}
		}
	}
	return nil
}

func (s *flowState) apply(fn *Function, program Program, instruction Instruction) error {
	badStack := &ValidationError{Source: instruction.Source, Detail: "incorrect operand types or stack underflow"}
	switch instruction.Op {
	case Const, EnumConst:
		s.stack = append(s.stack, instruction.Kind)
	case EnumEqual:
		if !s.popPair(instruction.Kind) {
			return badStack
		}
		s.stack = append(s.stack, ir.Bool)
	case MakeEnum:
		enum, _ := ir.EnumFor(program.Enums, instruction.Kind)
		if !s.pop(enum.VariantPayload(instruction.Index)) {
			return badStack
		}
		s.stack = append(s.stack, instruction.Kind)
	case EnumIs, EnumPayload:
		if !s.pop(instruction.Kind) {
			return badStack
		}
		result := ir.Bool
		if instruction.Op == EnumPayload {
			enum, _ := ir.EnumFor(program.Enums, instruction.Kind)
			result = enum.VariantPayload(instruction.Index)
		}
		s.stack = append(s.stack, result)
	case None:
		s.stack = append(s.stack, instruction.Kind)
	case Some:
		if !s.pop(program.Composites.OptionalPayload(instruction.Kind)) {
			return badStack
		}
		s.stack = append(s.stack, instruction.Kind)
	case IsPresent, Unwrap:
		if !s.pop(instruction.Kind) {
			return badStack
		}
		result := ir.Bool
		if instruction.Op == Unwrap {
			result = program.Composites.OptionalPayload(instruction.Kind)
		}
		s.stack = append(s.stack, result)
	case Load:
		if !s.initialized[instruction.Index] {
			return &ValidationError{Source: instruction.Source, Detail: "read of an uninitialized local"}
		}
		s.stack = append(s.stack, fn.Locals[instruction.Index])
	case Store:
		if !s.pop(fn.Locals[instruction.Index]) {
			return badStack
		}
		s.initialized[instruction.Index] = true
	case Add, Sub, Mul, Div, Mod, Lt, Le, Gt, Ge:
		if !s.popPair(ir.Int) {
			return badStack
		}
		kind := ir.Int
		if instruction.Op == Lt || instruction.Op == Le || instruction.Op == Gt || instruction.Op == Ge {
			kind = ir.Bool
		}
		s.stack = append(s.stack, kind)
	case Eq, Ne:
		if len(s.stack) < 2 {
			return badStack
		}
		kind := s.stack[len(s.stack)-1]
		if (kind != ir.Int && kind != ir.Bool) || !s.popPair(kind) {
			return badStack
		}
		s.stack = append(s.stack, ir.Bool)
	case Neg, Not:
		kind := ir.Int
		if instruction.Op == Not {
			kind = ir.Bool
		}
		if !s.pop(kind) {
			return badStack
		}
		s.stack = append(s.stack, kind)
	case Print:
		if len(s.stack) == 0 || !ir.IsPrimitiveValue(s.stack[len(s.stack)-1]) {
			return badStack
		}
		s.stack = s.stack[:len(s.stack)-1]
	case MakeRecord:
		record, _ := ir.RecordFor(program.Records, instruction.Kind)
		base := len(s.stack) - len(record.Fields)
		if base < 0 || !slices.Equal(s.stack[base:], record.Fields) {
			return badStack
		}
		s.stack = append(s.stack[:base], instruction.Kind)
	case GetField:
		if !s.pop(instruction.Kind) {
			return badStack
		}
		record, _ := ir.RecordFor(program.Records, instruction.Kind)
		s.stack = append(s.stack, record.Fields[instruction.Index])
	case MakeList:
		element := program.Composites.ListElement(instruction.Kind)
		base := len(s.stack) - instruction.Index
		if base < 0 {
			return badStack
		}
		for _, operand := range s.stack[base:] {
			if operand != element {
				return badStack
			}
		}
		s.stack = append(s.stack[:base], instruction.Kind)
	case ListAt:
		if !s.pop(ir.Int) || !s.pop(instruction.Kind) {
			return badStack
		}
		s.stack = append(s.stack, program.Composites.ListElement(instruction.Kind))
	case ListLength:
		if !s.pop(instruction.Kind) {
			return badStack
		}
		s.stack = append(s.stack, ir.Int)
	case JumpIfFalse:
		if !s.pop(ir.Bool) {
			return badStack
		}
	case HostCall:
		host := program.HostImports[instruction.Index]
		parameters := host.Parameters()
		for index := len(parameters) - 1; index >= 0; index-- {
			if !s.pop(parameters[index]) {
				return badStack
			}
		}
		s.stack = append(s.stack, host.Result)
	case Call:
		callee := program.Functions[instruction.Index]
		if len(s.stack) < len(callee.Params) {
			return badStack
		}
		base := len(s.stack) - len(callee.Params)
		if !slices.Equal(s.stack[base:], callee.Params) {
			return badStack
		}
		s.stack = s.stack[:base]
		if callee.Result != ir.Void {
			s.stack = append(s.stack, callee.Result)
		}
	case Return:
		if (fn.Result != ir.Void && !s.pop(fn.Result)) || len(s.stack) != 0 {
			return &ValidationError{Source: instruction.Source, Detail: "return stack does not match function result"}
		}
	}
	return nil
}

func (s *flowState) pop(kind ir.Kind) bool {
	v := len(s.stack) - 1
	if v < 0 || s.stack[v] != kind {
		return false
	}
	s.stack = s.stack[:v]
	return true
}

func (s *flowState) popPair(kind ir.Kind) bool {
	base := len(s.stack) - 2
	if base < 0 || s.stack[base] != kind || s.stack[base+1] != kind {
		return false
	}
	s.stack = s.stack[:base]
	return true
}
