package ir

import (
	"fmt"

	"gosplash.dev/splash/internal/hostops"
)

// ToolDeclaration identifies an owned declaration in a captured source closure.
type ToolDeclaration struct {
	Path   string
	Module string
	Name   string
}

func (decl ToolDeclaration) Selector() string {
	return decl.Module + "." + decl.Name
}

// ToolABI identifies the checked invocation shape of an inventory export.
type ToolABI uint8

const (
	InventoryLookupTool ToolABI = iota
	InventoryBatchOrderTool
)

// Matches accepts only the parameter and result kinds for this ABI.
func (abi ToolABI) Matches(params []Kind, result Kind) bool {
	if result != IntOptional {
		return false
	}
	switch abi {
	case InventoryLookupTool:
		return len(params) == 1 && params[0] == Int
	case InventoryBatchOrderTool:
		return len(params) == 4 && params[0] == Int && params[1] == Int && params[2] == Int && params[3] == Int
	default:
		return false
	}
}

// ToolExport binds an exact checked tool declaration to its callable signature.
type ToolExport struct {
	Declaration ToolDeclaration
	Function    int
	ABI         ToolABI
	Parameter   Kind
	Result      Kind
}

// ValidateToolExports checks exports against the functions of the representation
// being validated. Tool artifacts have a separate entry path from main.
func ValidateToolExports(exports []ToolExport, imports []HostImport, entry, functionCount int, function func(int) (ToolDeclaration, []Kind, Kind)) error {
	if len(exports) == 0 {
		return nil
	}
	if entry != -1 {
		return fmt.Errorf("tool exports require a tool-only VM artifact")
	}
	selectors := make(map[string]bool, len(exports))
	for _, export := range exports {
		decl := export.Declaration
		if decl.Path == "" || decl.Module == "" || decl.Name == "" || export.Function < 0 || export.Function >= functionCount {
			return fmt.Errorf("invalid tool export declaration or function index")
		}
		if selectors[decl.Selector()] {
			return fmt.Errorf("duplicate tool export selector %q", decl.Selector())
		}
		selectors[decl.Selector()] = true
		if export.ABI == InventoryBatchOrderTool &&
			(len(exports) != 1 || len(imports) != 1 || imports[0] != HostImportFor(hostops.InventoryReserveBatch())) {
			return fmt.Errorf("batch order tool requires one export and the exact inventory batch import")
		}
		owner, params, result := function(export.Function)
		if owner != decl || export.Parameter != Int || export.Result != result || !export.ABI.Matches(params, result) {
			return fmt.Errorf("tool export %q does not match its owned function and signature", decl.Selector())
		}
	}
	return nil
}
