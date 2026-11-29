package compiler

import (
	"slices"

	"gosplash.dev/splash/internal/ast"
	"gosplash.dev/splash/internal/callgraph"
	"gosplash.dev/splash/internal/diagnostic"
	"gosplash.dev/splash/internal/effects"
)

// PrivilegedReachabilityComparison compares verified source call reachability
// from each agent root to declarations carrying modeled authority or a gate.
type PrivilegedReachabilityComparison struct {
	Status   ComparisonStatus               `json:"status"`
	Complete bool                           `json:"complete"`
	Changes  []PrivilegedReachabilityChange `json:"changes"`
}

type PrivilegedReachabilityChange struct {
	Root             AuthorityFunctionID   `json:"root"`
	Target           AuthorityFunctionID   `json:"target"`
	Kind             string                `json:"kind"`
	Witness          []AuthorityFunctionID `json:"witness"`
	WitnessLength    int                   `json:"witnessLength"`
	WitnessTruncated bool                  `json:"witnessTruncated"`
}

type ApprovalDeclarationsComparison struct {
	Status  ComparisonStatus            `json:"status"`
	Changes []ApprovalDeclarationChange `json:"changes"`
}

type ApprovalDeclarationChange struct {
	Function AuthorityFunctionID `json:"function"`
	Before   bool                `json:"before"`
	After    bool                `json:"after"`
}

type sourceAuthorityGraph struct {
	graph      *callgraph.Graph
	ids        map[string]AuthorityFunctionID
	roots      map[AuthorityFunctionID]string
	privileged map[AuthorityFunctionID]string
	approvals  map[AuthorityFunctionID]bool
}

func (a *analysis) authorityGraph(facts map[AuthorityFunctionID]authorityFunctionFacts) sourceAuthorityGraph {
	view := sourceAuthorityGraph{
		graph: a.graph, ids: make(map[string]AuthorityFunctionID, len(facts)),
		roots: make(map[AuthorityFunctionID]string), privileged: make(map[AuthorityFunctionID]string),
		approvals: make(map[AuthorityFunctionID]bool),
	}
	for id, fact := range facts {
		key := a.graph.FunctionKey(fact.effects.Function)
		view.ids[key] = id
		approval := a.graph.Node(key).HasAnnotation(ast.AnnotApprove)
		if approval {
			view.approvals[id] = true
		}
		if approval || fact.declared()&^effects.Agent != effects.None {
			view.privileged[id] = key
		}
	}
	for _, key := range a.graph.AgentRoots() {
		view.roots[view.ids[key]] = key
	}
	return view
}

func compareSourceAuthority(base, head sourceAuthorityGraph, ordered []AuthorityFunctionID) (*PrivilegedReachabilityComparison, *ApprovalDeclarationsComparison) {
	// Verification requires source coverage for all agent roots and their
	// resolved closures. Approval host behavior is a separate evidence scope.
	reachable := &PrivilegedReachabilityComparison{Status: ComparisonUnchanged, Complete: true, Changes: []PrivilegedReachabilityChange{}}
	approvals := &ApprovalDeclarationsComparison{Status: ComparisonUnchanged, Changes: []ApprovalDeclarationChange{}}
	for _, id := range ordered {
		before, after := base.approvals[id], head.approvals[id]
		if before != after {
			approvals.Status = ComparisonChanged
			approvals.Changes = append(approvals.Changes, ApprovalDeclarationChange{Function: id, Before: before, After: after})
		}
	}
	if len(base.privileged) == 0 && len(head.privileged) == 0 {
		return reachable, approvals
	}
	for _, root := range ordered {
		if base.roots[root] == "" && head.roots[root] == "" {
			continue
		}
		// Keep one pair of path trees at a time. Construct path excerpts only
		// for changes, so the full root by target relation is never retained.
		before, after := base.paths(root), head.paths(root)
		start := len(reachable.Changes)
		reachable.Changes = base.appendUnmatched(reachable.Changes, head, root, before, after, "removed")
		reachable.Changes = head.appendUnmatched(reachable.Changes, base, root, after, before, "added")
		slices.SortFunc(reachable.Changes[start:], func(a, b PrivilegedReachabilityChange) int {
			return compareAuthorityFunctionIDs(a.Target, b.Target)
		})
	}
	if len(reachable.Changes) != 0 {
		reachable.Status = ComparisonChanged
	}
	return reachable, approvals
}

func (view sourceAuthorityGraph) appendUnmatched(changes []PrivilegedReachabilityChange, other sourceAuthorityGraph, root AuthorityFunctionID, paths, otherPaths callgraph.PathTree, kind string) []PrivilegedReachabilityChange {
	for key := range paths {
		target := view.ids[key]
		if view.privileged[target] == "" {
			continue
		}
		if _, found := otherPaths[other.privileged[target]]; found {
			continue
		}
		witness, length := view.excerpt(paths, key)
		changes = append(changes, PrivilegedReachabilityChange{
			Root: root, Target: target, Kind: kind, Witness: witness, WitnessLength: length, WitnessTruncated: len(witness) < length,
		})
	}
	return changes
}

func (view sourceAuthorityGraph) paths(root AuthorityFunctionID) callgraph.PathTree {
	key := view.roots[root]
	if key == "" || len(view.privileged) == 0 {
		return nil
	}
	return view.graph.ShortestPaths([]string{key})
}

func (view sourceAuthorityGraph) excerpt(tree callgraph.PathTree, target string) ([]AuthorityFunctionID, int) {
	keys, length := tree.PathExcerpt(target, diagnostic.WitnessLimit)
	path := make([]AuthorityFunctionID, len(keys))
	for i, key := range keys {
		path[i] = view.ids[key]
	}
	return path, length
}
