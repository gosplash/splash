package ir

import (
	"strings"
	"testing"
)

func TestValidateUnitEnumOperands(t *testing.T) {
	first, second, missing := EnumKind(0), EnumKind(1), EnumKind(2)
	for _, test := range []struct {
		name      string
		enums     []Enum
		kind      Kind
		variant   int
		wantError string
	}{
		{"exact nominal kind", []Enum{{VariantCount: 2}, {VariantCount: 2}}, first, 1, ""},
		{"same shape different nominal kind", []Enum{{VariantCount: 2}, {VariantCount: 2}}, second, 1, "invalid result or operand types"},
		{"unknown enum", []Enum{{VariantCount: 2}, {VariantCount: 2}}, missing, 0, "invalid enum variant"},
		{"negative variant", []Enum{{VariantCount: 2}, {VariantCount: 2}}, first, -1, "invalid enum variant"},
		{"past last variant", []Enum{{VariantCount: 2}, {VariantCount: 2}}, first, 2, "invalid enum variant"},
		{"record namespace rejected", []Enum{{VariantCount: 2}, {VariantCount: 2}}, RecordBase, 0, "invalid enum variant"},
		{"empty unused enum rejected", []Enum{{VariantCount: 2}, {}}, first, 0, "has no variants"},
	} {
		t.Run(test.name, func(t *testing.T) {
			program := Program{Enums: test.enums, Records: []Record{{Fields: []Kind{first}}}, Functions: []Function{{
				Result: Void,
				Blocks: []Block{
					{End: Terminator{Op: Return, Value: -1}},
					{Ops: []Instruction{
						{Op: EnumConst, Type: first, Dest: 0},
						{Op: MakeRecord, Type: RecordBase, Dest: 1, Args: []int{0}},
						{Op: GetField, Type: first, Dest: 2, Args: []int{1}},
						{Op: EnumConst, Type: test.kind, Dest: 3, Index: test.variant},
						{Op: EnumEqual, Type: Bool, Dest: 4, Args: []int{2, 3}},
					}, End: Terminator{Op: Return, Value: -1}},
				},
			}}}
			err := Validate(program)
			if test.wantError == "" && err != nil ||
				test.wantError != "" && (err == nil || !strings.Contains(err.Error(), test.wantError)) {
				t.Fatalf("Validate = %v, want %q", err, test.wantError)
			}
		})
	}
}

func TestValidatePayloadEnumOperands(t *testing.T) {
	kind := EnumKind(0)
	for _, test := range []struct {
		name string
		edit func(*Program)
		want string
	}{
		{"valid", func(*Program) {}, ""},
		{"short schema", func(p *Program) { p.Enums[0].Payloads = []Kind{RecordBase} }, "payload table length"},
		{"unsupported payload kind", func(p *Program) { p.Enums[0].Payloads[1] = kind }, "invalid payload type"},
		{"different nominal argument", func(p *Program) { p.Functions[0].Blocks[1].Ops[0].Type++ }, "invalid result or operand types"},
		{"missing argument", func(p *Program) { p.Functions[0].Blocks[1].Ops[1].Args = nil }, "invalid result or operand types"},
		{"unit constructor for payload", func(p *Program) { p.Functions[0].Blocks[1].Ops[1].Op = EnumConst }, "does not match the declared payload"},
		{"wrong projected type", func(p *Program) { p.Functions[0].Blocks[1].Ops[3].Type++ }, "invalid result or operand types"},
		{"project unit variant", func(p *Program) { p.Functions[0].Blocks[1].Ops[3].Index = 0 }, "variant has no payload"},
		{"unreachable invalid ordinal", func(p *Program) { p.Functions[0].Blocks[1].Ops[2].Index = 2 }, "invalid enum variant"},
		{"unreachable spurious operand", func(p *Program) { p.Functions[0].Blocks[1].Ops[2].Text = "extra" }, "requires one enum operand"},
	} {
		t.Run(test.name, func(t *testing.T) {
			program := Program{Enums: []Enum{{VariantCount: 2, Payloads: []Kind{0, RecordBase}}},
				Records: []Record{{}, {}}, Functions: []Function{{Result: Void, Blocks: []Block{
					{End: Terminator{Op: Return, Value: -1}},
					{Ops: []Instruction{
						{Op: MakeRecord, Type: RecordBase, Dest: 0},
						{Op: MakeEnum, Type: kind, Index: 1, Dest: 1, Args: []int{0}},
						{Op: EnumIs, Type: Bool, Index: 1, Dest: 2, Args: []int{1}},
						{Op: EnumPayload, Type: RecordBase, Index: 1, Dest: 3, Args: []int{1}},
					}, End: Terminator{Op: Return, Value: -1}},
				}}}}
			test.edit(&program)
			err := Validate(program)
			if test.want == "" && err != nil || test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
				t.Fatalf("Validate returned %v, want %q", err, test.want)
			}
		})
	}
}
