package vm

import (
	"bytes"
	"context"
	"testing"
	"time"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/hostops"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/token"
)

func TestRunMainContextRejectsBeforeDispatch(t *testing.T) {
	var output bytes.Buffer
	program := bytecode.Program{Functions: []bytecode.Function{{Result: ir.Void, Code: []bytecode.Instruction{
		{Op: bytecode.Const, Kind: ir.String, Text: "entry"}, {Op: bytecode.Print}, {Op: bytecode.Return},
	}}}}
	runtime, err := New(program, &output, Limits{Instructions: 3, Frames: 1})
	if err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	expired, release := context.WithDeadline(t.Context(), time.Time{})
	defer release()
	for _, example := range []struct {
		ctx  context.Context
		want error
	}{{canceled, context.Canceled}, {expired, context.DeadlineExceeded}} {
		if err := runtime.RunMainContext(example.ctx); err != example.want || output.Len() != 0 {
			t.Fatalf("pre-stopped invocation = %v, output %q, want %v", err, &output, example.want)
		}
	}
	requireError(t, runtime.RunMainContext(nil), InvalidInvocation, 0, 0, token.Position{})
	if output.Len() != 0 {
		t.Fatalf("nil context wrote %q", &output)
	}
}

type cancelAfterWrite struct {
	output bytes.Buffer
	cancel context.CancelFunc
}

func (writer *cancelAfterWrite) Write(data []byte) (int, error) {
	n, err := writer.output.Write(data)
	if writer.cancel != nil {
		writer.cancel()
		writer.cancel = nil
	}
	return n, err
}

func TestRunMainContextStopsBeforeNextInstruction(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	writer := cancelAfterWrite{cancel: cancel}
	position := token.Position{File: "division.splash", Line: 3, Column: 9}
	program := bytecode.Program{Functions: []bytecode.Function{{Result: ir.Void, Code: []bytecode.Instruction{
		{Op: bytecode.Const, Kind: ir.Int, Int: 1}, {Op: bytecode.Const, Kind: ir.Int},
		{Op: bytecode.Const, Kind: ir.String, Text: "first"}, {Op: bytecode.Print},
		{Op: bytecode.Div, Source: position}, {Op: bytecode.Print}, {Op: bytecode.Return},
	}}}}
	runtime, err := New(program, &writer, Limits{Instructions: 7, Frames: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.RunMainContext(ctx); err != context.Canceled || writer.output.String() != "first\n" {
		t.Fatalf("stopped invocation = %v, output %q", err, &writer.output)
	}
	// The instruction immediately following Print is checked division. A fresh
	// invocation reaches that instruction and returns the ordinary exact fault.
	writer.output.Reset()
	fresh, release := context.WithCancel(t.Context())
	defer release()
	requireError(t, runtime.RunMainContext(fresh), DivisionByZero, 5, 1, position)
	if writer.output.String() != "first\n" {
		t.Fatalf("fresh invocation wrote %q", &writer.output)
	}
}

func TestRunMainContextCancellationStaysWithinInvocation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	writer := cancelAfterWrite{cancel: cancel}
	program := bytecode.Program{Functions: []bytecode.Function{
		{Result: ir.Void, Code: []bytecode.Instruction{
			{Op: bytecode.Call, Index: 1}, {Op: bytecode.Const, Kind: ir.String, Text: "caller"},
			{Op: bytecode.Print}, {Op: bytecode.Return},
		}},
		{Result: ir.Void, Code: []bytecode.Instruction{
			{Op: bytecode.Const, Kind: ir.String, Text: "callee"}, {Op: bytecode.Print}, {Op: bytecode.Return},
		}},
	}}
	runtime, err := New(program, &writer, Limits{Instructions: 7, Frames: 2})
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.RunMainContext(ctx); err != context.Canceled || writer.output.String() != "callee\n" {
		t.Fatalf("canceled callee invocation = %v, output %q", err, &writer.output)
	}
	for _, run := range []func() error{func() error { return runtime.RunMainContext(t.Context()) }, runtime.RunMain} {
		writer.output.Reset()
		if err := run(); err != nil || writer.output.String() != "callee\ncaller\n" {
			t.Fatalf("fresh invocation = %v, output %q", err, &writer.output)
		}
	}
}

func TestRunMainContextKeepsBudgetsAndEmptyHostAccess(t *testing.T) {
	position := token.Position{File: "loop.splash", Line: 2, Column: 9}
	loop := bytecode.Program{Functions: []bytecode.Function{{Result: ir.Void, Code: []bytecode.Instruction{
		{Op: bytecode.Jump, Source: position},
	}}}}
	for _, example := range []struct {
		limits Limits
		code   ErrorCode
		count  uint64
		depth  int
	}{
		{Limits{Instructions: 4, Frames: 1}, InstructionLimit, 4, 1},
		{Limits{Instructions: 4, Frames: 0}, FrameLimit, 0, 0},
	} {
		runtime, err := New(loop, nil, example.limits)
		if err != nil {
			t.Fatal(err)
		}
		requireError(t, runtime.RunMainContext(t.Context()), example.code, example.count, example.depth, position)
	}

	list := bytecode.Program{Functions: []bytecode.Function{{Result: ir.Void, Code: []bytecode.Instruction{
		{Op: bytecode.MakeList, Kind: ir.ListKind(ir.Int), Source: position},
		{Op: bytecode.ListLength, Kind: ir.ListKind(ir.Int)}, {Op: bytecode.Print}, {Op: bytecode.Return},
	}}}}
	noSlots := uint64(0)
	runtime, err := New(list, nil, Limits{Instructions: 4, Frames: 1, AggregateSlots: &noSlots})
	if err != nil {
		t.Fatal(err)
	}
	requireError(t, runtime.RunMainContext(t.Context()), AggregateSlotLimit, 1, 1, position)

	lookup := bytecode.Program{
		HostImports: []ir.HostImport{ir.HostImportFor(hostops.InventoryLookup())},
		Functions: []bytecode.Function{{Result: ir.Void, Code: []bytecode.Instruction{
			{Op: bytecode.Const, Kind: ir.Int, Int: 17}, {Op: bytecode.HostCall, Source: position},
			{Op: bytecode.IsPresent, Kind: ir.IntOptional}, {Op: bytecode.Print}, {Op: bytecode.Return},
		}}},
	}
	var output bytes.Buffer
	runtime, err = New(lookup, &output, Limits{Instructions: 5, Frames: 1})
	if err != nil {
		t.Fatal(err)
	}
	requireError(t, runtime.RunMainContext(t.Context()), HostOperationDenied, 2, 1, position)
	if output.Len() != 0 {
		t.Fatalf("denied lookup wrote %q", &output)
	}
}
