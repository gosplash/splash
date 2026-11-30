package bytecode

import (
	"encoding/binary"
	"fmt"
	"io"
	"slices"
	"unicode/utf8"

	"gosplash.dev/splash/internal/ir"
)

const (
	closedArtifactMagic   = "SPBC"
	closedArtifactVersion = 1
	closedArtifactProfile = 1
	closedHeaderSize      = 12

	// MaxClosedApplicationBytes bounds the complete frame, including the header.
	MaxClosedApplicationBytes = 256 * 1024
	maxClosedTypes            = 128 // Each of the two nominal type tables.
	maxClosedFields           = 128 // Per record or enum.
	maxClosedFunctions        = 128
	maxClosedFunctionLocals   = 512
	maxClosedLocals           = 8192
	maxClosedFunctionCode     = 1024
	maxClosedCode             = 8192
	maxClosedText             = 4096
	maxClosedFlowWork         = 1_000_000
)

type artifactProfile uint16

// EncodeClosedApplication serializes validated closed bytecode. The frame
// represents execution inputs; it carries no source verification or authority.
func EncodeClosedApplication(program Program) ([]byte, error) {
	if err := checkClosedApplicationBounds(program); err != nil {
		return nil, err
	}
	return encodeArtifact(program, closedArtifactProfile)
}

func encodeArtifact(program Program, profile artifactProfile) ([]byte, error) {
	budget := flowBudget{remaining: maxClosedFlowWork}
	if err := validate(program, &budget); err != nil {
		return nil, err
	}

	writer := closedWriter{data: make([]byte, closedHeaderSize), profile: profile}
	writer.program(program)
	if profile == governedArtifactProfile {
		writer.governedMetadata(program)
	}
	if writer.err != nil {
		return nil, writer.err
	}
	copy(writer.data, closedArtifactMagic)
	binary.LittleEndian.PutUint16(writer.data[4:6], closedArtifactVersion)
	binary.LittleEndian.PutUint16(writer.data[6:8], uint16(profile))
	binary.LittleEndian.PutUint32(writer.data[8:12], uint32(len(writer.data)-closedHeaderSize))
	return writer.data, nil
}

func (w *closedWriter) program(program Program) {
	w.u16(uint16(len(program.Records)))
	for _, record := range program.Records {
		w.kinds(record.Fields)
	}
	w.u16(uint16(len(program.Enums)))
	for _, enum := range program.Enums {
		w.u16(uint16(enum.VariantCount))
		for ordinal := range int(enum.VariantCount) {
			w.kind(enum.VariantPayload(ordinal))
		}
	}
	w.u16(uint16(len(program.Functions)))
	w.u16(uint16(program.Entry))
	for _, fn := range program.Functions {
		w.kind(fn.Result)
		w.u16(uint16(len(fn.Params)))
		w.kinds(fn.Locals)
		w.u16(uint16(len(fn.Code)))
		for _, instruction := range fn.Code {
			w.instruction(instruction)
		}
	}
}

func checkClosedApplicationBounds(program Program) error {
	if program.Entry < 0 || len(program.HostImports) != 0 || len(program.ToolExports) != 0 ||
		len(program.SourceApprovalGates) != 0 || program.SourceApprovalCapture != "" {
		return fmt.Errorf("closed bytecode requires an application entry without governed metadata")
	}
	if err := checkArtifactTableBounds(program); err != nil {
		return err
	}
	for _, fn := range program.Functions {
		if fn.Tool != (ir.ToolDeclaration{}) || fn.SourceApproval != (ir.SourceDeclaration{}) {
			return fmt.Errorf("closed bytecode function contains governed metadata")
		}
	}
	return nil
}

