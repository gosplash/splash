package main

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestVMPayloadEnumWarehouseOutcome(t *testing.T) {
	dir := t.TempDir()
	writeSplashFile(t, dir, "allocation.splash", `module allocation
expose Outcome, offer
type Shipment { units: Int unit_cents: Int }
enum Outcome { Packed(Shipment) Waiting(Int) Empty Failed(Int) }
fn prepare(units: Int) -> Int { println("prepare") return units }
fn offer(units: Int) -> Outcome {
    if units > 0 {
        return Outcome.Packed(Shipment { units: prepare(units), unit_cents: 125 })
    }
    return Outcome.Waiting(3)
}
`)
	entry := writeSplashFile(t, dir, "main.splash", `module app
use allocation as warehouse
fn fault() -> Int { return 1 / 0 }
fn cents(state: warehouse.Outcome) -> Int {
    let shipment = 100
    return match state {
        warehouse.Outcome.Packed(shipment) => shipment.units * shipment.unit_cents + 100,
        warehouse.Outcome.Waiting(missing) => 100 - shipment - missing,
        warehouse.Outcome.Failed(_) => fault(),
        warehouse.Outcome.Empty => 0
    }
}
fn main() {
    println(cents(warehouse.offer(5)))
    println(cents(warehouse.offer(0)))
    println(cents(warehouse.Outcome.Empty))
}
`)
	binary := buildSplashCLI(t)
	for _, slots := range []string{"7", "6"} {
		t.Run(slots, func(t *testing.T) {
			command := exec.Command(binary, "run", entry, "--backend", "vm", "--max-aggregate-slots", slots)
			command.Env = append(os.Environ(), "PATH="+t.TempDir())
			var stdout, stderr bytes.Buffer
			command.Stdout, command.Stderr = &stdout, &stderr
			err := command.Run()
			if slots == "7" {
				if err != nil || stdout.String() != "prepare\n725\n-3\n0\n" || stderr.Len() != 0 {
					t.Fatalf("run returned %v, stdout %q, stderr %q, want the Warehouse outcomes", err, &stdout, &stderr)
				}
				return
			}
			if err == nil || stdout.String() != "prepare\n725\n" ||
				!strings.Contains(stderr.String(), "SPLASH_VM_AGGREGATE_SLOT_LIMIT: aggregate construction needs 2 slots with 1 remaining") {
				t.Fatalf("run returned %v, stdout %q, stderr %q, want denial before second outcome", err, &stdout, &stderr)
			}
		})
	}
}

func TestPayloadEnumSourceRejectsMalformedConstructionAndMatches(t *testing.T) {
	dir := t.TempDir()
	writeSplashFile(t, dir, "shipping.splash", "module shipping\ntype Pack { units: Int }\n")
	for _, test := range []struct{ name, body, diagnostic string }{
		{"missing argument", "let item = Status.Count()", "requires exactly one payload argument"},
		{"extra argument", "let item = Status.Count(1, 2)", "requires exactly one payload argument"},
		{"bare variant", "let item = Status.Count", "has a payload and requires one argument"},
		{"scalar mismatch", "let item = Status.Count(true)", "requires the exact declared payload type Int, got Bool"},
		{"nominal mismatch", "let item = Status.Packed(shipping.Pack { units: 1 })", "requires the exact declared payload type Pack"},
		{"missing variant", "let item = match state { Status.Count(n) => n }", "nonexhaustive match, missing Status.Packed"},
		{"duplicate variant", "let item = match state { Status.Count(n) => n, Status.Count(n) => n, Status.Packed(p) => p.units, Status.Empty => 0 }", "duplicate match pattern"},
		{"bad unit pattern", "let item = match state { Status.Count(n) => n, Status.Packed(p) => p.units, Status.Empty(n) => n }", "cannot be called"},
		{"missing binding", "let item = match state { Status.Count => 2, Status.Packed(p) => p.units, Status.Empty => 0 }", "pattern requires one binding"},
		{"binder scope", "let item = match state { Status.Count(n) => n, Status.Packed(p) => p.units, Status.Empty => n }", "undefined: n"},
		{"wrong enum pattern", "let item = match state { Other.Count(n) => n, Status.Packed(p) => p.units, Status.Empty => 0 }", "match pattern belongs to a different enum"},
	} {
		t.Run(test.name, func(t *testing.T) {
			entry := writeSplashFile(t, dir, "main.splash", "module app\nuse shipping\n"+
				"type Pack { units: Int }\nenum Status { Count(Int) Packed(Pack) Empty }\nenum Other { Count(Int) }\n"+
				"fn consume(state: Status) { "+test.body+" }\nfn main() {}\n")
			out, diagnostics, err := captureEffectCommand(t, func() error { return runCheck(entry) })
			if err == nil || out != "" || !strings.Contains(diagnostics, test.diagnostic) {
				t.Fatalf("check returned %v, stdout %q and stderr %q, want %q", err, out, diagnostics, test.diagnostic)
			}
		})
	}
}

