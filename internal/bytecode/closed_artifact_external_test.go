package bytecode_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/compiler"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/vm"
)

func printingProgram(code ...bytecode.Instruction) bytecode.Program {
	return bytecode.Program{Entry: 0, Functions: []bytecode.Function{{Result: ir.Void, Code: code}}}
}

func TestClosedApplicationGolden(t *testing.T) {
	program := printingProgram(bytecode.Instruction{Op: bytecode.Const, Kind: ir.Int, Int: 42},
		bytecode.Instruction{Op: bytecode.Print}, bytecode.Instruction{Op: bytecode.Return})
	// SPBC, version 1, closed profile 1, 29 payload bytes; empty type tables,
	// one function at index 0; void main with Const(Int, 42), Print, Return.
	golden, err := hex.DecodeString("53504243010001001d000000" +
		"0000000001000000" + "0100000000000300" + "0102002a00000000000000" + "1217")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := bytecode.EncodeClosedApplication(program)
	if err != nil || !bytes.Equal(encoded, golden) {
		t.Fatalf("encode = %x, %v; want %x", encoded, err, golden)
	}
	loaded, err := bytecode.DecodeClosedApplication(bytes.NewReader(golden))
	if err != nil {
		t.Fatal(err)
	}
	encoded, err = bytecode.EncodeClosedApplication(loaded)
	if err != nil || !bytes.Equal(encoded, golden) {
		t.Fatalf("re-encode = %x, %v; want %x", encoded, err, golden)
	}
}

func TestClosedApplicationRejectsInvalidFramingAndOperands(t *testing.T) {
	program := printingProgram(bytecode.Instruction{Op: bytecode.Const, Kind: ir.String, Text: "oak"},
		bytecode.Instruction{Op: bytecode.Print}, bytecode.Instruction{Op: bytecode.Return})
	data, err := bytecode.EncodeClosedApplication(program)
	if err != nil {
		t.Fatal(err)
	}
	for n := range len(data) {
		if _, err := bytecode.DecodeClosedApplication(bytes.NewReader(data[:n])); err == nil {
			t.Fatalf("accepted truncated artifact of %d bytes", n)
		}
	}
	for _, test := range []struct {
		name, reason string
		edit         func([]byte) []byte
	}{
		{"magic", "magic", func(raw []byte) []byte { raw[0] = 'X'; return raw }},
		{"version", "version", func(raw []byte) []byte { raw[4] = 2; return raw }},
		{"profile", "profile", func(raw []byte) []byte { raw[6] = 2; return raw }},
		{"byte bound", "size limit", func(raw []byte) []byte {
			binary.LittleEndian.PutUint32(raw[8:12], 256*1024)
			return raw
		}},
		{"artifact suffix", "trailing", func(raw []byte) []byte { return append(raw, 0) }},
		{"record count", "record count", func(raw []byte) []byte {
			binary.LittleEndian.PutUint16(raw[12:14], 129)
			return raw
		}},
		{"entry", "entry", func(raw []byte) []byte { raw[18] = 1; return raw }},
		{"unknown type", "type identifier", func(raw []byte) []byte { raw[20] = 0xf0; return raw }},
		{"unknown opcode", "opcode", func(raw []byte) []byte { raw[28] = 255; return raw }},
		{"UTF-8", "UTF-8", func(raw []byte) []byte { raw[bytes.Index(raw, []byte("oak"))] = 0xff; return raw }},
	} {
		t.Run(test.name, func(t *testing.T) {
			raw := test.edit(bytes.Clone(data))
			loaded, err := bytecode.DecodeClosedApplication(bytes.NewReader(raw))
			if err == nil || !strings.Contains(err.Error(), test.reason) || len(loaded.Functions) != 0 {
				t.Fatalf("decode = %+v, %v; want %q and no program", loaded, err, test.reason)
			}
		})
	}

	branch, err := bytecode.EncodeClosedApplication(printingProgram(
		bytecode.Instruction{Op: bytecode.Jump, Index: 1}, bytecode.Instruction{Op: bytecode.Return},
	))
	if err != nil {
		t.Fatal(err)
	}
	branch[29] = 2 // The branch target is a u16 immediately following the first opcode.
	_, err = bytecode.DecodeClosedApplication(bytes.NewReader(branch))
	var invalid *bytecode.ValidationError
	if !errors.As(err, &invalid) || invalid.Detail != "invalid instruction operand" {
		t.Fatalf("loaded branch did not retain independent operand validation: %v", err)
	}
}

