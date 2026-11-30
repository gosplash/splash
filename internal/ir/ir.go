// Package ir defines and validates Splash's backend-independent typed operations.
package ir

import (
	"fmt"
	"slices"
	"unicode/utf8"

	"gosplash.dev/splash/internal/token"
)

type Kind uint32

const (
	Void Kind = iota + 1
	String
	Int
	Bool
	StringOptional
	IntOptional
	BoolOptional
	RecordBase // Record kinds start here and index the program's record table.
)

// MaxListElements bounds the number of values copied into one immutable list.
const MaxListElements = 4096

const (
	optionalRecordTag Kind = 1 << 30
	listTag           Kind = 1 << 31
)

func isRecordKind(kind Kind) bool {
	return kind >= RecordBase && kind < EnumBase
}

func (kind Kind) String() string {
	if element := ListElement(kind); element != 0 {
		return "List<" + element.String() + ">"
	}
	if payload := OptionalPayload(kind); payload != 0 {
		return payload.String() + "?"
	}
	switch kind {
	case Void:
		return "Void"
	case String:
		return "String"
	case Int:
		return "Int"
	case Bool:
		return "Bool"
	default:
		if isRecordKind(kind) {
			return fmt.Sprintf("record %d", kind-RecordBase)
		}
		if IsEnumKind(kind) {
			return fmt.Sprintf("enum %d", kind-EnumBase)
		}
		if kind&compositeTag == compositeTag {
			return fmt.Sprintf("composite type %d", kind&^compositeTag)
		}
		return fmt.Sprintf("invalid kind %d", kind)
	}
}

type Program struct {
	Records               []Record
	Enums                 []Enum
	Composites            CompositeTypes
	Functions             []Function
	HostImports           []HostImport
	ToolExports           []ToolExport
	SourceApprovalCapture string
	SourceApprovalGates   []SourceApprovalGate
	Entry                 int
}

// Record holds declaration-order field types. Its table index is its nominal
// identity within a program, even when two declarations have the same shape.
type Record struct {
	Fields []Kind
}

func RecordFor(records []Record, kind Kind) (Record, bool) {
	if !isRecordKind(kind) || uint64(kind-RecordBase) >= uint64(len(records)) {
		return Record{}, false
	}
	return records[kind-RecordBase], true
}

func CloneRecords(records []Record) []Record {
	cloned := slices.Clone(records)
	for i := range cloned {
		cloned[i].Fields = slices.Clone(records[i].Fields)
	}
	return cloned
}

func IsPrimitiveValue(kind Kind) bool {
	return kind == Int || kind == Bool || kind == String
}

// ListKind encodes a scalar or nominal record element kind, or returns zero.
// Validate verifies that a nominal element exists in the owning program.
func ListKind(element Kind) Kind {
	if !IsPrimitiveValue(element) && !isRecordKind(element) {
		return 0
	}
	return listTag | element
}

// ListElement returns the element kind of a list, or zero for a non-list kind.
func ListElement(kind Kind) Kind {
	if kind < listTag {
		return 0
	}
	element := kind &^ listTag
	if !IsPrimitiveValue(element) && !isRecordKind(element) {
		return 0
	}
	return element
}

// OptionalKind returns the optional kind for a scalar or nominal record payload,
// or zero. Validate checks that a nominal payload exists in the program.
func OptionalKind(payload Kind) Kind {
	switch payload {
	case String:
		return StringOptional
	case Int:
		return IntOptional
	case Bool:
		return BoolOptional
	default:
		if isRecordKind(payload) {
			return optionalRecordTag | payload
		}
		return 0
	}
}

// OptionalPayload returns the scalar or nominal record kind of an optional, or zero.
func OptionalPayload(kind Kind) Kind {
	switch kind {
	case StringOptional:
		return String
	case IntOptional:
		return Int
	case BoolOptional:
		return Bool
	default:
		if payload := kind &^ optionalRecordTag; kind&optionalRecordTag != 0 && isRecordKind(payload) {
			return payload
		}
		return 0
	}
}

