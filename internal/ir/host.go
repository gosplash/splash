package ir

import (
	"fmt"

	"gosplash.dev/splash/internal/hostops"
)

// HostImport binds a program-local operand to a versioned host signature.
type HostImport struct {
	Contract   hostops.Contract
	Parameter  Kind
	Result     Kind
	Capability hostops.Capability
}

func (imp HostImport) IsInventoryLookup() bool {
	descriptor := hostops.InventoryLookup()
	return imp.Contract == descriptor.Contract && imp.Parameter == hostKind(descriptor.Parameter) &&
		imp.Result == hostKind(descriptor.Result) && imp.Capability == descriptor.Capability
}

func hostKind(kind hostops.Kind) Kind {
	switch kind {
	case hostops.Int:
		return Int
	case hostops.OptionalInt:
		return IntOptional
	default:
		return 0
	}
}

// ValidateHostImports checks schemas independently of host configuration.
func ValidateHostImports(imports []HostImport) error {
	// This slice admits a single deduplicated operation.
	if len(imports) > 1 {
		return fmt.Errorf("duplicate or unsupported host imports")
	}
	if len(imports) == 1 && !imports[0].IsInventoryLookup() {
		return fmt.Errorf("invalid host import contract or signature")
	}
	return nil
}
