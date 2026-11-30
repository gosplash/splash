package vm

import "maps"

// InventoryLookup reads stock for an exact SKU. A miss returns zero and false.
type InventoryLookup func(sku int64) (quantity int64, found bool, err error)

// InventoryAccess binds the version-1 inventory lookup adapter and one resource
// grant to a single invocation. A zero GrantedSKU grants no access.
type InventoryAccess struct {
	Lookup     InventoryLookup
	GrantedSKU int64
}

// NewInventoryLookup captures an immutable in-memory inventory snapshot.
func NewInventoryLookup(stock map[int64]int64) InventoryLookup {
	stock = maps.Clone(stock)
	return func(sku int64) (int64, bool, error) {
		quantity, found := stock[sku]
		return quantity, found, nil
	}
}
