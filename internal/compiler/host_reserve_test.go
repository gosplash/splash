package compiler_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/compiler"
	"gosplash.dev/splash/internal/hostops"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/safety"
	"gosplash.dev/splash/internal/vm"
)

const reservationSource = `module warehouse
use std/inventory as stock
@sandbox(allow: [DB.write])
fn main() needs DB.write { println(stock.reserve(17, 3) ?? -1) }
`

func TestInventoryReservationUsesCheckedVersionedWriteContract(t *testing.T) {
	src := `module warehouse
use std/inventory as stock
fn reserve(sku: Int, count: Int) needs DB.write -> Int? { return stock.reserve(sku, count) }
@sandbox(allow: [DB.read, DB.write])
fn main() needs DB.read, DB.write {
    println(stock.lookup(17) ?? -1)
    println(reserve(17, 3) ?? -1)
    println(stock.reserve(17, 4) ?? -1)
}
`
	verified := verify(t, analyze(t, writeSource(t, t.TempDir(), "main.splash", src)))
	program, err := verified.LowerVM()
	if err != nil {
		t.Fatal(err)
	}
	code, err := bytecode.Lower(program)
	if err != nil {
		t.Fatal(err)
	}
	writeContract := hostops.Contract{Name: "inventory.reserve", Version: 1}
	readContract := hostops.Contract{Name: "inventory.lookup", Version: 1}
	if len(program.HostImports) != 2 || !slices.Equal(program.HostImports, code.HostImports) {
		t.Fatalf("imports = %v, lowered = %v", program.HostImports, code.HostImports)
	}
	seen := make(map[hostops.Contract]bool)
	for _, imp := range code.HostImports {
		seen[imp.Contract] = true
		if imp.Contract == writeContract && (imp.Capability != "DB.write" || imp.Params != [2]ir.Kind{ir.Int, ir.Int} || imp.Result != ir.IntOptional) {
			t.Fatalf("incorrect reservation import: %+v", imp)
		}
	}
	if !seen[writeContract] || !seen[readContract] {
		t.Fatalf("missing exact contracts: %v", code.HostImports)
	}
	for _, emit := range []func() (string, error){verified.EmitGo, verified.EmitExecutableGo} {
		if source, err := emit(); source != "" || err == nil || !strings.Contains(err.Error(), "Go backend does not support inventory.reserve") {
			t.Fatalf("Go emission = %q, %v", source, err)
		}
	}
}

func TestInventoryReservationContributesStaticWriteEffect(t *testing.T) {
	for _, test := range []struct {
		name          string
		before, after string
		want          string
	}{
		{"undeclared", "needs DB.write", "", "inferred effect DB.write exceeds"},
		{"sandbox denial", "allow: [DB.write]", "allow: [DB.read]", "DB.write"},
	} {
		t.Run(test.name, func(t *testing.T) {
			src := strings.Replace(reservationSource, test.before, test.after, 1)
			program := analyze(t, writeSource(t, t.TempDir(), "main.splash", src))
			verified, report, err := compiler.Verify(program)
			if verified != nil || !errors.Is(err, safety.ErrRejected) || len(report.Violations) != 1 ||
				!strings.Contains(report.Violations[0].Message, test.want) {
				t.Fatalf("verification = %v, %+v, %v", verified, report, err)
			}
			if test.name == "undeclared" && !strings.Contains(report.Violations[0].Message, "inventory.reserve@1") {
				t.Fatalf("violation did not identify the versioned operation: %+v", report.Violations[0])
			}
		})
	}
}

func TestInventoryReservationRejectsMalformedSourceCalls(t *testing.T) {
	for _, test := range []struct{ expression, message string }{
		{"stock.reserve(17)", "requires two Int arguments"},
		{"stock.reserve(17, 3, 4)", "requires two Int arguments"},
		{"stock.reserve(true, 3)", "requires Int, got Bool"},
		{"stock.reserve(17, true)", "requires Int, got Bool"},
		{"stock?.reserve(17, 3)", "requires two Int arguments"},
	} {
		t.Run(test.expression, func(t *testing.T) {
			src := strings.Replace(reservationSource, "stock.reserve(17, 3)", test.expression, 1)
			path := writeSource(t, t.TempDir(), "main.splash", src)
			program, diagnostics, err := compiler.Analyze(path)
			if program != nil || err == nil || len(diagnostics) == 0 || !strings.Contains(diagnostics[0].Message, test.message) {
				t.Fatalf("analysis = %v, %+v, %v", program, diagnostics, err)
			}
		})
	}
}

func TestInventoryReservationRequiresSourceEvidenceForVMAdmission(t *testing.T) {
	for _, src := range []string{
		strings.Replace(strings.Replace(reservationSource, "allow: [DB.write]", "allow: [DB.read, DB.write]", 1), "needs DB.write", "needs DB", 1),
		strings.Replace(reservationSource, "println(stock.reserve(17, 3) ?? -1)", "println(42)", 1),
	} {
		verified := verify(t, analyze(t, writeSource(t, t.TempDir(), "main.splash", src)))
		if _, err := verified.LowerVM(); err == nil {
			t.Fatalf("admitted a write declaration without exact evidence: %s", src)
		}
	}
}

