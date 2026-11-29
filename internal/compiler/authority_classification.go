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
	Status        ComparisonStatus                 `json:"status"`
	Complete      bool                             `json:"complete"`
	Changes       []FieldClassificationChange      `json:"changes"`
	Uncertainties []FieldClassificationUncertainty `json:"uncertainties"`
}

type FieldClassificationChange struct {
	Field  AuthorityFieldID `json:"field"`
	Before string           `json:"before,omitempty"`
	After  string           `json:"after,omitempty"`
}

type FieldClassificationUncertainty struct {
	Field           AuthorityFieldID `json:"field"`
	BaseUnavailable bool             `json:"baseUnavailable,omitempty"`
	HeadUnavailable bool             `json:"headUnavailable,omitempty"`
}

type checkedFieldClassification struct {
	level       types.Classification
	unavailable bool
}

func compareFieldClassifications(base, head *analysis) *FieldClassificationComparison {
	before, after := base.fieldClassifications(), head.fieldClassifications()
	report := &FieldClassificationComparison{
		Status: ComparisonUnchanged, Complete: true,
		Changes: []FieldClassificationChange{}, Uncertainties: []FieldClassificationUncertainty{},
	}
	for id, old := range before {
		next, nextExists := after[id]
		delete(after, id)
		report.add(id, old, true, next, nextExists)
	}
	for id, next := range after {
		report.add(id, checkedFieldClassification{}, false, next, true)
	}
	if len(report.Changes) != 0 {
		report.Status = ComparisonChanged
	} else if !report.Complete {
		report.Status = ComparisonIndeterminate
	}
	slices.SortFunc(report.Changes, func(a, b FieldClassificationChange) int {
		return compareAuthorityFieldIDs(a.Field, b.Field)
	})
	slices.SortFunc(report.Uncertainties, func(a, b FieldClassificationUncertainty) int {
		return compareAuthorityFieldIDs(a.Field, b.Field)
	})
	return report
}

func compareAuthorityFieldIDs(a, b AuthorityFieldID) int {
	return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Module, b.Module),
		cmp.Compare(a.Record, b.Record), cmp.Compare(a.Name, b.Name))
}

func (report *FieldClassificationComparison) add(id AuthorityFieldID, old checkedFieldClassification, oldExists bool, next checkedFieldClassification, nextExists bool) {
	if old.unavailable || next.unavailable {
		report.Complete = false
		report.Uncertainties = append(report.Uncertainties, FieldClassificationUncertainty{
			Field: id, BaseUnavailable: old.unavailable, HeadUnavailable: next.unavailable,
		})
		return
	}
	// Absence and public fields contribute the same lack of restrictions.
	if old.level == next.level {
		return
	}
	row := FieldClassificationChange{Field: id}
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