func checkArtifactTableBounds(program Program) error {
	if len(program.Composites) != 0 {
		return fmt.Errorf("closed bytecode version 1 does not support extended composite types")
	}
	if len(program.Records) > maxClosedTypes || len(program.Enums) > maxClosedTypes || len(program.Functions) > maxClosedFunctions {
		return fmt.Errorf("closed bytecode table count exceeds profile limit")
	}
	for _, record := range program.Records {
		if len(record.Fields) > maxClosedFields {
			return fmt.Errorf("closed bytecode record field count exceeds profile limit")
		}
	}
	for _, enum := range program.Enums {
		if enum.VariantCount > maxClosedFields || len(enum.Payloads) > maxClosedFields {
			return fmt.Errorf("closed bytecode enum variant count exceeds profile limit")
		}
	}
	var locals, code, textBytes int
	for _, fn := range program.Functions {
		if len(fn.Locals) > min(maxClosedFunctionLocals, maxClosedLocals-locals) ||
			len(fn.Code) > min(maxClosedFunctionCode, maxClosedCode-code) {
			return fmt.Errorf("closed bytecode locals or instructions exceed profile limit")
		}
		locals += len(fn.Locals)
		code += len(fn.Code)
		for _, instruction := range fn.Code {
			if instruction.Op == Const && instruction.Kind == ir.String {
				if len(instruction.Text) > maxClosedText {
					return fmt.Errorf("closed bytecode string size limit exceeded")
				}
				textBytes += len(instruction.Text)
				if textBytes > MaxClosedApplicationBytes-closedHeaderSize {
					return fmt.Errorf("closed bytecode artifact size limit exceeded")
				}
			}
		}
	}
	return nil
}

// DecodeClosedApplication reads exactly one bounded frame and validates the
// reconstructed bytecode, without interpreting any application instruction.
func DecodeClosedApplication(source io.Reader) (Program, error) {
	return decodeArtifact(source, closedArtifactProfile)
}

func decodeArtifact(source io.Reader, profile artifactProfile) (Program, error) {
	var header [closedHeaderSize]byte
	if _, err := io.ReadFull(source, header[:]); err != nil {
		return Program{}, fmt.Errorf("read closed bytecode header: %w", err)
	}
	if string(header[:4]) != closedArtifactMagic {
		return Program{}, fmt.Errorf("invalid closed bytecode magic")
	}
	if binary.LittleEndian.Uint16(header[4:6]) != closedArtifactVersion {
		return Program{}, fmt.Errorf("unsupported closed bytecode version")
	}
	if artifactProfile(binary.LittleEndian.Uint16(header[6:8])) != profile {
		return Program{}, fmt.Errorf("unsupported closed bytecode profile")
	}
	size := binary.LittleEndian.Uint32(header[8:12])
	if size > MaxClosedApplicationBytes-closedHeaderSize {
		return Program{}, fmt.Errorf("closed bytecode artifact size limit exceeded")
	}
	payload := make([]byte, int(size))
	if _, err := io.ReadFull(source, payload); err != nil {
		return Program{}, fmt.Errorf("read closed bytecode payload: %w", err)
	}
	var suffix [1]byte
	if _, err := io.ReadFull(source, suffix[:]); err != io.EOF {
		if err == nil {
			return Program{}, fmt.Errorf("trailing data after closed bytecode artifact")
		}
		return Program{}, fmt.Errorf("check closed bytecode framing: %w", err)
	}

	reader := closedReader{data: payload, profile: profile}
	program := reader.program()
	if profile == governedArtifactProfile && reader.err == nil {
		reader.governedMetadata(&program)
	}
	if reader.err != nil {
		return Program{}, reader.err
	}
	if len(reader.data) != 0 {
		return Program{}, fmt.Errorf("trailing data in closed bytecode payload")
	}
	budget := flowBudget{remaining: maxClosedFlowWork}
	if err := validate(program, &budget); err != nil {
		return Program{}, err
	}
	return program, nil
}

// These type tags are the V1 wire vocabulary, independent of ir.Kind values.
var closedPrimitiveKinds = [...]ir.Kind{
	0: 0, 1: ir.Void, 2: ir.Int, 3: ir.Bool, 4: ir.String,
	5: ir.IntOptional, 6: ir.BoolOptional, 7: ir.StringOptional,
	8: ir.ListKind(ir.Int), 9: ir.ListKind(ir.Bool), 10: ir.ListKind(ir.String),
}