func TestClosedApplicationRejectsUnsupportedPrograms(t *testing.T) {
	for _, edit := range []func(*bytecode.Program){
		func(p *bytecode.Program) { p.Entry = -1 },
		func(p *bytecode.Program) { p.HostImports = []ir.HostImport{{}} },
		func(p *bytecode.Program) { p.ToolExports = []ir.ToolExport{{}} },
		func(p *bytecode.Program) { p.SourceApprovalCapture = "capture" },
		func(p *bytecode.Program) { p.SourceApprovalGates = []ir.SourceApprovalGate{{}} },
		func(p *bytecode.Program) { p.Functions[0].Tool = ir.ToolDeclaration{Name: "lookup"} },
		func(p *bytecode.Program) { p.Functions[0].SourceApproval = ir.SourceDeclaration{Name: "decision"} },
		func(p *bytecode.Program) {
			p.Composites = ir.CompositeTypes{{Form: ir.CompositeList, Payload: ir.ListKind(ir.Int)}}
		},
		func(p *bytecode.Program) { p.Functions[0].Code[0].Op = bytecode.HostCall },
	} {
		program := printingProgram(bytecode.Instruction{Op: bytecode.Return})
		edit(&program)
		if raw, err := bytecode.EncodeClosedApplication(program); err == nil || len(raw) != 0 {
			t.Fatalf("encoded unsupported program: %+v", program)
		}
	}
}

