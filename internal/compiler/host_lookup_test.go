package compiler_test

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/compiler"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/safety"
	"gosplash.dev/splash/internal/token"
	"gosplash.dev/splash/internal/vm"
)

func TestInventoryLookupUsesVerifiedSourceAndDefaultsToDenial(t *testing.T) {
	const src = `module warehouse
use std/inventory as stock
fn available(sku: Int) needs DB.read -> Int? { return stock.lookup(sku) }
@sandbox(allow: [DB.read])
fn main() needs DB.read { println(available(17) ?? -1) }
`
	verified := verify(t, analyze(t, writeSource(t, t.TempDir(), "main.splash", src)))
	limits := vm.Limits{Instructions: 100, Frames: 3}
	var output bytes.Buffer
	err := verified.RunVM(&output, limits)
	var fault *vm.Error
	if !errors.As(err, &fault) || fault.Code != "SPLASH_VM_HOST_OPERATION_DENIED" || fault.Source.Line != 3 || output.Len() != 0 {
		t.Fatalf("ungranted run produced %q, %v", output.String(), err)
	}
	if source, err := verified.EmitGo(); source != "" || err == nil || !strings.Contains(err.Error(), "Go backend does not support inventory.lookup") {
		t.Fatalf("Go emit returned %q, %v", source, err)
	}
}

func TestInventoryLookupContributesStaticEffect(t *testing.T) {
	path := writeSource(t, t.TempDir(), "main.splash", `module warehouse
use std/inventory
fn main() { println(inventory.lookup(17) ?? -1) }
`)
	program := analyze(t, path)
	verified, report, err := compiler.Verify(program)
	if verified != nil || !errors.Is(err, safety.ErrRejected) || len(report.Violations) != 1 ||
		!strings.Contains(report.Violations[0].Message, "inferred effect DB.read exceeds") ||
		!strings.Contains(report.Violations[0].Message, "inventory.lookup@1") {
		t.Fatalf("verification = %v, %+v, %v", verified, report, err)
	}
}

func TestInventoryLookupDispatchRequiresExactInvocationGrant(t *testing.T) {
	for _, test := range []struct {
		name         string
		sku          string
		grant        int64
		instructions uint64
		want         string
		code         vm.ErrorCode
		calls        int
	}{
		{"hit", "17", 17, 100, "42\n", "", 1},
		{"miss", "18", 18, 100, "-1\n", "", 1},
		{"zero stock", "19", 19, 100, "0\n", "", 1},
		{"no grant", "17", 0, 100, "", "SPLASH_VM_HOST_OPERATION_DENIED", 0},
		{"wrong resource", "17", 18, 100, "", "SPLASH_VM_HOST_OPERATION_DENIED", 0},
		{"invalid SKU", "0", 17, 100, "", "SPLASH_VM_HOST_INVALID_REQUEST", 0},
		{"dispatch budget exhausted", "17", 17, 0, "", vm.InstructionLimit, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := writeSource(t, t.TempDir(), "main.splash", `module warehouse
use std/inventory
fn main() needs DB.read { println(inventory.lookup(`+test.sku+`) ?? -1) }
`)
			verified := verify(t, analyze(t, path))
			var output bytes.Buffer
			lookup := vm.NewInventoryLookup(test.grant, map[int64]int64{17: 42, 19: 0})
			calls := 0
			access := vm.InventoryAccess{
				GrantedSKU: test.grant,
				Lookup: func(sku int64) (int64, bool, error) {
					calls++
					return lookup(sku)
				},
			}
			budget := test.instructions
			var hostSource token.Position
			if test.code == vm.InstructionLimit {
				program, err := verified.LowerVM()
				if err != nil {
					t.Fatal(err)
				}
				code, err := bytecode.Lower(program)
				if err != nil {
					t.Fatal(err)
				}
				instructions := code.Functions[code.Entry].Code
				hostPC := slices.IndexFunc(instructions, func(op bytecode.Instruction) bool { return op.Op == bytecode.HostCall })
				if hostPC <= 0 {
					t.Fatal("fixture must reach a host call after preparing its argument")
				}
				budget = uint64(hostPC)
				hostSource = instructions[hostPC].Source
			}
			err := verified.RunVMWithInventory(&output, vm.Limits{Instructions: budget, Frames: 1}, access)
			var fault *vm.Error
			if output.String() != test.want || calls != test.calls ||
				test.code == "" && err != nil ||
				test.code != "" && (!errors.As(err, &fault) || fault.Code != test.code || fault.Source.Line != 3) {
				t.Fatalf("run produced %q, %v, %d calls", output.String(), err, calls)
			}
			if test.code == vm.InstructionLimit && (fault.InstructionCount != budget || fault.Source != hostSource) {
				t.Fatalf("budget stopped at %+v, want the undispatched host call at %v", fault, hostSource)
			}
			if test.code == "" {
				access.GrantedSKU = 0
				output.Reset()
				err = verified.RunVMWithInventory(&output, vm.Limits{Instructions: 100, Frames: 1}, access)
				if !errors.As(err, &fault) || fault.Code != vm.HostOperationDenied || calls != 1 || output.Len() != 0 {
					t.Fatalf("next invocation inherited authority: %q, %v, %d calls", output.String(), err, calls)
				}
			}
		})
	}
}

