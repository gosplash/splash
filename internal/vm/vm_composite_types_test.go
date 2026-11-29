package vm

import (
	"testing"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/token"
)

func TestOptionalListsRetainTypeAndRuntimeOwnership(t *testing.T) {
	list := ir.ListKind(ir.Int)
	maybeInts, maybeBools := ir.CompositeKind(0), ir.CompositeKind(1)
	program := bytecode.Program{Entry: -1,
		Composites: ir.CompositeTypes{
			{Form: ir.CompositeOptional, Payload: list},
			{Form: ir.CompositeOptional, Payload: ir.ListKind(ir.Bool)},
		},
		Functions: []bytecode.Function{
			{Result: maybeInts, Code: []bytecode.Instruction{{Op: bytecode.None, Kind: maybeInts}, {Op: bytecode.Return}}},
			{Result: maybeInts, Code: []bytecode.Instruction{
				{Op: bytecode.Const, Kind: ir.Int, Int: 42}, {Op: bytecode.MakeList, Kind: list, Index: 1},
				{Op: bytecode.Some, Kind: maybeInts}, {Op: bytecode.Return},
			}},
			{Params: []ir.Kind{maybeInts}, Locals: []ir.Kind{maybeInts}, Result: ir.Bool, Code: []bytecode.Instruction{
				{Op: bytecode.Load}, {Op: bytecode.IsPresent, Kind: maybeInts}, {Op: bytecode.Return},
			}},
			{Params: []ir.Kind{maybeInts}, Locals: []ir.Kind{maybeInts}, Result: ir.Int, Code: []bytecode.Instruction{
				{Op: bytecode.Load}, {Op: bytecode.Unwrap, Kind: maybeInts}, {Op: bytecode.Const, Kind: ir.Int},
				{Op: bytecode.ListAt, Kind: list}, {Op: bytecode.Return},
			}},
			{Params: []ir.Kind{maybeBools}, Locals: []ir.Kind{maybeBools}, Result: ir.Void, Code: []bytecode.Instruction{{Op: bytecode.Return}}},
			{Params: []ir.Kind{list}, Locals: []ir.Kind{list}, Result: ir.Void, Code: []bytecode.Instruction{{Op: bytecode.Return}}},
		},
	}
	slots := uint64(2)
	limits := Limits{Instructions: 20, Frames: 1, AggregateSlots: &slots}
	first, err := New(program, nil, limits)
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := New(program, nil, limits)
	if err != nil {
		t.Fatal(err)
	}
	program.Composites[0].Payload = ir.ListKind(ir.String)
	for create, present := range []bool{false, true} {
		value, err := first.Invoke(create, nil)
		if err != nil {
			t.Fatal(err)
		}
		result, err := first.Invoke(2, []Value{value})
		if err != nil || result != (Value{Kind: ir.Bool, Bool: present}) {
			t.Fatalf("presence = %v, %v, want %t", result, err, present)
		}
		if present {
			result, err = first.Invoke(3, []Value{value})
			if err != nil || result != (Value{Kind: ir.Int, Int: 42}) {
				t.Fatalf("element = %v, %v, want 42", result, err)
			}
		}
		_, err = foreign.Invoke(2, []Value{value})
		requireError(t, err, InvalidInvocation, 0, 0, token.Position{})
		value.Kind = maybeBools
		_, err = first.Invoke(4, []Value{value})
		requireError(t, err, InvalidInvocation, 0, 0, token.Position{})
		value.Kind = list
		_, err = first.Invoke(5, []Value{value})
		requireError(t, err, InvalidInvocation, 0, 0, token.Position{})
	}
	_, err = first.Invoke(2, []Value{{Kind: maybeInts}})
	requireError(t, err, InvalidInvocation, 0, 0, token.Position{})
}