func isCompactValue(records []Record, enums []Enum, kind Kind) bool {
	if payload := OptionalPayload(kind); payload != 0 {
		kind = payload
	} else if element := ListElement(kind); element != 0 {
		kind = element
	}
	_, record := RecordFor(records, kind)
	_, enum := EnumFor(enums, kind)
	return record || enum || IsPrimitiveValue(kind)
}

// ValidateSchemas checks type descriptors and record fields. Lists and
// optionals can hold no records, so only required record fields form edges.
func (types CompositeTypes) ValidateSchemas(records []Record, enums []Enum) error {
	if uint64(len(records)) > uint64(EnumBase-RecordBase) || uint64(len(enums)) > uint64(optionalRecordTag-EnumBase) {
		return fmt.Errorf("too many nominal types")
	}
	for index, enum := range enums {
		if enum.VariantCount == 0 {
			return fmt.Errorf("enum %d has no variants", index)
		}
		if enum.Payloads != nil && uint64(len(enum.Payloads)) != uint64(enum.VariantCount) {
			return fmt.Errorf("enum %d payload table length does not match its variants", index)
		}
		for ordinal, payload := range enum.Payloads {
			if payload != 0 && !IsPrimitiveValue(payload) {
				if _, ok := RecordFor(records, payload); !ok {
					return fmt.Errorf("enum %d variant %d has invalid payload type %s", index, ordinal, payload)
				}
			}
		}
	}
	if err := types.validate(records, enums); err != nil {
		return err
	}
	const (
		visiting = 1
		complete = 2
	)
	type frame struct{ record, nextField int }
	state := make([]uint8, len(records))
	var path []frame
	for root := range records {
		if state[root] == complete {
			continue
		}
		state[root] = visiting
		path = append(path, frame{record: root})
		for len(path) != 0 {
			top := &path[len(path)-1]
			fields := records[top.record].Fields
			if top.nextField == len(fields) {
				state[top.record] = complete
				path = path[:len(path)-1]
				continue
			}
			field := top.nextField
			top.nextField++
			kind := fields[field]
			_, enum := EnumFor(enums, kind)
			if IsPrimitiveValue(kind) || enum ||
				(types.ListElement(kind) != 0 || types.OptionalPayload(kind) >= RecordBase) && types.IsValue(records, enums, kind) {
				continue
			}
			if _, ok := RecordFor(records, kind); !ok {
				return fmt.Errorf("record %d field %d has invalid value type %s", top.record, field, kind)
			}
			child := int(kind - RecordBase)
			switch state[child] {
			case visiting:
				return fmt.Errorf("recursive record schema at record %d field %d", top.record, field)
			case complete:
				continue
			}
			state[child] = visiting
			path = append(path, frame{record: child})
		}
	}
	return nil
}

type Function struct {
	Params         []Kind
	Result         Kind
	Locals         []Kind // Parameters occupy the first slots.
	Tool           ToolDeclaration
	SourceApproval SourceDeclaration
	Blocks         []Block
	Source         token.Position
}

type Block struct {
	Ops []Instruction
	End Terminator
}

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

// Instruction defines a fresh temporary in Dest when Type is non-void.
// Args reads temporaries in this block. MakeRecord takes them in declaration
// order after the initializers have run. Index names a local, function, field,
// or host import, depending on the opcode.
type Instruction struct {
	Op     Op
	Type   Kind
	Dest   int
	Args   []int
	Index  int
	Int    int64
	Text   string
	Bool   bool
	Source token.Position
}

type TermOp uint8

const (
	Jump TermOp = iota + 1
	Branch
	Return
)

type Terminator struct {
	Op     TermOp
	Value  int // Condition for Branch, result for Return, or -1 for a Void return.
	Target int // Destination for Jump, true destination for Branch.
	Else   int // False destination for Branch.
	Source token.Position
}

type ValidationError struct {
	Source token.Position
	Detail string
}

func (e *ValidationError) Error() string {
	const code = "SPLASH_VM_INVALID_IR"
	if e.Source.File == "" {
		return fmt.Sprintf("%s: %s", code, e.Detail)
	}
	return fmt.Sprintf("%s: %s: %s", e.Source, code, e.Detail)
}

func invalid(source token.Position, format string, args ...any) error {
	return &ValidationError{Source: source, Detail: fmt.Sprintf(format, args...)}
}