const (
	wireRecord         = 0x1000
	wireEnum           = 0x2000
	wireOptionalRecord = 0x3000
	wireListRecord     = 0x4000
)

type wireOperands uint8

const (
	noOperands wireOperands = iota
	constantOperand
	indexOperand
	kindOperand
	kindIndexOperands
)

type wireInstruction struct {
	op       Op
	operands wireOperands
}

// Explicit wire IDs stay stable when internal opcode ordinals change.
var closedInstructions = [...]wireInstruction{
	1: {Const, constantOperand},
	2: {Load, indexOperand}, 3: {Store, indexOperand},
	4: {Add, noOperands}, 5: {Sub, noOperands}, 6: {Mul, noOperands},
	7: {Div, noOperands}, 8: {Mod, noOperands},
	9: {Eq, noOperands}, 10: {Ne, noOperands},
	11: {Lt, noOperands}, 12: {Le, noOperands}, 13: {Gt, noOperands}, 14: {Ge, noOperands},
	15: {Neg, noOperands}, 16: {Not, noOperands},
	17: {Call, indexOperand}, 18: {Print, noOperands},
	19: {MakeRecord, kindOperand}, 20: {GetField, kindIndexOperands},
	21: {Jump, indexOperand}, 22: {JumpIfFalse, indexOperand}, 23: {Return, noOperands},
	24: {None, kindOperand}, 25: {Some, kindOperand}, 26: {IsPresent, kindOperand}, 27: {Unwrap, kindOperand},
	28: {MakeList, kindIndexOperands}, 29: {ListAt, kindOperand}, 30: {ListLength, kindOperand},
	31: {EnumConst, kindIndexOperands}, 32: {EnumEqual, kindOperand}, 33: {MakeEnum, kindIndexOperands},
	34: {EnumIs, kindIndexOperands}, 35: {EnumPayload, kindIndexOperands},
}

var closedOpcodeWireID = func() [256]uint8 {
	var ids [256]uint8
	for id, definition := range closedInstructions {
		ids[definition.op] = uint8(id)
	}
	return ids
}()

type closedWriter struct {
	data    []byte
	err     error
	profile artifactProfile
}

// Reserve on demand so a valid small frame does not allocate the full limit.
func (w *closedWriter) reserve(size int) []byte {
	if w.err != nil {
		return nil
	}
	end := len(w.data) + size
	if end > MaxClosedApplicationBytes {
		w.err = fmt.Errorf("closed bytecode artifact size limit exceeded")
		return nil
	}
	start := len(w.data)
	if end > cap(w.data) {
		grown := make([]byte, end, min(MaxClosedApplicationBytes, max(end, 2*cap(w.data))))
		copy(grown, w.data)
		w.data = grown
	} else {
		w.data = w.data[:end]
	}
	return w.data[start:end]
}

func (w *closedWriter) u8(value uint8) {
	if raw := w.reserve(1); raw != nil {
		raw[0] = value
	}
}

func (w *closedWriter) u16(value uint16) {
	if raw := w.reserve(2); raw != nil {
		binary.LittleEndian.PutUint16(raw, value)
	}
}

func (w *closedWriter) kind(kind ir.Kind) {
	for id, value := range closedPrimitiveKinds {
		if value == kind {
			w.u16(uint16(id))
			return
		}
	}
	switch {
	case kind >= ir.RecordBase && kind-ir.RecordBase < maxClosedTypes:
		w.u16(wireRecord + uint16(kind-ir.RecordBase))
	case kind >= ir.EnumBase && kind-ir.EnumBase < maxClosedTypes:
		w.u16(wireEnum + uint16(kind-ir.EnumBase))
	case ir.OptionalPayload(kind) >= ir.RecordBase && ir.OptionalPayload(kind)-ir.RecordBase < maxClosedTypes:
		w.u16(wireOptionalRecord + uint16(ir.OptionalPayload(kind)-ir.RecordBase))
	case ir.ListElement(kind) >= ir.RecordBase && ir.ListElement(kind)-ir.RecordBase < maxClosedTypes:
		w.u16(wireListRecord + uint16(ir.ListElement(kind)-ir.RecordBase))
	default:
		w.err = fmt.Errorf("unsupported closed bytecode type %d", kind)
	}
}