func TestHostCallBudgetIsSharedAcrossFramesAndResetsPerInvocation(t *testing.T) {
	const source = `module meter
use std/inventory
fn read(sku: Int) needs DB.read -> Int {
    return inventory.lookup(sku) ?? 0
}
fn main() needs DB.read {
    println(read(17))
    println(read(17))
}
`
	program := batchContextCode(t, source)
	for _, test := range []struct {
		name     string
		cap      *uint64
		want     string
		calls    int
		wantCode vm.ErrorCode
	}{
		{"default", nil, "42\n42\n", 2, ""},
		{"zero", new(uint64), "", 0, vm.HostCallLimit},
		{"one", new(uint64(1)), "42\n", 1, vm.HostCallLimit},
		{"exact", new(uint64(2)), "42\n42\n", 2, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			runtime, err := vm.New(program, &output, vm.Limits{Instructions: 100, Frames: 2, HostCalls: test.cap})
			if err != nil {
				t.Fatal(err)
			}
			if test.cap != nil {
				*test.cap = 100
			}
			calls := 0
			access := vm.InventoryAccess{GrantedSKU: 17, Lookup: func(_ int64) (int64, bool, error) {
				calls++
				return 42, true, nil
			}}
			for range 2 {
				output.Reset()
				calls = 0
				err := runtime.RunMainWithInventory(access)
				var fault *vm.Error
				if calls != test.calls || output.String() != test.want ||
					test.wantCode == "" && err != nil ||
					test.wantCode != "" && (!errors.As(err, &fault) || fault.Code != test.wantCode ||
						fault.Source.Line != 4 || fault.FrameDepth != 2 || fault.HostOutcomeUnknown) {
					t.Fatalf("invocation = %q, %d dispatches, %v", output.String(), calls, err)
				}
			}
		})
	}
}

