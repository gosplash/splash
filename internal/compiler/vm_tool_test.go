package compiler_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/compiler"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/safety"
	"gosplash.dev/splash/internal/vm"
)

const warehouseToolSource = `@containment(agent: "read_only")
module warehouse
expose stock
use std/inventory
fn private_stock(sku: Int) needs DB.read -> Int? { return inventory.lookup(sku) }
tool fn hidden_stock(sku: Int) needs DB.read -> Int? { return private_stock(sku) }
@sandbox(allow: [DB.read])
tool fn stock(sku: Int) needs DB.read -> Int? {
    println("stock")
    return private_stock(sku)
}
`

func TestVerifiedWarehouseToolChecksRoleSelectorAndInvocationGrant(t *testing.T) {
	verified := verify(t, analyze(t, writeSource(t, t.TempDir(), "warehouse.splash", warehouseToolSource)))
	grant := compiler.VMToolPermission{
		Role:        "warehouse-reader",
		Declaration: compiler.AuthorityFunctionID{Path: "warehouse.splash", Module: "warehouse", Name: "stock"},
	}
	var output bytes.Buffer
	runtime, err := verified.BindVMTool(&output, vm.Limits{Instructions: 100, Frames: 3}, grant)
	if err != nil {
		t.Fatal(err)
	}
	stock := map[int64]int64{17: 42, 19: 0}
	dispatches := 0
	foreign := foreignToolArgument(t)
	for _, test := range []struct {
		name, role, selector string
		arguments            []vm.Value
		scope                int64
		quantity             int64
		found                bool
		code                 vm.ErrorCode
	}{
		{"zero stock", grant.Role, "warehouse.stock", []vm.Value{{Kind: ir.Int, Int: 19}}, 19, 0, true, ""},
		{"miss", grant.Role, "warehouse.stock", []vm.Value{{Kind: ir.Int, Int: 18}}, 18, 0, false, ""},
		{"missing role", "", "warehouse.stock", []vm.Value{{Kind: ir.Int, Int: 17}}, 17, 0, false, vm.ToolInvocationDenied},
		{"wrong role", "warehouse-writer", "warehouse.stock", []vm.Value{{Kind: ir.Int, Int: 17}}, 17, 0, false, vm.ToolInvocationDenied},
		{"unknown selector", grant.Role, "warehouse.other", []vm.Value{{Kind: ir.Int, Int: 17}}, 17, 0, false, vm.ToolInvocationDenied},
		{"private selector", grant.Role, "warehouse.private_stock", []vm.Value{{Kind: ir.Int, Int: 17}}, 17, 0, false, vm.ToolInvocationDenied},
		{"hidden tool", grant.Role, "warehouse.hidden_stock", []vm.Value{{Kind: ir.Int, Int: 17}}, 17, 0, false, vm.ToolInvocationDenied},
		{"unqualified selector", grant.Role, "stock", []vm.Value{{Kind: ir.Int, Int: 17}}, 17, 0, false, vm.ToolInvocationDenied},
		{"wrong kind", grant.Role, "warehouse.stock", []vm.Value{{Kind: ir.Bool}}, 17, 0, false, vm.InvalidInvocation},
		{"wrong arity", grant.Role, "warehouse.stock", nil, 17, 0, false, vm.InvalidInvocation},
		{"foreign aggregate", grant.Role, "warehouse.stock", []vm.Value{foreign}, 17, 0, false, vm.InvalidInvocation},
		{"invalid SKU", grant.Role, "warehouse.stock", []vm.Value{{Kind: ir.Int}}, 17, 0, false, vm.HostInvalidRequest},
		{"wrong scope", grant.Role, "warehouse.stock", []vm.Value{{Kind: ir.Int, Int: 18}}, 17, 0, false, vm.HostOperationDenied},
		{"empty scope", grant.Role, "warehouse.stock", []vm.Value{{Kind: ir.Int, Int: 17}}, 0, 0, false, vm.HostOperationDenied},
		{"hit", grant.Role, "warehouse.stock", []vm.Value{{Kind: ir.Int, Int: 17}}, 17, 42, true, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			output.Reset()
			calls := 0
			lookup := vm.NewInventoryLookup(test.scope, stock)
			access := vm.InventoryAccess{GrantedSKU: test.scope, Lookup: func(sku int64) (int64, bool, error) {
				calls++
				dispatches++
				return lookup(sku)
			}}
			result, err := runtime.Invoke(test.role, test.selector, test.arguments, access)
			if test.code == "" {
				if err != nil || result.Quantity != test.quantity || result.Found != test.found || calls != 1 || output.String() != "stock\n" {
					t.Fatalf("invoke = %+v, output %q, %d calls, %v", result, output.String(), calls, err)
				}
				return
			}
			var fault *vm.Error
			if !errors.As(err, &fault) || fault.Code != test.code || calls != 0 || output.Len() != 0 || result != (vm.ToolResult{}) {
				t.Fatalf("denied invoke = %+v, output %q, %d calls, %v", result, output.String(), calls, err)
			}
		})
	}
	// Check immediately after the successful use of the same SKU.
	output.Reset()
	result, err := runtime.Invoke(grant.Role, "warehouse.stock", []vm.Value{{Kind: ir.Int, Int: 17}}, vm.InventoryAccess{})
	var fault *vm.Error
	if !errors.As(err, &fault) || fault.Code != vm.HostOperationDenied || output.Len() != 0 || result != (vm.ToolResult{}) || dispatches != 3 {
		t.Fatalf("empty inventory access = %+v, %q, %d total calls, %v", result, output.String(), dispatches, err)
	}
	output.Reset()
	result, err = runtime.Invoke(grant.Role, "warehouse.stock", []vm.Value{{Kind: ir.Int, Int: 17}}, vm.InventoryAccess{
		GrantedSKU: 17,
		Lookup: func(int64) (int64, bool, error) {
			dispatches++
			return 0, false, errors.New("inventory storage unavailable")
		},
	})
	if !errors.As(err, &fault) || fault.Code != vm.HostUnavailable || result != (vm.ToolResult{}) || dispatches != 4 || output.String() != "stock\n" {
		t.Fatalf("adapter failure = %+v, %q, %d total calls, %v", result, output.String(), dispatches, err)
	}
}

