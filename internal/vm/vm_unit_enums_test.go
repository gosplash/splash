package vm

import (
	"testing"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/token"
)

func TestUnitEnumValuesKeepNominalRuntimeOwnership(t *testing.T) {
	first, other := ir.EnumKind(0), ir.EnumKind(1)
	source := token.Position{File: "status.splash", Line: 2}
	program := bytecode.Program{
		Entry: -1,
		Enums: []ir.Enum{{VariantCount: 2}, {VariantCount: 2}},
		Functions: []bytecode.Function{
			{Result: first, Code: []bytecode.Instruction{{Op: bytecode.EnumConst, Kind: first, Index: 1}, {Op: bytecode.Return}}},
			{Params: []ir.Kind{first}, Locals: []ir.Kind{first}, Result: ir.Bool, Source: source, Code: []bytecode.Instruction{
				{Op: bytecode.Load}, {Op: bytecode.EnumConst, Kind: first, Index: 1}, {Op: bytecode.EnumEqual, Kind: first}, {Op: bytecode.Return},
			}},
			{Params: []ir.Kind{other}, Locals: []ir.Kind{other}, Result: ir.Void, Source: source, Code: []bytecode.Instruction{{Op: bytecode.Return}}},
			{Params: []ir.Kind{ir.Int}, Locals: []ir.Kind{ir.Int}, Result: ir.Void, Source: source, Code: []bytecode.Instruction{{Op: bytecode.Return}}},
		},
	}
	zero := uint64(0)
	limits := Limits{Instructions: 20, Frames: 1, AggregateSlots: &zero}
	runtime, err := New(program, nil, limits)
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := New(program, nil, limits)
	if err != nil {
		t.Fatal(err)
	}
	program.Enums[0].VariantCount = 1
	value, err := runtime.Invoke(0, nil)
	if err != nil {
		t.Fatal(err)
	}
	value.Int = 0
	result, err := runtime.Invoke(1, []Value{value})
	if err != nil || result != (Value{Kind: ir.Bool, Bool: true}) {
		t.Fatalf("projected enum test = %v, %v, want true", result, err)
	}
	_, err = foreign.Invoke(1, []Value{value})
	requireError(t, err, InvalidInvocation, 0, 0, source)
	_, err = runtime.Invoke(1, []Value{{Kind: first, Int: 1}})
	requireError(t, err, InvalidInvocation, 0, 0, source)
	value.Kind = other
	_, err = runtime.Invoke(2, []Value{value})
	requireError(t, err, InvalidInvocation, 0, 0, source)
	value.Kind = ir.Int
	_, err = runtime.Invoke(3, []Value{value})
	requireError(t, err, InvalidInvocation, 0, 0, source)
}
