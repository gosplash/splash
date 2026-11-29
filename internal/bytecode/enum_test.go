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
		Enums: []ir.Enum{{VariantCount: 2}},
		Functions: []ir.Function{{Result: ir.Void, Blocks: []ir.Block{{
			Ops: []ir.Instruction{{Op: ir.EnumConst, Type: kind, Index: 1, Dest: 0}},
			End: ir.Terminator{Op: ir.Return, Value: -1},
		}}}},
	}
	output, err := Lower(input)
	if err != nil {
		t.Fatal(err)
	}
	input.Enums[0].VariantCount = 1
	if err := Validate(output); err != nil {
		t.Fatalf("original schema change invalidated lowered bytecode: %v", err)
	}
}
