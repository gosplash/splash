package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/vm"
)

func TestVMResultWarehouseLookup(t *testing.T) {
	dir := t.TempDir()
	writeSplashFile(t, dir, "inventory.splash", `module inventory
expose Stock, UnknownSku, lookup
type Stock { available: Int unit_cents: Int }
type UnknownSku { requested: Int }
fn lookup(sku: Int) -> Result<Stock, UnknownSku> {
    if sku == 17 {
        return Result.Ok(Stock { available: 5, unit_cents: 125 })
    }
    return Result.Err(UnknownSku { requested: sku })
}
`)
	entry := writeSplashFile(t, dir, "main.splash", `module app
use inventory as stock
fn relay(sku: Int) -> Result<stock.Stock, stock.UnknownSku> {
    let result = stock.lookup(sku)
    return result
}
fn quote(result: Result<stock.Stock, stock.UnknownSku>, units: Int) -> Int {
    let missing = 0
    return match result {
        Result.Ok(item) => item.unit_cents * units + missing,
        Result.Err(missing) => -missing.requested
    }
}
fn main() {
    println(quote(relay(17), 3))
    println(quote(relay(99), 3))
}
`)
	binary := buildSplashCLI(t)
	for _, test := range []struct{ slots, stdout, errorText string }{
		{"9", "375\n-99\n", ""},
		{"8", "375\n", "SPLASH_VM_AGGREGATE_SLOT_LIMIT: aggregate construction needs 2 slots with 1 remaining"},
	} {
		t.Run(test.slots, func(t *testing.T) {
			cmd := exec.Command(binary, "run", entry, "--backend", "vm", "--max-aggregate-slots", test.slots)
			cmd.Env = append(os.Environ(), "PATH="+t.TempDir())
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			if stdout.String() != test.stdout || test.errorText == "" && (err != nil || stderr.Len() != 0) ||
				test.errorText != "" && (err == nil || !strings.Contains(stderr.String(), test.errorText)) {
				t.Fatalf("run returned %v, stdout %q, stderr %q", err, &stdout, &stderr)
			}
		})
	}
}

