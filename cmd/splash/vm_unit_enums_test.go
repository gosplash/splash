package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gosplash.dev/splash/internal/compiler"
	"gosplash.dev/splash/internal/safety"
	"gosplash.dev/splash/internal/vm"
)

func TestVMUnitEnumsMatchOneArmAndEvaluateSubjectOnce(t *testing.T) {
	dir := t.TempDir()
	writeSplashFile(t, dir, "inventory.splash", "module inventory\nexpose Status\nenum Status { Packed Held }\n")
	entry := writeSplashFile(t, dir, "main.splash", `module app
use inventory as stock
enum Local { Ready Paused }
type Order { state: stock.Status cents: Int }
fn observe(state: stock.Status) -> stock.Status {
    println("subject")
    return state
}
fn fault() -> Int { return 1 / 0 }
fn cents(order: Order) -> Int {
    return match observe(order.state) {
        stock.Status.Held => fault(),
        stock.Status.Packed => order.cents
    }
}
fn main() {
    println(match Local.Ready { Local.Paused => fault(), Local.Ready => 13 })
    println(match Local.Paused { Local.Paused => 7, Local.Ready => fault() })
    let shipment = Order { cents: 21, state: stock.Status.Packed }
    println(cents(shipment))
}
`)
	command := exec.Command(buildSplashCLI(t), "run", entry, "--backend", "vm", "--max-aggregate-slots", "3")
	command.Env = append(os.Environ(), "PATH="+t.TempDir())
	output, err := command.CombinedOutput()
	if want := "13\n7\nsubject\n21\n"; err != nil || string(output) != want {
		t.Fatalf("VM returned %q, %v, want %q", output, err, want)
	}
}

