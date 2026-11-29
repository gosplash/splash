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

func TestVMCompositeOrderBatch(t *testing.T) {
	dir := t.TempDir()
	writeSplashFile(t, dir, "sales.splash", `module sales
expose Line, Order, print_order

type Line { units: Int unit_cents: Int }
type Order { id: String count: Int lines: List<Line> }
type Totals { units: Int cents: Int }

fn quote(lines: List<Line>, count: Int) -> Totals {
    if count == 0 { return Totals { units: 0, cents: 0 } }
    let line = lines[count - 1]
    let rest = quote(lines, count - 1)
    return Totals { units: rest.units + line.units, cents: rest.cents + line.units * line.unit_cents }
}

fn print_order(order: Order) {
    let totals = quote(order.lines, order.count)
    println(order.id)
    println(totals.units)
    println(totals.cents)
}
`)
	entry := writeSplashFile(t, dir, "main.splash", `module app
use sales
type Batch { groups: List<List<sales.Order>> rechecks: List<sales.Order>? }

fn no_rechecks() -> List<sales.Order> {
    println("no rechecks")
    return []
}

fn run_batch(batch: Batch) {
    for group in batch.groups {
        for order in group { sales.print_order(order) }
    }
    for order in (batch.rechecks ?? no_rechecks()) { sales.print_order(order) }
}

fn main() {
    let first = sales.Order { id: "A", count: 2, lines: [
        sales.Line { units: 2, unit_cents: 125 }, sales.Line { units: 3, unit_cents: 40 }
    ] }
    let second = sales.Order { id: "B", count: 1, lines: [sales.Line { units: 4, unit_cents: 70 }] }
    run_batch(Batch { rechecks: [first], groups: [[first, second], []] })
    run_batch(Batch { groups: [], rechecks: none })
}
`)
	binary, emptyPath := buildSplashCLI(t), t.TempDir()
	// A has five units for 2*125 + 3*40 cents. B has four units for 4*70.
	const want = "A\n5\n370\nB\n4\n280\nA\n5\n370\nno rechecks\n"
	// Orders cost 22 slots, batches cost 16, and quotes cost 24. The
	// absent recheck's fallback needs one more slot for its empty list.
	for _, test := range []struct{ slots, diagnostic string }{
		{"63", ""},
		{"62", "SPLASH_VM_AGGREGATE_SLOT_LIMIT: aggregate construction needs 1 slots with 0 remaining"},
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
