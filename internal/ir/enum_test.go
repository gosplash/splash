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
		{"exact nominal kind", []Enum{{2}, {2}}, first, 1, ""},
		{"same shape different nominal kind", []Enum{{2}, {2}}, second, 1, "invalid result or operand types"},
		{"unknown enum", []Enum{{2}, {2}}, missing, 0, "invalid enum variant"},
		{"negative variant", []Enum{{2}, {2}}, first, -1, "invalid enum variant"},
		{"past last variant", []Enum{{2}, {2}}, first, 2, "invalid enum variant"},
		{"record namespace rejected", []Enum{{2}, {2}}, RecordBase, 0, "invalid enum variant"},
		{"empty unused enum rejected", []Enum{{2}, {0}}, first, 0, "has no variants"},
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
