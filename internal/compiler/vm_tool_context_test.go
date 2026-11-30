package compiler_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"gosplash.dev/splash/internal/compiler"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/vm"
)

const scopedReader = "warehouse-reader"
const scopedTool = "warehouse.stock"

func bindScopedRead(t *testing.T, source string, limits vm.Limits, output *bytes.Buffer) *compiler.VMToolRuntime {
	t.Helper()
	verified := verify(t, analyze(t, writeSource(t, t.TempDir(), "warehouse.splash", source)))
	tool, err := verified.BindVMTool(output, limits, compiler.VMToolPermission{Role: scopedReader,
		Declaration: compiler.AuthorityFunctionID{Path: "warehouse.splash", Module: "warehouse", Name: "stock"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return tool
}

func requireToolContextFault(t *testing.T, result vm.ToolResult, err error, code vm.ErrorCode) *vm.Error {
	t.Helper()
	var fault *vm.Error
	if result != (vm.ToolResult{}) || !errors.As(err, &fault) || fault.Code != code {
		t.Fatalf("tool result = %+v, error %v, want zero result and %s", result, err, code)
	}
	return fault
}

func TestScopedReadContextStopsBeforeDispatch(t *testing.T) {
	var output bytes.Buffer
	tool := bindScopedRead(t, warehouseToolSource, vm.Limits{Instructions: 100, Frames: 3}, &output)
	args := []vm.Value{{Kind: ir.Int, Int: 17}}
	calls := 0
	access := vm.InventoryAccessContext{GrantedSKU: 17, Lookup: func(context.Context, int64) (int64, bool, error) {
		calls++
		return 42, true, nil
	}}
	closed, cancel := context.WithCancel(t.Context())
	cancel()
	expired, release := context.WithDeadline(t.Context(), time.Time{})
	defer release()
	for _, example := range []struct {
		ctx  context.Context
		want error
	}{{closed, context.Canceled}, {expired, context.DeadlineExceeded}} {
		result, err := tool.InvokeContext(example.ctx, scopedReader, scopedTool, args, access)
		if result != (vm.ToolResult{}) || err != example.want || calls != 0 || output.Len() != 0 {
			t.Fatalf("closed read = %+v, %v, %d calls, output %q, want %v", result, err, calls, &output, example.want)
		}
	}
	result, err := tool.InvokeContext(nil, scopedReader, scopedTool, args, access)
	requireToolContextFault(t, result, err, vm.InvalidInvocation)
	if calls != 0 || output.Len() != 0 {
		t.Fatalf("nil context dispatched %d calls and wrote %q", calls, &output)
	}
}

func TestScopedReadContextCancelsAdapterAndDiscardsResult(t *testing.T) {
	var output bytes.Buffer
	tool := bindScopedRead(t, warehouseToolSource, vm.Limits{Instructions: 100, Frames: 3}, &output)
	args := []vm.Value{{Kind: ir.Int, Int: 17}}
	for _, example := range []struct {
		name        string
		providerErr error
	}{{"adapter error", errors.New("fixture adapter detail")}, {"completed read", nil}} {
		t.Run(example.name, func(t *testing.T) {
			output.Reset()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			type startedLookup struct {
				ctx context.Context
				sku int64
			}
			type outcome struct {
				result vm.ToolResult
				err    error
			}
			started, returned := make(chan startedLookup, 1), make(chan outcome, 1)
			go func() {
				result, err := tool.InvokeContext(ctx, scopedReader, scopedTool, args, vm.InventoryAccessContext{
					GrantedSKU: 17, Lookup: func(passed context.Context, sku int64) (int64, bool, error) {
						started <- startedLookup{passed, sku}
						if passed != ctx {
							return 0, false, errors.New("wrong fixture context")
						}
						<-passed.Done()
						return 42, true, example.providerErr
					},
				})
				returned <- outcome{result, err}
			}()
			select {
			case lookup := <-started:
				if lookup.ctx != ctx || lookup.sku != 17 {
					t.Fatalf("lookup context or SKU changed: %+v", lookup)
				}
			case done := <-returned:
				t.Fatalf("returned before lookup: %+v", done)
			case <-time.After(5 * time.Second):
				t.Fatal("lookup did not start")
			}
			cancel()
			select {
			case done := <-returned:
				if done.result != (vm.ToolResult{}) || done.err != context.Canceled || output.String() != "stock\n" {
					t.Fatalf("canceled lookup = %+v, output %q", done, &output)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("lookup did not return after cancellation")
			}
		})
	}
	output.Reset()
	result, err := tool.InvokeContext(t.Context(), scopedReader, scopedTool, args, vm.InventoryAccessContext{
		GrantedSKU: 17, Lookup: func(context.Context, int64) (int64, bool, error) { return 42, true, nil },
	})
	if err != nil || result != (vm.ToolResult{Quantity: 42, Found: true}) || output.String() != "stock\n" {
		t.Fatalf("fresh lookup = %+v, %v, output %q", result, err, &output)
	}
}

func TestScopedReadContextPreservesAuthorityAndBudgets(t *testing.T) {
	var output bytes.Buffer
	limits := vm.Limits{Instructions: 100, Frames: 3}
	tool := bindScopedRead(t, warehouseToolSource, limits, &output)
	args := []vm.Value{{Kind: ir.Int, Int: 17}}
	calls := 0
	lookup := func(context.Context, int64) (int64, bool, error) { calls++; return 42, true, nil }
	for _, example := range []struct {
		name, role, selector string
		args                 []vm.Value
		scope                int64
		code                 vm.ErrorCode
	}{
		{"role", "warehouse-writer", scopedTool, args, 17, vm.ToolInvocationDenied},
		{"selector", scopedReader, "stock", args, 17, vm.ToolInvocationDenied},
		{"arity", scopedReader, scopedTool, nil, 17, vm.InvalidInvocation},
		{"type", scopedReader, scopedTool, []vm.Value{{Kind: ir.Bool}}, 17, vm.InvalidInvocation},
		{"invalid SKU", scopedReader, scopedTool, []vm.Value{{Kind: ir.Int}}, 17, vm.HostInvalidRequest},
		{"ungranted SKU", scopedReader, scopedTool, args, 0, vm.HostOperationDenied},
		{"different SKU", scopedReader, scopedTool, args, 18, vm.HostOperationDenied},
	} {
		t.Run(example.name, func(t *testing.T) {
			result, err := tool.InvokeContext(t.Context(), example.role, example.selector, example.args,
				vm.InventoryAccessContext{GrantedSKU: example.scope, Lookup: lookup})
			requireToolContextFault(t, result, err, example.code)
			if calls != 0 || output.Len() != 0 {
				t.Fatalf("denied call dispatched %d times and wrote %q", calls, &output)
			}
		})
	}
	sibling := strings.Replace(warehouseToolSource, "return inventory.lookup(sku)", "return inventory.lookup(sku + 1)", 1)
	list := strings.Replace(warehouseToolSource, "return inventory.lookup(sku)", "let items = [sku]\n    return inventory.lookup(items[0])", 1)
	noSlots := uint64(0)
	for _, example := range []struct {
		name, source string
		limits       vm.Limits
		code         vm.ErrorCode
	}{
		{"sibling SKU", sibling, limits, vm.HostOperationDenied},
		{"instructions", warehouseToolSource, vm.Limits{Frames: 3}, vm.InstructionLimit},
		{"frames", warehouseToolSource, vm.Limits{Instructions: 100}, vm.FrameLimit},
		{"aggregate slots", list, vm.Limits{Instructions: 100, Frames: 3, AggregateSlots: &noSlots}, vm.AggregateSlotLimit},
	} {
		t.Run(example.name, func(t *testing.T) {
			limited := bindScopedRead(t, example.source, example.limits, &output)
			result, err := limited.InvokeContext(t.Context(), scopedReader, scopedTool, args,
				vm.InventoryAccessContext{GrantedSKU: 17, Lookup: lookup})
			requireToolContextFault(t, result, err, example.code)
			if calls != 0 {
				t.Fatalf("unexpected adapter calls: %d", calls)
			}
		})
	}
}

func TestScopedReadContextPreservesOrdinaryAdapterOutcomes(t *testing.T) {
	var output bytes.Buffer
	tool := bindScopedRead(t, warehouseToolSource, vm.Limits{Instructions: 100, Frames: 3}, &output)
	args := []vm.Value{{Kind: ir.Int, Int: 17}}
	for _, example := range []struct {
		name     string
		quantity int64
		found    bool
		returned error
		code     vm.ErrorCode
		detail   string
	}{
		{"zero stock", 0, true, nil, "", ""},
		{"miss", 0, false, nil, "", ""},
		{"sanitized provider error", 0, false, errors.New("fixture provider detail"), vm.HostUnavailable, "inventory.lookup adapter failed"},
		{"active context with provider cancellation", 0, false, context.Canceled, vm.HostUnavailable, "inventory.lookup adapter failed"},
		{"invalid quantity", -1, true, nil, vm.HostInvalidResponse, "inventory.lookup adapter returned an invalid quantity"},
		{"invalid miss", 3, false, nil, vm.HostInvalidResponse, "inventory.lookup adapter returned an invalid quantity"},
	} {
		t.Run(example.name, func(t *testing.T) {
			result, err := tool.InvokeContext(t.Context(), scopedReader, scopedTool, args, vm.InventoryAccessContext{
				GrantedSKU: 17, Lookup: func(context.Context, int64) (int64, bool, error) {
					return example.quantity, example.found, example.returned
				},
			})
			if example.code == "" {
				if err != nil || result != (vm.ToolResult{Quantity: example.quantity, Found: example.found}) {
					t.Fatalf("ordinary result = %+v, %v", result, err)
				}
			} else if fault := requireToolContextFault(t, result, err, example.code); fault.Detail != example.detail {
				t.Fatalf("unexpected adapter fault detail: %q", fault.Detail)
			}
		})
	}
	result, err := tool.InvokeContext(t.Context(), scopedReader, scopedTool, args, vm.InventoryAccessContext{GrantedSKU: 17})
	if fault := requireToolContextFault(t, result, err, vm.HostUnavailable); fault.Detail != "inventory.lookup adapter is unavailable" {
		t.Fatalf("unexpected missing-adapter detail: %q", fault.Detail)
	}
}
