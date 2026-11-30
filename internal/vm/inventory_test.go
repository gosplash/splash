package vm

import "testing"

func TestInMemoryInventoryLookupKeepsOnlyItsScopedEntry(t *testing.T) {
	stock := map[int64]int64{17: 42, 18: 99}
	lookup := NewInventoryLookup(17, stock)
	stock[17] = 30
	if quantity, found, err := lookup(17); err != nil || !found || quantity != 42 {
		t.Fatalf("scoped lookup returned %d, %v, %v", quantity, found, err)
	}
	if quantity, found, err := lookup(18); err == nil || found || quantity != 0 {
		t.Fatalf("unscoped lookup returned %d, %v, %v", quantity, found, err)
	}
}
