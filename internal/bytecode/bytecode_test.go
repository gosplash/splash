package bytecode

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/token"
)

func TestValidateRejectsMalformedFlow(t *testing.T) {
	pos := token.Position{File: "test.splash", Line: 5, Column: 3}
	intConst := Instruction{Op: Const, Kind: ir.Int, Int: 1}
	boolConst := Instruction{Op: Const, Kind: ir.Bool}
	tests := []struct {
		name   string
		locals []ir.Kind
		code   []Instruction
	}{
		{"branch outside code", nil, []Instruction{{Op: Jump, Index: 1, Source: pos}}},
		{"mismatched stack on join", nil, []Instruction{
			boolConst, {Op: JumpIfFalse, Index: 4}, intConst, {Op: Jump, Index: 5},
			{Op: Const, Kind: ir.Bool}, {Op: Print, Source: pos}, {Op: Return},
		}},
		{"mismatched stack height on join", nil, []Instruction{
			boolConst, {Op: JumpIfFalse, Index: 4}, intConst, {Op: Jump, Index: 4}, {Op: Return, Source: pos},
		}},
		{"mismatched stack on loop back edge", nil, []Instruction{
			{Op: Const, Kind: ir.Int, Source: pos}, {Op: Jump},
		}},
		{"local assigned on only one branch", []ir.Kind{ir.Int}, []Instruction{
			boolConst, {Op: JumpIfFalse, Index: 5}, intConst, {Op: Store}, {Op: Jump, Index: 5},
			{Op: Load, Source: pos}, {Op: Print}, {Op: Return},
		}},
		{"call argument has wrong type", nil, []Instruction{boolConst, {Op: Call, Index: 1, Source: pos}, {Op: Return}}},
		{"call argument missing", nil, []Instruction{{Op: Call, Index: 1, Source: pos}, {Op: Return}}},
		{"cannot fall through function", nil, []Instruction{intConst, {Op: Print, Source: pos}}},
		{"unreachable instruction has invalid opcode", nil, []Instruction{{Op: Return}, {Op: 255, Source: pos}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			program := Program{Functions: []Function{
				{Result: ir.Void, Locals: tt.locals, Code: tt.code},
				{Params: []ir.Kind{ir.Int}, Result: ir.Void, Locals: []ir.Kind{ir.Int}, Code: []Instruction{{Op: Return}}},
			}}
			var validation *ValidationError
			err := Validate(program)
			if !errors.As(err, &validation) || validation.Source != pos {
				t.Fatalf("want validation error at %s, got %v", pos, err)
			}
		})
	}
}

func TestValidateRevisitsLoopHeaderAfterJoin(t *testing.T) {
	load := token.Position{File: "loop.splash", Line: 2, Column: 5}
	code := []Instruction{
		{Op: Const, Kind: ir.Bool}, {Op: JumpIfFalse, Index: 5},
		{Op: Const, Kind: ir.Int}, {Op: Store}, {Op: Jump, Index: 8},
		{Op: Jump, Index: 6}, {Op: Jump, Index: 7}, {Op: Jump, Index: 8},
		{Op: Load, Source: load}, {Op: Print}, {Op: Jump, Index: 8},
	}
	program := Program{Entry: -1, Functions: []Function{{Result: ir.Void, Locals: []ir.Kind{ir.Int}, Code: code}}}
	var invalid *ValidationError
	if err := Validate(program); !errors.As(err, &invalid) || invalid.Source != load {
		t.Fatalf("want uninitialized load at %s, got %v", load, err)
	}
	program.Functions[0].Params = []ir.Kind{ir.Int}
	if err := Validate(program); err != nil {
		t.Fatalf("parameter remains initialized around the loop: %v", err)
	}
}

func TestValidateRequiresUTF8InStringConstants(t *testing.T) {
	pos := token.Position{File: "strings.splash", Line: 2, Column: 5}
	code := []Instruction{{Op: Return}, {Op: Const, Kind: ir.String, Text: "水🌊", Source: pos}}
	program := Program{Functions: []Function{{Result: ir.Void, Code: code}}}
	if err := Validate(program); err != nil {
		t.Fatal(err)
	}
	code[1].Text = "\xff"
	var invalid *ValidationError
	if err := Validate(program); !errors.As(err, &invalid) || invalid.Source != pos {
		t.Fatalf("want invalid string constant at %s, got %v", pos, err)
	}
}

