package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"gosplash.dev/splash/internal/bytecode"

	"gosplash.dev/splash/internal/compiler"
	"gosplash.dev/splash/internal/ir"

	"gosplash.dev/splash/internal/vm"
)

func TestVMOptionalScalars(t *testing.T) {
	const source = `
module main

fn relay(value: Int?) -> Int? { return value }
fn empty() -> Int? { return none }
fn zero() -> Int? {
    println("left")
    return 0
}
fn fallback() -> Int {
    println("right")
    return 17
}
fn fault() -> Int { return 1 / 0 }
fn pair(left: Int, right: Int) -> Int { return left * 100 + right }

type Pair {
    left: Int
    right: Int
}

fn main() {
    let boolean: Bool? = false
    let text: String? = ""
    let missing: String? = none
    let inferred = empty()
    println(relay(zero()) ?? fault())
    println(relay(none) ?? fallback())
    println(relay(3) ?? fault())
    println(boolean ?? true)
    println(text ?? "wrong")
    println(missing ?? "missing")
    println(pair(fallback(), inferred ?? (empty() ?? 4)))
    println(fallback() + (inferred ?? 5))
    let pair_record = Pair { right: fallback(), left: empty() ?? 8 }
    println(pair_record.left * 100 + pair_record.right)
    if boolean ?? true { println("wrong branch") }
}
`
	path := writeSplashFile(t, t.TempDir(), "main.splash", source)
	program, err := analyzeProgram(path)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := requireVerified(t, program).RunVM(&out, vm.Limits{Instructions: 5000, Frames: 16}); err != nil {
		t.Fatal(err)
	}
	const want = "left\n0\nright\n17\n3\nfalse\n\nmissing\nright\n1704\nright\n22\nright\n817\n"
	if got := out.String(); got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

func TestVMOptionalAdmission(t *testing.T) {
	for _, tt := range []struct {
		name string
		body string
		want string
	}{
		{"untyped none", "fn main() { let value = none }", "none requires a supported optional type"},
		{"bare none coalesce", "fn main() { println(none ?? 4) }", "coalescing requires a typed optional left operand"},
		{"nonoptional left", "fn main() { println(1 ?? 2) }", "coalescing requires a typed optional left operand"},
		{"mismatched fallback", "fn main() { let value: Int? = 0 println(value ?? false) }", "coalescing fallback must have the payload type"},
		{"optional fallback", "fn main() { let value: Int? = 0 println(value ?? value) }", "coalescing fallback must have the payload type"},
		{"optional member", "type Row { value: Int }\nfn main() { let row = Row { value: 0 } println(row?.value ?? 0) }", "optional member access"},
		{"optional nominal member", "type Row { value: Int }\nfn main() { let row: Row? = none println(row?.value ?? 0) }", "optional member access"},
		{"optional equality", "fn main() { let value: Int? = 0 println(value == value) }", "binary operators on optionals"},
		{"optional printing", "fn main() { let value: Int? = none println(value) }", "printing optional values"},
		{"optional condition", "fn main() { let value: Bool? = false if value {} }", "requires Bool"},
		{"optional list of optionals", "fn find() -> List<Int?>? { return none }\nfn main() {}", "supported subset"},
		{"wrong optional list call arity", "fn take(items: List<Int>?) {}\nfn main() { println(1) take() }", "call argument count must match"},
		{"list of nominal optionals", "type Row { value: Int }\nfn main() { let rows: List<Row?> = [] }", "supported subset"},
		{"different nominal fallback", "type Row { value: Int }\ntype Other { value: Int }\nfn main() { let row: Row? = none println((row ?? Other {value: 1}).value) }", "coalescing fallback must have the payload type"},
		{"optional field", "type Row { value: Int? }\nfn main() {}", "supported record field types"},
		{"optional initializer", "type Row { value: Int }\nfn main() { let value: Int? = 0 let row = Row { value: value } }", "optional record field values"},
		{"unsupported scalar", "fn find() -> Float? { return none }\nfn main() {}", "supported subset"},
		{"mismatched argument", "fn take(value: Int?) {}\nfn main() { let value: Bool? = false take(value) }", "requires Int?"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := writeSplashFile(t, t.TempDir(), "main.splash", "module main\n"+tt.body)
			program, err := analyzeProgram(path)
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			err = requireVerified(t, program).RunVM(&out, vm.Limits{Instructions: 5000, Frames: 16})
			var admission *compiler.VMAdmissionError
			if !errors.As(err, &admission) || admission.Source.File == "" || !strings.Contains(admission.Detail, tt.want) || out.Len() != 0 {
				t.Fatalf("RunVM = %v with output %q, want admission error containing %q before dispatch", err, out.String(), tt.want)
			}
		})
	}
}

func TestVMOptionalAbsentFallbackFault(t *testing.T) {
	path := writeSplashFile(t, t.TempDir(), "main.splash", `
module main
fn main() {
    let value: Int? = none
    println(value ?? (1 / 0))
}
`)
	program, err := analyzeProgram(path)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = requireVerified(t, program).RunVM(&out, vm.Limits{Instructions: 5000, Frames: 16})
	var runtimeError *vm.Error
	if !errors.As(err, &runtimeError) || runtimeError.Code != vm.DivisionByZero || out.Len() != 0 {
		t.Fatalf("RunVM = %v with output %q, want division by zero", err, out.String())
	}
}

