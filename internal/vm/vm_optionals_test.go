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
		{"invalid optional encoding", []bytecode.Instruction{{Op: bytecode.None, Kind: ir.Int}, {Op: bytecode.Store}}},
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