// Validate checks structure and types everywhere, and definite local
// initialization on every reachable control-flow path.
func Validate(program Program) error {
	if err := ValidateHostImports(program.HostImports); err != nil {
		return &ValidationError{Detail: err.Error()}
	}
	if err := program.Composites.ValidateSchemas(program.Records, program.Enums); err != nil {
		return &ValidationError{Detail: err.Error()}
	}
	if program.Entry < -1 || program.Entry >= len(program.Functions) || program.Entry == -1 && len(program.ToolExports) == 0 {
		return invalid(token.Position{}, "invalid entry function %d", program.Entry)
	}
	if program.Entry >= 0 {
		entry := program.Functions[program.Entry]
		if len(entry.Params) != 0 || entry.Result != Void {
			return invalid(entry.Source, "entry function must take no parameters and return Void")
		}
	}
	if err := ValidateToolExports(program.ToolExports, program.HostImports, program.Entry, len(program.Functions), func(index int) (ToolDeclaration, []Kind, Kind) {
		fn := program.Functions[index]
		return fn.Tool, fn.Params, fn.Result
	}); err != nil {
		return &ValidationError{Detail: err.Error()}
	}
	if err := ValidateSourceApprovalGates(program.SourceApprovalCapture, program.SourceApprovalGates,
		program.Entry, len(program.ToolExports), len(program.Functions), func(index int) (SourceDeclaration, []Kind, Kind) {
			fn := program.Functions[index]
			return fn.SourceApproval, fn.Params, fn.Result
		}); err != nil {
		return &ValidationError{Detail: err.Error()}
	}
	for _, function := range program.Functions {
		if function.Result != Void && !program.Composites.IsValue(program.Records, program.Enums, function.Result) {
			return invalid(function.Source, "invalid function result type %s", function.Result)
		}
		if len(function.Params) > len(function.Locals) {
			return invalid(function.Source, "missing parameter slots")
		}
		for slot, kind := range function.Locals {
			if slot < len(function.Params) && kind != function.Params[slot] {
				return invalid(function.Source, "parameter %d does not match its local slot", slot)
			}
			if !program.Composites.IsValue(program.Records, program.Enums, kind) {
				return invalid(function.Source, "invalid local type %s in slot %d", kind, slot)
			}
		}
		if len(function.Blocks) == 0 {
			return invalid(function.Source, "function has no entry block")
		}
	}
	for _, function := range program.Functions {
		if err := validateBlocks(program, function); err != nil {
			return err
		}
		if err := validateInitialization(function); err != nil {
			return err
		}
	}
	return nil
}

func validateBlocks(program Program, function Function) error {
	definitions := make(map[int]bool)
	for _, block := range function.Blocks {
		temporaries := make(map[int]Kind)
		for _, inst := range block.Ops {
			if inst.Op == MakeList && len(inst.Args) > MaxListElements {
				return invalid(inst.Source, "list construction supports at most %d values", MaxListElements)
			}
			operands := make([]Kind, 0, len(inst.Args))
			for _, arg := range inst.Args {
				kind, ok := temporaries[arg]
				if !ok {
					return invalid(inst.Source, "undefined temporary %d in block", arg)
				}
				operands = append(operands, kind)
			}
			if err := validateInstruction(program, function, inst, operands); err != nil {
				return err
			}
			if inst.Type != Void {
				if inst.Dest < 0 || definitions[inst.Dest] {
					return invalid(inst.Source, "invalid or duplicate temporary definition %d", inst.Dest)
				}
				definitions[inst.Dest] = true
				temporaries[inst.Dest] = inst.Type
			}
		}
		if err := validateTerminator(function, block.End, temporaries); err != nil {
			return err
		}
	}
	return nil
}

