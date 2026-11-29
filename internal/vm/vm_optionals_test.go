package vm

import (
	"errors"
	"testing"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/token"
)

func TestVMOptionalRejectsMalformedIR(t *testing.T) {
	for _, tt := range []struct {
		name    string
		operand ir.Instruction
		op      ir.Instruction
	}{
		{"none without optional result", ir.Instruction{}, ir.Instruction{Op: ir.None, Type: ir.Int}},
		{"none with payload", ir.Instruction{Op: ir.Const, Type: ir.Int}, ir.Instruction{Op: ir.None, Type: ir.IntOptional}},
		{"wrong payload", ir.Instruction{Op: ir.Const, Type: ir.Bool}, ir.Instruction{Op: ir.Some, Type: ir.IntOptional}},
		{"unwrapped scalar", ir.Instruction{Op: ir.Const, Type: ir.Int}, ir.Instruction{Op: ir.Unwrap, Type: ir.Int}},
		{"wrong result", ir.Instruction{Op: ir.None, Type: ir.BoolOptional}, ir.Instruction{Op: ir.Unwrap, Type: ir.Int}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var ops []ir.Instruction
			if tt.operand.Op != 0 {
				ops = append(ops, tt.operand)
				tt.op.Args = []int{0}
			}
			tt.op.Dest = len(ops)
			program := ir.Program{Functions: []ir.Function{{Result: ir.Void, Blocks: []ir.Block{{
				Ops: append(ops, tt.op), End: ir.Terminator{Op: ir.Return, Value: -1},
			}}}}}
			var validation *ir.ValidationError
			if err := ir.Validate(program); !errors.As(err, &validation) {
				t.Fatalf("Validate = %v, want invalid optional IR", err)
			}
		})
	}
}

func TestVMOptionalRejectsMalformedBytecode(t *testing.T) {
	for _, tt := range []struct {
		name string
		code []bytecode.Instruction
	}{
		{"invalid optional encoding", []bytecode.Instruction{{Op: bytecode.None, Kind: ir.Int}, {Op: bytecode.Print}}},
		{"wrong payload", []bytecode.Instruction{{Op: bytecode.Const, Kind: ir.Bool}, {Op: bytecode.Some, Kind: ir.IntOptional}, {Op: bytecode.Store}}},
		{"wrong optional operand", []bytecode.Instruction{{Op: bytecode.None, Kind: ir.StringOptional}, {Op: bytecode.IsPresent, Kind: ir.IntOptional}, {Op: bytecode.Print}}},
		{"wrong local type", []bytecode.Instruction{{Op: bytecode.None, Kind: ir.BoolOptional}, {Op: bytecode.Store}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			program := bytecode.Program{Functions: []bytecode.Function{{
				Locals: []ir.Kind{ir.IntOptional}, Result: ir.Void,
				Code: append(tt.code, bytecode.Instruction{Op: bytecode.Return}),
			}}}
			_, err := New(program, nil, Limits{Instructions: 10, Frames: 1})
			requireError(t, err, InvalidBytecode, 0, 0, token.Position{})
		})
	}
}

func TestVMOptionalUnwrapAbsentTraps(t *testing.T) {
	source := token.Position{File: "unwrap.splash", Line: 2}
	program := bytecode.Program{Entry: -1, Functions: []bytecode.Function{{
		Result: ir.Int,
		Code: []bytecode.Instruction{
			{Op: bytecode.None, Kind: ir.IntOptional},
			{Op: bytecode.Unwrap, Kind: ir.IntOptional, Source: source},
			{Op: bytecode.Return},
		},
	}}}
	runtime, err := New(program, nil, Limits{Instructions: 10, Frames: 1})
	if err != nil {
		t.Fatal(err)
	}
	_, err = runtime.Invoke(0, nil)
	requireError(t, err, AbsentOptional, 2, 1, source)
}

func TestOptionalRecordValuesAreRuntimeOwned(t *testing.T) {
	record := ir.RecordBase
	optional, distinct := ir.OptionalKind(record), ir.OptionalKind(record+1)
	program := bytecode.Program{Entry: -1, Records: []ir.Record{{Fields: []ir.Kind{ir.Int}}, {Fields: []ir.Kind{ir.Int}}}, Functions: []bytecode.Function{
		{Result: optional, Code: []bytecode.Instruction{{Op: bytecode.None, Kind: optional}, {Op: bytecode.Return}}},
		{Result: optional, Code: []bytecode.Instruction{
			{Op: bytecode.Const, Kind: ir.Int, Int: 42}, {Op: bytecode.MakeRecord, Kind: record}, {Op: bytecode.Some, Kind: optional}, {Op: bytecode.Return},
		}},
		{Params: []ir.Kind{optional}, Locals: []ir.Kind{optional}, Result: ir.Bool, Code: []bytecode.Instruction{
			{Op: bytecode.Load}, {Op: bytecode.IsPresent, Kind: optional}, {Op: bytecode.Return},
		}},
		{Params: []ir.Kind{optional}, Locals: []ir.Kind{optional}, Result: ir.Int, Code: []bytecode.Instruction{
			{Op: bytecode.Load}, {Op: bytecode.Unwrap, Kind: optional}, {Op: bytecode.GetField, Kind: record}, {Op: bytecode.Return},
		}},
		{Params: []ir.Kind{distinct}, Locals: []ir.Kind{distinct}, Result: ir.Void, Code: []bytecode.Instruction{{Op: bytecode.Return}}},
		{Params: []ir.Kind{record}, Locals: []ir.Kind{record}, Result: ir.Void, Code: []bytecode.Instruction{{Op: bytecode.Return}}},
	}}
	newRuntime := func(slots uint64) *Runtime {
		t.Helper()
		runtime, err := New(program, nil, Limits{Instructions: 20, Frames: 1, AggregateSlots: &slots})
		if err != nil {
			t.Fatal(err)
		}
		return runtime
	}
	first, other := newRuntime(2), newRuntime(0)
	for _, test := range []struct {
		create  int
		present bool
	}{{0, false}, {1, true}} {
		value, err := first.Invoke(test.create, nil)
		if err != nil {
			t.Fatal(err)
		}
		got, err := first.Invoke(2, []Value{value})
		if err != nil || got != (Value{Kind: ir.Bool, Bool: test.present}) {
			t.Fatalf("presence check returned %v, %v, want %t", got, err, test.present)
		}
		if test.present {
			value.Int = 99
			field, err := first.Invoke(3, []Value{value})
			if err != nil || field != (Value{Kind: ir.Int, Int: 42}) {
				t.Fatalf("field read returned %v, %v, want the original 42", field, err)
			}
		}
		_, err = other.Invoke(2, []Value{value})
		requireError(t, err, InvalidInvocation, 0, 0, token.Position{})
		value.Kind = distinct
		_, err = first.Invoke(4, []Value{value})
		requireError(t, err, InvalidInvocation, 0, 0, token.Position{})
		value.Kind = record
		_, err = first.Invoke(5, []Value{value})
		requireError(t, err, InvalidInvocation, 0, 0, token.Position{})
	}
	_, err := first.Invoke(2, []Value{{Kind: optional}})
	requireError(t, err, InvalidInvocation, 0, 0, token.Position{})
	absent, err := other.Invoke(0, nil)
	if err != nil {
		t.Fatalf("constructing an absent value with zero slots: %v", err)
	}
	if _, err := other.Invoke(2, []Value{absent}); err != nil {
		t.Fatalf("invocation with a local absent value and zero slots: %v", err)
	}
}
