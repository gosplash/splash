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
	for _, args := range [][]string{{"emit", entry}, {"build", entry, "-o", artifact}} {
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
		{"payload constructor", "state", "Status.Other(1) => 1, State.Held => 2", `enum variant "Other" has a payload`},
		{"dynamic pattern", "state", "state => 1, State.Held => 2", "match pattern must name a unit enum variant"},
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
	entry := writeSplashFile(t, t.TempDir(), "main.splash", "module app\nenum State { Ready }\nfn consume(value: State) {}\nfn main() { println(42) consume() }\n")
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
	entry := writeSplashFile(t, t.TempDir(), "main.splash", "module app\nfn dormant() { match 0 { 0 => 1 } }\nfn main() { println(42) }\n")
	program, err := analyzeProgram(entry)
	if err != nil {
		t.Fatal(err)
	}
	if output := runVM003GeneratedGo(t, requireVerified(t, program)); output != "42\n" {
		t.Fatalf("native Go returned %q, want 42", output)
	}
}

func TestGoArtifactRejectsCheckedEnumFormsInDefaults(t *testing.T) {
	for _, test := range []struct{ name, declaration, diagnostic string }{
		{"record field", "type Order { state: Int = match State.Ready { State.Ready => 1 } }", "match expressions"},
		{"parameter", "fn process(state: State = State.Ready) {}", "unit enum constructors"},
	} {
		t.Run(test.name, func(t *testing.T) {
			entry := writeSplashFile(t, t.TempDir(), "main.splash", "module app\nenum State { Ready }\n"+test.declaration+"\nfn main() {}\n")
			out, err := captureStdout(t, func() error { return runEmit(entry) })
			if err == nil || out != "" || !strings.Contains(err.Error(), "Go backend does not support "+test.diagnostic) {
				t.Fatalf("Go emit returned %q, %v, want unsupported %s in the captured default", out, err, test.diagnostic)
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
