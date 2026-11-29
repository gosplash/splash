package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/vm"
)

func TestVM005NestedRecordsPreserveIdentityAndSourceOrder(t *testing.T) {
	dir := t.TempDir()
	for _, module := range []string{"east", "west"} {
		writeSplashFile(t, dir, module+".splash", `module `+module+`
expose Stock
type Stock { quantity: Int }
`)
	}
	entry := writeSplashFile(t, dir, "main.splash", `module main
use east as e
use west as w

type Shipment { item: Item }
type Item {
    east_stock: e.Stock
    west_stock: w.Stock
}

fn east_stock() -> e.Stock {
    println("east")
    return e.Stock { quantity: 4 }
}

fn west_stock() -> w.Stock {
    println("west")
    return w.Stock { quantity: 7 }
}

fn unpack(shipment: Shipment) -> Item {
    return shipment.item
}

fn main() {
    let shipment = Shipment { item: Item { west_stock: west_stock(), east_stock: east_stock() } }
    let item = unpack(shipment)
    println(item.east_stock.quantity)
    println(item.west_stock.quantity)
}
`)
	analyzed, err := analyzeProgram(entry)
	if err != nil {
		t.Fatal(err)
	}
	program, err := requireVerified(t, analyzed).LowerVM()
	if err != nil {
		t.Fatal(err)
	}
	if len(program.Records) != 4 || len(program.Records[3].Fields) != 2 {
		t.Fatalf("unexpected record table: %+v", program.Records)
	}
	eastKind, westKind := program.Records[3].Fields[0], program.Records[3].Fields[1]
	if eastKind == westKind || eastKind < ir.RecordBase || westKind < ir.RecordBase {
		t.Fatalf("same-shaped imported types lost their nominal identities: %s, %s", eastKind, westKind)
	}
	command := exec.Command(buildSplashCLI(t), "run", entry, "--backend", "vm")
	command.Env = append(os.Environ(), "PATH="+t.TempDir())
	output, err := command.CombinedOutput()
	if want := "west\neast\n4\n7\n"; err != nil || string(output) != want {
		t.Fatalf("VM CLI returned %q, %v; want %q", output, err, want)
	}
}

func TestVM005RejectsRecursiveRecordSchemasBeforeOutput(t *testing.T) {
	for _, test := range []struct{ name, schema string }{
		{"self cycle", "type First { child: First }"},
		{"mutual cycle", "type First { child: Second }\ntype Second { parent: First }"},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := writeSplashFile(t, t.TempDir(), "main.splash", "module main\n"+test.schema+"\nfn main() { println(1) }\n")
			analyzed, err := analyzeProgram(path)
			if err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			err = requireVerified(t, analyzed).RunVM(&output, vm.Limits{Instructions: 100, Frames: 2})
			var invalid *ir.ValidationError
			if !errors.As(err, &invalid) || !strings.Contains(invalid.Detail, "recursive record schema") || output.Len() != 0 {
				t.Fatalf("want recursive schema rejection before output; got %v, output %q", err, output.String())
			}
		})
	}
}
