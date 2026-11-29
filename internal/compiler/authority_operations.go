package compiler

import (
	"cmp"
	"slices"

	"gosplash.dev/splash/internal/callgraph"
	"gosplash.dev/splash/internal/diagnostic"
	"gosplash.dev/splash/internal/effects"
)

// ModeledOperationReachabilityComparison compares the canonical operation
// names reachable in verified agent and tool source closures.
type ModeledOperationReachabilityComparison struct {
	Status   ComparisonStatus                     `json:"status"`
	Complete bool                                 `json:"complete"`
	Changes  []ModeledOperationReachabilityChange `json:"changes"`
}

type ModeledOperationReachabilityChange struct {
	Root             AuthorityFunctionID    `json:"root"`
	Operation        string                 `json:"operation"`
	Kind             string                 `json:"kind"`
	Function         AuthorityFunctionID    `json:"function"`
	Site             AuthorityEvidencePoint `json:"site"`
	End              AuthorityEvidencePoint `json:"end"`
	Witness          []AuthorityFunctionID  `json:"witness"`
	WitnessLength    int                    `json:"witnessLength"`
	WitnessTruncated bool                   `json:"witnessTruncated"`
}

func (a *analysis) modeledOperationSites() map[string]map[string]effects.Operation {
	var sites map[string]map[string]effects.Operation
	for _, module := range a.modules {
		for _, fact := range module.EffectFacts {
			if len(fact.Operations) == 0 {
				continue
			}
			firstByName := make(map[string]effects.Operation)
			for _, op := range fact.Operations {
				if _, exists := firstByName[op.Name]; !exists {
					firstByName[op.Name] = op
				}
			}
			if sites == nil {
				sites = make(map[string]map[string]effects.Operation)
			}
			sites[a.graph.FunctionKey(fact.Function)] = firstByName
		}
	}
	return sites
}

type reachableOperation struct {
	key       string
	operation effects.Operation
}

func (view sourceAuthorityGraph) reachableOperations(paths callgraph.PathTree) map[string]reachableOperation {
	var result map[string]reachableOperation
	if len(view.operations) == 0 || len(paths) == 0 {
		return nil
	}
	add := func(key string, operations map[string]effects.Operation) {
		for name, op := range operations {
			previous, seen := result[name]
			if !seen || compareAuthorityFunctionIDs(view.ids[key], view.ids[previous.key]) < 0 {
				if result == nil {
					result = make(map[string]reachableOperation)
				}
				result[name] = reachableOperation{key: key, operation: op}
			}
		}
	}
	if len(paths) < len(view.operations) {
		for key := range paths {
			add(key, view.operations[key])
		}
	} else {
		for key, operations := range view.operations {
			if _, reachable := paths[key]; reachable {
				add(key, operations)
			}
		}
	}
	return result
}

func (comparison *ModeledOperationReachabilityComparison) addRoot(base, head *analysis, oldGraph, newGraph sourceAuthorityGraph, root AuthorityFunctionID, oldPaths, newPaths callgraph.PathTree) {
	old, next := oldGraph.reachableOperations(oldPaths), newGraph.reachableOperations(newPaths)
	start := len(comparison.Changes)
	comparison.addChangedOperations(base, oldGraph, root, oldPaths, old, next, "removed")
	comparison.addChangedOperations(head, newGraph, root, newPaths, next, old, "added")
	changes := comparison.Changes[start:]
	if len(changes) != 0 {
		comparison.Status = ComparisonChanged
		slices.SortFunc(changes, func(a, b ModeledOperationReachabilityChange) int {
			return cmp.Compare(a.Operation, b.Operation)
		})
	}
}

func (comparison *ModeledOperationReachabilityComparison) addChangedOperations(program *analysis, view sourceAuthorityGraph, root AuthorityFunctionID, paths callgraph.PathTree, operations, other map[string]reachableOperation, kind string) {
	for name, site := range operations {
		if _, found := other[name]; found {
			continue
		}
		keys, length := paths.PathExcerpt(site.key, diagnostic.WitnessLimit)
		witness := make([]AuthorityFunctionID, len(keys))
		for i, key := range keys {
			witness[i] = view.ids[key]
		}
		comparison.Changes = append(comparison.Changes, ModeledOperationReachabilityChange{
			Root: root, Operation: name, Kind: kind, Function: view.ids[site.key],
			Site: program.authorityEvidencePoint(site.operation.Position), End: program.authorityEvidencePoint(site.operation.End),
			Witness: witness, WitnessLength: length, WitnessTruncated: len(witness) < length,
		})
	}
}