func TestBindVMToolRequiresVerifiedExactDeclaration(t *testing.T) {
	verified := verify(t, analyze(t, writeSource(t, t.TempDir(), "warehouse.splash", warehouseToolSource)))
	for _, permission := range []compiler.VMToolPermission{
		{Role: "reader", Declaration: compiler.AuthorityFunctionID{Path: "warehouse.splash", Module: "warehouse", Name: "private_stock"}},
		{Role: "reader", Declaration: compiler.AuthorityFunctionID{Path: "warehouse.splash", Module: "warehouse", Name: "hidden_stock"}},
		{Role: "reader", Declaration: compiler.AuthorityFunctionID{Path: "elsewhere.splash", Module: "warehouse", Name: "stock"}},
		{Declaration: compiler.AuthorityFunctionID{Path: "warehouse.splash", Module: "warehouse", Name: "stock"}},
	} {
		runtime, err := verified.BindVMTool(nil, vm.Limits{}, permission)
		var fault *vm.Error
		if runtime != nil || !errors.As(err, &fault) || fault.Code != vm.ToolInvocationDenied {
			t.Fatalf("bind with %+v = %v, %v", permission, runtime, err)
		}
	}
	if runtime, err := (&compiler.VerifiedProgram{}).BindVMTool(nil, vm.Limits{}, compiler.VMToolPermission{}); runtime != nil || !errors.Is(err, compiler.ErrUnverifiedProgram) {
		t.Fatalf("bind with zero verified handle = %v, %v", runtime, err)
	}
	for _, tool := range []*compiler.VMToolRuntime{nil, {}} {
		result, err := tool.Invoke("reader", "warehouse.stock", nil, vm.InventoryAccess{})
		var fault *vm.Error
		if !errors.As(err, &fault) || fault.Code != vm.ToolInvocationDenied || result != (vm.ToolResult{}) {
			t.Fatalf("unbound handle invocation = %+v, %v", result, err)
		}
	}
}

func TestWarehouseToolRemainsSubjectToSourcePolicy(t *testing.T) {
	for _, test := range []struct {
		name, source, rule string
		err                error
	}{
		{"sandbox", `module warehouse
use std/inventory
@sandbox(deny: [DB.read])
tool fn stock(sku: Int) needs DB.read -> Int? { return inventory.lookup(sku) }
`, "sandbox.denied_effect", safety.ErrRejected},
		{"containment", `@containment(agent: "none")
module warehouse
use std/inventory
tool fn stock(sku: Int) needs DB.read -> Int? { return inventory.lookup(sku) }
`, "containment.none", safety.ErrRejected},
		{"classified return", `module warehouse
use std/inventory
type Secret { @sensitive quantity: Int }
tool fn stock(sku: Int) needs DB.read -> Secret { return Secret { quantity: inventory.lookup(sku) ?? 0 } }
`, "tool.classified_return", safety.ErrRejected},
		{"unknown target", `module warehouse
use std/inventory
tool fn stock(sku: Int, helper: fn(Int) -> Int) needs DB.read -> Int? {
    let query = helper(sku)
    return inventory.lookup(query)
}
`, "coverage.required_source", safety.ErrIndeterminate},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := writeSource(t, t.TempDir(), "warehouse.splash", test.source)
			verified, report, err := compiler.Verify(analyze(t, path))
			findings := report.Violations
			if test.err == safety.ErrIndeterminate {
				findings = report.Incomplete
			}
			if verified != nil || !errors.Is(err, test.err) || len(findings) != 1 || findings[0].PolicyRuleID != test.rule {
				t.Fatalf("verification = %v, %+v, %v", verified, report, err)
			}
		})
	}
}

