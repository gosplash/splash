package bytecode

import (
	"strings"
	"testing"

	"gosplash.dev/splash/internal/ir"
)

func TestValidateCompositeTypes(t *testing.T) {
	first, second := ir.CompositeKind(0), ir.CompositeKind(1)
	matrix := ir.CompositeType{Form: ir.CompositeList, Payload: ir.ListKind(ir.Int)}
	maybeMatrix := ir.CompositeType{Form: ir.CompositeOptional, Payload: first}
	returnVoid := []Instruction{{Op: Return}}
	for _, test := range []struct {
		name       string
		composites ir.CompositeTypes
		code       []Instruction
		want       string
	}{
		{"empty nested list", ir.CompositeTypes{matrix}, []Instruction{
			{Op: MakeList, Kind: first}, {Op: ListLength, Kind: first}, {Op: Print}, {Op: Return},
		}, ""},
		{"unreachable missing kind", ir.CompositeTypes{matrix}, []Instruction{{Op: Return}, {Op: None, Kind: second}}, "invalid optional instruction operands"},
		{"wrong operation for kind", ir.CompositeTypes{matrix, maybeMatrix}, []Instruction{{Op: Return}, {Op: MakeList, Kind: second}}, "invalid list instruction operands"},
		{"wrong payload", ir.CompositeTypes{matrix, maybeMatrix}, []Instruction{
			{Op: MakeList, Kind: ir.ListKind(ir.Int)}, {Op: Some, Kind: second}, {Op: Return},
		}, "incorrect operand types"},
		{"forward reference", ir.CompositeTypes{{Form: ir.CompositeOptional, Payload: second}, matrix}, returnVoid, "invalid composite type"},
		{"compact kind alias", ir.CompositeTypes{{Form: ir.CompositeOptional, Payload: ir.Int}}, returnVoid, "invalid composite type"},
		{"duplicates", ir.CompositeTypes{matrix, matrix}, returnVoid, "duplicate composite type"},
	} {
		t.Run(test.name, func(t *testing.T) {
			program := Program{Composites: test.composites, Functions: []Function{{Result: ir.Void, Code: test.code}}}
			err := Validate(program)
			if test.want == "" && err != nil || test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
				t.Fatalf("Validate = %v, want %q", err, test.want)
			}
		})
	}
}

func TestLowerCapturesCompositeTypes(t *testing.T) {
	matrix := ir.CompositeKind(0)
	input := ir.Program{
		Composites: ir.CompositeTypes{{Form: ir.CompositeList, Payload: ir.ListKind(ir.Int)}},
		Functions: []ir.Function{{Result: ir.Void, Blocks: []ir.Block{{
			Ops: []ir.Instruction{
				{Op: ir.MakeList, Type: ir.ListKind(ir.Int), Dest: 0},
				{Op: ir.MakeList, Type: matrix, Dest: 1, Args: []int{0}},
			},
			End: ir.Terminator{Op: ir.Return, Value: -1},
		}}}},
	}
	output, err := Lower(input)
	if err != nil {
		t.Fatal(err)
	}
	input.Composites[0].Payload = ir.ListKind(ir.Bool)
	if err := Validate(output); err != nil {
		t.Fatalf("input descriptor mutation invalidated lowered bytecode: %v", err)
	}
}