func TestUnitEnumMatchContributesUnselectedArmToVerification(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", `module app
enum Status { Ready Held }
redline fn administrative() -> Int { return 1 }
agent fn decision() -> Int {
    return match Status.Ready {
        Status.Ready => 0,
        Status.Held => administrative()
    }
}
fn main() {}
`)
	out, diag, err := captureEffectCommand(t, func() error { return runCheck(entry) })
	if !errors.Is(err, safety.ErrRejected) || out != "" || !strings.Contains(diag, "decision → administrative") {
		t.Fatalf("check returned %v, stdout %q and stderr %q, want resolved redline path from the unselected arm", err, out, diag)
	}
}

func TestGoArtifactRejectsUnitEnumMatchBeforeOutput(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", `module app
enum Status { Ready Held }
fn main() { println(match (Status.Ready) { Status.Ready => 2, Status.Held => 3 }) }
`)
	binary := buildSplashCLI(t)
	artifact := filepath.Join(t.TempDir(), "existing")
	if err := os.WriteFile(artifact, []byte("original artifact"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"emit", entry}, {"emit", entry, "--json", "--executable"}, {"build", entry, "-o", artifact}} {
		command := exec.Command(binary, args...)
		command.Env = append(os.Environ(), "PATH="+t.TempDir())
		var stdout, stderr bytes.Buffer
		command.Stdout, command.Stderr = &stdout, &stderr
		err := command.Run()
		if err == nil || stdout.Len() != 0 || !strings.Contains(stderr.String(), "Go backend does not support match expressions") {
			t.Fatalf("Go %s returned %v, stdout %q and stderr %q, want unsupported match", args[0], err, &stdout, &stderr)
		}
	}
	contents, err := os.ReadFile(artifact)
	if err != nil || string(contents) != "original artifact" {
		t.Fatalf("written artifact = %q, %v, want original bytes", contents, err)
	}
}

func TestUnitEnumMatchRetainsInferredEffectsFromEveryArm(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", `module app
use std/ai
enum Status { Ready Held }
agent fn decision() -> Int {
    return match Status.Ready {
        Status.Ready => 0,
        Status.Held => ai.prompt<Int>("unselected")
    }
}
fn main() {}
`)
	out, diag, err := captureEffectCommand(t, func() error { return runCheck(entry) })
	if !errors.Is(err, safety.ErrRejected) || out != "" || !strings.Contains(diag, "decision -> std/ai.prompt") {
		t.Fatalf("check returned %v, stdout %q and stderr %q, want inferred AI origin from unselected arm", err, out, diag)
	}
}

func TestUnitEnumMatchRejectsInvalidArms(t *testing.T) {
	dir := t.TempDir()
	writeSplashFile(t, dir, "other.splash", "module other\nenum State { Ready Held }\n")
	for _, test := range []struct {
		name, subject, arms, diagnostic string
	}{
		{"nonexhaustive", "state", "State.Ready => 1", "nonexhaustive match, missing State.Held"},
		{"duplicate", "state", "State.Ready => 1, State.Held => 2, State.Ready => 3", "duplicate match pattern"},
		{"wrong nominal", "state", "alternate.State.Ready => 1, State.Held => 2", "match pattern belongs to a different enum"},
		{"unknown variant", "state", "State.Unknown => 1, State.Held => 2", `enum State has no variant "Unknown"`},
		{"payload constructor", "state", "Status.Other(1) => 1, State.Held => 2", "match pattern belongs to a different enum"},
		{"dynamic pattern", "state", "state == state => 1, State.Held => 2", "match pattern must name a unit enum variant"},
		{"incompatible result", "state", "State.Ready => 1, State.Held => true", "as match arm result of type Int"},
		{"type as subject", "State", "State.Ready => 1, State.Held => 2", "enum type State is not a value"},
		{"type as arm", "state", "State.Ready => State, State.Held => state", "enum type State is not a value"},
		{"empty constructor match", "State.Ready", "", "nonexhaustive match, missing State.Ready"},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := "Int"
			if test.name == "type as arm" {
				result = "State"
			}
			entry := writeSplashFile(t, dir, "main.splash", "module app\nuse other as alternate\n"+
				"enum State { Ready Held }\nenum Status { Other(Int) }\n"+
				"fn value(state: State) -> "+result+" { return match "+test.subject+" { "+test.arms+" } }\nfn main() {}\n")
			out, diag, err := captureEffectCommand(t, func() error { return runCheck(entry) })
			if err == nil || out != "" || !strings.Contains(diag, test.diagnostic) {
				t.Fatalf("check returned %v, stdout %q and stderr %q, want %q", err, out, diag, test.diagnostic)
			}
		})
	}
}

func TestUnitEnumsRejectCrossModuleFieldAndCallSubstitution(t *testing.T) {
	dir := t.TempDir()
	for _, module := range []string{"packed", "pending"} {
		writeSplashFile(t, dir, module+".splash", "module "+module+"\nenum State { Ready Held }\n")
	}
	for _, test := range []struct{ name, body, diagnostic string }{
		{"field", "let shipment = Order { state: pending.State.Ready }", "as record field of type State"},
		{"call", "consume(pending.State.Ready)", "as argument 1 of type State"},
	} {
		t.Run(test.name, func(t *testing.T) {
			entry := writeSplashFile(t, dir, "main.splash", "module app\nuse packed\nuse pending\n"+
				"type Order { state: packed.State }\nfn consume(state: packed.State) {}\nfn main() { "+test.body+" }\n")
			out, diag, err := captureEffectCommand(t, func() error { return runCheck(entry) })
			if err == nil || out != "" || !strings.Contains(diag, test.diagnostic) {
				t.Fatalf("check returned %v, stdout %q and stderr %q, want %q", err, out, diag, test.diagnostic)
			}
		})
	}
}

func TestGoArtifactRejectsUnitEnumConstruction(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", "module app\nenum Status { Ready }\nfn main() { println(Status.Ready) }\n")
	out, err := captureStdout(t, func() error { return runEmit(entry) })
	if err == nil || out != "" || !strings.Contains(err.Error(), "Go backend does not support unit enum constructors") {
		t.Fatalf("Go emit returned %q, %v, want unsupported unit enum constructor", out, err)
	}
}

func TestUnitEnumChecksRetainLegacyGoNilValues(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", `module app
enum Status { Ready }
type Order { state: Status }
fn ignore(value: Status) -> Int { return 17 }
fn main() {
    let shipment = Order { state: none }
    println(ignore(shipment.state))
    println(ignore(none))
}
`)
	program, err := analyzeProgram(entry)
	if err != nil {
		t.Fatal(err)
	}
	verified := requireVerified(t, program)
	if output := runVM003GeneratedGo(t, verified); output != "17\n17\n" {
		t.Fatalf("native Go returned %q, want two 17s", output)
	}
	var output bytes.Buffer
	err = verified.RunVM(&output, vm.Limits{Instructions: 500, Frames: 4})
	var admission *compiler.VMAdmissionError
	if !errors.As(err, &admission) || output.Len() != 0 {
		t.Fatalf("VM returned %q, %v, want admission rejection before output", output.String(), err)
	}
}

func TestVMUnitEnumCallArityFailsAdmission(t *testing.T) {
	for _, test := range []struct{ declaration, call string }{
		{"fn consume(value: State) {}", "consume()"},
		{"fn make() -> State { return State.Ready }", "make(1)"},
		{"fn make(value: Int) -> State { return State.Ready }", "make()"},
	} {
		t.Run(test.call, func(t *testing.T) {
			entry := writeSplashFile(t, t.TempDir(), "main.splash", "module app\nenum State { Ready }\n"+test.declaration+"\nfn main() { println(42) "+test.call+" }\n")
			program, err := analyzeProgram(entry)
			if err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			err = requireVerified(t, program).RunVM(&output, vm.Limits{Instructions: 500, Frames: 4})
			var admission *compiler.VMAdmissionError
			if !errors.As(err, &admission) || output.Len() != 0 || !strings.Contains(admission.Detail, "call argument count must match") {
				t.Fatalf("VM returned %q, %v, want enum call arity admission failure before output", output.String(), err)
			}
		})
	}
}

func TestVMUnitEnumMatchPreservesEmptyRecordArgument(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", "module app\nenum State { Ready }\ntype Empty {}\nfn inspect(input: Empty) -> State { return State.Ready }\nfn main() { println(match inspect(Empty{}) { State.Ready => 42 }) }\n")
	program, err := analyzeProgram(entry)
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	err = requireVerified(t, program).RunVM(&output, vm.Limits{Instructions: 500, Frames: 4})
	if err != nil || output.String() != "42\n" {
		t.Fatalf("VM returned %q, %v, want 42", output.String(), err)
	}
}

func TestGoArtifactPreservesDormantLegacyMatch(t *testing.T) {
	for _, test := range []struct {
		name, declaration string
		complete          bool
	}{
		{"literal pattern", "fn dormant() { match 0 { 0 => 1 } }", false},
		{"scalar binding", "fn dormant() { match 0 { n => n } }", false},
		{"payload binding", "enum Shape { Circle(Int) }\nfn dormant(s: Shape) { match s { Shape.Circle(radius) => radius } }", true},
		{"payload constructor subject", "enum Shape { Circle(Int) }\nfn dormant() { match Shape.Circle(42) { Shape.Circle(radius) => radius } }", true},
		{"legacy payload literal pattern", "enum Shape { Circle(Int) }\nfn dormant(s: Shape) { match s { Shape.Circle(42) => 1 } }", false},
		{"opaque subject", "fn dormant() { match unknownSubject { n => n } }", false},
		{"omitted enum expression", "enum State { Ready }\nfn zero(state: State) -> Int { return 0 }\nfn dormant() { match zero(State.Ready) { 0 => 1 } }", false},
		{"empty record operands", "type Empty {}\nfn dormant() { match Empty{} == Empty{} { true => 1 } }", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			entry := writeSplashFile(t, t.TempDir(), "main.splash", "module app\n"+test.declaration+"\nfn main() { println(42) }\n")
			program, err := analyzeProgram(entry)
			if err != nil {
				t.Fatal(err)
			}
			if output := runVM003GeneratedGo(t, requireVerified(t, program)); output != "42\n" {
				t.Fatalf("native Go returned %q, want 42", output)
			}
			facts, err := captureStdout(t, func() error { return runEffects(entry) })
			wantCoverage := "unsupported expression"
			if test.complete {
				wantCoverage = "- dormant: none (declared)\n  inferred: none\n  coverage: complete"
			}
			if err != nil || !strings.Contains(facts, wantCoverage) {
				t.Fatalf("effects returned %q, %v, want %q", facts, err, wantCoverage)
			}
		})
	}
}

func TestGoArtifactPreservesDormantUnitEnumBindingMatch(t *testing.T) {
	for _, test := range []struct{ name, extraParams, arms string }{
		{"wildcard", "", "_ => 1"},
		{"fresh binding", "", "value => value"},
		{"shadowed binding", ", value: Int", "value => value"},
		{"variant and wildcard", "", "State.Ready => 1, _ => 0"},
		{"mixed arm result types", "", "State.Ready => 1, State.Held => true, _ => 0"},
		{"mixed void arm result", "", "State.Ready => println(1), _ => 0"},
	} {
		t.Run(test.name, func(t *testing.T) {
			entry := writeSplashFile(t, t.TempDir(), "main.splash", "module app\nenum State { Ready Held }\n"+
				"fn dormant(state: State"+test.extraParams+") { match state { "+test.arms+" } }\nfn main() { println(42) }\n")
			program, err := analyzeProgram(entry)
			if err != nil {
				t.Fatal(err)
			}
			verified := requireVerified(t, program)
			if output := runVM003GeneratedGo(t, verified); output != "42\n" {
				t.Fatalf("Go returned %q, want 42", output)
			}
			var output bytes.Buffer
			err = verified.RunVM(&output, vm.Limits{Instructions: 500, Frames: 4})
			var admission *compiler.VMAdmissionError
			if !errors.As(err, &admission) || output.Len() != 0 {
				t.Fatalf("VM returned %q, %v, want admission rejection before output", output.String(), err)
			}
		})
	}
}

func TestLegacyUnitEnumBindingMatchRemainsIncompleteInPolicyScope(t *testing.T) {
	for _, arms := range []string{"_ => 1", "State.Ready => 42, _ => 1"} {
		t.Run(arms, func(t *testing.T) {
			entry := writeSplashFile(t, t.TempDir(), "main.splash", "module app\nenum State { Ready Held }\n"+
				"agent fn decide(state: State) { match state { "+arms+" } }\nfn main() {}\n")
			out, diag, err := captureEffectCommand(t, func() error { return runCheck(entry) })
			if !errors.Is(err, safety.ErrIndeterminate) || out != "" || !strings.Contains(diag, "unsupported expression") {
				t.Fatalf("check returned %v, stdout %q and stderr %q, want incomplete required match coverage", err, out, diag)
			}
		})
	}
}

func TestGoArtifactPreservesIgnoredEnumMatchDefaults(t *testing.T) {
	for _, test := range []struct{ name, declaration, expression string }{
		{"checked field default", "type Order { price: Int = match (State.Ready) { State.Ready => 1 } }", "(Order { price: 42 }).price"},
		{"invalid field default", "type Order { price: Int = match (State.Ready) { State.Ready => 1, State.Ready => true } }", "(Order { price: 42 }).price"},
		{"checked parameter default", "fn process(value: Int = match (State.Ready) { State.Ready => 1 }) -> Int { return value }", "process(42)"},
	} {
		t.Run(test.name, func(t *testing.T) {
			entry := writeSplashFile(t, t.TempDir(), "main.splash", "module app\nenum State { Ready }\n"+test.declaration+"\nfn main() { println("+test.expression+") }\n")
			program, err := analyzeProgram(entry)
			if err != nil {
				t.Fatal(err)
			}
			verified := requireVerified(t, program)
			if output := runVM003GeneratedGo(t, verified); output != "42\n" {
				t.Fatalf("Go returned %q, want the explicit value 42", output)
			}
			var output bytes.Buffer
			err = verified.RunVM(&output, vm.Limits{Instructions: 500, Frames: 4})
			var admission *compiler.VMAdmissionError
			if !errors.As(err, &admission) || output.Len() != 0 {
				t.Fatalf("VM returned %q, %v, want default admission failure", output.String(), err)
			}
		})
	}
}

func TestUnitEnumRejectsDuplicateVariantDeclaration(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", "module app\nenum State { Ready Ready }\nfn main() {}\n")
	_, diag, err := captureEffectCommand(t, func() error { return runCheck(entry) })
	if err == nil || !strings.Contains(diag, `duplicate enum variant "Ready" in State`) {
		t.Fatalf("check returned %v and %q, want duplicate variant declaration", err, diag)
	}
}

func TestUnitEnumRejectsOptionalModuleQualification(t *testing.T) {
	dir := t.TempDir()
	writeSplashFile(t, dir, "inventory.splash", "module inventory\nenum State { Ready }\n")
	for _, subject := range []string{"stock?.State", "stock?.State.Ready"} {
		t.Run(subject, func(t *testing.T) {
			entry := writeSplashFile(t, dir, "main.splash", "module app\nuse inventory as stock\nfn main() { println(match "+subject+" { stock.State.Ready => 42 }) }\n")
			_, diag, err := captureEffectCommand(t, func() error { return runCheck(entry) })
			if err == nil || !strings.Contains(diag, "enum type selection requires a static module member") {
				t.Fatalf("check returned %v and %q, want optional namespace diagnostic", err, diag)
			}
		})
	}
}

func TestUnitEnumRejectsCallingVariant(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", "module app\nenum State { Ready }\nfn main() { println(State.Ready(1)) }\n")
	_, diag, err := captureEffectCommand(t, func() error { return runCheck(entry) })
	if err == nil || !strings.Contains(diag, `unit enum variant "Ready" is a value and cannot be called`) {
		t.Fatalf("check returned %v and %q, want invalid unit variant call", err, diag)
	}
}

func TestUnitEnumQualifierCanBeShadowedByRecord(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", "module app\nenum State { Ready }\ntype Row { Ready: Int }\nfn main() { let State = Row { Ready: 42 } println(State.Ready) }\n")
	program, err := analyzeProgram(entry)
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	err = requireVerified(t, program).RunVM(&output, vm.Limits{Instructions: 500, Frames: 4})
	if err != nil || output.String() != "42\n" {
		t.Fatalf("VM returned %q, %v, want shadowed record field", output.String(), err)
	}
}

func TestUnitEnumEmptyMatchBeforeArithmeticReportsNonexhaustive(t *testing.T) {
	for _, test := range []struct {
		name, expression string
		diagnostics      int
	}{
		{"before arithmetic", "match State.Ready {} + 1", 1},
		{"nested call", "identity(match State.Ready {} + 1)", 1},
		{"nested matches", "match State.Ready {} + (match State.Ready {} + 1)", 2},
		{"following match arm block", "match State.Ready {} + match State.Ready { State.Ready => 1 }", 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			entry := writeSplashFile(t, t.TempDir(), "main.splash", "module app\nenum State { Ready }\nfn identity(n: Int) -> Int { return n }\nfn compute() -> Int { return "+test.expression+" }\nfn main() {}\n")
			_, diag, err := captureEffectCommand(t, func() error { return runCheck(entry) })
			if err == nil || strings.Count(diag, "nonexhaustive match, missing State.Ready") != test.diagnostics {
				t.Fatalf("check returned %v and %q, want %d nonexhaustive diagnostics", err, diag, test.diagnostics)
			}
		})
	}
}

func TestUnitEnumEmptyMatchDoesNotConsumeEnclosingBlocks(t *testing.T) {
	for _, test := range []struct{ name, body string }{
		{"if condition", "if match State.Ready {} && true {}"},
		{"nested match subject", "let x = match match State.Ready {} { State.Ready => 42 }"},
		{"later if statement", "let x = match State.Ready {} + 1 if true { println(42) }"},
	} {
		t.Run(test.name, func(t *testing.T) {
			entry := writeSplashFile(t, t.TempDir(), "main.splash", "module app\nenum State { Ready }\nfn main() { "+test.body+" }\n")
			_, diag, err := captureEffectCommand(t, func() error { return runCheck(entry) })
			if err == nil || !strings.Contains(diag, "nonexhaustive match, missing State.Ready") {
				t.Fatalf("check returned %v and %q, want nonexhaustive match", err, diag)
			}
		})
	}
}

func TestOpaqueMatchPreservesSpecificUnitEnumDiagnostics(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", "module app\nenum State { Ready }\nfn main() { println(match (State.Ready(1) == State.Ready) { true => 42 }) }\n")
	_, diag, err := captureEffectCommand(t, func() error { return runCheck(entry) })
	if err == nil || !strings.Contains(diag, `unit enum variant "Ready" is a value and cannot be called`) {
		t.Fatalf("check returned %v and %q, want known unit enum violation", err, diag)
	}
}

func TestLegacyMatchPreservesExplicitUnitEnumDiagnostics(t *testing.T) {
	for _, test := range []struct{ name, arms, diagnostic string }{
		{"invalid constructor call", "State.Ready => State.Ready(1), _ => 0", `unit enum variant "Ready" is a value and cannot be called`},
		{"unknown variant pattern", "State.Unknown => 1, _ => 0", `enum State has no variant "Unknown"`},
		{"unknown constructor", "State.Ready => State.Unknown, value => value", `enum State has no variant "Unknown"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			entry := writeSplashFile(t, t.TempDir(), "main.splash", "module app\nenum State { Ready Held }\n"+
				"fn main() { println(match State.Ready { "+test.arms+" }) }\n")
			_, diag, err := captureEffectCommand(t, func() error { return runCheck(entry) })
			if err == nil || !strings.Contains(diag, test.diagnostic) {
				t.Fatalf("check returned %v and %q, want %q", err, diag, test.diagnostic)
			}
		})
	}
}

