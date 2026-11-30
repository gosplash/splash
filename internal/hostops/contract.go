// Package hostops identifies the fixed contracts shared by source checking and the VM.
package hostops

import (
	"fmt"

	"gosplash.dev/splash/internal/effects"
)

// Contract identifies one version of a checked operation.
type Contract struct {
	Name    string
	Version uint32
}

func (contract Contract) String() string {
	return fmt.Sprintf("%s@%d", contract.Name, contract.Version)
}

const (
	InventoryModule       = "std/inventory"
	InventoryMember       = "lookup"
	InventoryLookupName   = "inventory.lookup"
	InventoryLookupEffect = effects.DBRead
)

func InventoryLookup() Contract {
	return Contract{Name: InventoryLookupName, Version: 1}
}
