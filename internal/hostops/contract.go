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
	IntList     Kind       = "List<Int>"
	ReadStock   Capability = "DB.read"
	WriteStock  Capability = "DB.write"
)

type Descriptor struct {
	Contract
	Params     [2]Kind
	Result     Kind
	Capability Capability
}

const (
	InventoryModule    = "std/inventory"
	LookupMember       = "lookup"
	ReserveMember      = "reserve"
	ReserveBatchMember = "reserve_batch"
)

func InventoryLookup() Descriptor {
	return Descriptor{
		Contract: Contract{Name: "inventory.lookup", Version: 1},
		Params:   [2]Kind{Int}, Result: OptionalInt, Capability: ReadStock,
	}
}

func InventoryReserve() Descriptor {
	return Descriptor{
		Contract: Contract{Name: "inventory.reserve", Version: 1},
		Params:   [2]Kind{Int, Int}, Result: OptionalInt, Capability: WriteStock,
	}
}

func InventoryReserveBatch() Descriptor {
	return Descriptor{
		Contract: Contract{Name: "inventory.reserve_batch", Version: 1},
		Params:   [2]Kind{IntList, IntList}, Result: OptionalInt, Capability: WriteStock,
	}
}

// InventoryMember resolves a member of the checked inventory namespace.
func InventoryMember(member string) (Descriptor, bool) {
	switch member {
	case LookupMember:
		return InventoryLookup(), true
	case ReserveMember:
		return InventoryReserve(), true
	case ReserveBatchMember:
		return InventoryReserveBatch(), true
	default:
		return Descriptor{}, false
	}
}

func (descriptor Descriptor) Parameters() []Kind {
	if descriptor.Params[1] == "" {
		return descriptor.Params[:1]
	}
	return descriptor.Params[:]
}