func TestVMOptionalRecordPayloads(t *testing.T) {
	path := writeSplashFile(t, t.TempDir(), "main.splash", `
module main
type Row { value: Int }
fn row(value: Int) -> Row {
    println(value)
    return Row { value: value }
}
fn absent() -> Row? { return none }
fn relay(value: Row?) -> Row? { return value }
fn fault() -> Row { return Row { value: 1 / 0 } }
fn main() {
    let present: Row? = row(3)
    println((relay(present) ?? fault()).value)
    println((relay(none) ?? row(5)).value)
    println((absent() ?? row(7)).value)
    println((relay(row(8)) ?? fault()).value)
}
`)
	program, err := analyzeProgram(path)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	exact := uint64(8)
	if err := requireVerified(t, program).RunVM(&out, vm.Limits{Instructions: 5000, Frames: 16, AggregateSlots: &exact}); err != nil {
		t.Fatal(err)
	}
	const want = "3\n3\n5\n5\n7\n7\n8\n8\n"
	if got := out.String(); got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

func TestVMOptionalRecordFieldsPermitFiniteRecursiveValues(t *testing.T) {
	dir := t.TempDir()
	writeSplashFile(t, dir, "tree.splash", `module tree
type Node {
    value: Int
    next: Node?
}
type Parent { child: Child }
type Child {
    value: Int
    parent: Parent?
}
`)
	entry := writeSplashFile(t, dir, "main.splash", `module main
use tree as nodes
fn trace(value: Int) -> Int { println(value) return value }
fn leaf(value: Int) -> nodes.Node? {
    return nodes.Node { value: trace(value), next: none }
}
fn fault() -> nodes.Node { return nodes.Node { value: 1 / 0, next: none } }
fn main() {
    let missing: Int? = none
    let root = nodes.Node { next: leaf(7), value: trace(10) + (missing ?? 0) }
    let next = root.next ?? fault()
    println(next.value)
    println((next.next ?? root).value)
    let child = nodes.Child { value: 21, parent: none }
    let owner = nodes.Parent { child: child }
    let descendant = nodes.Child { parent: owner, value: 33 }
    println((descendant.parent ?? owner).child.value)
    println((child.parent ?? owner).child.value)
}
`)
	command := exec.Command(buildSplashCLI(t), "run", entry, "--backend", "vm", "--max-aggregate-slots", "14")
	command.Env = append(os.Environ(), "PATH="+t.TempDir())
	output, err := command.CombinedOutput()
	if want := "7\n10\n7\n10\n21\n21\n"; err != nil || string(output) != want {
		t.Fatalf("VM returned %q, %v, want %q", output, err, want)
	}
}

func TestVMOptionalRejectsSameNamedNominalFallback(t *testing.T) {
	dir := t.TempDir()
	for _, module := range []string{"east", "west"} {
		writeSplashFile(t, dir, module+".splash", "module "+module+"\ntype Stock { amount: Int }\n")
	}
	entry := writeSplashFile(t, dir, "main.splash", `module app
use east as origin
use west as other
fn main() {
    println("unreachable")
    let item: origin.Stock? = none
    println((item ?? other.Stock { amount: 3 }).amount)
}
`)
	command := exec.Command(buildSplashCLI(t), "run", entry, "--backend", "vm")
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	const want = "SPLASH_VM_UNSUPPORTED_SOURCE: coalescing fallback must have the payload type"
	if err == nil || stdout.Len() != 0 || !strings.Contains(stderr.String(), want) {
		t.Fatalf("VM returned %v, stdout %q, stderr %q, want %q before dispatch", err, &stdout, &stderr, want)
	}
}

func TestVMOptionalInvocation(t *testing.T) {
	path := writeSplashFile(t, t.TempDir(), "main.splash", `
module main
fn absent() -> String? { return none }
fn present() -> String? { return "hé" }
fn wrongKind() -> Int? { return none }
fn read(value: String?) -> String { return value ?? "fallback" }
fn main() {}
`)
	program, err := analyzeProgram(path)
	if err != nil {
		t.Fatal(err)
	}
	input, err := requireVerified(t, program).LowerVM()
	if err != nil {
		t.Fatal(err)
	}
	executable, err := bytecode.Lower(input)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := vm.New(executable, nil, vm.Limits{Instructions: 5000, Frames: 16})
	if err != nil {
		t.Fatal(err)
	}
	var values []vm.Value
	for i, want := range []string{"fallback", "hé"} {
		value, err := runtime.Invoke(i, nil)
		if err != nil {
			t.Fatal(err)
		}
		values = append(values, value)
		got, err := runtime.Invoke(3, []vm.Value{value})
		if err != nil || got.Kind != ir.String || got.Text != want {
			t.Fatalf("read after invoking %d = %+v, %v, want %q", i, got, err, want)
		}
	}
	wrong, err := runtime.Invoke(2, nil)
	if err != nil {
		t.Fatal(err)
	}
	forged := vm.Value{Kind: values[0].Kind}
	retagged := wrong
	retagged.Kind = values[0].Kind
	badUTF8 := values[1]
	badUTF8.Text = "\xff"
	for _, bad := range []vm.Value{wrong, forged, retagged, badUTF8, {Kind: ir.String, Text: "scalar"}} {
		_, err := runtime.Invoke(3, []vm.Value{bad})
		var runtimeError *vm.Error
		if !errors.As(err, &runtimeError) || runtimeError.Code != vm.InvalidInvocation || runtimeError.InstructionCount != 0 {
			t.Fatalf("read(%+v) = %v, want invalid invocation before dispatch", bad, err)
		}
	}
}