func TestOpaqueMatchPreservesNestedUnitEnumArmMismatch(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", `module app
enum State { Ready Held }
fn main() {
    println(match (match State.Ready {
        State.Ready => 0,
        State.Held => true
    }) { 0 => 42 })
}
`)
	_, diag, err := captureEffectCommand(t, func() error { return runCheck(entry) })
	if err == nil || !strings.Contains(diag, "cannot use Bool as match arm result of type Int") {
		t.Fatalf("check returned %v and %q, want inner unit enum arm mismatch", err, diag)
	}
}

func TestUnitEnumMatchPreservesResolvedCallsWithUnknownResult(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", "module app\nenum State { Ready }\nredline fn forbidden() -> Int { return 1 }\nagent fn choose() { match State.Ready { State.Ready => forbidden().unresolved } }\nfn main() {}\n")
	program, err := analyzeProgram(entry)
	if err != nil {
		t.Fatal(err)
	}
	if callees := findFunction(t, program, "choose").Callees; len(callees) != 1 || callees[0] != "forbidden" {
		t.Fatalf("choose callees = %v, want resolved redline call", callees)
	}
	_, diag, err := captureEffectCommand(t, func() error { return runCheck(entry) })
	if !errors.Is(err, safety.ErrRejected) || !strings.Contains(diag, "choose → forbidden") ||
		!strings.Contains(diag, "unresolved match arm result") {
		t.Fatalf("check returned %v and %q, want both redline violation and incomplete result", err, diag)
	}
}

func TestGoArtifactPreservesIgnoredUnitEnumDefaults(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", `module app
enum State { Ready }
type Order { state: State = State.Ready }
fn process(state: State = State.Ready) {}
fn main() {
    let shipment = Order { state: none }
    process(shipment.state)
    process(none)
    println(42)
}
`)
	program, err := analyzeProgram(entry)
	if err != nil {
		t.Fatal(err)
	}
	verified := requireVerified(t, program)
	if output := runVM003GeneratedGo(t, verified); output != "42\n" {
		t.Fatalf("native Go returned %q, want 42", output)
	}
	facts, err := captureStdout(t, func() error { return runEffects(entry) })
	if err != nil || !strings.Contains(facts, "parameter default was not analyzed") {
		t.Fatalf("effects returned %q, %v, want incomplete default coverage", facts, err)
	}
}