func TestValidateChecksListOperands(t *testing.T) {
	list := ir.ListKind(ir.Int)
	position := token.Position{File: "list.splash", Line: 2, Column: 4}
	constInt := Instruction{Op: Const, Kind: ir.Int}
	for _, test := range []struct {
		name   string
		prefix []Instruction
		op     Instruction
	}{
		{"negative count after return", []Instruction{{Op: Return}}, Instruction{Op: MakeList, Kind: list, Index: -1}},
		{"oversized count after return", []Instruction{{Op: Return}}, Instruction{Op: MakeList, Kind: list, Index: ir.MaxListElements + 1}},
		{"unknown record element after return", []Instruction{{Op: Return}}, Instruction{Op: MakeList, Kind: ir.ListKind(ir.RecordBase)}},
		{"tagged kind passed to record instruction", []Instruction{{Op: Return}}, Instruction{Op: MakeRecord, Kind: list}},
		{"wrong element on stack", []Instruction{{Op: Const, Kind: ir.Bool}}, Instruction{Op: MakeList, Kind: list, Index: 1}},
		{"missing element on stack", nil, Instruction{Op: MakeList, Kind: list, Index: 1}},
		{"wrong index on stack", []Instruction{{Op: MakeList, Kind: list}, {Op: Const, Kind: ir.Bool}}, Instruction{Op: ListAt, Kind: list}},
		{"non-list length operand", []Instruction{constInt}, Instruction{Op: ListLength, Kind: list}},
	} {
		t.Run(test.name, func(t *testing.T) {
			test.op.Source = position
			program := Program{Functions: []Function{{Result: ir.Void, Code: append(test.prefix, test.op, Instruction{Op: Return})}}}
			var invalid *ValidationError
			if err := Validate(program); !errors.As(err, &invalid) || invalid.Source != position {
				t.Fatalf("want list validation error at %s, got %v", position, err)
			}
		})
	}
	program := Program{Entry: -1, Functions: []Function{{Result: ir.Int, Code: []Instruction{
		constInt, {Op: MakeList, Kind: list, Index: 1}, {Op: ListLength, Kind: list}, {Op: Return},
	}}}}
	if err := Validate(program); err != nil {
		t.Fatalf("valid list operations rejected: %v", err)
	}
}

func TestValidateChecksRecordOperands(t *testing.T) {
	first, second := ir.RecordBase, ir.RecordBase+1
	pos := token.Position{File: "records.splash", Line: 5, Column: 5}
	for _, tc := range []struct {
		name   string
		prefix []Instruction
		op     Instruction
	}{
		{"missing field", nil, Instruction{Op: MakeRecord, Kind: first}},
		{"wrong field type", []Instruction{{Op: Const, Kind: ir.Bool}}, Instruction{Op: MakeRecord, Kind: first}},
		{"wrong nominal record", []Instruction{{Op: Const, Kind: ir.Int}, {Op: MakeRecord, Kind: second}}, Instruction{Op: GetField, Kind: first}},
		{"unreachable invalid field slot", []Instruction{{Op: Return}}, Instruction{Op: GetField, Kind: first, Index: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			op := tc.op
			op.Source = pos
			program := Program{Records: []ir.Record{{Fields: []ir.Kind{ir.Int}}, {Fields: []ir.Kind{ir.Int}}}, Functions: []Function{
				{Result: ir.Void, Code: append(tc.prefix, op, Instruction{Op: Return})},
			}}
			var invalid *ValidationError
			if err := Validate(program); !errors.As(err, &invalid) || invalid.Source != pos {
				t.Fatalf("want record error at %s, got %v", pos, err)
			}
		})
	}
}

