package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestVMTryWarehouseLookup(t *testing.T) {
	dir := t.TempDir()
	writeSplashFile(t, dir, "inventory.splash", `module inventory
expose Stock, UnknownSku, lookup
type Stock { available: Int unit_cents: Int }
type UnknownSku { requested: Int }
fn lookup(sku: Int) -> Result<Stock, UnknownSku> {
    println("lookup")
    if sku == 17 {
        return Result.Ok(Stock { available: 5, unit_cents: 125 })
    }
    return Result.Err(UnknownSku { requested: sku })
}
`)
	binary := buildSplashCLI(t)
	for _, test := range []struct{ name, entry, slots, output, fault string }{
		{"success", "show_quote(quote(17))", "7", "lookup\npricing\n375\n", ""},
		{"shared failure", "show_stock(recheck(99))", "4", "lookup\n-99\n", ""},
		{"shared failure budget", "show_stock(recheck(99))", "3", "lookup\n", "SPLASH_VM_AGGREGATE_SLOT_LIMIT"},
		{"retagged failure", "show_quote(quote(99))", "6", "lookup\n-99\n", ""},
		{"retagged failure budget", "show_quote(quote(99))", "5", "lookup\n", "SPLASH_VM_AGGREGATE_SLOT_LIMIT: aggregate construction needs 2 slots with 1 remaining"},
	} {
		t.Run(test.name, func(t *testing.T) {
			entry := writeSplashFile(t, dir, "main.splash", `module app
use inventory as stock
fn recheck(sku: Int) -> Result<stock.Stock, stock.UnknownSku> {
    let item = try stock.lookup(sku)
    println("recheck")
    return Result.Ok(item)
}
fn quote(sku: Int) -> Result<Int, stock.UnknownSku> {
    let item = try stock.lookup(sku)
    println("pricing")
    return Result.Ok(item.unit_cents * 3)
}
fn show_stock(r: Result<stock.Stock, stock.UnknownSku>) {
    println(match r { Result.Ok(s) => s.available, Result.Err(e) => -e.requested })
}
fn show_quote(r: Result<Int, stock.UnknownSku>) {
    println(match r { Result.Ok(cents) => cents, Result.Err(e) => -e.requested })
}
fn main() { `+test.entry+` }
`)
			cmd := exec.Command(binary, "run", entry, "--backend", "vm", "--max-aggregate-slots", test.slots)
			cmd.Env = append(os.Environ(), "PATH="+t.TempDir())
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			if stdout.String() != test.output || test.fault == "" && (err != nil || stderr.Len() != 0) ||
				test.fault != "" && (err == nil || !strings.Contains(stderr.String(), test.fault)) {
				t.Fatalf("run returned %v, stdout %q, stderr %q, want %q and %q", err, &stdout, &stderr, test.output, test.fault)
			}
		})
	}
}