func (w *closedWriter) kinds(types []ir.Kind) {
	w.u16(uint16(len(types)))
	for _, kind := range types {
		w.kind(kind)
	}
}

func (w *closedWriter) instruction(instruction Instruction) {
	if w.profile == governedArtifactProfile && instruction.Op == HostCall {
		w.u8(wireHostCall)
		w.u16(uint16(instruction.Index))
		return
	}
	id := closedOpcodeWireID[instruction.Op]
	if id == 0 {
		w.err = fmt.Errorf("unsupported closed bytecode opcode %d", instruction.Op)
		return
	}
	w.u8(id)
	switch closedInstructions[id].operands {
	case constantOperand:
		w.kind(instruction.Kind)
		switch instruction.Kind {
		case ir.Int:
			if raw := w.reserve(8); raw != nil {
				binary.LittleEndian.PutUint64(raw, uint64(instruction.Int))
			}
		case ir.Bool:
			if instruction.Bool {
				w.u8(1)
			} else {
				w.u8(0)
			}
		case ir.String:
			w.u16(uint16(len(instruction.Text)))
			copy(w.reserve(len(instruction.Text)), instruction.Text)
		}
	case indexOperand:
		w.u16(uint16(instruction.Index))
	case kindOperand:
		w.kind(instruction.Kind)
	case kindIndexOperands:
		w.kind(instruction.Kind)
		w.u16(uint16(instruction.Index))
	}
}

type closedReader struct {
	data    []byte
	err     error
	profile artifactProfile
}

func (r *closedReader) take(size int) []byte {
	if r.err != nil {
		return nil
	}
	if size > len(r.data) {
		r.err = fmt.Errorf("truncated closed bytecode field")
		return nil
	}
	raw := r.data[:size]
	r.data = r.data[size:]
	return raw
}

func (r *closedReader) u8() uint8 {
	if raw := r.take(1); raw != nil {
		return raw[0]
	}
	return 0
}

func (r *closedReader) u16() uint16 {
	if raw := r.take(2); raw != nil {
		return binary.LittleEndian.Uint16(raw)
	}
	return 0
}

// A declared count must fit both the profile and the minimum remaining bytes
// before the caller allocates space for its entries.
func (r *closedReader) count(maximum, minimumBytes int, field string) int {
	return r.checkCount(int(r.u16()), maximum, minimumBytes, field)
}

func (r *closedReader) checkCount(count, maximum, minimumBytes int, field string) int {
	if r.err != nil {
		return 0
	}
	if count > maximum || count > len(r.data)/minimumBytes {
		r.err = fmt.Errorf("closed bytecode %s count exceeds profile or payload limit", field)
		return 0
	}
	return count
}

func (r *closedReader) kind() ir.Kind {
	id := r.u16()
	switch {
	case int(id) < len(closedPrimitiveKinds):
		return closedPrimitiveKinds[id]
	case id >= wireRecord && id-wireRecord < maxClosedTypes:
		return ir.RecordBase + ir.Kind(id-wireRecord)
	case id >= wireEnum && id-wireEnum < maxClosedTypes:
		return ir.EnumKind(int(id - wireEnum))
	case id >= wireOptionalRecord && id-wireOptionalRecord < maxClosedTypes:
		return ir.OptionalKind(ir.RecordBase + ir.Kind(id-wireOptionalRecord))
	case id >= wireListRecord && id-wireListRecord < maxClosedTypes:
		return ir.ListKind(ir.RecordBase + ir.Kind(id-wireListRecord))
	default:
		r.err = fmt.Errorf("unknown closed bytecode type identifier %d", id)
		return 0
	}
}

