package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"gosplash.dev/splash/internal/ir"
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
