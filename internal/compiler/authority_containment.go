package compiler

import (
	"cmp"
	"fmt"
	"slices"

	"gosplash.dev/splash/internal/safety"
)

// AuthorityModuleID identifies an owning module within a captured source tree.
type AuthorityModuleID struct {
	Path   string `json:"path"`
	Module string `json:"module"`
}

// ModuleContainmentComparison compares declared agent containment policies.
type ModuleContainmentComparison struct {
	Status  ComparisonStatus          `json:"status"`
	Changes []ModuleContainmentChange `json:"changes"`
}

type ModuleContainmentChange struct {
	Module AuthorityModuleID        `json:"module"`
	Before safety.ContainmentPolicy `json:"before"`
	After  safety.ContainmentPolicy `json:"after"`
}

func compareModuleContainment(base, head *analysis) (*ModuleContainmentComparison, error) {
	before, err := base.containmentPolicies()
	if err != nil {
		return nil, fmt.Errorf("base: %w", err)
	}
	after, err := head.containmentPolicies()
	if err != nil {
		return nil, fmt.Errorf("head: %w", err)
	}

	report := &ModuleContainmentComparison{Status: ComparisonUnchanged, Changes: []ModuleContainmentChange{}}
	for id, old := range before {
		next, present := after[id]
		delete(after, id)
		if !present {
			next = safety.ContainmentUnrestricted
		}
		if old != next {
			report.Changes = append(report.Changes, ModuleContainmentChange{Module: id, Before: old, After: next})
		}
	}
	for id, next := range after {
		report.Changes = append(report.Changes, ModuleContainmentChange{Module: id, Before: safety.ContainmentUnrestricted, After: next})
	}
	if len(report.Changes) != 0 {
		report.Status = ComparisonChanged
		slices.SortFunc(report.Changes, func(a, b ModuleContainmentChange) int {
			return cmp.Or(cmp.Compare(a.Module.Path, b.Module.Path), cmp.Compare(a.Module.Module, b.Module.Module))
		})
	}
	return report, nil
}

func (a *analysis) containmentPolicies() (map[AuthorityModuleID]safety.ContainmentPolicy, error) {
	policies := make(map[AuthorityModuleID]safety.ContainmentPolicy)
	for _, owner := range a.modules {
		decl := owner.File.Module
		if decl == nil {
			continue
		}
		policy, invalid := safety.ModuleContainment(owner.File)
		if invalid != nil {
			return nil, fmt.Errorf("%s: %s", invalid.Pos, invalid.Message)
		}
		if policy == safety.ContainmentUnrestricted {
			continue
		}
		id := AuthorityModuleID{Path: a.sourcePath(decl.Pos().File), Module: decl.Name}
		policies[id] = policy
	}
	return policies, nil
}
