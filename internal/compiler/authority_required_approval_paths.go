package compiler

import (
	"cmp"
	"slices"

	"gosplash.dev/splash/internal/callgraph"
	"gosplash.dev/splash/internal/diagnostic"
)

// RequiredApprovalPathComparison compares approvals on every resolved call
// path from an agent root to a privileged declaration.
type RequiredApprovalPathComparison struct {
	Status   ComparisonStatus             `json:"status"`
	Complete bool                         `json:"complete"`
	Changes  []RequiredApprovalPathChange `json:"changes"`
}

type RequiredApprovalPathChange struct {
	Root     AuthorityFunctionID    `json:"root"`
	Target   AuthorityFunctionID    `json:"target"`
	Approval AuthorityFunctionID    `json:"approval"`
	Kind     string                 `json:"kind"`
	Bypass   *ApprovalBypassWitness `json:"bypass,omitempty"`
}

type ApprovalBypassWitness struct {
	ApprovalDeclared bool                  `json:"approvalDeclared"`
	Witness          []AuthorityFunctionID `json:"witness"`
	WitnessLength    int                   `json:"witnessLength"`
	WitnessTruncated bool                  `json:"witnessTruncated"`
}

// Equal canonical topology and root, privilege and approval membership imply
// equal approval dependencies. This proof is independent of the source text.
func sameApprovalDependencies(base, head sourceAuthorityGraph) bool {
	if len(base.ids) != len(head.ids) {
		return false
	}
	headKeys := make(map[AuthorityFunctionID]string, len(head.ids))
	for key, id := range head.ids {
		headKeys[id] = key
	}
	for key, id := range base.ids {
		nextKey, exists := headKeys[id]
		if !exists || (base.roots[id] == "") != (head.roots[id] == "") ||
			(base.privileged[id] == "") != (head.privileged[id] == "") ||
			base.approvals[key] != head.approvals[nextKey] {
			return false
		}
		before := base.graph.Node(key).Callees()
		after := head.graph.Node(nextKey)
		if len(before) != len(after.Callees()) {
			return false
		}
		for _, edge := range before {
			if target, known := base.ids[edge]; !known || !after.Calls(headKeys[target]) {
				return false
			}
		}
	}
	return true
}

func (view sourceAuthorityGraph) requiredApprovalSets(root AuthorityFunctionID, paths callgraph.PathTree, sets *approvalSets) map[AuthorityFunctionID]*approvalSetNode {
	key := view.roots[root]
	if key == "" || len(view.approvals) == 0 {
		return nil
	}
	reachesApproval := false
	for node := range paths {
		if view.approvals[node] {
			reachesApproval = true
			break
		}
	}
	if !reachesApproval {
		return nil
	}
	nodes := view.graph.Dominators(key)
	required := make(map[string]*approvalSetNode, len(nodes))
	targets := make(map[AuthorityFunctionID]*approvalSetNode)
	for _, node := range nodes {
		set := required[node.Parent]
		id := view.ids[node.Key]
		if view.approvals[node.Key] {
			set = sets.add(set, id)
		}
		required[node.Key] = set
		if view.privileged[id] != "" && set != nil {
			targets[id] = set
		}
	}
	return targets
}

func (report *RequiredApprovalPathComparison) addRoot(base, head sourceAuthorityGraph, root AuthorityFunctionID, oldPaths, newPaths callgraph.PathTree, index approvalSetIndex) {
	sets := approvalSets{index: index, nodes: make(map[approvalSetNode]*approvalSetNode)}
	before := base.requiredApprovalSets(root, oldPaths, &sets)
	after := head.requiredApprovalSets(root, newPaths, &sets)

	start := len(report.Changes)
	for target, old := range before {
		report.addTarget(root, target, &sets, old, after[target])
		delete(after, target)
	}
	for target, next := range after {
		report.addTarget(root, target, &sets, nil, next)
	}
	changes := report.Changes[start:]
	if len(changes) == 0 {
		return
	}
	report.Status = ComparisonChanged
	addApprovalBypassWitnesses(changes, root, base, head, oldPaths, newPaths)
	slices.SortFunc(changes, func(a, b RequiredApprovalPathChange) int {
		return cmp.Or(compareAuthorityFunctionIDs(a.Target, b.Target), compareAuthorityFunctionIDs(a.Approval, b.Approval))
	})
}

func (report *RequiredApprovalPathComparison) addTarget(root, target AuthorityFunctionID, sets *approvalSets, before, after *approvalSetNode) {
	sets.differences(before, after, 0, len(sets.index.ids), func(approval AuthorityFunctionID, added bool) {
		kind := "removed"
		if added {
			kind = "added"
		}
		report.Changes = append(report.Changes, RequiredApprovalPathChange{Root: root, Target: target, Approval: approval, Kind: kind})
	})
}

func addApprovalBypassWitnesses(changes []RequiredApprovalPathChange, root AuthorityFunctionID, base, head sourceAuthorityGraph, oldPaths, newPaths callgraph.PathTree) {
	// Group by capture and gate to reuse at most one extra path tree at a time.
	slices.SortFunc(changes, func(a, b RequiredApprovalPathChange) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), compareAuthorityFunctionIDs(a.Approval, b.Approval))
	})
	baseKeys, headKeys := reachableFunctionKeys(base, oldPaths), reachableFunctionKeys(head, newPaths)
	for first := 0; first < len(changes); {
		last := first + 1
		kind, approval := changes[first].Kind, changes[first].Approval
		for last < len(changes) && changes[last].Kind == kind && changes[last].Approval == approval {
			last++
		}
		other, paths, keys := base, oldPaths, baseKeys
		if kind == "removed" {
			other, paths, keys = head, newPaths, headKeys
		}
		addGateBypasses(changes[first:last], root, approval, other, paths, keys)
		first = last
	}
}

func reachableFunctionKeys(view sourceAuthorityGraph, paths callgraph.PathTree) map[AuthorityFunctionID]string {
	keys := make(map[AuthorityFunctionID]string, len(paths))
	for key := range paths {
		keys[view.ids[key]] = key
	}
	return keys
}

func addGateBypasses(changes []RequiredApprovalPathChange, root, approval AuthorityFunctionID, view sourceAuthorityGraph, paths callgraph.PathTree, targets map[AuthorityFunctionID]string) {
	gate := view.privileged[approval]
	declared := view.approvals[gate]
	computed := !declared
	for i := range changes {
		target := targets[changes[i].Target]
		if !computed {
			// A witness is useful only for a pair still reachable in this capture.
			if _, reachable := paths[target]; !reachable {
				continue
			}
			paths = view.paths(root, map[string]bool{gate: true})
			computed = true
		}
		keys, length := paths.PathExcerpt(target, diagnostic.WitnessLimit)
		if length == 0 {
			continue
		}
		witness := make([]AuthorityFunctionID, len(keys))
		for index, key := range keys {
			witness[index] = view.ids[key]
		}
		changes[i].Bypass = &ApprovalBypassWitness{
			ApprovalDeclared: declared, Witness: witness, WitnessLength: length, WitnessTruncated: len(keys) < length,
		}
	}
}