func validateInstruction(program Program, function Function, inst Instruction, operands []Kind) error {
	expect := func(result Kind, args ...Kind) error {
		if inst.Type != result || !slices.Equal(operands, args) {
			return invalid(inst.Source, "invalid result or operand types for operation %d", inst.Op)
		}
		return nil
	}
	switch inst.Op {
	case Const:
		if !IsPrimitiveValue(inst.Type) || len(operands) != 0 {
			return invalid(inst.Source, "constant requires a value type and no operands")
		}
		if inst.Type == String && !utf8.ValidString(inst.Text) {
			return invalid(inst.Source, "string constant must be valid UTF-8")
		}
		return nil
	case Load, Store:
		if inst.Index < 0 || inst.Index >= len(function.Locals) {
			return invalid(inst.Source, "local slot %d out of range", inst.Index)
		}
		kind := function.Locals[inst.Index]
		if inst.Op == Load {
			return expect(kind)
		}
		return expect(Void, kind)
	case Add, Sub, Mul, Div, Mod:
		return expect(Int, Int, Int)
	case Lt, Le, Gt, Ge:
		return expect(Bool, Int, Int)
	case Eq, Ne:
		if len(operands) > 0 && operands[0] == Bool {
			return expect(Bool, Bool, Bool)
		}
		return expect(Bool, Int, Int)
	case EnumConst, MakeEnum:
		enum, ok := EnumFor(program.Enums, inst.Type)
		if !ok || !enum.HasVariant(inst.Index) || inst.Int != 0 || inst.Bool || inst.Text != "" {
			return invalid(inst.Source, "invalid enum variant")
		}
		payload := enum.VariantPayload(inst.Index)
		if inst.Op == EnumConst && payload == 0 {
			return expect(inst.Type)
		}
		if inst.Op == MakeEnum && payload != 0 {
			return expect(inst.Type, payload)
		}
		return invalid(inst.Source, "enum construction does not match the declared payload")
	case EnumIs, EnumPayload:
		if len(operands) != 1 || inst.Int != 0 || inst.Bool || inst.Text != "" {
			return invalid(inst.Source, "enum test or projection requires one enum operand")
		}
		enum, ok := EnumFor(program.Enums, operands[0])
		if !ok || !enum.HasVariant(inst.Index) {
			return invalid(inst.Source, "invalid enum variant")
		}
		if inst.Op == EnumIs {
			return expect(Bool, operands[0])
		}
		payload := enum.VariantPayload(inst.Index)
		if payload == 0 {
			return invalid(inst.Source, "enum variant has no payload")
		}
		return expect(payload, operands[0])
	case EnumEqual:
		if len(operands) != 2 || inst.Index != 0 || inst.Int != 0 || inst.Bool || inst.Text != "" {
			return invalid(inst.Source, "enum comparison requires two enum operands")
		}
		if _, ok := EnumFor(program.Enums, operands[0]); !ok {
			return invalid(inst.Source, "enum comparison requires a known enum")
		}
		return expect(Bool, operands[0], operands[0])
	case Neg:
		return expect(Int, Int)
	case Not:
		return expect(Bool, Bool)
	case HostCall:
		if inst.Index < 0 || inst.Index >= len(program.HostImports) || inst.Int != 0 || inst.Bool || inst.Text != "" {
			return invalid(inst.Source, "invalid host call operands")
		}
		host := program.HostImports[inst.Index]
		return expect(host.Result, host.Parameters()...)
	case Call:
		if inst.Index < 0 || inst.Index >= len(program.Functions) {
			return invalid(inst.Source, "call target %d out of range", inst.Index)
		}
		callee := program.Functions[inst.Index]
		return expect(callee.Result, callee.Params...)
	case Print:
		if inst.Type != Void || len(operands) != 1 || !IsPrimitiveValue(operands[0]) {
			return invalid(inst.Source, "print requires one value operand and a Void result")
		}
		return nil
	case None, Some:
		payload := program.Composites.OptionalPayload(inst.Type)
		if payload == 0 || !program.Composites.IsValue(program.Records, program.Enums, inst.Type) || inst.Index != 0 {
			return invalid(inst.Source, "optional construction requires a known optional result type")
		}
		if inst.Op == None {
			return expect(inst.Type)
		}
		return expect(inst.Type, payload)
	case IsPresent, Unwrap:
		if len(operands) != 1 || program.Composites.OptionalPayload(operands[0]) == 0 ||
			!program.Composites.IsValue(program.Records, program.Enums, operands[0]) || inst.Index != 0 {
			return invalid(inst.Source, "optional operation requires one known optional operand")
		}
		if inst.Op == IsPresent {
			return expect(Bool, operands[0])
		}
		return expect(program.Composites.OptionalPayload(operands[0]), operands[0])
	case MakeRecord:
		record, ok := RecordFor(program.Records, inst.Type)
		if !ok || !slices.Equal(operands, record.Fields) {
			return invalid(inst.Source, "record construction requires the declared field types")
		}
		return nil
	case GetField:
		if len(operands) != 1 {
			return invalid(inst.Source, "field projection requires one record")
		}
		record, ok := RecordFor(program.Records, operands[0])
		if !ok || inst.Index < 0 || inst.Index >= len(record.Fields) || inst.Type != record.Fields[inst.Index] {
			return invalid(inst.Source, "invalid field projection")
		}
		return nil
	case MakeList:
		element := program.Composites.ListElement(inst.Type)
		if element == 0 || !program.Composites.IsValue(program.Records, program.Enums, inst.Type) || inst.Index != 0 {
			return invalid(inst.Source, "list construction requires a known element type and no index")
		}
		for _, operand := range operands {
			if operand != element {
				return invalid(inst.Source, "list construction requires matching element types")
			}
		}
		return nil
	case ListAt, ListLength:
		if len(operands) == 0 || inst.Index != 0 || !program.Composites.IsValue(program.Records, program.Enums, operands[0]) || program.Composites.ListElement(operands[0]) == 0 {
			return invalid(inst.Source, "list operation requires a known list type")
		}
		if inst.Op == ListLength {
			return expect(Int, operands[0])
		}
		return expect(program.Composites.ListElement(operands[0]), operands[0], Int)
	default:
		return invalid(inst.Source, "unknown operation %d", inst.Op)
	}
}

