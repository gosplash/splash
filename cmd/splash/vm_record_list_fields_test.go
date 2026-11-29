package main

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestVMRecordListFieldsPreserveOrderAndBudget(t *testing.T) {
	dir := t.TempDir()
	writeSplashFile(t, dir, "inventory.splash", `module inventory
type Line { quantity: Int }
`)
	entry := writeSplashFile(t, dir, "main.splash", `module main
use inventory as stock
type Batch {
    previous: List<stock.Line>
    current: List<stock.Line>
    sequence: Int
}
fn trace(value: Int) -> Int {
    println(value)
    return value
}
fn read(items: List<stock.Line>) -> List<stock.Line> {
    println("items")
    return items
}
fn main() {
    let items = [stock.Line { quantity: trace(3) }, stock.Line { quantity: trace(4) }]
    let batch = Batch { sequence: trace(5), current: read(items), previous: [] }
    for item in batch.previous { println(-1) }
    for item in batch.current { println(item.quantity) }
    println(batch.current[0].quantity)
    println(batch.sequence)
}
`)
	binary := buildSplashCLI(t)
	emptyPath := t.TempDir()
	for _, test := range []struct{ name, slots, stdout, diagnostic string }{
		{"exact slots", "12", "3\n4\n5\nitems\n3\n4\n3\n5\n", ""},
		{"one slot short", "11", "3\n4\n5\nitems\n", "SPLASH_VM_AGGREGATE_SLOT_LIMIT: aggregate construction needs 4 slots with 3 remaining"},
	} {
		t.Run(test.name, func(t *testing.T) {
			command := exec.Command(binary, "run", entry, "--backend", "vm", "--max-aggregate-slots", test.slots)
			command.Env = append(os.Environ(), "PATH="+emptyPath)
			var stdout, stderr bytes.Buffer
			command.Stdout, command.Stderr = &stdout, &stderr
			err := command.Run()
			if stdout.String() != test.stdout || test.diagnostic == "" && (err != nil || stderr.Len() != 0) ||
				test.diagnostic != "" && (err == nil || !strings.Contains(stderr.String(), test.diagnostic)) {
				t.Fatalf("VM returned %v, stdout %q and stderr %q; want stdout %q and diagnostic %q", err, &stdout, &stderr, test.stdout, test.diagnostic)
			}
		})
	}
}

func TestVMRecordListFieldsPermitFiniteRecursiveValues(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", `module main
type Node {
    value: Int
    children: List<Node>
}
type Parent { child: Child }
type Child {
    value: Int
    parents: List<Parent>
}
fn main() {
    let leaf = Node { value: 7, children: [] }
    let root = Node { children: [leaf], value: 10 }
    for node in root.children {
        println(node.value)
        for ignored in node.children { println(-1) }
    }
    let member = Child { value: 21, parents: [] }
    let owner = Parent { child: member }
    let tree = Child { parents: [owner], value: 33 }
    println(tree.parents[0].child.value)
    for ignored in tree.parents[0].child.parents { println(-1) }
}
`)
	command := exec.Command(buildSplashCLI(t), "run", entry, "--backend", "vm")
	command.Env = append(os.Environ(), "PATH="+t.TempDir())
	output, err := command.CombinedOutput()
	if want := "7\n21\n"; err != nil || string(output) != want {
		t.Fatalf("VM returned %q, %v; want %q", output, err, want)
	}
}

func TestVMRecordListFieldsRejectWrongNominalListBeforeOutput(t *testing.T) {
	dir := t.TempDir()
	for _, module := range []string{"east", "west"} {
		writeSplashFile(t, dir, module+".splash", "module "+module+"\ntype Line { quantity: Int }\n")
	}
	writeSplashFile(t, dir, "delivery.splash", `module delivery
use east as origin
type Shipment { lines: List<origin.Line> }
`)
	entry := writeSplashFile(t, dir, "main.splash", `module main
use delivery
use west as other
fn main() {
    println(99)
    let shipment = Shipment { lines: [other.Line { quantity: 5 }] }
}
`)
	command := exec.Command(buildSplashCLI(t), "run", entry, "--backend", "vm")
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	if err == nil || stdout.Len() != 0 || !strings.Contains(stderr.String(), `SPLASH_VM_UNSUPPORTED_SOURCE: record field "lines" requires List<origin.Line>`) {
		t.Fatalf("VM returned %v, stdout %q, stderr %q; want nominal list field admission error", err, &stdout, &stderr)
	}
}

func TestVMRecordListFieldsRejectUnsupportedElementAndFieldShapes(t *testing.T) {
	binary := buildSplashCLI(t)
	for _, annotation := range []string{"List<Int?>", "List<List<Int?>>", "List<Line<Int>>", "List<List<Line<Int>>>"} {
		t.Run(annotation, func(t *testing.T) {
			source := "module main\ntype Line { quantity: Int }\ntype Batch { field: " + annotation + " }\nfn main() { println(42) }\n"
			entry := writeSplashFile(t, t.TempDir(), "main.splash", source)
			command := exec.Command(binary, "run", entry, "--backend", "vm")
			var stdout, stderr bytes.Buffer
			command.Stdout, command.Stderr = &stdout, &stderr
			err := command.Run()
			if err == nil || stdout.Len() != 0 || !strings.Contains(stderr.String(), "SPLASH_VM_UNSUPPORTED_SOURCE") {
				t.Fatalf("VM returned %v, stdout %q, stderr %q; want field admission error", err, &stdout, &stderr)
			}
		})
	}
}
