package ir

import "fmt"

// ToolDeclaration identifies an owned declaration in a captured source closure.
type ToolDeclaration struct {
	Path   string
	Module string
	Name   string
}

func (decl ToolDeclaration) Selector() string {
	return decl.Module + "." + decl.Name
}

// ToolExport binds an exact checked tool declaration to its callable signature.
type ToolExport struct {
	Declaration ToolDeclaration
	Function    int
	Parameter   Kind
	Result      Kind
}

// ValidateToolExports checks exports against the functions of the representation
// being validated. Tool artifacts have a separate entry path from main.
func ValidateToolExports(exports []ToolExport, entry, functionCount int, function func(int) (ToolDeclaration, []Kind, Kind)) error {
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
		owner, params, result := function(export.Function)
		if owner != decl || export.Parameter != Int || export.Result != IntOptional ||
			len(params) != 1 || params[0] != export.Parameter || result != export.Result {
			return fmt.Errorf("tool export %q does not match its owned function and signature", decl.Selector())
		}
	}
	return nil
}
