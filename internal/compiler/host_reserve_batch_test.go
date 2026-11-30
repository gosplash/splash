package compiler_test

import (
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/compiler"
	"gosplash.dev/splash/internal/hostops"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/safety"
	"gosplash.dev/splash/internal/vm"
)

const reservationBatchSource = `module warehouse
use std/inventory as stock
@sandbox(allow: [DB.write])
fn main() needs DB.write { println(stock.reserve_batch([17, 23], [3, 4]) ?? -1) }
`

func TestInventoryBatchCheckedHostImportAndOperandTypes(t *testing.T) {
	source := `module warehouse
use std/inventory as stock
fn quantities() -> List<Int>? { return none }
fn main() needs DB.read, DB.write {
    println(stock.lookup(17) ?? -1)
    println(stock.reserve(17, 3) ?? -1)
    println(stock.reserve_batch([17, 23], quantities() ?? [3, 4]) ?? -1)
    println(stock.reserve_batch([17], [3]) ?? -1)
}
`
	verified := verifiedReservation(t, source)
	program, err := verified.LowerVM()
	if err != nil {
		t.Fatal(err)
	}
	code, err := bytecode.Lower(program)
	if err != nil {
		t.Fatal(err)
	}
	batchImport := ir.HostImport{
		Contract: hostops.Contract{Name: "inventory.reserve_batch", Version: 1},
		Params:   [2]ir.Kind{ir.ListKind(ir.Int), ir.ListKind(ir.Int)},
		Result:   ir.IntOptional, Capability: "DB.write",
	}
	if len(program.HostImports) != 3 || !slices.Equal(program.HostImports, code.HostImports) ||
		!slices.Contains(code.HostImports, batchImport) {
		t.Fatalf("imports = %v, lowered = %v", program.HostImports, code.HostImports)
	}
	batchIndex := slices.Index(program.HostImports, batchImport)
	program.HostImports[batchIndex].Params[1] = ir.ListKind(ir.Bool)
	code.HostImports[batchIndex].Params[1] = ir.ListKind(ir.Bool)
	if ir.Validate(program) == nil || bytecode.Validate(code) == nil {
		t.Fatal("accepted a batch host import with a noncanonical parameter type")
	}
	batchOnly := verifiedReservation(t, reservationBatchSource)
	for _, emit := range []func() (string, error){batchOnly.EmitGo, batchOnly.EmitExecutableGo} {
		if _, err := emit(); err == nil || !strings.Contains(err.Error(), "Go backend does not support inventory.reserve_batch") {
			t.Fatalf("Go emission error = %v", err)
		}
	}
}

func TestInventoryBatchRequiresCheckedWriteEffect(t *testing.T) {
	for _, change := range []struct{ before, after string }{
		{"needs DB.write", ""},
		{"allow: [DB.write]", "allow: [DB.read]"},
	} {
		source := strings.Replace(reservationBatchSource, change.before, change.after, 1)
		program := analyze(t, writeSource(t, t.TempDir(), "main.splash", source))
		verified, report, err := compiler.Verify(program)
		if verified != nil || !errors.Is(err, safety.ErrRejected) || len(report.Violations) != 1 ||
			!strings.Contains(report.Violations[0].Message, "DB.write") {
			t.Fatalf("verification = %v, %+v, %v", verified, report, err)
		}
		if change.after == "" && !strings.Contains(report.Violations[0].Message, "inventory.reserve_batch@1") {
			t.Fatalf("violation lacks versioned operation evidence: %+v", report.Violations)
		}
	}
}

func TestInventoryBatchRejectsMalformedSourceOperands(t *testing.T) {
	for _, test := range []struct{ call, detail string }{
		{"stock.reserve_batch([17])", "requires two List<Int> arguments"},
		{"stock?.reserve_batch([17], [3])", "requires two List<Int> arguments"},
		{"stock.reserve_batch(17, [3])", "requires List<Int>, got Int"},
		{"stock.reserve_batch([17], [true])", "requires List<Int>, got List<Bool>"},
		{"stock.reserve_batch([17, true], [3, 4])", "requires Int list elements, got Bool"},
	} {
		t.Run(test.call, func(t *testing.T) {
			source := strings.Replace(reservationBatchSource, "stock.reserve_batch([17, 23], [3, 4])", test.call, 1)
			path := writeSource(t, t.TempDir(), "main.splash", source)
			program, diagnostics, err := compiler.Analyze(path)
			if program != nil || err == nil || len(diagnostics) != 1 || !strings.Contains(diagnostics[0].Message, test.detail) {
				t.Fatalf("analysis = %v, %+v, %v", program, diagnostics, err)
			}
		})
	}
}

func TestInventoryBatchOrdinaryVMRunHasNoGrant(t *testing.T) {
	verified := verifiedReservation(t, reservationBatchSource)
	requireReservationError(t, verified.RunVM(io.Discard, reservationLimits), vm.HostOperationDenied, false)
}
