package vm

import (
	"errors"
	"testing"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/token"
)

func TestInvokePayloadEnumIdentityProjectionAndBudget(t *testing.T) {
	kind := ir.EnumKind(0)
	otherKind := ir.EnumKind(1)
	projection := token.Position{File: "payload.splash", Line: 7, Column: 3}
	program := bytecode.Program{
		Enums: []ir.Enum{
			{VariantCount: 3, Payloads: []ir.Kind{0, ir.Int, ir.Int}},
			{VariantCount: 3, Payloads: []ir.Kind{0, ir.Int, ir.Int}},
		},
		Functions: []bytecode.Function{
			{Result: ir.Void, Code: []bytecode.Instruction{{Op: bytecode.Return}}},
			{Result: kind, Code: []bytecode.Instruction{
				{Op: bytecode.Const, Kind: ir.Int, Int: 725},
				{Op: bytecode.MakeEnum, Kind: kind, Index: 1},
				{Op: bytecode.Return},
			}},
			{Result: ir.Int, Params: []ir.Kind{kind}, Locals: []ir.Kind{kind}, Code: []bytecode.Instruction{
				{Op: bytecode.Load},
				{Op: bytecode.EnumPayload, Kind: kind, Index: 1, Source: projection},
				{Op: bytecode.Return},
			}},
			{Result: kind, Code: []bytecode.Instruction{
				{Op: bytecode.EnumConst, Kind: kind},
				{Op: bytecode.Return},
			}},
			{Result: ir.Int, Params: []ir.Kind{otherKind}, Locals: []ir.Kind{otherKind}, Code: []bytecode.Instruction{
				{Op: bytecode.Load},
				{Op: bytecode.EnumPayload, Kind: otherKind, Index: 1, Source: projection},
				{Op: bytecode.Return},
			}},
		},
	}
	budget := uint64(2)
	limits := Limits{Instructions: 30, Frames: 2, AggregateSlots: &budget}
	runtime, err := New(program, nil, limits)
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := New(program, nil, limits)
	if err != nil {
		t.Fatal(err)
	}
	program.Enums[0].Payloads[1] = ir.Bool
	budget = 0
	value, err := runtime.Invoke(1, nil)
	if err != nil {
		t.Fatal(err)
	}
	foreignValue, err := foreign.Invoke(1, nil)
	if err != nil {
		t.Fatal(err)
	}
	unit, err := runtime.Invoke(3, nil)
	if err != nil {
		t.Fatal(err)
	}
	retagged := value
	retagged.Kind = otherKind
	wrongOrdinal := value
	wrongOrdinal.variant = 2
	for _, test := range []struct {
		name  string
		fn    int
		value Value
	}{
		{"foreign", 2, foreignValue},
		{"retagged", 4, retagged},
		{"forged", 2, Value{Kind: kind}},
		{"changed ordinal", 2, wrongOrdinal},
	} {
		t.Run(test.name, func(t *testing.T) {
			result, err := runtime.Invoke(test.fn, []Value{test.value})
			var failure *Error
			if !errors.As(err, &failure) || failure.Code != InvalidInvocation {
				t.Fatalf("Invoke returned %v, %v, want invocation denial", result, err)
			}
		})
	}
	got, err := runtime.Invoke(2, []Value{value})
	if err != nil || got.Kind != ir.Int || got.Int != 725 {
		t.Fatalf("projection returned %v, %v, want immutable payload 725", got, err)
	}
	_, err = runtime.Invoke(2, []Value{unit})
	var failure *Error
	if !errors.As(err, &failure) || failure.Code != EnumVariantMismatch || failure.Source != projection {
		t.Fatalf("wrong variant projection returned %v, want structured variant mismatch at %v", err, projection)
	}
}
