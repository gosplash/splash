package bytecode

import (
	"strings"
	"testing"

	"gosplash.dev/splash/internal/ir"
)

func TestValidateUnitEnumOperands(t *testing.T) {
	first, second, missing := ir.EnumKind(0), ir.EnumKind(1), ir.EnumKind(2)
	for _, test := range []struct {
		name string
		code []Instruction
		want string
	}{
		{"valid", []Instruction{
			{Op: EnumConst, Kind: first}, {Op: EnumConst, Kind: first, Index: 1},
			{Op: EnumEqual, Kind: first}, {Op: Print}, {Op: Return},
		}, ""},
		{"different operand identity", []Instruction{
			{Op: EnumConst, Kind: first}, {Op: EnumConst, Kind: second},
			{Op: EnumEqual, Kind: first}, {Op: Print}, {Op: Return},
		}, "incorrect operand types"},
		{"unreachable bad ordinal", []Instruction{{Op: Return}, {Op: EnumConst, Kind: second, Index: 2}}, "invalid enum instruction"},
		{"unreachable missing enum", []Instruction{{Op: Return}, {Op: EnumConst, Kind: missing}}, "invalid enum instruction"},
		{"unreachable payload on unit variant", []Instruction{{Op: Return}, {Op: EnumConst, Kind: first, Text: "payload"}}, "invalid enum instruction"},
		{"unreachable bad compare kind", []Instruction{{Op: Return}, {Op: EnumEqual, Kind: ir.RecordBase}}, "invalid enum instruction"},
		{"unreachable bad compare index", []Instruction{{Op: Return}, {Op: EnumEqual, Kind: first, Index: 1}}, "invalid enum instruction"},
	} {
		t.Run(test.name, func(t *testing.T) {
			program := Program{
				Enums:     []ir.Enum{{VariantCount: 2}, {VariantCount: 2}},
				Records:   []ir.Record{{}},
				Functions: []Function{{Result: ir.Void, Code: test.code}},
			}
			err := Validate(program)
			if test.want == "" && err != nil || test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
				t.Fatalf("Validate = %v, want %q", err, test.want)
			}
		})
	}
}

func TestLowerCapturesEnumSchema(t *testing.T) {
	kind := ir.EnumKind(0)
	input := ir.Program{
		Enums: []ir.Enum{{VariantCount: 2, Payloads: []ir.Kind{0, ir.Int}}},
		Functions: []ir.Function{{Result: ir.Void, Blocks: []ir.Block{{
			Ops: []ir.Instruction{
				{Op: ir.Const, Type: ir.Int, Dest: 0},
				{Op: ir.MakeEnum, Type: kind, Index: 1, Dest: 1, Args: []int{0}},
			},
			End: ir.Terminator{Op: ir.Return, Value: -1},
		}}}},
	}
	output, err := Lower(input)
	if err != nil {
		t.Fatal(err)
	}
	input.Enums[0].VariantCount = 1
	input.Enums[0].Payloads[1] = ir.Bool
	if err := Validate(output); err != nil {
		t.Fatalf("original schema change invalidated lowered bytecode: %v", err)
	}
}

func TestValidatePayloadEnumOperands(t *testing.T) {
	kind := ir.EnumKind(0)
	for _, test := range []struct {
		name string
		edit func(*Program)
		want string
	}{
		{"valid", func(*Program) {}, ""},
		{"short schema", func(p *Program) { p.Enums[0].Payloads = []ir.Kind{ir.RecordBase} }, "payload table length"},
		{"wrong nominal argument", func(p *Program) { p.Functions[0].Code[0].Kind++ }, "incorrect operand types"},
		{"missing operand", func(p *Program) { p.Functions[0].Code = p.Functions[0].Code[1:] }, "stack underflow"},
		{"wrong nominal projection", func(p *Program) { p.Functions[0].Code[2].Kind++ }, "incorrect operand types"},
		{"wrong nominal local", func(p *Program) { p.Functions[0].Locals[0]++ }, "incorrect operand types"},
		{"unit construction for payload", func(p *Program) { p.Functions[0].Code[1].Op = EnumConst }, "does not match the declared payload"},
		{"project unit variant", func(p *Program) { p.Functions[0].Code[2].Index = 0 }, "does not match the declared payload"},
		{"unreachable invalid ordinal", func(p *Program) { p.Functions[0].Code[5].Index = 2 }, "invalid enum instruction"},
		{"unreachable spurious operand", func(p *Program) { p.Functions[0].Code[5].Text = "unexpected" }, "invalid enum instruction"},
	} {
		t.Run(test.name, func(t *testing.T) {
			program := Program{
				Records: []ir.Record{{}, {}},
				Enums: []ir.Enum{
					{VariantCount: 2, Payloads: []ir.Kind{0, ir.RecordBase}},
					{VariantCount: 2, Payloads: []ir.Kind{0, ir.RecordBase}},
				},
				Functions: []Function{{Result: ir.Void, Locals: []ir.Kind{ir.RecordBase}, Code: []Instruction{
					{Op: MakeRecord, Kind: ir.RecordBase},
					{Op: MakeEnum, Kind: kind, Index: 1},
					{Op: EnumPayload, Kind: kind, Index: 1},
					{Op: Store},
					{Op: Return},
					{Op: EnumIs, Kind: kind, Index: 1},
				}}},
			}
			test.edit(&program)
			err := Validate(program)
			if test.want == "" && err != nil || test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
				t.Fatalf("Validate returned %v, want %q", err, test.want)
			}
		})
	}
}
