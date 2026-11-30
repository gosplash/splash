package compiler

import (
	"cmp"
	"slices"

	"gosplash.dev/splash/internal/ast"
	"gosplash.dev/splash/internal/types"
)

// AuthorityFieldID identifies a field in a capture-relative nominal declaration.
type AuthorityFieldID struct {
	Path   string `json:"path"`
	Module string `json:"module"`
	Record string `json:"record"`
	Name   string `json:"name"`
}

// FieldClassificationComparison compares checked labels on declared record fields.
type FieldClassificationComparison struct {
	Status                  ComparisonStatus                      `json:"status"`
	Complete                bool                                  `json:"complete"`
	Changes                 []FieldClassificationChange           `json:"changes"`
	Uncertainties           []FieldClassificationUncertainty      `json:"uncertainties"`
	ToolReturnUncertainties []ToolReturnClassificationUncertainty `json:"toolReturnUncertainties,omitempty"`
}

type FieldClassificationChange struct {
	Field  AuthorityFieldID     `json:"field"`
	Before string               `json:"before,omitempty"`
	After  string               `json:"after,omitempty"`
	Kind   string               `json:"kind,omitempty"`
	Tool   *AuthorityFunctionID `json:"tool,omitempty"`
}

type FieldClassificationUncertainty struct {
	Field           AuthorityFieldID     `json:"field"`
	BaseUnavailable bool                 `json:"baseUnavailable,omitempty"`
	HeadUnavailable bool                 `json:"headUnavailable,omitempty"`
	Tool            *AuthorityFunctionID `json:"tool,omitempty"`
}

type ToolReturnClassificationUncertainty struct {
	Tool    AuthorityFunctionID     `json:"tool"`
	BaseGap *AuthorityEvidencePoint `json:"baseGap,omitempty"`
	HeadGap *AuthorityEvidencePoint `json:"headGap,omitempty"`
}

type checkedFieldClassification struct {
	level       types.Classification
	unavailable bool
}

func compareFieldClassifications(base, head *analysis, scope authorityModuleScope, oldFacts, newFacts map[AuthorityFunctionID]authorityFunctionFacts, oldTools, newTools map[AuthorityFunctionID]bool) *FieldClassificationComparison {
	before, after := base.fieldClassifications(), head.fieldClassifications()
	report := &FieldClassificationComparison{
		Status: ComparisonUnchanged, Complete: true,
		Changes: []FieldClassificationChange{}, Uncertainties: []FieldClassificationUncertainty{},
	}
	for id, old := range before {
		next, nextExists := after[id]
		if scope.includes(AuthorityModuleID{Path: id.Path, Module: id.Module}) {
			report.add(id, old, true, next, nextExists, nil)
		}
	}
	for id, next := range after {
		if _, existed := before[id]; !existed && scope.includes(AuthorityModuleID{Path: id.Path, Module: id.Module}) {
			report.add(id, checkedFieldClassification{}, false, next, true, nil)
		}
	}
	if scope != nil && (len(oldTools) != 0 || len(newTools) != 0) {
		oldReturns := base.authorityToolReturnFields(scope, oldFacts, oldTools, before)
		newReturns := head.authorityToolReturnFields(scope, newFacts, newTools, after)
		report.addToolReturnFields(oldReturns, newReturns)
	}
	if len(report.Changes) != 0 {
		report.Status = ComparisonChanged
	} else if !report.Complete {
		report.Status = ComparisonIndeterminate
	}
	slices.SortFunc(report.Changes, func(a, b FieldClassificationChange) int {
		return cmp.Or(compareAuthorityFieldIDs(a.Field, b.Field), compareClassificationTools(a.Tool, b.Tool))
	})
	slices.SortFunc(report.Uncertainties, func(a, b FieldClassificationUncertainty) int {
		return cmp.Or(compareAuthorityFieldIDs(a.Field, b.Field), compareClassificationTools(a.Tool, b.Tool))
	})
	return report
}

func compareAuthorityFieldIDs(a, b AuthorityFieldID) int {
	return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Module, b.Module),
		cmp.Compare(a.Record, b.Record), cmp.Compare(a.Name, b.Name))
}

func (report *FieldClassificationComparison) add(id AuthorityFieldID, old checkedFieldClassification, oldExists bool, next checkedFieldClassification, nextExists bool, tool *AuthorityFunctionID) {
	if old.unavailable || next.unavailable {
		report.Complete = false
		report.Uncertainties = append(report.Uncertainties, FieldClassificationUncertainty{
			Field: id, BaseUnavailable: old.unavailable, HeadUnavailable: next.unavailable, Tool: tool,
		})
		return
	}
	// Absence and public fields contribute the same lack of restrictions.
	if old.level == next.level && (tool == nil || oldExists == nextExists) {
		return
	}
	row := FieldClassificationChange{Field: id, Tool: tool}
	if tool != nil {
		switch {
		case !oldExists:
			row.Kind = "tool_return_added"
		case !nextExists:
			row.Kind = "tool_return_removed"
		default:
			row.Kind = "tool_return_modified"
		}
	}
	if oldExists {
		row.Before = old.level.String()
	}
	if nextExists {
		row.After = next.level.String()
	}
	report.Changes = append(report.Changes, row)
}

func (a *analysis) fieldClassifications() map[AuthorityFieldID]checkedFieldClassification {
	facts := make(map[AuthorityFieldID]checkedFieldClassification)
	for _, owner := range a.modules {
		var module string
		if owner.File.Module != nil {
			module = owner.File.Module.Name
		}
		for _, decl := range owner.File.Declarations {
			record, ok := decl.(*ast.TypeDecl)
			if !ok {
				continue
			}
			checked, ok := owner.Types[record].(*types.NamedType)
			complete := ok && checked != nil && checked.Declaration == record &&
				len(checked.FieldClassifications) == len(record.Fields)
			path := a.sourcePath(record.Pos().File)
			for index, field := range record.Fields {
				id := AuthorityFieldID{Path: path, Module: module, Record: record.Name, Name: field.Name}
				_, duplicate := facts[id]
				value := checkedFieldClassification{unavailable: duplicate || !complete}
				if !value.unavailable {
					value.level = checked.FieldClassifications[index]
				}
				facts[id] = value
			}
		}
	}
	return facts
}
