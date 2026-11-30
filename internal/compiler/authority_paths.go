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

type AuthorityDeclarationMarkerComparison struct {
	Status  ComparisonStatus                   `json:"status"`
	Changes []AuthorityDeclarationMarkerChange `json:"changes"`
}

type AuthorityDeclarationMarkerChange struct {
	Function AuthorityFunctionID `json:"function"`
	Before   bool                `json:"before"`
	After    bool                `json:"after"`
}

func (comparison *AuthorityDeclarationMarkerComparison) add(id AuthorityFunctionID, before, after bool) {
	if before != after {
		comparison.Status = ComparisonChanged
		comparison.Changes = append(comparison.Changes, AuthorityDeclarationMarkerChange{Function: id, Before: before, After: after})
	}
}

type sourceAuthorityGraph struct {
	graph        *callgraph.Graph
	ids          map[string]AuthorityFunctionID
	roots        map[AuthorityFunctionID]string
	privileged   map[AuthorityFunctionID]string
	approvals    map[string]bool
	tools        map[AuthorityFunctionID]bool
	redlines     map[AuthorityFunctionID]bool
	agentAllowed map[AuthorityFunctionID]bool
	operations   map[string]map[string]effects.Operation
}

func (a *analysis) authorityGraph(facts map[AuthorityFunctionID]authorityFunctionFacts) sourceAuthorityGraph {
	view := sourceAuthorityGraph{
		graph: a.graph, ids: make(map[string]AuthorityFunctionID, len(facts)),
		roots: make(map[AuthorityFunctionID]string), privileged: make(map[AuthorityFunctionID]string),
		approvals: make(map[string]bool), tools: make(map[AuthorityFunctionID]bool),
		redlines: make(map[AuthorityFunctionID]bool), agentAllowed: make(map[AuthorityFunctionID]bool),
	}
	for id, fact := range facts {
		key := a.graph.FunctionKey(fact.effects.Function)
		view.ids[key] = id
		node := a.graph.Node(key)
		if node.HasAnnotation(ast.AnnotTool) {
			view.tools[id] = true
		}
		if node.HasAnnotation(ast.AnnotRedline) {
			view.redlines[id] = true
		}
		if node.HasAnnotation(ast.AnnotAgentAllowed) {
			view.agentAllowed[id] = true
		}
		approval := node.HasAnnotation(ast.AnnotApprove)
		if approval {
			view.approvals[key] = true
		}
		if approval || fact.declared()&^effects.Agent != effects.None {
			view.privileged[id] = key
		}
	}
	for _, key := range a.graph.AgentRoots() {
		view.roots[view.ids[key]] = key
	}
	if len(view.roots) != 0 {
		view.operations = a.modeledOperationSites()
	}
	return view
}

func (view sourceAuthorityGraph) appendUnmatched(changes []PrivilegedReachabilityChange, other sourceAuthorityGraph, root AuthorityFunctionID, paths, otherPaths callgraph.PathTree, kind string, scope authorityModuleScope) []PrivilegedReachabilityChange {
	rootSelected := scope.includesFunction(root)
	for key := range paths {
		target := view.ids[key]
		if view.privileged[target] == "" || (!rootSelected && !scope.includesFunction(target)) {
			continue
		}
		if _, found := otherPaths[other.privileged[target]]; found {
			continue
		}
		keys, length := paths.PathExcerpt(key, diagnostic.WitnessLimit)
		witness := make([]AuthorityFunctionID, len(keys))
		for i, key := range keys {
			witness[i] = view.ids[key]
		}
		changes = append(changes, PrivilegedReachabilityChange{
			Root: root, Target: target, Kind: kind, Witness: witness, WitnessLength: length, WitnessTruncated: len(witness) < length,
		})
	}
	return changes
}

func (comparison *PrivilegedReachabilityComparison) addRoot(base, head sourceAuthorityGraph, root AuthorityFunctionID, oldPaths, newPaths callgraph.PathTree, scope authorityModuleScope) {
	start := len(comparison.Changes)
	comparison.Changes = base.appendUnmatched(comparison.Changes, head, root, oldPaths, newPaths, "removed", scope)
	comparison.Changes = head.appendUnmatched(comparison.Changes, base, root, newPaths, oldPaths, "added", scope)
	slices.SortFunc(comparison.Changes[start:], func(a, b PrivilegedReachabilityChange) int {
		return compareAuthorityFunctionIDs(a.Target, b.Target)
	})
	if len(comparison.Changes) > start {
		comparison.Status = ComparisonChanged
	}
}

func (view sourceAuthorityGraph) paths(root AuthorityFunctionID, excluded map[string]bool) callgraph.PathTree {
	if len(view.privileged) == 0 && len(view.operations) == 0 {
		return nil
	}
	return view.rootPaths(root, excluded)
}

func (view sourceAuthorityGraph) rootPaths(root AuthorityFunctionID, excluded map[string]bool) callgraph.PathTree {
	key := view.roots[root]
	if key == "" {
		return nil
	}
	return view.graph.ShortestPathsAvoiding([]string{key}, excluded)
}
