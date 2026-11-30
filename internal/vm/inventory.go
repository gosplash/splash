package vm

import (
	"context"
	"errors"
)

// InventoryLookup reads stock for an exact SKU. A miss returns zero and false.
type InventoryLookup func(sku int64) (quantity int64, found bool, err error)

// InventoryAccess binds the version-1 inventory lookup adapter and one resource
// grant to a single invocation. A zero GrantedSKU grants no access.
type InventoryAccess struct {
	Lookup     InventoryLookup
	GrantedSKU int64
}

// InventoryLookupContext reads the exact granted SKU using the invocation context.
// Like InventoryLookup, a miss returns zero and false.
type InventoryLookupContext func(ctx context.Context, sku int64) (quantity int64, found bool, err error)

// InventoryAccessContext binds a cooperative lookup and one SKU grant for this call.
type InventoryAccessContext struct {
	Lookup     InventoryLookupContext
	GrantedSKU int64
}

// NewInventoryLookup captures the stock entry for the adapter's single SKU.
func NewInventoryLookup(sku int64, stock map[int64]int64) InventoryLookup {
	quantity, found := stock[sku]
	return func(requested int64) (int64, bool, error) {
		if sku <= 0 || requested != sku {
			return 0, false, errors.New("inventory lookup is outside the adapter's scope")
		}
		return quantity, found, nil
	}
}