func TestVMTryPrefixAndArgumentOrder(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", `module app
fn noted(n: Int) -> Int { println(n) return n }
fn lookup(ok: Bool) -> Result<Int, Int> {
    println(2)
    if ok { return Result.Ok(4) }
    return Result.Err(5)
}
fn combine(a: Int, b: Int, c: Int) -> Int { return a + b + c }
fn compute(ok: Bool) -> Result<Int, Int> {
    return Result.Ok(combine(noted(1), try lookup(ok) * 2, noted(3)))
}
fn discard() -> Result<Int, Int> {
    try lookup(false)
    println(44)
    return Result.Ok(1)
}
fn show(r: Result<Int, Int>) {
    println(match r { Result.Ok(v) => v, Result.Err(e) => -e })
}
fn main() { show(compute(true)) show(compute(false)) show(discard()) }
`)
	cmd := exec.Command(buildSplashCLI(t), "run", entry, "--backend", "vm")
	cmd.Env = append(os.Environ(), "PATH="+t.TempDir())
	if output, err := cmd.CombinedOutput(); err != nil || string(output) != "1\n2\n3\n12\n1\n2\n-5\n2\n-5\n" {
		t.Fatalf("run returned %v and %q, want left-to-right evaluation stopping at Err", err, output)
	}
}

func TestVMTryDoesNotCatchArithmeticFault(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", `module app
fn read() -> Result<Int, String> { return Result.Ok(1 / 0) }
fn relay() -> Result<Bool, String> {
    let value = try read()
    return Result.Ok(value > 0)
}
fn main() { println(match relay() { Result.Ok(ok) => 0, Result.Err(_) => 99 }) }
`)
	cmd := exec.Command(buildSplashCLI(t), "run", entry, "--backend", "vm")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err == nil || stdout.Len() != 0 || !strings.Contains(stderr.String(), "SPLASH_RUNTIME_DIVISION_BY_ZERO") {
		t.Fatalf("run returned %v, stdout %q, stderr %q, want the arithmetic fault", err, &stdout, &stderr)
	}
}

func TestTryRejectsIllTypedOperandsAndScopes(t *testing.T) {
	for _, test := range []struct{ name, source, want string }{
		{"plain operand", "fn bad() -> Result<Int, String> { let value = try 1 return Result.Ok(value) }", "try requires a supported Result operand"},
		{"plain caller", "fn bad(value: Result<Int, String>) -> Int { return try value }", "try requires a function returning a supported Result"},
		{"wrong error kind", "fn bad(value: Result<Int, String>) -> Result<Bool, Int> { let n = try value return Result.Ok(n > 0) }", "try requires the same error payload type"},
		{"wrong nominal error", "type Missing { id: Int } fn bad(value: Result<Int, Missing>) -> Result<Bool, stock.Missing> { let n = try value return Result.Ok(n > 0) }", "try requires the same error payload type"},
		{"erased operand", "type Missing { id: Int } fn bad(value: Result<Int, Missing<Int>>) -> Result<Bool, Missing> { let n = try value return Result.Ok(n > 0) }", "try requires a supported Result operand"},
		{"erased caller", "type Missing { id: Int } fn bad(value: Result<Int, Missing>) -> Result<Bool, Missing<Int>> { let n = try value return Result.Ok(n > 0) }", "try requires a function returning a supported Result"},
		{"parameter default", "fn bad(value: Int = 1 + try stock.read()) -> Result<Int, String> { return Result.Ok(value) }", "try is only allowed in function body expressions"},
		{"field default", "type Record { value: Int = try stock.read() }", "try is only allowed in function body expressions"},
		{"match pattern", "fn bad(r: Result<Int, String>) -> Result<Int, String> { let n = match r { try r => 4, _ => 0 } return Result.Ok(n) }", "try is only allowed in function body expressions"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			writeSplashFile(t, dir, "inventory.splash", "module inventory\nexpose Missing, read\ntype Missing { id: Int }\nfn read() -> Result<Int, String> { return Result.Ok(1) }")
			entry := writeSplashFile(t, dir, "main.splash", "module app\nuse inventory as stock\n"+test.source+"\nfn main() {}")
			_, diagnostics, err := captureEffectCommand(t, func() error { return runCheck(entry) })
			if err == nil || !strings.Contains(diagnostics, test.want) {
				t.Fatalf("check returned %v and %q, want %q", err, diagnostics, test.want)
			}
		})
	}
}

func TestTryJSONDiagnosticHasTypePhase(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", `module app
fn bad() -> Result<Int, String> { let n = try 1 return Result.Ok(0) }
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
	if len(report.Diagnostics) != 1 || report.Diagnostics[0].Code != "INVALID_RESULT_EXPRESSION" ||
		report.Diagnostics[0].Phase != "type" {
		t.Fatalf("got diagnostics %+v, want one INVALID_RESULT_EXPRESSION type error", report.Diagnostics)
	}
}

func TestTryRetainsResolvedPolicyEvidence(t *testing.T) {
	for _, test := range []struct{ name, declarations, want string }{
		{"redline", "redline fn lookup() -> Result<Int, String> { return Result.Ok(42) }", "choose → lookup"},
		{"modeled operation", `use std/ai
fn lookup() needs AI -> Result<Int, String> {
    let value = ai.prompt<Int>("typed lookup")
    return Result.Ok(value)
}`, "choose -> lookup -> std/ai.prompt"},
	} {
		t.Run(test.name, func(t *testing.T) {
			entry := writeSplashFile(t, t.TempDir(), "main.splash", "module app\n"+test.declarations+`
agent fn choose() -> Result<Int, String> {
    let value = try lookup()
    return Result.Ok(value)
}
fn main() {}
`)
			_, diagnostics, err := captureEffectCommand(t, func() error { return runCheck(entry) })
			if err == nil || !strings.Contains(diagnostics, test.want) {
				t.Fatalf("check returned %v and %q, want %q", err, diagnostics, test.want)
			}
		})
	}
}

func TestGoArtifactRejectsRenderedTry(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", `module app
type Result {}
fn relay(value: Result<Int, String>) -> Result<Int, String> {
    let number = try value
    println(number)
    return value
}
fn main() { println(42) }
`)
	out, err := captureStdout(t, func() error { return runEmit(entry) })
	if err == nil || out != "" || !strings.Contains(err.Error(), "Go backend does not support Result propagation") {
		t.Fatalf("Go emit returned %q, %v, want unsupported Result propagation", out, err)
	}
}
