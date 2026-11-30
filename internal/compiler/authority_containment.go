package compiler

import (
	"cmp"
	"fmt"
	"slices"

	"gosplash.dev/splash/internal/callgraph"
	"gosplash.dev/splash/internal/diagnostic"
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
	Module   AuthorityModuleID        `json:"module"`
	Before   safety.ContainmentPolicy `json:"before"`
	After    safety.ContainmentPolicy `json:"after"`
	Kind     string                   `json:"kind,omitempty"`
	Incoming *ContainmentIncomingPath `json:"incoming,omitempty"`
}

type ContainmentIncomingPath struct {
	Root             AuthorityFunctionID   `json:"root"`
	Caller           AuthorityFunctionID   `json:"caller"`
	Target           AuthorityFunctionID   `json:"target"`
	Witness          []AuthorityFunctionID `json:"witness"`
	WitnessLength    int                   `json:"witnessLength"`
	WitnessTruncated bool                  `json:"witnessTruncated"`
}

func compareModuleContainment(before, after map[AuthorityModuleID]safety.ContainmentPolicy, scope authorityModuleScope) *ModuleContainmentComparison {
	report := &ModuleContainmentComparison{Status: ComparisonUnchanged, Changes: []ModuleContainmentChange{}}
	for id, old := range before {
		next, present := after[id]
		if !present {
			next = safety.ContainmentUnrestricted
		}
		if old != next && scope.includes(id) {
			report.Changes = append(report.Changes, ModuleContainmentChange{Module: id, Before: old, After: next})
		}
	}
	for id, next := range after {
		if _, existed := before[id]; !existed && scope.includes(id) {
			report.Changes = append(report.Changes, ModuleContainmentChange{Module: id, Before: safety.ContainmentUnrestricted, After: next})
		}
	}
	if len(report.Changes) != 0 {
		report.Status = ComparisonChanged
		slices.SortFunc(report.Changes, func(a, b ModuleContainmentChange) int {
			return cmp.Or(cmp.Compare(a.Module.Path, b.Module.Path), cmp.Compare(a.Module.Module, b.Module.Module))
		})
	}
	return report
}

type containmentEdge struct {
	caller, target AuthorityFunctionID
}

func scopeContainsRestrictedModule(scope authorityModuleScope, policies map[AuthorityModuleID]safety.ContainmentPolicy) bool {
	for module := range scope {
		if _, restricted := policies[module]; restricted {
			return true
		}
	}
	return false
}

func (view sourceAuthorityGraph) containedIncomingEdges(root AuthorityFunctionID, paths callgraph.PathTree, policies map[AuthorityModuleID]safety.ContainmentPolicy, scope authorityModuleScope) map[containmentEdge]string {
	var edges map[containmentEdge]string
	rootSelected := scope.includesFunction(root)
	for key := range paths {
		caller := view.ids[key]
		owner := AuthorityModuleID{Path: caller.Path, Module: caller.Module}
		for _, targetKey := range view.graph.Node(key).Callees() {
			target := view.ids[targetKey]
			destination := AuthorityModuleID{Path: target.Path, Module: target.Module}
			if owner == destination || (!rootSelected && !scope.includes(destination)) {
				continue
			}
			if _, restricted := policies[destination]; restricted {
				if edges == nil {
					edges = make(map[containmentEdge]string)
				}
				edges[containmentEdge{caller, target}] = key
			}
		}
	}
	return edges
}

func (report *ModuleContainmentComparison) addIncoming(root AuthorityFunctionID, base, head sourceAuthorityGraph, before, after callgraph.PathTree, basePolicies, headPolicies map[AuthorityModuleID]safety.ContainmentPolicy, scope authorityModuleScope) {
	oldEdges := base.containedIncomingEdges(root, before, basePolicies, scope)
	newEdges := head.containedIncomingEdges(root, after, headPolicies, scope)
	start := len(report.Changes)
	add := func(edge containmentEdge, kind string, view sourceAuthorityGraph, paths callgraph.PathTree, caller string) {
		module := AuthorityModuleID{Path: edge.target.Path, Module: edge.target.Module}
		oldPolicy, newPolicy := safety.ContainmentUnrestricted, safety.ContainmentUnrestricted
		if policy, exists := basePolicies[module]; exists {
			oldPolicy = policy
		}
		if policy, exists := headPolicies[module]; exists {
			newPolicy = policy
		}
		keys, length := paths.PathExcerpt(caller, diagnostic.WitnessLimit-1)
		witness := make([]AuthorityFunctionID, 0, len(keys)+1)
		for _, key := range keys {
			witness = append(witness, view.ids[key])
		}
		witness = append(witness, edge.target)
		report.Changes = append(report.Changes, ModuleContainmentChange{
			Module: module, Before: oldPolicy, After: newPolicy, Kind: kind,
			Incoming: &ContainmentIncomingPath{
				Root: root, Caller: edge.caller, Target: edge.target,
				Witness: witness, WitnessLength: length + 1, WitnessTruncated: len(witness) < length+1,
			},
		})
	}
	for edge, key := range oldEdges {
		if next, present := newEdges[edge]; !present {
			add(edge, "incoming_removed", base, before, key)
		} else if target := (AuthorityModuleID{Path: edge.target.Path, Module: edge.target.Module}); basePolicies[target] != headPolicies[target] {
			add(edge, "incoming_modified", head, after, next)
		}
	}
	for edge, key := range newEdges {
		if _, present := oldEdges[edge]; !present {
			add(edge, "incoming_added", head, after, key)
		}
	}
	if len(report.Changes) != start {
		report.Status = ComparisonChanged
		slices.SortFunc(report.Changes[start:], func(a, b ModuleContainmentChange) int {
			return cmp.Or(compareAuthorityFunctionIDs(a.Incoming.Target, b.Incoming.Target),
				compareAuthorityFunctionIDs(a.Incoming.Caller, b.Incoming.Caller))
		})
	}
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