func TestRoleBoundInventoryToolRequiresReadOnlyClosure(t *testing.T) {
	source := `module warehouse
use std/inventory as inventory
tool fn stock(sku: Int) needs DB.read -> Int? { return inventory.lookup(sku) }
fn commit_order(sku: Int, quantity: Int) needs DB.write -> Int? {
    return inventory.reserve(sku, quantity)
}
`
	path := writeSource(t, t.TempDir(), "warehouse.splash", source)
	verified := verify(t, analyze(t, path))
	permission := compiler.VMToolPermission{
		Role: "warehouse-reader",
		Declaration: compiler.AuthorityFunctionID{
			Path: "warehouse.splash", Module: "warehouse", Name: "stock",
		},
	}
	if tool, err := verified.BindVMTool(nil, vm.Limits{}, permission); tool != nil || err == nil ||
		!strings.Contains(err.Error(), "SPLASH_VM_UNSUPPORTED_SOURCE") {
		t.Fatalf("role-bound read-only binding issued %v, error %v", tool, err)
	}
}

func TestInventoryReservationRejectsDuplicateHostImportsInEachRepresentation(t *testing.T) {
	path := writeSource(t, t.TempDir(), "main.splash", reservationSource)
	verified := verify(t, analyze(t, path))
	program, err := verified.LowerVM()
	if err != nil {
		t.Fatal(err)
	}
	code, err := bytecode.Lower(program)
	if err != nil {
		t.Fatal(err)
	}
	program.HostImports = append(program.HostImports, program.HostImports[0])
	code.HostImports = append(code.HostImports, code.HostImports[0])
	for _, validate := range []func() error{
		func() error { return ir.Validate(program) },
		func() error { return bytecode.Validate(code) },
	} {
		if err := validate(); err == nil || !strings.Contains(err.Error(), "duplicate host import") {
			t.Fatalf("duplicate import validation = %v", err)
		}
	}
}

func TestInventoryReservationValidatesBothOperandsInEachRepresentation(t *testing.T) {
	src := `module warehouse
use std/inventory as stock
fn main() needs DB.write { println(stock.reserve(17, 3) ?? -1) }
`
	verified := verify(t, analyze(t, writeSource(t, t.TempDir(), "main.splash", src)))
	for _, test := range []struct {
		name         string
		editImport   func(*ir.HostImport)
		editIR       func([]ir.Instruction, int)
		editBytecode func([]bytecode.Instruction, int)
	}{
		{name: "contract", editImport: func(in *ir.HostImport) { in.Contract.Name = "inventory.lookup" }},
		{name: "version", editImport: func(in *ir.HostImport) { in.Contract.Version++ }},
		{name: "effect", editImport: func(in *ir.HostImport) { in.Capability = "DB.read" }},
		{name: "result", editImport: func(in *ir.HostImport) { in.Result = ir.BoolOptional }},
		{name: "wrong parameter signature", editImport: func(in *ir.HostImport) { in.Params[1] = ir.Bool }},
		{name: "missing parameter signature", editImport: func(in *ir.HostImport) { in.Params[1] = 0 }},
		{name: "wrong index",
			editIR:       func(ops []ir.Instruction, pc int) { ops[pc].Index++ },
			editBytecode: func(ops []bytecode.Instruction, pc int) { ops[pc].Index++ },
		},
		{name: "missing quantity",
			editIR:       func(ops []ir.Instruction, pc int) { ops[pc].Args = ops[pc].Args[:1] },
			editBytecode: func(ops []bytecode.Instruction, pc int) { ops[pc-1] = bytecode.Instruction{Op: bytecode.Print} },
		},
		{name: "wrong quantity",
			editIR: func(ops []ir.Instruction, pc int) {
				operand := ops[pc].Args[1]
				definition := slices.IndexFunc(ops[:pc], func(op ir.Instruction) bool { return op.Dest == operand && op.Op == ir.Const })
				ops[definition].Type, ops[definition].Int = ir.Bool, 0
			},
			editBytecode: func(ops []bytecode.Instruction, pc int) {
				ops[pc-1] = bytecode.Instruction{Op: bytecode.Const, Kind: ir.Bool}
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			program, err := verified.LowerVM()
			if err != nil {
				t.Fatal(err)
			}
			code, err := bytecode.Lower(program)
			if err != nil {
				t.Fatal(err)
			}
			if test.editImport != nil {
				test.editImport(&program.HostImports[0])
				test.editImport(&code.HostImports[0])
			} else {
				ops := program.Functions[program.Entry].Blocks[0].Ops
				pc := slices.IndexFunc(ops, func(op ir.Instruction) bool { return op.Op == ir.HostCall })
				if pc < 0 || len(ops[pc].Args) != 2 {
					t.Fatal("missing IR host call with two operands")
				}
				test.editIR(ops, pc)
				instructions := code.Functions[code.Entry].Code
				pc = slices.IndexFunc(instructions, func(op bytecode.Instruction) bool { return op.Op == bytecode.HostCall })
				if pc < 2 || instructions[pc-1].Op != bytecode.Load {
					t.Fatal("missing bytecode host call with loaded quantity")
				}
				test.editBytecode(instructions, pc)
			}
			if err := ir.Validate(program); err == nil {
				t.Fatal("IR accepted invalid reservation data")
			}
			if err := bytecode.Validate(code); err == nil {
				t.Fatal("bytecode accepted invalid reservation data")
			}
		})
	}
}
