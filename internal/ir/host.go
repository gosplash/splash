package ir

import (
	"fmt"

	"gosplash.dev/splash/internal/hostops"
)

// HostImport binds a program-local operand to a versioned host signature.
type HostImport struct {
	Contract  hostops.Contract
	Parameter Kind
	Result    Kind
}

func (imp HostImport) IsInventoryLookup() bool {
	return imp.Contract == hostops.InventoryLookup() && imp.Parameter == Int && imp.Result == IntOptional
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
