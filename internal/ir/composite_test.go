package ir

import (
	"strings"
	"testing"
)

func TestValidateCompositeTypes(t *testing.T) {
	first, second := CompositeKind(0), CompositeKind(1)
	matrix := CompositeType{Form: CompositeList, Payload: ListKind(Int)}
	maybeMatrix := CompositeType{Form: CompositeOptional, Payload: first}
	for _, test := range []struct {
		name       string
		composites CompositeTypes
		want       string
	}{
		{"nested lists and optional payload", CompositeTypes{matrix, maybeMatrix}, ""},
		{"unknown operation", CompositeTypes{{Form: 9, Payload: ListKind(Int)}}, "invalid composite type"},
		{"missing nominal leaf", CompositeTypes{{Form: CompositeList, Payload: ListKind(RecordBase)}}, "invalid composite type"},
		{"recursively aliased kind", CompositeTypes{{Form: CompositeList, Payload: first}}, "invalid composite type"},
		{"forward reference", CompositeTypes{{Form: CompositeList, Payload: second}, matrix}, "invalid composite type"},
		{"compact kind alias", CompositeTypes{{Form: CompositeList, Payload: Int}}, "invalid composite type"},
		{"optional of an optional", CompositeTypes{matrix, maybeMatrix, {Form: CompositeOptional, Payload: second}}, "invalid composite type"},
		{"duplicates", CompositeTypes{matrix, matrix}, "duplicate composite type"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var ops []Instruction
			if test.want == "" {
				ops = []Instruction{
					{Op: MakeList, Type: ListKind(Int), Dest: 0},
					{Op: MakeList, Type: first, Dest: 1, Args: []int{0}},
					{Op: Some, Type: second, Dest: 2, Args: []int{1}},
					{Op: Unwrap, Type: first, Dest: 3, Args: []int{2}},
					{Op: ListLength, Type: Int, Dest: 4, Args: []int{3}},
				}
			}
			program := Program{Composites: test.composites, Functions: []Function{{Result: Void, Blocks: []Block{{
				Ops: ops, End: Terminator{Op: Return, Value: -1},
			}}}}}
			err := Validate(program)
			if test.want == "" && err != nil || test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
				t.Fatalf("Validate = %v, want %q", err, test.want)
			}
		})
	}
}