func TestValidateRecordListFieldKinds(t *testing.T) {
	container, element, distinct := ir.RecordBase, ir.RecordBase+1, ir.RecordBase+2
	list := ir.ListKind(element)
	for _, test := range []struct {
		name               string
		declared, supplied ir.Kind
		want               string
	}{
		{"valid nominal list field", list, list, ""},
		{"self reference through list", ir.ListKind(container), ir.ListKind(container), ""},
		{"missing nominal element", ir.ListKind(ir.RecordBase + 3), list, "invalid value type"},
		{"different same-shaped nominal list", list, ir.ListKind(distinct), "incorrect operand types"},
	} {
		t.Run(test.name, func(t *testing.T) {
			program := Program{
				Entry:   -1,
				Records: []ir.Record{{Fields: []ir.Kind{test.declared}}, {Fields: []ir.Kind{ir.Int}}, {Fields: []ir.Kind{ir.Int}}},
				Functions: []Function{{Result: ir.Int, Code: []Instruction{
					{Op: MakeList, Kind: test.supplied}, {Op: MakeRecord, Kind: container},
					{Op: GetField, Kind: container}, {Op: ListLength, Kind: test.declared}, {Op: Return},
				}}},
			}
			err := Validate(program)
			if test.want == "" && err != nil || test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
				t.Fatalf("Validate returned %v; want %q", err, test.want)
			}
		})
	}
}

func TestValidateRecordOptionalFieldKinds(t *testing.T) {
	container, child, distinct := ir.RecordBase, ir.RecordBase+1, ir.RecordBase+2
	optional := ir.OptionalKind(child)
	for _, test := range []struct {
		name               string
		declared, supplied ir.Kind
		want               string
	}{
		{"valid nominal optional", optional, optional, ""},
		{"self reference through absence", ir.OptionalKind(container), ir.OptionalKind(container), ""},
		{"unknown schema payload", ir.OptionalKind(distinct + 1), optional, "invalid value type"},
		{"wrong supplied payload", optional, ir.OptionalKind(distinct), "incorrect operand types"},
	} {
		t.Run(test.name, func(t *testing.T) {
			program := Program{
				Entry:   -1,
				Records: []ir.Record{{Fields: []ir.Kind{test.declared}}, {Fields: []ir.Kind{ir.Int}}, {Fields: []ir.Kind{ir.Int}}},
				Functions: []Function{{Result: ir.Bool, Code: []Instruction{
					{Op: None, Kind: test.supplied}, {Op: MakeRecord, Kind: container},
					{Op: GetField, Kind: container}, {Op: IsPresent, Kind: test.declared}, {Op: Return},
				}}},
			}
			err := Validate(program)
			if test.want == "" && err != nil || test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
				t.Fatalf("Validate returned %v, want %q", err, test.want)
			}
		})
	}
}

func TestValidateRejectsUnreachableOptionalsWithInvalidPayloads(t *testing.T) {
	pos := token.Position{File: "optional.splash", Line: 2}
	for _, op := range []Op{None, Some, IsPresent, Unwrap} {
		for _, kind := range []ir.Kind{
			ir.OptionalKind(ir.RecordBase + 1),
			ir.OptionalKind(ir.RecordBase) | ir.ListKind(ir.RecordBase),
		} {
			program := Program{Records: []ir.Record{{Fields: []ir.Kind{ir.Int}}}, Functions: []Function{
				{Result: ir.Void, Code: []Instruction{{Op: Return}, {Op: op, Kind: kind, Source: pos}}},
			}}
			var invalid *ValidationError
			if err := Validate(program); !errors.As(err, &invalid) || invalid.Source != pos {
				t.Fatalf("want optional error for opcode %d and kind %s at %s, got %v", op, kind, pos, err)
			}
		}
	}
}

func TestValidateNestedRecordSchemas(t *testing.T) {
	parent, child := ir.RecordBase, ir.RecordBase+1
	for _, test := range []struct {
		name    string
		records []ir.Record
		want    string
	}{
		{"forward reference", []ir.Record{{Fields: []ir.Kind{child}}, {Fields: []ir.Kind{ir.Int}}}, ""},
		{"unknown kind", []ir.Record{{Fields: []ir.Kind{child}}}, "invalid value type"},
		{"cycle", []ir.Record{{Fields: []ir.Kind{child}}, {Fields: []ir.Kind{parent}}}, "recursive record schema"},
	} {
		t.Run(test.name, func(t *testing.T) {
			program := Program{Records: test.records, Functions: []Function{{Result: ir.Void, Code: []Instruction{{Op: Return}}}}}
			err := Validate(program)
			if test.want == "" && err != nil || test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
				t.Fatalf("Validate returned %v, want %q", err, test.want)
			}
		})
	}
}

