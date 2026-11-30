package compiler

// A nil scope preserves the entry-closure comparison. A module scope changes
// which declarations and relationships count, while keeping both graphs intact.
type authorityModuleScope map[AuthorityModuleID]struct{}

func (scope authorityModuleScope) includes(module AuthorityModuleID) bool {
	if scope == nil {
		return true
	}
	_, selected := scope[module]
	return selected
}

func (scope authorityModuleScope) includesFunction(function AuthorityFunctionID) bool {
	return scope.includes(AuthorityModuleID{Path: function.Path, Module: function.Module})
}

func (a *analysis) authorityModules() map[AuthorityModuleID]int {
	modules := make(map[AuthorityModuleID]int, len(a.modules))
	for _, owner := range a.modules {
		if declaration := owner.File.Module; declaration != nil {
			modules[AuthorityModuleID{Path: a.sourcePath(declaration.Pos().File), Module: declaration.Name}]++
		}
	}
	return modules
}
