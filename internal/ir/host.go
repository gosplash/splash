package ir

import (
	"fmt"
	"slices"

	"gosplash.dev/splash/internal/hostops"
)

// HostImport binds a program-local operand to a versioned host signature.
type HostImport struct {
	Contract   hostops.Contract
	Params     [2]Kind
	Result     Kind
	Capability hostops.Capability
}

// HostImportFor translates the checked ABI to IR kinds.
func HostImportFor(descriptor hostops.Descriptor) HostImport {
	imp := HostImport{Contract: descriptor.Contract, Capability: descriptor.Capability, Result: hostKind(descriptor.Result)}
	for index, kind := range descriptor.Parameters() {
		imp.Params[index] = hostKind(kind)
	}
	return imp
}

func (imp HostImport) Parameters() []Kind {
	if imp.Params[1] == 0 {
		return imp.Params[:1]
	}
	return imp.Params[:]
}

func (imp HostImport) IsInventoryLookup() bool {
	return imp == HostImportFor(hostops.InventoryLookup())
}

func hostKind(kind hostops.Kind) Kind {
	switch kind {
	case hostops.Int:
		return Int
	case hostops.OptionalInt:
		return IntOptional
	case hostops.IntList:
		return ListKind(Int)
	default:
		return 0
	}
}

// ValidateHostImports checks schemas independently of host configuration.
func ValidateHostImports(imports []HostImport) error {
	if len(imports) > 3 {
		return fmt.Errorf("duplicate or unsupported host imports")
	}
	lookup := HostImportFor(hostops.InventoryLookup())
	reserve := HostImportFor(hostops.InventoryReserve())
	batch := HostImportFor(hostops.InventoryReserveBatch())
	for index, imp := range imports {
		if imp != lookup && imp != reserve && imp != batch {
			return fmt.Errorf("invalid host import contract or signature")
		}
		if slices.Contains(imports[:index], imp) {
			return fmt.Errorf("duplicate host import")
		}
	}
	return nil
}