func TestClosedApplicationPreservesCheckedIntegerLimits(t *testing.T) {
	program := printingProgram(
		bytecode.Instruction{Op: bytecode.Const, Kind: ir.Int, Int: math.MinInt64}, bytecode.Instruction{Op: bytecode.Print},
		bytecode.Instruction{Op: bytecode.Const, Kind: ir.Int, Int: math.MaxInt64}, bytecode.Instruction{Op: bytecode.Print},
		bytecode.Instruction{Op: bytecode.Const, Kind: ir.Int, Int: math.MaxInt64},
		bytecode.Instruction{Op: bytecode.Const, Kind: ir.Int, Int: 1}, bytecode.Instruction{Op: bytecode.Add},
		bytecode.Instruction{Op: bytecode.Print}, bytecode.Instruction{Op: bytecode.Return},
	)
	data, err := bytecode.EncodeClosedApplication(program)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := bytecode.DecodeClosedApplication(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	runtime, err := vm.New(loaded, &output, vm.Limits{Instructions: 100, Frames: 1})
	if err != nil {
		t.Fatal(err)
	}
	var failure *vm.Error
	if err := runtime.RunMain(); !errors.As(err, &failure) || failure.Code != vm.IntegerOverflow ||
		output.String() != "-9223372036854775808\n9223372036854775807\n" {
		t.Fatalf("replay = %q, %v", output.String(), err)
	}
}

func warehouseProgram(t testing.TB, entry string) bytecode.Program {
	t.Helper()
	analyzed, diagnostics, err := compiler.Analyze(entry)
	if err != nil {
		t.Fatalf("Warehouse analysis: %v (%v)", err, diagnostics)
	}
	verified, report, err := compiler.Verify(analyzed)
	if err != nil {
		t.Fatalf("Warehouse verification: %v (%v)", err, report)
	}
	program, err := verified.LowerVM()
	if err != nil {
		t.Fatal(err)
	}
	lowered, err := bytecode.Lower(program)
	if err != nil {
		t.Fatal(err)
	}
	return lowered
}

func TestClosedApplicationWarehouseRoundTrip(t *testing.T) {
	root, err := filepath.Abs("../../examples/warehouse-vm2")
	if err != nil {
		t.Fatal(err)
	}
	data, err := bytecode.EncodeClosedApplication(warehouseProgram(t, filepath.Join(root, "main.splash")))
	if err != nil {
		t.Fatal(err)
	}

	relocated := t.TempDir()
	sources, err := filepath.Glob(filepath.Join(root, "*.splash"))
	if err != nil || len(sources) == 0 {
		t.Fatalf("discover source fixture: %v", err)
	}
	for _, path := range sources {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(relocated, filepath.Base(path)), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	moved, err := bytecode.EncodeClosedApplication(warehouseProgram(t, filepath.Join(relocated, "main.splash")))
	if err != nil || !bytes.Equal(moved, data) {
		t.Fatalf("relocated capture changed artifact bytes: %v", err)
	}
	for _, path := range sources {
		if err := os.Remove(filepath.Join(relocated, filepath.Base(path))); err != nil {
			t.Fatal(err)
		}
	}
	artifact := filepath.Join(relocated, "warehouse.spb")
	if err := os.WriteFile(artifact, data, 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(artifact)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := bytecode.DecodeClosedApplication(file)
	closeErr := file.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("load = %v, close = %v", err, closeErr)
	}
	if err := os.Remove(artifact); err != nil {
		t.Fatal(err)
	}
	encoded, err := bytecode.EncodeClosedApplication(loaded)
	if err != nil || !bytes.Equal(encoded, data) {
		t.Fatalf("decode/re-encode of Warehouse changed bytes: %v", err)
	}
	t.Logf("portable Warehouse footprint: %d bytes, sha256:%x", len(data), sha256.Sum256(data))

	run := func(instructions, slots uint64) (string, error) {
		var output bytes.Buffer
		runtime, err := vm.New(loaded, &output, vm.Limits{Instructions: instructions, Frames: 256, AggregateSlots: &slots})
		if err != nil {
			t.Fatal(err)
		}
		err = runtime.RunMain()
		return output.String(), err
	}
	full, err := run(25961, 813)
	if err != nil || len(full) != 1396 ||
		fmt.Sprintf("%x", sha256.Sum256([]byte(full))) != "9a079e5c10e0f61da7c40d37b78290d3c9f24fa65b40fb460b025424cbe42ccf" {
		t.Fatalf("Warehouse exact budgets: output bytes=%d err=%v", len(full), err)
	}
	short, err := run(25961, 812)
	var fault *vm.Error
	if !errors.As(err, &fault) || fault.Code != vm.AggregateSlotLimit || short != strings.TrimSuffix(full, "end\n") ||
		fault.Detail != "aggregate construction needs 5 slots with 4 remaining" {
		t.Fatalf("one-below aggregate budget: %d bytes, %v", len(short), err)
	}
	partial, err := run(25960, 813)
	if !errors.As(err, &fault) || fault.Code != vm.InstructionLimit || partial != full || fault.Detail != "instruction budget exhausted" {
		t.Fatalf("one-below instruction budget: %d bytes, %v", len(partial), err)
	}
}

func BenchmarkClosedApplicationWarehouse(b *testing.B) {
	program := warehouseProgram(b, "../../examples/warehouse-vm2/main.splash")
	data, err := bytecode.EncodeClosedApplication(program)
	if err != nil {
		b.Fatal(err)
	}
	b.Run("encode", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(data)))
		for b.Loop() {
			if _, err := bytecode.EncodeClosedApplication(program); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("decode", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(data)))
		for b.Loop() {
			if _, err := bytecode.DecodeClosedApplication(bytes.NewReader(data)); err != nil {
				b.Fatal(err)
			}
		}
	})
}
