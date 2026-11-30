// Package hostops defines the fixed ABI shared by checked source and the VM.
package hostops

import "fmt"

// Contract identifies one version of a checked operation.
type Contract struct {
	Name    string
	Version uint32
}

func (contract Contract) String() string {
	return fmt.Sprintf("%s@%d", contract.Name, contract.Version)
}

// Kind and Capability describe the operation without depending on source or VM types.
type Kind string

type Capability string

const (
	Int         Kind       = "Int"
	OptionalInt Kind       = "Int?"
	ReadStock   Capability = "DB.read"
)

type Descriptor struct {
	Contract
	Parameter  Kind
	Result     Kind
	Capability Capability
}

const (
	InventoryModule = "std/inventory"
	InventoryMember = "lookup"
)

func InventoryLookup() Descriptor {
	return Descriptor{
		Contract:  Contract{Name: "inventory.lookup", Version: 1},
		Parameter: Int, Result: OptionalInt, Capability: ReadStock,
	}
}
