// Package embedding runs the governed Warehouse example in Go.
package embedding

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"gosplash.dev/splash/examples/warehouse-governed/internal/warehouse"
	"gosplash.dev/splash/internal/ir"
	runtimevm "gosplash.dev/splash/internal/vm"
	"gosplash.dev/splash/internal/vmembed"
	"gosplash.dev/splash/vm"
)

// WarehouseStockReaderRole is the exact role required to read Warehouse stock.
const WarehouseStockReaderRole = warehouse.StockReaderRole

var (
	// ErrInvalidPromotedWarehouseArtifact indicates that Warehouse admission rejected the envelope or pin.
	ErrInvalidPromotedWarehouseArtifact = errors.New("invalid promoted Warehouse artifact")
	// ErrInvalidWarehouseReader indicates a nil or zero-value WarehouseReader.
	ErrInvalidWarehouseReader = errors.New("invalid Warehouse reader")
)

// WarehouseStockAccess supplies the trusted host's authorization and lookup
// for one call. The host authenticates its caller and authorizes both the role
// and SKU before populating this value.
type WarehouseStockAccess struct {
	// Role must equal WarehouseStockReaderRole.
	Role string
	// GrantedSKU is the independently authorized SKU for this invocation.
	GrantedSKU int64
	// Lookup receives the invocation context and exact authorized SKU if the
	// tool dispatches. It returns a nonnegative quantity and true for a hit,
	// or zero and false for a miss. A nil Lookup leaves the adapter unavailable.
	Lookup func(context.Context, int64) (quantity int64, found bool, err error)
}

// WarehouseStockResult is the checked result of the stock tool. A found zero
// quantity and a miss are distinct.
type WarehouseStockResult struct {
	Quantity int64
	Found    bool
}

// WarehouseReader runs the stock tool from one admitted promotion. Its zero
// value is invalid. Copies share the same runtime and invocation guard.
type WarehouseReader struct {
	state *vmembed.InstanceState
}

// LoadPromotedWarehouseReader validates the whole promoted Warehouse envelope
// and instantiates its stock tool with a copy of limits. The trusted supervisor
// authenticates the snapshot's origin and freshness and supplies the SHA-256
// of the exact raw hosted receipt separately, as 64 lowercase hexadecimal digits.
// Keep envelope unchanged during loading. The reader owns its program after return.
func LoadPromotedWarehouseReader(envelope []byte, trustedReceiptSHA256 string, limits vm.Limits) (*WarehouseReader, error) {
	if limits.Frames < 0 || limits.OutputBytes < 0 {
		return nil, vm.ErrInvalidLimits
	}
	promoted, err := warehouse.LoadPromotedFixture(bytes.NewReader(envelope), trustedReceiptSHA256)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalidPromotedWarehouseArtifact, err)
	}
	state := vmembed.NewInstanceState(limits.OutputBytes)
	state.Machine, err = promoted.NewReadRuntime(&state.Output, runtimeLimits(limits))
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalidPromotedWarehouseArtifact, err)
	}
	return &WarehouseReader{state: state}, nil
}

// LookupStock runs the stock tool for the given SKU and independently granted
// access, with fresh resource budgets. It returns an empty result on error.
// Output produced by the tool is bounded and discarded. A pre-canceled context
// returns its standard context error. An overlapping valid call on the same
// reader or a copy returns vm.ErrInstanceBusy. The lookup adapter runs synchronously
// and must cooperate with the context to bound cancellation latency.
func (reader *WarehouseReader) LookupStock(ctx context.Context, sku int64, access WarehouseStockAccess) (WarehouseStockResult, error) {
	if reader == nil || reader.state == nil {
		return WarehouseStockResult{}, ErrInvalidWarehouseReader
	}
	if ctx == nil {
		return WarehouseStockResult{}, vm.ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return WarehouseStockResult{}, err
	}
	if access.Role != WarehouseStockReaderRole {
		return WarehouseStockResult{}, &vm.Error{Code: vm.ToolInvocationDenied, Detail: "Warehouse stock reader role is required"}
	}
	state := reader.state
	if !state.BeginInvocation() {
		return WarehouseStockResult{}, vm.ErrInstanceBusy
	}
	defer state.EndInvocation()

	args := [1]runtimevm.Value{{Kind: ir.Int, Int: sku}}
	result, err := state.Machine.InvokeInventoryToolContext(ctx, warehouse.StockDeclaration(), args[:], runtimevm.InventoryAccessContext{
		GrantedSKU: access.GrantedSKU, Lookup: access.Lookup,
	})
	if err != nil {
		if fault, ok := err.(*runtimevm.Error); ok {
			err = executionError(fault)
		}
		return WarehouseStockResult{}, err
	}
	return WarehouseStockResult{Quantity: result.Quantity, Found: result.Found}, nil
}