func TestValidateChecksNominalNestedRecordFields(t *testing.T) {
	child, impostor, parent := ir.RecordBase, ir.RecordBase+1, ir.RecordBase+2
	pos := token.Position{File: "records.splash", Line: 5, Column: 5}
	code := []Instruction{{Op: Const, Kind: ir.Int}, {Op: MakeRecord, Kind: child}, {Op: MakeRecord, Kind: parent, Source: pos}, {Op: Return}}
	program := Program{Entry: -1, Records: []ir.Record{{Fields: []ir.Kind{ir.Int}}, {Fields: []ir.Kind{ir.Int}}, {Fields: []ir.Kind{child}}}, Functions: []Function{
		{Result: parent, Code: code},
	}}
	if err := Validate(program); err != nil {
		t.Fatal(err)
	}
	code[1].Kind = impostor
	var invalid *ValidationError
	if err := Validate(program); !errors.As(err, &invalid) || invalid.Source != pos || !strings.Contains(invalid.Detail, "incorrect operand types") {
		t.Fatalf("want a nominal field mismatch at %s, got %v", pos, err)
	}
}

func BenchmarkValidateStraightLine(b *testing.B) {
	for _, size := range []struct{ operations, locals int }{
		{32, 32}, {128, 128}, {512, 512}, {1024, 1024}, {1024, 32}, {32, 1024},
	} {
		b.Run(fmt.Sprintf("instructions=%d/locals=%d", 4*size.operations+1, size.locals), func(b *testing.B) {
			locals := slices.Repeat([]ir.Kind{ir.Int}, size.locals)
			code := make([]Instruction, 0, 4*size.operations+1)
			for i := 0; i < size.operations; i++ {
				slot := i % len(locals)
				code = append(code, Instruction{Op: Const, Kind: ir.Int}, Instruction{Op: Store, Index: slot},
					Instruction{Op: Load, Index: slot}, Instruction{Op: Print})
			}
			code = append(code, Instruction{Op: Return})
			program := Program{Functions: []Function{{Result: ir.Void, Locals: locals, Code: code}}}
			b.ReportAllocs()
			for b.Loop() {
				if err := Validate(program); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestValidateAcceptsLocalAssignedAcrossBothBranches(t *testing.T) {
	program := Program{Functions: []Function{{Result: ir.Void, Locals: []ir.Kind{ir.Int}, Code: []Instruction{
		{Op: Const, Kind: ir.Bool}, {Op: JumpIfFalse, Index: 5},
		{Op: Const, Kind: ir.Int, Int: 1}, {Op: Store}, {Op: Jump, Index: 7},
		{Op: Const, Kind: ir.Int, Int: 2}, {Op: Store},
		{Op: Load}, {Op: Print}, {Op: Return},
	}}}}
	if err := Validate(program); err != nil {
		t.Fatal(err)
	}
}

func TestValidateRejectsInvalidApplicationEntrySignature(t *testing.T) {
	pos := token.Position{File: "application.splash", Line: 4, Column: 1}
	for _, fn := range []Function{
		{Params: []ir.Kind{ir.Int}, Locals: []ir.Kind{ir.Int}, Result: ir.Void, Source: pos, Code: []Instruction{{Op: Return}}},
		{Result: ir.Int, Source: pos, Code: []Instruction{{Op: Const, Kind: ir.Int}, {Op: Return}}},
	} {
		var invalid *ValidationError
		err := Validate(Program{Entry: 0, Functions: []Function{fn}})
		if !errors.As(err, &invalid) || invalid.Source != pos {
			t.Fatalf("want invalid main signature at %s, got %v", pos, err)
		}
		if err := Validate(Program{Entry: -1, Functions: []Function{fn}}); err != nil {
			t.Fatalf("valid direct-invocation program: %v", err)
		}
	}
}