func TestInventoryLookupValidatesHostImportsAndOperandsInBothRepresentations(t *testing.T) {
	path := writeSource(t, t.TempDir(), "main.splash", `module warehouse
use std/inventory
fn main() needs DB.read { println(inventory.lookup(17) ?? -1) }
`)
	verified := verify(t, analyze(t, path))
	for _, test := range []struct {
		name         string
		editIR       func(*ir.HostImport, *ir.Instruction)
		editBytecode func(*ir.HostImport, *bytecode.Instruction)
	}{
		{"version", func(in *ir.HostImport, _ *ir.Instruction) { in.Contract.Version++ }, func(in *ir.HostImport, _ *bytecode.Instruction) { in.Contract.Version++ }},
		{"signature", func(in *ir.HostImport, _ *ir.Instruction) { in.Result = ir.BoolOptional }, func(in *ir.HostImport, _ *bytecode.Instruction) { in.Result = ir.BoolOptional }},
		{"index", func(_ *ir.HostImport, op *ir.Instruction) { op.Index++ }, func(_ *ir.HostImport, op *bytecode.Instruction) { op.Index++ }},
		{"encoding", func(_ *ir.HostImport, op *ir.Instruction) { op.Int = 1 }, func(_ *ir.HostImport, op *bytecode.Instruction) { op.Int = 1 }},
		{"capability", func(in *ir.HostImport, _ *ir.Instruction) { in.Capability = "DB.write" }, func(in *ir.HostImport, _ *bytecode.Instruction) { in.Capability = "DB.write" }},
		{"operand type", nil, nil},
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
			if len(program.HostImports) != 1 || len(code.HostImports) != 1 || program.HostImports[0] != code.HostImports[0] {
				t.Fatalf("host imports were not carried forward: IR=%v bytecode=%v", program.HostImports, code.HostImports)
			}
			ops := program.Functions[program.Entry].Blocks[0].Ops
			index := slices.IndexFunc(ops, func(op ir.Instruction) bool { return op.Op == ir.HostCall })
			if index < 0 {
				t.Fatal("missing IR host call")
			}
			if test.editIR == nil {
				operand := ops[index].Args[0]
				definition := slices.IndexFunc(ops[:index], func(op ir.Instruction) bool { return op.Dest == operand && op.Op == ir.Const })
				if definition < 0 {
					t.Fatal("fixture needs a constant host operand")
				}
				ops[definition].Type, ops[definition].Int = ir.Bool, 0
				if err := ir.Validate(program); err == nil || !strings.Contains(err.Error(), "invalid result or operand types") {
					t.Fatalf("IR accepted a Bool host operand: %v", err)
				}
			} else {
				test.editIR(&program.HostImports[0], &ops[index])
				if err := ir.Validate(program); err == nil {
					t.Fatal("IR validated a malformed host call")
				}
			}
			instructions := code.Functions[code.Entry].Code
			pc := slices.IndexFunc(instructions, func(op bytecode.Instruction) bool { return op.Op == bytecode.HostCall })
			if pc < 0 {
				t.Fatal("missing bytecode host call")
			}
			if test.editBytecode == nil {
				instructions[pc-1] = bytecode.Instruction{Op: bytecode.Const, Kind: ir.Bool}
			} else {
				test.editBytecode(&code.HostImports[0], &instructions[pc])
			}
			if err := bytecode.Validate(code); err == nil {
				t.Fatal("bytecode validated a malformed host call")
			}
		})
	}
}

func TestInventoryNamespaceUsesLexicalBindings(t *testing.T) {
	for _, test := range []struct{ name, imports string }{
		{"inventory then AI", "use std/inventory as ai\nuse std/ai"},
		{"AI then inventory", "use std/ai\nuse std/inventory as ai"},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := writeSource(t, t.TempDir(), "main.splash", "module warehouse\n"+test.imports+`
fn main() needs DB.read { println(ai.lookup(17) ?? -1) }
`)
			if program, diagnostics, err := compiler.Analyze(path); program != nil || err == nil ||
				len(diagnostics) == 0 || !strings.Contains(diagnostics[0].Message, "ambiguous") {
				t.Fatalf("analysis accepted colliding adapters: %v, %v, %v", program, diagnostics, err)
			}
		})
	}

	dir := t.TempDir()
	writeSource(t, dir, "inventory.splash", "module inventory\nfn lookup(sku: Int) -> Int { return sku + 25 }\n")
	path := writeSource(t, dir, "main.splash", `module warehouse
use inventory
use std/inventory as stock
fn main() { println(inventory.lookup(17)) }
`)
	verified := verify(t, analyze(t, path))
	var output bytes.Buffer
	if err := verified.RunVM(&output, vm.Limits{Instructions: 100, Frames: 2}); err != nil || output.String() != "42\n" {
		t.Fatalf("ordinary module lookup produced %q, %v", output.String(), err)
	}
	if _, err := verified.EmitGo(); err != nil {
		t.Fatalf("Go rejected an ordinary lookup with an unused host import: %v", err)
	}
}