func (r *closedReader) kinds(count int) []ir.Kind {
	types := make([]ir.Kind, count)
	for i := range types {
		types[i] = r.kind()
	}
	return types
}

func (r *closedReader) program() Program {
	var program Program
	program.Records = make([]ir.Record, r.count(maxClosedTypes, 2, "record"))
	for i := range program.Records {
		program.Records[i].Fields = r.kinds(r.count(maxClosedFields, 2, "record field"))
	}
	program.Enums = make([]ir.Enum, r.count(maxClosedTypes, 2, "enum"))
	for i := range program.Enums {
		count := r.count(maxClosedFields, 2, "enum variant")
		payloads := r.kinds(count)
		// Keep the runtime's compact representation for a unit-only enum.
		if !slices.ContainsFunc(payloads, func(kind ir.Kind) bool { return kind != 0 }) {
			payloads = nil
		}
		program.Enums[i] = ir.Enum{VariantCount: uint32(count), Payloads: payloads}
	}
	functions := int(r.u16())
	program.Entry = int(r.u16())
	if r.profile == governedArtifactProfile && program.Entry == governedToolEntry {
		program.Entry = -1
	}
	program.Functions = make([]Function, r.checkCount(functions, maxClosedFunctions, 8, "function"))
	var locals, instructions int
	for i := range program.Functions {
		fn := &program.Functions[i]
		fn.Result = r.kind()
		parameters := int(r.u16())
		localCount := r.count(min(maxClosedFunctionLocals, maxClosedLocals-locals), 2, "local")
		if r.err != nil {
			break
		}
		if parameters > localCount {
			r.err = fmt.Errorf("closed bytecode parameter count exceeds local count")
			break
		}
		fn.Locals = r.kinds(localCount)
		fn.Params = slices.Clone(fn.Locals[:parameters])
		locals += localCount

		codeCount := r.count(min(maxClosedFunctionCode, maxClosedCode-instructions), 1, "instruction")
		instructions += codeCount
		fn.Code = make([]Instruction, codeCount)
		for index := range fn.Code {
			fn.Code[index] = r.instruction()
			if r.err != nil {
				break
			}
		}
		if r.err != nil {
			break
		}
	}
	return program
}

func (r *closedReader) instruction() Instruction {
	id := r.u8()
	if r.err != nil {
		return Instruction{}
	}
	if r.profile == governedArtifactProfile && id == wireHostCall {
		return Instruction{Op: HostCall, Index: int(r.u16())}
	}
	if id == 0 || int(id) >= len(closedInstructions) || closedInstructions[id].op == 0 {
		r.err = fmt.Errorf("unknown closed bytecode opcode %d", id)
		return Instruction{}
	}
	definition := closedInstructions[id]
	instruction := Instruction{Op: definition.op}
	switch definition.operands {
	case constantOperand:
		instruction.Kind = r.kind()
		if r.err != nil {
			break
		}
		switch instruction.Kind {
		case ir.Int:
			if raw := r.take(8); raw != nil {
				instruction.Int = int64(binary.LittleEndian.Uint64(raw))
			}
		case ir.Bool:
			value := r.u8()
			if value > 1 {
				r.err = fmt.Errorf("invalid closed bytecode boolean")
			}
			instruction.Bool = value == 1
		case ir.String:
			count := r.count(maxClosedText, 1, "string byte")
			raw := r.take(count)
			if r.err == nil && !utf8.Valid(raw) {
				r.err = fmt.Errorf("closed bytecode string is not valid UTF-8")
			}
			instruction.Text = string(raw)
		default:
			r.err = fmt.Errorf("closed bytecode constant has an invalid type")
		}
	case indexOperand:
		instruction.Index = int(r.u16())
	case kindOperand:
		instruction.Kind = r.kind()
	case kindIndexOperands:
		instruction.Kind = r.kind()
		instruction.Index = int(r.u16())
	}
	return instruction
}
