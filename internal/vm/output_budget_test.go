package vm

import (
	"bytes"
	"errors"
	"testing"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/token"
)

func TestOutputByteLimitIsCopiedAndResetPerInvocation(t *testing.T) {
	var output bytes.Buffer
	position := token.Position{File: "output.splash", Line: 3, Column: 5}
	program := bytecode.Program{Functions: []bytecode.Function{{Result: ir.Void, Code: []bytecode.Instruction{
		{Op: bytecode.Const, Kind: ir.String, Text: "é"}, {Op: bytecode.Print},
		{Op: bytecode.Const, Kind: ir.String, Text: "😀"}, {Op: bytecode.Print, Source: position},
		{Op: bytecode.Return},
	}}}}
	budget := uint64(7)
	runtime, err := New(program, &output, Limits{Instructions: 5, Frames: 1, OutputBytes: &budget})
	if err != nil {
		t.Fatal(err)
	}
	budget = 8
	for range 2 {
		requireError(t, runtime.RunMain(), OutputLimit, 4, 1, position)
		if output.String() != "é\n" {
			t.Fatalf("output = %q, want the first completed line", output.String())
		}
		output.Reset()
	}
}

func TestOutputByteLimitRetainsWriterError(t *testing.T) {
	program := bytecode.Program{Functions: []bytecode.Function{{Result: ir.Void, Code: []bytecode.Instruction{
		{Op: bytecode.Const, Kind: ir.String, Text: "x"}, {Op: bytecode.Print}, {Op: bytecode.Return},
	}}}}
	var output bytes.Buffer
	budget := uint64(2)
	runtime, err := New(program, outputFailWriter{output: &output}, Limits{Instructions: 3, Frames: 1, OutputBytes: &budget})
	if err != nil {
		t.Fatal(err)
	}
	var fault *Error
	if err := runtime.RunMain(); !errors.As(err, &fault) || fault.Code != OutputError ||
		fault.Detail != "fixture write failed" || output.String() != "x" {
		t.Fatalf("runtime returned %q and %v", output.String(), err)
	}
}

type outputFailWriter struct {
	output *bytes.Buffer
}

func (writer outputFailWriter) Write(data []byte) (int, error) {
	n, _ := writer.output.Write(data[:1])
	return n, errors.New("fixture write failed")
}