func validateTerminator(function Function, end Terminator, temporaries map[int]Kind) error {
	switch end.Op {
	case Jump:
		if end.Target < 0 || end.Target >= len(function.Blocks) {
			return invalid(end.Source, "branch target %d out of range", end.Target)
		}
	case Branch:
		if temporaries[end.Value] != Bool {
			return invalid(end.Source, "branch requires a Bool condition defined in the block")
		}
		if end.Target < 0 || end.Target >= len(function.Blocks) || end.Else < 0 || end.Else >= len(function.Blocks) {
			return invalid(end.Source, "branch target out of range")
		}
	case Return:
		if function.Result == Void {
			if end.Value != -1 {
				return invalid(end.Source, "Void return cannot return a value")
			}
		} else if temporaries[end.Value] != function.Result {
			return invalid(end.Source, "return requires a %s value defined in the block", function.Result)
		}
	default:
		return invalid(end.Source, "missing or invalid block terminator")
	}
	return nil
}

func validateInitialization(function Function) error {
	inputs := make([][]bool, len(function.Blocks))
	inputs[0] = make([]bool, len(function.Locals))
	for slot := range function.Params {
		inputs[0][slot] = true
	}
	queued := make([]bool, len(function.Blocks))
	queued[0] = true
	work := []int{0}

	// Intersect predecessor states. Once a slot is uninitialized at a block
	// entry, a later predecessor cannot turn it into an initialized slot.
	for len(work) > 0 {
		index := work[len(work)-1]
		work = work[:len(work)-1]
		queued[index] = false
		block := function.Blocks[index]
		state := slices.Clone(inputs[index])
		for _, inst := range block.Ops {
			switch inst.Op {
			case Store:
				state[inst.Index] = true
			case Load:
				if !state[inst.Index] {
					return invalid(inst.Source, "load from uninitialized local %d", inst.Index)
				}
			}
		}
		if block.End.Op == Return {
			continue
		}
		targets := []int{block.End.Target}
		if block.End.Op == Branch {
			targets = append(targets, block.End.Else)
		}
		for _, target := range targets {
			input := inputs[target]
			changed := input == nil
			if input == nil {
				inputs[target] = slices.Clone(state)
			} else {
				for slot := range input {
					if input[slot] && !state[slot] {
						input[slot] = false
						changed = true
					}
				}
			}
			if changed && !queued[target] {
				work = append(work, target)
				queued[target] = true
			}
		}
	}
	return nil
}