func TestInventoryLookupRejectsInvalidResponse(t *testing.T) {
	path := writeSource(t, t.TempDir(), "main.splash", `module warehouse
use std/inventory
fn main() needs DB.read { println(inventory.lookup(17) ?? -1) }
`)
	verified := verify(t, analyze(t, path))
	for _, test := range []struct {
		name   string
		lookup vm.InventoryLookup
		code   vm.ErrorCode
	}{
		{"no adapter", nil, vm.HostUnavailable},
		{"adapter failure", func(int64) (int64, bool, error) { return 0, false, errors.New("example private detail") }, vm.HostUnavailable},
		{"negative quantity", func(int64) (int64, bool, error) { return -1, true, nil }, vm.HostInvalidResponse},
		{"nonzero miss", func(int64) (int64, bool, error) { return 1, false, nil }, vm.HostInvalidResponse},
	} {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			var fault *vm.Error
			err := verified.RunVMWithInventory(&output, vm.Limits{Instructions: 100, Frames: 1}, vm.InventoryAccess{
				Lookup: test.lookup, GrantedSKU: 17,
			})
			if !errors.As(err, &fault) || fault.Code != test.code || output.Len() != 0 || strings.Contains(fault.Detail, "private detail") {
				t.Fatalf("run returned %q, %v", output.String(), err)
			}
		})
	}
}

func TestInventoryLookupRequiresStaticSandboxPermission(t *testing.T) {
	path := writeSource(t, t.TempDir(), "main.splash", `module warehouse
use std/inventory
@sandbox(deny: [DB.read])
fn main() needs DB.read { println(inventory.lookup(17) ?? -1) }
`)
	verified, report, err := compiler.Verify(analyze(t, path))
	if verified != nil || !errors.Is(err, safety.ErrRejected) || len(report.Violations) != 1 ||
		report.Violations[0].PolicyRuleID != "sandbox.denied_effect" {
		t.Fatalf("verification = %v, %+v, %v", verified, report, err)
	}
}

func TestInventoryLookupCapturesImportAndAdapterSnapshots(t *testing.T) {
	path := writeSource(t, t.TempDir(), "main.splash", `module warehouse
use std/inventory
fn main() needs DB.read {
    println((inventory.lookup(17) ?? 0) + (inventory.lookup(17) ?? 0))
}
`)
	verified := verify(t, analyze(t, path))
	program, err := verified.LowerVM()
	if err != nil {
		t.Fatal(err)
	}
	code, err := bytecode.Lower(program)
	if err != nil {
		t.Fatal(err)
	}
	if len(code.HostImports) != 1 {
		t.Fatalf("two calls to the same contract produced %d imports", len(code.HostImports))
	}
	program.HostImports[0].Contract.Version++
	var output bytes.Buffer
	runtime, err := vm.New(code, &output, vm.Limits{Instructions: 100, Frames: 1})
	if err != nil {
		t.Fatalf("lowered import changed with IR: %v", err)
	}
	code.HostImports[0].Contract.Version++
	if _, err := vm.New(code, &output, vm.Limits{}); err == nil {
		t.Fatal("runtime accepted an unregistered contract version")
	}

	stock := map[int64]int64{17: 21}
	lookup := vm.NewInventoryLookup(17, stock)
	stock[17] = 99
	calls := 0
	access := vm.InventoryAccess{GrantedSKU: 17, Lookup: func(sku int64) (int64, bool, error) {
		calls++
		return lookup(sku)
	}}
	if err := runtime.RunMainWithInventory(access); err != nil || output.String() != "42\n" || calls != 2 {
		t.Fatalf("snapshot invocation produced %q, %v, %d calls", output.String(), err, calls)
	}
	output.Reset()
	var fault *vm.Error
	if err := runtime.RunMain(); !errors.As(err, &fault) || fault.Code != vm.HostOperationDenied || output.Len() != 0 || calls != 2 {
		t.Fatalf("default invocation reused access: %q, %v, %d calls", output.String(), err, calls)
	}
}