func TestPayloadEnumRetainsUnselectedPolicyEvidence(t *testing.T) {
	for _, test := range []struct{ name, header, other, expected string }{
		{"redline call", "redline fn forbidden(value: Int) -> Int { return value }", "forbidden(quantity)", "choose → forbidden"},
		{"inferred operation", "use std/ai", `ai.prompt<Int>("unselected")`, "choose -> std/ai.prompt"},
	} {
		t.Run(test.name, func(t *testing.T) {
			entry := writeSplashFile(t, t.TempDir(), "main.splash", "module app\n"+test.header+"\n"+
				"enum Status { Ready Held(Int) }\nagent fn choose() -> Int {"+
				" return match Status.Ready { Status.Ready => 0, Status.Held(quantity) => "+test.other+" } }\nfn main() {}\n")
			out, diagnostics, err := captureEffectCommand(t, func() error { return runCheck(entry) })
			if err == nil || out != "" || !strings.Contains(diagnostics, test.expected) {
				t.Fatalf("check returned %v, stdout %q and stderr %q, want %q", err, out, diagnostics, test.expected)
			}
		})
	}
}

func TestGoArtifactRejectsRenderedPayloadEnumConstructor(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", "module app\nenum State { Ready(Int) }\n"+
		"fn main() { let ready = State.Ready(7) println(42) }\n")
	out, err := captureStdout(t, func() error { return runEmit(entry) })
	if err == nil || out != "" || !strings.Contains(err.Error(), "Go backend does not support payload enum constructors") {
		t.Fatalf("Go emit returned %q, %v, want unsupported payload constructor", out, err)
	}
}

func TestEnumMatchRejectsMalformedQualifiedCallPatterns(t *testing.T) {
	for _, test := range []struct{ name, declarations, match, diagnostic string }{
		{"unit variant with literal", "enum S { A B }", "match S.A { S.A(123) => 7, S.B => 0 }", `unit enum variant "A" is a value and cannot be called`},
		{"unit variant without argument", "enum S { A(Int) B }", "match S.B { S.B() => 7, _ => 0 }", `unit enum variant "B" is a value and cannot be called`},
		{"unit variant with extra arguments", "enum S { A B }", "match S.A { S.A(1, 2) => 7, S.B => 0 }", `unit enum variant "A" is a value and cannot be called`},
		{"payload variant without argument", "enum S { A(Int) B }", "match S.B { S.A() => 7, S.B => 0 }", "requires exactly one payload argument"},
		{"payload variant with extra arguments", "enum S { A(Int) B }", "match S.B { S.A(x, y) => 7, _ => 0 }", "requires exactly one payload argument"},
		{"explicit generic arguments", "enum S { A(Int) B }", "match S.B { S.A<Int>(x) => 7, _ => 0 }", "and no type arguments"},
		{"unknown variant without argument", "enum S { A(Int) B }", "match S.B { S.Missing() => 7, S.B => 0 }", `enum S has no variant "Missing"`},
		{"unknown variant with literal", "enum S { A(Int) B }", "match S.B { S.Missing(1) => 7, _ => 0 }", `enum S has no variant "Missing"`},
		{"different enum with literal", "enum S { A(Int) B } enum Other { A(Int) }", "match S.B { Other.A(1) => 7, _ => 0 }", "match pattern belongs to a different enum"},
		{"nested unit variant call", "enum S { A(Int) B }", "match S.B { S.B()() => 7, S.B => 0 }", `unit enum variant "B" is a value and cannot be called`},
		{"nested payload variant call", "enum S { A(Int) B }", "match S.B { S.A(n)() => 7, S.B => 0 }", "pattern cannot contain nested calls"},
	} {
		t.Run(test.name, func(t *testing.T) {
			entry := writeSplashFile(t, t.TempDir(), "main.splash", "module app\n"+test.declarations+"\n"+
				"fn main() { println("+test.match+") }\n")
			out, diagnostics, err := captureEffectCommand(t, func() error { return runCheck(entry) })
			if err == nil || out != "" || !strings.Contains(diagnostics, test.diagnostic) {
				t.Fatalf("check returned %v, stdout %q and stderr %q, want %q", err, out, diagnostics, test.diagnostic)
			}
		})
	}
}