func foreignToolArgument(t *testing.T) vm.Value {
	t.Helper()
	path := writeSource(t, t.TempDir(), "foreign.splash", `module foreign
type Stock { quantity: Int }
fn value() -> Stock { return Stock { quantity: 17 } }
fn main() {}
`)
	program, err := verify(t, analyze(t, path)).LowerVM()
	if err != nil {
		t.Fatal(err)
	}
	code, err := bytecode.Lower(program)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := vm.New(code, nil, vm.Limits{Instructions: 100, Frames: 1})
	if err != nil {
		t.Fatal(err)
	}
	value, err := runtime.Invoke(0, nil)
	if err != nil {
		t.Fatal(err)
	}
	value.Kind, value.Int = ir.Int, 17
	return value
}

func TestWarehouseToolCannotDispatchASiblingSKU(t *testing.T) {
	path := writeSource(t, t.TempDir(), "warehouse.splash", `module warehouse
use std/inventory
tool fn stock(sku: Int) needs DB.read -> Int? { return inventory.lookup(sku + 1) }
`)
	verified := verify(t, analyze(t, path))
	permission := compiler.VMToolPermission{Role: "reader", Declaration: compiler.AuthorityFunctionID{
		Path: "warehouse.splash", Module: "warehouse", Name: "stock",
	}}
	var output bytes.Buffer
	runtime, err := verified.BindVMTool(&output, vm.Limits{Instructions: 100, Frames: 1}, permission)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	adapter := vm.NewInventoryLookup(17, map[int64]int64{17: 42, 18: 99})
	access := vm.InventoryAccess{GrantedSKU: 17, Lookup: func(sku int64) (int64, bool, error) {
		calls++
		return adapter(sku)
	}}
	result, err := runtime.Invoke(permission.Role, "warehouse.stock", []vm.Value{{Kind: ir.Int, Int: 17}}, access)
	var fault *vm.Error
	if !errors.As(err, &fault) || fault.Code != vm.HostOperationDenied || fault.InstructionCount == 0 ||
		calls != 0 || output.Len() != 0 || result != (vm.ToolResult{}) {
		t.Fatalf("sibling SKU invoke = %+v, output %q, %d calls, %v", result, output.String(), calls, err)
	}
}

func TestWarehouseToolRejectsCollidingSelectors(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"west.splash", "east.splash"} {
		writeSource(t, dir, name, `module warehouse
use std/inventory
tool fn stock(sku: Int) needs DB.read -> Int? { return inventory.lookup(sku) }
`)
	}
	path := writeSource(t, dir, "main.splash", `module app
use west as west
use east as east
`)
	verified := verify(t, analyze(t, path))
	permission := compiler.VMToolPermission{Role: "reader", Declaration: compiler.AuthorityFunctionID{
		Path: "west.splash", Module: "warehouse", Name: "stock",
	}}
	runtime, err := verified.BindVMTool(nil, vm.Limits{}, permission)
	if runtime != nil || err == nil || !strings.Contains(err.Error(), `duplicate tool export selector "warehouse.stock"`) {
		t.Fatalf("colliding tool bind = %v, %v", runtime, err)
	}
}

func TestWarehouseToolBindingIsIndependentOfUnrelatedTool(t *testing.T) {
	dir := t.TempDir()
	writeSource(t, dir, "status.splash", `module status
tool fn health() -> Bool { return true }
`)
	path := writeSource(t, dir, "warehouse.splash", `module warehouse
use status
use std/inventory
tool fn stock(sku: Int) needs DB.read -> Int? { return inventory.lookup(sku) }
`)
	verified := verify(t, analyze(t, path))
	permission := compiler.VMToolPermission{
		Role:        "reader",
		Declaration: compiler.AuthorityFunctionID{Path: "warehouse.splash", Module: "warehouse", Name: "stock"},
	}
	handle, err := verified.BindVMTool(nil, vm.Limits{Instructions: 100, Frames: 2}, permission)
	if err != nil {
		t.Fatal(err)
	}
	access := vm.InventoryAccess{GrantedSKU: 7, Lookup: vm.NewInventoryLookup(7, map[int64]int64{7: 21})}
	result, err := handle.Invoke(permission.Role, "warehouse.stock", []vm.Value{{Kind: ir.Int, Int: 7}}, access)
	if err != nil || result != (vm.ToolResult{Quantity: 21, Found: true}) {
		t.Fatalf("selected tool invocation = %+v, %v", result, err)
	}
	if _, err := handle.Invoke(permission.Role, "status.health", nil, vm.InventoryAccess{}); err == nil {
		t.Fatal("unrelated tool was callable through the inventory binding")
	}
}