func TestInventoryLookupRejectsMalformedSourceCalls(t *testing.T) {
	for _, test := range []struct{ name, expression, diagnostic string }{
		{"wrong type", "inventory.lookup(true)", "inventory.lookup requires Int, got Bool"},
		{"wrong arity", "inventory.lookup()", "requires one Int argument"},
		{"explicit type arguments", "inventory.lookup<Int>(17)", "with no type arguments"},
		{"optional member", "inventory?.lookup(17)", "requires one Int argument"},
		{"unknown operation", "inventory.restock(17)", `inventory has no operation "restock"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := writeSource(t, t.TempDir(), "main.splash", `module warehouse
use std/inventory
fn main() needs DB.read { `+test.expression+` }
`)
			if program, diagnostics, err := compiler.Analyze(path); program != nil || err == nil || len(diagnostics) != 1 ||
				!strings.Contains(diagnostics[0].Message, test.diagnostic) {
				t.Fatalf("analysis = %v, %v, %v", program, diagnostics, err)
			}
		})
	}
}

func TestInventoryNamespaceCannotBeUsedAsValue(t *testing.T) {
	for _, test := range []struct{ name, body string }{
		{"binding", "let adapter = inventory"},
		{"alias", "println(stock)"},
		{"opaque match subject", "match inventory { _ => 0 }"},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := writeSource(t, t.TempDir(), "main.splash", `module warehouse
use std/inventory
use std/inventory as stock
fn main() { `+test.body+` }
`)
			if program, diagnostics, err := compiler.Analyze(path); program != nil || err == nil || len(diagnostics) != 1 ||
				!strings.Contains(diagnostics[0].Message, "inventory namespace is not a value") {
				t.Fatalf("analysis = %v, %v, %v", program, diagnostics, err)
			}
		})
	}
}

func TestInventoryNamespaceCannotBeUsedAsType(t *testing.T) {
	for _, spelling := range []string{"stock", "stock.lookup"} {
		t.Run(spelling, func(t *testing.T) {
			path := writeSource(t, t.TempDir(), "main.splash", `module warehouse
use std/inventory as stock
fn handle(value: `+spelling+`) {}
fn main() {}
`)
			program, diagnostics, err := compiler.Analyze(path)
			if program != nil || err == nil || len(diagnostics) != 1 ||
				string(diagnostics[0].Code) != "INVALID_HOST_EXPRESSION" ||
				!strings.Contains(diagnostics[0].Message, "inventory namespace is not a type") {
				t.Fatalf("analysis = %v, %v, %v", program, diagnostics, err)
			}
		})
	}
}

func TestInventoryAliasCannotCollideWithAIError(t *testing.T) {
	for _, imports := range []string{
		"use std/inventory as AIError\nuse std/ai",
		"use std/ai\nuse std/inventory as AIError",
	} {
		path := writeSource(t, t.TempDir(), "main.splash", "module warehouse\n"+imports+"\nfn main() {}\n")
		if program, diagnostics, err := compiler.Analyze(path); program != nil || err == nil || len(diagnostics) != 1 ||
			!strings.Contains(diagnostics[0].Message, `ambiguous imported name "AIError"`) {
			t.Fatalf("analysis = %v, %v, %v", program, diagnostics, err)
		}
	}
}

func TestLegacyAINamespaceStillOverridesOrdinaryImportAmbiguity(t *testing.T) {
	dir := t.TempDir()
	writeSource(t, dir, "one.splash", "module one\nfn first() {}\n")
	writeSource(t, dir, "two.splash", "module two\nfn second() {}\n")
	path := writeSource(t, dir, "main.splash", `module warehouse
use one as ai
use two as ai
use std/ai
fn report() needs AI { println(ai.prompt<Int>("catalog")) }
fn main() {}
`)
	verify(t, analyze(t, path))
}

func TestInventoryReadAdmissionUsesCanonicalEffectSet(t *testing.T) {
	path := writeSource(t, t.TempDir(), "main.splash", `module warehouse
use std/inventory
fn main() needs DB.read, DB.read { println(inventory.lookup(17) ?? 0) }
`)
	if _, err := verify(t, analyze(t, path)).LowerVM(); err != nil {
		t.Fatal(err)
	}
}
