package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"gosplash.dev/splash/internal/compiler"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/vm"
)

func TestVM005ImmutableListsPreserveTypesAndEvaluationOrder(t *testing.T) {
	dir := t.TempDir()
	writeSplashFile(t, dir, "inventory.splash", `module inventory
type Stock { quantity: Int }
fn items() -> List<Stock> { return [Stock { quantity: 4 }, Stock { quantity: 7 }] }
`)
	entry := writeSplashFile(t, dir, "main.splash", `module main
use inventory as store
fn number(value: Int) -> Int {
    println(value)
    return value
}
fn middle() -> Int? {
    println("middle")
    return none
}
fn index() -> Int? {
    println("index")
    return 1
}
fn empty() -> List<String> { return [] }
fn accept_empty(values: List<String>) -> Int { return 99 }

@sandbox(allow: [])
fn amounts() -> List<Int> {
    return [number(10), middle() ?? number(20), number(30)]
}

fn main() {
    let bare: List<String> = []
    println(accept_empty(bare))
    println(accept_empty(empty()))
    println(accept_empty([]))
    println(amounts()[index() ?? 0])
    println(store.items()[1].quantity)
}
`)
	command := exec.Command(buildSplashCLI(t), "run", entry, "--backend", "vm")
	command.Env = append(os.Environ(), "PATH="+t.TempDir())
	output, err := command.CombinedOutput()
	const want = "99\n99\n99\n10\nmiddle\n20\n30\nindex\n20\n7\n"
	if err != nil || string(output) != want {
		t.Fatalf("VM CLI returned %q, %v; want %q", output, err, want)
	}
}

func TestVM005ListIndexBounds(t *testing.T) {
	binary := buildSplashCLI(t)
	for _, index := range []string{"-1", "1", "9223372036854775807"} {
		t.Run(index, func(t *testing.T) {
			entry := writeSplashFile(t, t.TempDir(), "main.splash", "module main\nfn main() { println([42]["+index+"]) }\n")
			output, err := exec.Command(binary, "run", entry, "--backend", "vm").CombinedOutput()
			if err == nil || !strings.Contains(string(output), "SPLASH_RUNTIME_LIST_INDEX_OUT_OF_BOUNDS") {
				t.Fatalf("VM CLI returned %q, %v; want a stable list bounds error", output, err)
			}
		})
	}
}

func TestVM005ListBackendsPreserveLegacyNativeValues(t *testing.T) {
	for _, test := range []struct{ name, declarations, body, want string }{
		{name: "nested inferred lists", body: "println([[1], []])", want: "[[1] []]\n"},
		{name: "mixed iteration", body: "for item in [1, true] { println(item) }", want: "1\ntrue\n"},
		{name: "mixed indexed literal", body: "println([1, true][0])", want: "1\n"},
		{name: "integral float index", body: "println([42][0.0])", want: "42\n"},
		{
			name: "untyped nil slice argument", declarations: "fn ignore(items: List<Int>) -> Int { return 17 }\n",
			body: "println(ignore(none))", want: "17\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := "module main\n" + test.declarations + "fn main() {\n" + test.body + "\n}\n"
			entry := writeSplashFile(t, t.TempDir(), "main.splash", source)
			analyzed, err := analyzeProgram(entry)
			if err != nil {
				t.Fatal(err)
			}
			verified := requireVerified(t, analyzed)
			if got := runVM003GeneratedGo(t, verified); got != test.want {
				t.Fatalf("native Go printed %q; want %q", got, test.want)
			}
			var output bytes.Buffer
			err = verified.RunVM(&output, vm.Limits{Instructions: 100, Frames: 4})
			var unsupported *compiler.VMAdmissionError
			if !errors.As(err, &unsupported) || output.Len() != 0 {
				t.Fatalf("VM printed %q, returned %v; want admission error before output", output.String(), err)
			}
		})
	}
}

func TestVM005RejectsUnsupportedListOperandsBeforeOutput(t *testing.T) {
	binary := buildSplashCLI(t)
	for _, test := range []struct{ name, declarations, body, want string }{
		{name: "whole list output", body: "println([1])", want: "printing list values"},
		{name: "list comparison", body: "println([1] == [1])", want: "binary operators on lists"},
		{name: "list arithmetic", body: "println(1 + [1])", want: "binary operators on lists"},
		{name: "non-integer index", body: "println([1][true])", want: "list index must be Int"},
		{
			name: "mismatched typed argument", declarations: "fn accept(items: List<Int>) {}\n",
			body: "accept([false])", want: "list value boundary requires List<Int>",
		},
		{
			name: "surplus list argument", declarations: "fn accept() {}\n",
			body: "accept([1])", want: "call argument count must match the checked signature",
		},
		{
			name: "missing list argument", declarations: "fn accept(items: List<Int>) {}\n",
			body: "accept()", want: "call argument count must match the checked signature",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := "module main\n" + test.declarations + "fn main() {\nprintln(99)\n" + test.body + "\n}\n"
			entry := writeSplashFile(t, t.TempDir(), "main.splash", source)
			var output, diagnostic bytes.Buffer
			command := exec.Command(binary, "run", entry, "--backend", "vm")
			command.Stdout, command.Stderr = &output, &diagnostic
			err := command.Run()
			if err == nil || output.Len() != 0 || !strings.Contains(diagnostic.String(), "SPLASH_VM_UNSUPPORTED_SOURCE") ||
				!strings.Contains(diagnostic.String(), test.want) {
				t.Fatalf("VM printed %q, diagnosed %q, returned %v; want %q before output", output.String(), diagnostic.String(), err, test.want)
			}
		})
	}
}

func TestVM005ListElementLimit(t *testing.T) {
	binary := buildSplashCLI(t)
	for _, test := range []struct {
		name, want string
		count      int
	}{
		{"at limit", "42\n", ir.MaxListElements},
		{"over limit", fmt.Sprintf("VM lists support at most %d elements", ir.MaxListElements), ir.MaxListElements + 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := "module main\nfn main() { println([" + strings.Repeat("0,", test.count-1) + "42][" + fmt.Sprint(test.count-1) + "]) }\n"
			entry := writeSplashFile(t, t.TempDir(), "main.splash", source)
			output, err := exec.Command(binary, "run", entry, "--backend", "vm").CombinedOutput()
			if test.count == ir.MaxListElements {
				if err != nil || string(output) != test.want {
					t.Fatalf("VM CLI returned %q, %v; want %q", output, err, test.want)
				}
			} else if err == nil || !strings.Contains(string(output), test.want) {
				t.Fatalf("VM CLI returned %q, %v; want %q", output, err, test.want)
			}
		})
	}
}
