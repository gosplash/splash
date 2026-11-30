package compiler

import (
	"slices"

	"gosplash.dev/splash/internal/ast"
	"gosplash.dev/splash/internal/safety"
	"gosplash.dev/splash/internal/token"
	"gosplash.dev/splash/internal/types"
)

type toolReturnFieldID struct {
	tool  AuthorityFunctionID
	field AuthorityFieldID
}

type authorityToolReturns struct {
	fields map[toolReturnFieldID]checkedFieldClassification
	gaps   map[AuthorityFunctionID]*AuthorityEvidencePoint
}

func (a *analysis) authorityToolReturnFields(scope authorityModuleScope, facts map[AuthorityFunctionID]authorityFunctionFacts, tools map[AuthorityFunctionID]bool, fields map[AuthorityFieldID]checkedFieldClassification) authorityToolReturns {
	result := authorityToolReturns{make(map[toolReturnFieldID]checkedFieldClassification), make(map[AuthorityFunctionID]*AuthorityEvidencePoint)}
	if len(tools) == 0 {
		return result
	}
	owners := make(map[*ast.TypeDecl]map[ast.Node]types.Type)
	ids := make(map[*ast.TypeDecl]AuthorityModuleID)
	for _, owner := range a.modules {
		var module string
		if owner.File.Module != nil {
			module = owner.File.Module.Name
		}
		for _, declaration := range owner.File.Declarations {
			if record, ok := declaration.(*ast.TypeDecl); ok {
				owners[record] = owner.Types
				ids[record] = AuthorityModuleID{Path: a.sourcePath(record.Pos().File), Module: module}
			}
		}
	}
	for tool := range tools {
		fact := facts[tool]
		function := fact.effects.Function
		if function.ReturnType == nil {
			continue
		}
		var returnType types.Type
		if signature, ok := fact.owner.Types[function].(*types.FunctionType); ok && signature != nil {
			returnType = signature.Return
		}
		boundarySelected := scope.includesFunction(tool)
		var returnedRecords []*ast.TypeDecl
		gap := safety.VisitToolReturnRecords(function, returnType, owners, func(record *ast.TypeDecl) {
			if module, known := ids[record]; known {
				returnedRecords = append(returnedRecords, record)
				boundarySelected = boundarySelected || scope.includes(module)
			}
		})
		if gap != (token.Position{}) {
			// A verified tool normally has complete return coverage. An
			// unknown return from an outside tool could still expose a
			// protected field, so it cannot be excluded by ownership.
			point := a.authorityEvidencePoint(gap)
			result.gaps[tool] = &point
		}
		if !boundarySelected {
			continue
		}
		for _, record := range returnedRecords {
			module := ids[record]
			for _, field := range record.Fields {
				id := AuthorityFieldID{Path: module.Path, Module: module.Module, Record: record.Name, Name: field.Name}
				classification, exists := fields[id]
				classification.unavailable = classification.unavailable || !exists
				result.fields[toolReturnFieldID{tool: tool, field: id}] = classification
			}
		}
	}
	return result
}

func (report *FieldClassificationComparison) addToolReturnFields(before, after authorityToolReturns) {
	for id, old := range before.fields {
		next, present := after.fields[id]
		report.add(id.field, old, true, next, present, &id.tool)
	}
	for id, next := range after.fields {
		if _, existed := before.fields[id]; !existed {
			report.add(id.field, checkedFieldClassification{}, false, next, true, &id.tool)
		}
	}
	for id, gap := range before.gaps {
		report.ToolReturnUncertainties = append(report.ToolReturnUncertainties, ToolReturnClassificationUncertainty{
			Tool: id, BaseGap: gap, HeadGap: after.gaps[id],
		})
	}
	for id, gap := range after.gaps {
		if _, existed := before.gaps[id]; !existed {
			report.ToolReturnUncertainties = append(report.ToolReturnUncertainties, ToolReturnClassificationUncertainty{Tool: id, HeadGap: gap})
		}
	}
	if len(report.ToolReturnUncertainties) != 0 {
		report.Complete = false
		slices.SortFunc(report.ToolReturnUncertainties, func(a, b ToolReturnClassificationUncertainty) int {
			return compareAuthorityFunctionIDs(a.Tool, b.Tool)
		})
	}
}

func compareClassificationTools(a, b *AuthorityFunctionID) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return -1
	case b == nil:
		return 1
	default:
		return compareAuthorityFunctionIDs(*a, *b)
	}
}