func TestEmptyEnumMatchRejectsUnknownQualifiedPattern(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", `module app
enum S {}
fn dormant(s: S) { match s { S.Missing(1) => 7 } }
fn main() {}
`)
	out, diagnostics, err := captureEffectCommand(t, func() error { return runCheck(entry) })
	if err == nil || out != "" || !strings.Contains(diagnostics, `enum S has no variant "Missing"`) {
		t.Fatalf("check returned %v, stdout %q and stderr %q, want unknown variant", err, out, diagnostics)
	}
}

func TestLegacyPayloadPatternsRetainIncompleteCoverage(t *testing.T) {
	for _, test := range []struct{ name, declarations string }{
		{"empty enum", "enum S {}\nfn dormant(s: S) { match s { _ => 7 } }"},
		{"qualified non-enum call", "use outside as legacy\nenum S { A(Int) B }\nfn dormant(s: S) { match s { legacy.choose() => 7 } }"},
		{"non-enum member", "type Box { value: Int }\nenum S { A(Int) B }\nfn dormant(s: S, box: Box) { match s { box.value => 7 } }"},
		{"nested non-enum call", "use outside as legacy\nenum S { A(Int) B }\nfn dormant(s: S) { match s { legacy.choose()() => 7 } }"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			writeSplashFile(t, dir, "outside.splash", "module outside\nfn choose() -> Int { return 1 }\n")
			entry := writeSplashFile(t, dir, "main.splash", "module app\n"+test.declarations+"\nfn main() { println(42) }\n")
			effects, err := captureStdout(t, func() error { return runEffects(entry) })
			if err != nil || !strings.Contains(effects, "unsupported expression") {
				t.Fatalf("effects returned %q, %v, want incomplete legacy pattern", effects, err)
			}
			out, err := captureStdout(t, func() error { return runEmit(entry) })
			if err != nil || !strings.Contains(out, "panic(") {
				t.Fatalf("Go emit returned %q, %v, want legacy match stub", out, err)
			}
			cmd := exec.Command(buildSplashCLI(t), "run", entry, "--backend", "vm")
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			if err := cmd.Run(); err == nil || stdout.Len() != 0 || !strings.Contains(stderr.String(), "SPLASH_VM_UNSUPPORTED_SOURCE") {
				t.Fatalf("run returned %v, stdout %q and stderr %q, want unsupported pattern before output", err, &stdout, &stderr)
			}
		})
	}
}

func TestLegacyEnumLiteralPayloadPatternRemainsVMInadmissible(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", `module app
enum State { Count(Int) Empty }
fn main() {
    let state = State.Count(42)
    println(match state { State.Count(42) => 42, State.Empty => 0 })
}
`)
	effects, err := captureStdout(t, func() error { return runEffects(entry) })
	if err != nil || !strings.Contains(effects, "unsupported expression") {
		t.Fatalf("effects returned %q, %v, want incomplete legacy pattern", effects, err)
	}
	cmd := exec.Command(buildSplashCLI(t), "run", entry, "--backend", "vm")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err == nil || stdout.Len() != 0 || !strings.Contains(stderr.String(), "SPLASH_VM_UNSUPPORTED_SOURCE") {
		t.Fatalf("run returned %v, stdout %q and stderr %q, want unsupported pattern before output", err, &stdout, &stderr)
	}
}

func TestPayloadEnumRejectsErasedRecordApplication(t *testing.T) {
	dir := t.TempDir()
	writeSplashFile(t, dir, "shipping.splash", "module shipping\ntype Pack { units: Int }\n")
	for _, test := range []struct{ name, declarations, body string }{
		{"parameter", "", "fn bad(p: Pack<String>) -> E { return E.A(p) }"},
		{"inferred alias", "", "fn bad(p: Pack<String>) -> E { let value = p return E.A(value) }"},
		{"local annotation", "", "fn bad(p: Pack) -> E { let value: Pack<String> = p return E.A(value) }"},
		{"field", "type Box { packed: Pack<String> }", "fn bad(box: Box) -> E { return E.A(box.packed) }"},
		{"return", "fn legacy(p: Pack) -> Pack<String> { return p }", "fn bad(p: Pack) -> E { return E.A(legacy(p)) }"},
		{"plain then unresolved match arm", "enum Choice { First Second }", "fn bad(p: Pack, q: Pack<String>) -> E { return E.A(match Choice.Second { Choice.First => p, Choice.Second => q }) }"},
		{"unresolved then plain match arm", "enum Choice { First Second }", "fn bad(p: Pack, q: Pack<String>) -> E { return E.A(match Choice.Second { Choice.First => q, Choice.Second => p }) }"},
		{"list match plain then unresolved", "enum Choice { First Second }", "fn bad(s: Choice, p: List<Pack>, q: List<Pack<String>>) -> E { return E.A((match s { Choice.First => p, Choice.Second => q })[0]) }"},
		{"list match unresolved then plain", "enum Choice { First Second }", "fn bad(s: Choice, p: List<Pack>, q: List<Pack<String>>) -> E { return E.A((match s { Choice.First => q, Choice.Second => p })[0]) }"},
		{"optional match plain then unresolved", "enum Choice { First Second }", "fn bad(s: Choice, p: Pack?, q: Pack<String>?, fallback: Pack) -> E { return E.A((match s { Choice.First => p, Choice.Second => q }) ?? fallback) }"},
		{"optional match unresolved then plain", "enum Choice { First Second }", "fn bad(s: Choice, p: Pack?, q: Pack<String>?, fallback: Pack) -> E { return E.A((match s { Choice.First => q, Choice.Second => p }) ?? fallback) }"},
		{"coalesced fallback", "", "fn bad(p: Pack?, q: Pack<String>) -> E { return E.A(p ?? q) }"},
		{"list literal plain then unresolved", "", "fn bad(p: Pack, q: Pack<String>) -> E { return E.A([p, q][1]) }"},
		{"list literal unresolved then plain", "", "fn bad(p: Pack, q: Pack<String>) -> E { return E.A([q, p][0]) }"},
		{"qualified parameter", "use shipping\nenum Other { Seal(shipping.Pack) }", "fn bad(p: shipping.Pack<String>) -> Other { return Other.Seal(p) }"},
	} {
		t.Run(test.name, func(t *testing.T) {
			entry := writeSplashFile(t, dir, "main.splash", "module app\n"+test.declarations+"\n"+
				"type Pack { units: Int }\nenum E { A(Pack) }\n"+test.body+"\nfn main() {}\n")
			out, diagnostics, err := captureEffectCommand(t, func() error { return runCheck(entry) })
			if err == nil || out != "" || !strings.Contains(diagnostics, "payload argument has unresolved type arguments") {
				t.Fatalf("check returned %v, stdout %q and stderr %q, want unresolved payload argument type", err, out, diagnostics)
			}
		})
	}
}

func TestLegacyErasedRecordApplicationStillBuildsWithGo(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", `module app
type Pack { units: Int }
fn discard_type_arguments(p: Pack<String>) -> Pack { return p }
fn main() { println(discard_type_arguments(Pack { units: 42 }).units) }
`)
	program, err := analyzeProgram(entry)
	if err != nil {
		t.Fatal(err)
	}
	if output := runVM003GeneratedGo(t, requireVerified(t, program)); output != "42\n" {
		t.Fatalf("native Go returned %q, want 42", output)
	}
}

func TestMixedPayloadMatchKeepsKnownPolicyEvidence(t *testing.T) {
	for _, test := range []struct{ name, header, arm, want string }{
		{"redline", "redline fn forbidden(n: Int) -> Int { return n }", "forbidden(n)", "choose → forbidden"},
		{"operation", "use std/ai", `ai.prompt<Int>("recognized")`, "choose -> std/ai.prompt"},
	} {
		t.Run(test.name, func(t *testing.T) {
			entry := writeSplashFile(t, t.TempDir(), "main.splash", "module app\n"+test.header+"\n"+
				"enum S { A(Int) B }\nagent fn choose(s: S) -> Int {"+
				" return match s { S.A(n) => "+test.arm+", _ => 0 } }\nfn main() {}\n")
			_, diagnostics, err := captureEffectCommand(t, func() error { return runCheck(entry) })
			if err == nil || !strings.Contains(diagnostics, test.want) {
				t.Fatalf("check returned %v, stderr %q, want %q", err, diagnostics, test.want)
			}
			effects, err := captureStdout(t, func() error { return runEffects(entry) })
			if err != nil || !strings.Contains(effects, "unsupported expression") {
				t.Fatalf("effects returned %q, %v, want incomplete mixed match", effects, err)
			}
		})
	}
}

func TestMixedEnumMatchKeepsNestedKnownPolicyEvidence(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", `module app
enum Outer { First Second }
enum Inner { A(Int) B }
redline fn forbidden(n: Int) -> Int { return n }
agent fn choose(s: Outer, p: Inner) -> Int {
    return match s {
        Outer.First => match p { Inner.A(n) => forbidden(n), Inner.B => 0 },
        _ => 0
    }
}
fn main() {}
`)
	_, diagnostics, err := captureEffectCommand(t, func() error { return runCheck(entry) })
	if err == nil || !strings.Contains(diagnostics, "choose → forbidden") {
		t.Fatalf("check returned %v, stderr %q, want known redline path", err, diagnostics)
	}
	effects, err := captureStdout(t, func() error { return runEffects(entry) })
	if err != nil || !strings.Contains(effects, "unsupported expression") {
		t.Fatalf("effects returned %q, %v, want incomplete outer match", effects, err)
	}
}

func TestMixedPayloadMatchKeepsKnownClassificationError(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", `module app
type Record { @sensitive value: String }
enum S { A(Record) B }
fn classify(s: S) {
    match s { S.A(record) => println(record), _ => 0 }
}
fn main() {}
`)
	_, diagnostics, err := captureEffectCommand(t, func() error { return runCheck(entry) })
	if err == nil || !strings.Contains(diagnostics, "cannot pass sensitive type Record to println") {
		t.Fatalf("check returned %v, stderr %q, want known classification error", err, diagnostics)
	}
}

func TestPayloadEnumClassificationControlsLogging(t *testing.T) {
	for _, test := range []struct{ name, annotation, want string }{
		{"public", "", ""},
		{"sensitive", "@sensitive ", "cannot pass sensitive type S to println"},
	} {
		t.Run(test.name, func(t *testing.T) {
			entry := writeSplashFile(t, t.TempDir(), "main.splash", "module app\n"+
				"type Record { "+test.annotation+"value: String }\nenum S { A(Record) B }\n"+
				"fn main() { println(S.A(Record { value: \"value\" })) }")
			_, diagnostics, err := captureEffectCommand(t, func() error { return runCheck(entry) })
			if test.want == "" && err != nil || test.want != "" && (err == nil || !strings.Contains(diagnostics, test.want)) {
				t.Fatalf("check returned %v, stderr %q, want %q", err, diagnostics, test.want)
			}
		})
	}
}
