package main

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestVMNestedAndOptionalListsAcrossTypedBoundaries(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", `module app
type Parcel {
    groups: List<List<Int>>
    rechecks: List<Int>?
}
fn missing() -> List<Int>? { return none }
fn saved() -> List<Int>? { return [] }
fn seed() -> List<List<Int>> { return [[], [5]] }
fn fallback() -> List<Int> { println("fallback") return [17] }
fn display(groups: List<List<Int>>) {
    for row in groups {
        for item in row { println(item) }
    }
}
fn show(parcel: Parcel) {
    display(parcel.groups)
    for item in (parcel.rechecks ?? fallback()) { println(item) }
}
fn main() {
    let groups: List<List<Int>> = [[], [7]]
    display([[], [8]])
    show(Parcel { groups: groups, rechecks: [9] })
    show(Parcel { rechecks: missing(), groups: seed() })
    for item in (saved() ?? fallback()) { println(item) }
    for item in (missing() ?? []) { println(item) }
}
`)
	binary, emptyPath := buildSplashCLI(t), t.TempDir()
	const want = "8\n7\n9\n5\nfallback\n17\n"
	for _, test := range []struct{ slots, diagnostic string }{
		{"30", ""},
		{"29", "SPLASH_VM_AGGREGATE_SLOT_LIMIT: aggregate construction needs 1 slots with 0 remaining"},
	} {
		t.Run(test.slots, func(t *testing.T) {
			command := exec.Command(binary, "run", entry, "--backend", "vm", "--max-aggregate-slots", test.slots)
			command.Env = append(os.Environ(), "PATH="+emptyPath)
			var stdout, stderr bytes.Buffer
			command.Stdout, command.Stderr = &stdout, &stderr
			err := command.Run()
			if stdout.String() != want || test.diagnostic == "" && (err != nil || stderr.Len() != 0) ||
				test.diagnostic != "" && (err == nil || !strings.Contains(stderr.String(), test.diagnostic)) {
				t.Fatalf("VM returned %v, stdout %q and stderr %q, want stdout %q and diagnostic %q", err, &stdout, &stderr, want, test.diagnostic)
			}
		})
	}
}

func TestVMCompositeRecordFieldsPermitFiniteRecursiveValues(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", `module app
type Node {
    tag: Int
    groups: List<List<Node>>
    rechecks: List<List<Node>>?
}
fn main() {
    let leaf = Node { groups: [[]], rechecks: none, tag: 7 }
    let root = Node { tag: 8, rechecks: [[leaf]], groups: [[leaf]] }
    println(root.groups[0][0].tag)
    println((root.rechecks ?? [])[0][0].tag)
    for group in (leaf.rechecks ?? [[]]) {
        for item in group { println(item.tag) }
    }
}
`)
	command := exec.Command(buildSplashCLI(t), "run", entry, "--backend", "vm")
	command.Env = append(os.Environ(), "PATH="+t.TempDir())
	output, err := command.CombinedOutput()
	if want := "7\n7\n"; err != nil || string(output) != want {
		t.Fatalf("VM returned %q, %v, want %q", output, err, want)
	}
}

func TestVMNestedListsRejectSameNamedNominalElement(t *testing.T) {
	dir := t.TempDir()
	for _, module := range []string{"east", "west"} {
		writeSplashFile(t, dir, module+".splash", "module "+module+"\ntype Stock { amount: Int }\n")
	}
	entry := writeSplashFile(t, dir, "main.splash", `module app
use east as origin
use west as other
fn main() {
    println("unreachable")
    let groups: List<List<origin.Stock>> = [[origin.Stock { amount: 2 }], [other.Stock { amount: 3 }]]
}
`)
	command := exec.Command(buildSplashCLI(t), "run", entry, "--backend", "vm")
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	if err == nil || stdout.Len() != 0 || !strings.Contains(stderr.String(), "SPLASH_VM_UNSUPPORTED_SOURCE: list value boundary requires") {
		t.Fatalf("VM returned %v, stdout %q, stderr %q, want nominal element rejection before dispatch", err, &stdout, &stderr)
	}
}