func TestVMResultDoesNotCatchArithmeticFault(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", `module app
fn lookup() -> Result<Int, Int> { return Result.Ok(1 / 0) }
fn main() {
    println(match lookup() { Result.Err(_) => 99, Result.Ok(value) => value })
}
`)
	cmd := exec.Command(buildSplashCLI(t), "run", entry, "--backend", "vm")
	cmd.Env = append(os.Environ(), "PATH="+t.TempDir())
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err == nil || stdout.Len() != 0 || !strings.Contains(stderr.String(), "SPLASH_RUNTIME_DIVISION_BY_ZERO") {
		t.Fatalf("run returned %v, stdout %q, stderr %q, want unhandled arithmetic fault", err, &stdout, &stderr)
	}
}

func TestVMResultDistinguishesEqualPayloadKinds(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", `module app
fn outcome(success: Bool) -> Result<Int, Int> {
    if success { return Result.Ok(42) }
    return Result.Err(42)
}
fn show(success: Bool) -> Int {
    return match outcome(success) { Result.Err(value) => -value, Result.Ok(value) => value }
}
fn main() { println(show(true)) println(show(false)) }
`)
	cmd := exec.Command(buildSplashCLI(t), "run", entry, "--backend", "vm", "--max-aggregate-slots", "4")
	cmd.Env = append(os.Environ(), "PATH="+t.TempDir())
	if output, err := cmd.CombinedOutput(); err != nil || string(output) != "42\n-42\n" {
		t.Fatalf("run returned %v and %q, want distinct variant tags", err, output)
	}
}

func TestVMResultValidatesBothNominalPayloads(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", `module app
type Stock { number: Int }
type Missing { number: Int }
fn found() -> Result<Stock, Missing> { return Result.Ok(Stock { number: 42 }) }
fn not_found() -> Result<Stock, Missing> { return Result.Err(Missing { number: 7 }) }
fn consume(value: Result<Stock, Missing>) -> Int {
    return match value { Result.Ok(v) => v.number, Result.Err(v) => -v.number }
}
fn reversed(value: Result<Missing, Stock>) -> Int {
    return match value { Result.Ok(v) => v.number, Result.Err(v) => -v.number }
}
fn main() {}
`)
	analyzed, err := analyzeProgram(entry)
	if err != nil {
		t.Fatal(err)
	}
	program, err := requireVerified(t, analyzed).LowerVM()
	if err != nil {
		t.Fatal(err)
	}
	code, err := bytecode.Lower(program)
	if err != nil {
		t.Fatal(err)
	}
	for fn, name := range []string{"Ok", "Err"} {
		t.Run(name, func(t *testing.T) {
			ops := program.Functions[fn].Blocks[0].Ops
			irIndex := slices.IndexFunc(ops, func(op ir.Instruction) bool { return op.Op == ir.MakeEnum })
			if irIndex < 0 {
				t.Fatal("missing IR result construction")
			}
			ops[irIndex].Index = 1 - ops[irIndex].Index
			if err := ir.Validate(program); err == nil || !strings.Contains(err.Error(), "invalid result or operand types") {
				t.Fatalf("IR validation returned %v, want mismatched nominal payload", err)
			}
			ops[irIndex].Index = 1 - ops[irIndex].Index

			instructions := code.Functions[fn].Code
			bytecodeIndex := slices.IndexFunc(instructions, func(op bytecode.Instruction) bool { return op.Op == bytecode.MakeEnum })
			if bytecodeIndex < 0 {
				t.Fatal("missing bytecode result construction")
			}
			instructions[bytecodeIndex].Index = 1 - instructions[bytecodeIndex].Index
			if err := bytecode.Validate(code); err == nil || !strings.Contains(err.Error(), "incorrect operand types") {
				t.Fatalf("bytecode validation returned %v, want mismatched nominal payload", err)
			}
			instructions[bytecodeIndex].Index = 1 - instructions[bytecodeIndex].Index
		})
	}

	limits := vm.Limits{Instructions: 100, Frames: 1}
	runtime, err := vm.New(code, io.Discard, limits)
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := vm.New(code, io.Discard, limits)
	if err != nil {
		t.Fatal(err)
	}
	for fn, want := range []int64{42, -7} {
		value, err := runtime.Invoke(fn, nil)
		if err != nil {
			t.Fatal(err)
		}
		got, err := runtime.Invoke(2, []vm.Value{value})
		if err != nil || got.Kind != ir.Int || got.Int != want {
			t.Fatalf("consume returned %v, %v, want %d", got, err, want)
		}
		for _, target := range []struct {
			runtime *vm.Runtime
			index   int
		}{{runtime, 3}, {foreign, 2}} {
			_, err := target.runtime.Invoke(target.index, []vm.Value{value})
			var failure *vm.Error
			if !errors.As(err, &failure) || failure.Code != vm.InvalidInvocation {
				t.Fatalf("Invoke returned %v, want invalid invocation", err)
			}
		}
	}
}

func TestResultChecksConstructorsCallsAndPatterns(t *testing.T) {
	for _, test := range []struct{ name, body, diagnostic string }{
		{"payload", "fn bad() -> Result<Int, String> { return Result.Ok(true) }", "requires the exact declared payload type Int, got Bool"},
		{"bare return", "fn bad() -> Result<Int, String> { return }", "must return Result<Int, String>"},
		{"erased payload through plain local", "fn bad(value: Item<Bool>) -> Result<Item, String> { let local: Item = value return Result.Ok(local) }", "requires the exact declared payload type Item"},
		{"erased payload through optional local", "fn bad(value: Item<Bool>, fallback: Item) -> Result<Item, String> { let local: Item? = value return Result.Ok(local ?? fallback) }", "requires the exact declared payload type Item"},
		{"no payload", "fn bad() -> Result<Int, String> { return Result.Err() }", "requires exactly one payload argument"},
		{"wrong nominal payload", "fn bad() -> Result<Item, String> { return Result.Ok(other.Item { units: 1 }) }", "requires the exact declared payload type Item"},
		{"wrong result argument", "fn take(value: Result<Int, String>) {} fn bad(value: Result<String, Int>) { take(value) }", "cannot pass Result<String, Int> as argument 1 of type Result<Int, String>"},
		{"wrong result return", "fn bad(value: Result<String, Int>) -> Result<Int, String> { return value }", "cannot return Result<String, Int>"},
		{"wrong result local", "fn bad(value: Result<String, Int>) { let item: Result<Int, String> = value }", "cannot assign Result<String, Int>"},
		{"erased result local", "fn bad(value: Result<Item<Int>, String>) { let item: Result<Item, String> = value }", "cannot assign Result<Item, String>"},
		{"erased primitive payload argument", "fn take(value: Result<Int, String>) {} fn bad(value: Result<Int<Bool>, String>) { take(value) }", "cannot pass Result<Int, String>"},
		{"erased result match arm", "enum Choice { First Second } fn bad(choice: Choice, plain: Result<Item, String>, erased: Result<Item<Int>, String>) -> Result<Item, String> { return match choice { Choice.First => plain, Choice.Second => erased } }", "cannot return Result<Item, String>"},
		{"erased result first match arm", "enum Choice { First Second } fn bad(choice: Choice, plain: Result<Item, String>, erased: Result<Item<Int>, String>) -> Result<Item, String> { return match choice { Choice.First => erased, Choice.Second => plain } }", "cannot return Result<Item, String>"},
		{"missing arm", "fn bad(value: Result<Int, String>) { match value { Result.Ok(x) => x } }", "nonexhaustive match, missing Result.Err"},
		{"duplicate arm", "fn bad(value: Result<Int, String>) { match value { Result.Ok(x) => x, Result.Ok(y) => y, Result.Err(_) => 0 } }", "duplicate match pattern"},
		{"missing binding", "fn bad(value: Result<Int, String>) { match value { Result.Ok => 1, Result.Err(_) => 0 } }", "pattern requires one binding"},
		{"binder scope", "fn bad(value: Result<Int, String>) { match value { Result.Ok(x) => x, Result.Err(_) => x } }", "undefined: x"},
		{"different arm types", "fn bad(value: Result<Int, String>) { match value { Result.Ok(x) => x, Result.Err(e) => e } }", "as match arm result of type Int"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			writeSplashFile(t, dir, "other.splash", "module other\ntype Item { units: Int }")
			entry := writeSplashFile(t, dir, "main.splash", "module app\nuse other as other\ntype Item { units: Int }\n"+test.body+"\nfn main() {}")
			_, diagnostics, err := captureEffectCommand(t, func() error { return runCheck(entry) })
			if err == nil || !strings.Contains(diagnostics, test.diagnostic) {
				t.Fatalf("check returned %v and %q, want %q", err, diagnostics, test.diagnostic)
			}
		})
	}
}

func TestResultJSONDiagnosticHasTypePhase(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", `module app
fn outcome() -> Result<Int, String> { return Result.Ok() }
fn main() {}
`)
	var output bytes.Buffer
	if verified, err := runCheckJSON(entry, &output); err != nil || verified {
		t.Fatalf("check --json returned verified=%v, error=%v", verified, err)
	}
	var report checkReport
	if err := json.Unmarshal(output.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Diagnostics) != 1 {
		t.Fatalf("got diagnostics %+v, want one Result diagnostic", report.Diagnostics)
	}
	got := report.Diagnostics[0]
	if got.Code != "INVALID_RESULT_EXPRESSION" || got.Phase != "type" {
		t.Fatalf("got code %q and phase %q, want INVALID_RESULT_EXPRESSION and type", got.Code, got.Phase)
	}
}

func TestResultMatchRetainsKnownCalls(t *testing.T) {
	for _, arms := range []string{
		"Result.Ok(n) => n, Result.Err(n) => forbidden(n)",
		"Result.Err(n) => forbidden(n), _ => 0",
	} {
		t.Run(arms, func(t *testing.T) {
			entry := writeSplashFile(t, t.TempDir(), "main.splash", "module app\n"+
				"redline fn forbidden(n: Int) -> Int { return n }\n"+
				"agent fn choose() -> Int { let value = outcome() return match value { "+arms+" } }\n"+
				"fn outcome() -> Result<Int, Int> { return Result.Ok(42) }\nfn main() {}")
			_, diagnostics, err := captureEffectCommand(t, func() error { return runCheck(entry) })
			if err == nil || !strings.Contains(diagnostics, "choose → forbidden") {
				t.Fatalf("check returned %v and %q, want known redline path", err, diagnostics)
			}
		})
	}
}

func TestResultClassificationIncludesBothPayloadTypes(t *testing.T) {
	for _, test := range []struct{ name, pair, constructor string }{
		{"success classification", "Result<Secret, String>", `Result.Err("missing")`},
		{"failure classification", "Result<String, Secret>", `Result.Ok("found")`},
	} {
		t.Run(test.name, func(t *testing.T) {
			entry := writeSplashFile(t, t.TempDir(), "main.splash", "module app\n"+
				"type Secret { @sensitive value: String }\n"+
				"fn produce() -> "+test.pair+" { return "+test.constructor+" }\n"+
				"fn main() { println(produce()) }")
			_, diagnostics, err := captureEffectCommand(t, func() error { return runCheck(entry) })
			if err == nil || !strings.Contains(diagnostics, "cannot pass sensitive type "+test.pair+" to println") {
				t.Fatalf("check returned %v and %q, want sensitive payload diagnostic", err, diagnostics)
			}
		})
	}
}

func TestGoArtifactRejectsRenderedResultConstructor(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", `module app
fn outcome() -> Result<Int, String> { return Result.Ok(42) }
fn main() { println(42) }
`)
	out, err := captureStdout(t, func() error { return runEmit(entry) })
	if err == nil || out != "" || !strings.Contains(err.Error(), "Go backend does not support Result constructors") {
		t.Fatalf("Go emit returned %q, %v, want unsupported Result constructor", out, err)
	}
}

func TestGoArtifactPreservesLegacyResultTypeAndMatch(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", `module app
type Result { number: Int }
fn relay(value: Result<Int, String>) -> Result<Int, String> { return value }
fn dormant(value: Result<Int, String>) {
    match value { Result.Ok(n) => n, Result.Err(_) => 0 }
}
fn main() { println(42) }
`)
	program, err := analyzeProgram(entry)
	if err != nil {
		t.Fatal(err)
	}
	if output := runVM003GeneratedGo(t, requireVerified(t, program)); output != "42\n" {
		t.Fatalf("native Go returned %q, want 42", output)
	}
}

func TestGoArtifactPreservesOpaqueResultLiteralMatch(t *testing.T) {
	dir := t.TempDir()
	writeSplashFile(t, dir, "legacy.splash", `module legacy
expose keep
type Result { number: Int }
fn keep() -> Int { return 42 }
`)
	entry := writeSplashFile(t, dir, "main.splash", `module app
use legacy as old
fn dormant(value: Result<Int, String>) {
    println(match value { Result.Ok(42) => 42, Result.Err(_) => 0 })
}
fn main() { println(old.keep()) }
`)
	program, err := analyzeProgram(entry)
	if err != nil {
		t.Fatal(err)
	}
	verified := requireVerified(t, program)
	if output := runVM003GeneratedGo(t, verified); output != "42\n" {
		t.Fatalf("native Go returned %q, want 42", output)
	}
	if _, report := makeCheckReport(entry); report.EffectCoverage == nil || report.EffectCoverage.Status != "incomplete" {
		t.Fatalf("check report did not retain incomplete literal match coverage: %+v", report)
	}
	if _, err := verified.LowerVM(); err == nil || !strings.Contains(err.Error(), "VM requires a checked exhaustive variant match") {
		t.Fatalf("VM lowering returned %v, want unsupported literal match", err)
	}
}

func TestGoArtifactPreservesResultImportAliasAndOrdinaryNames(t *testing.T) {
	dir := t.TempDir()
	writeSplashFile(t, dir, "warehouse.splash", `module warehouse
expose Ok, Err
type Result {}
fn Ok(value: Result<Int, String>) -> Result<Int, String> { return value }
fn Err(value: Int) -> Int { return value }
`)
	entry := writeSplashFile(t, dir, "main.splash", `module app
use warehouse as Result
fn Ok(value: Int) -> Int { return Result.Err(value) }
fn relay(value: Result<Int, String>) -> Result<Int, String> { return Result.Ok(value) }
fn main() { println(Ok(42)) }
`)
	program, err := analyzeProgram(entry)
	if err != nil {
		t.Fatal(err)
	}
	if output := runVM003GeneratedGo(t, requireVerified(t, program)); output != "42\n" {
		t.Fatalf("native Go returned %q, want 42", output)
	}
}
