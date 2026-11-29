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

type requiredApprovalChain struct {
	approval AuthorityFunctionID
	parent   *requiredApprovalChain
	depth    int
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

func (view sourceAuthorityGraph) requiredApprovalChains(root AuthorityFunctionID, paths callgraph.PathTree, intern map[requiredApprovalChain]*requiredApprovalChain) map[AuthorityFunctionID]*requiredApprovalChain {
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
	chains := make(map[string]*requiredApprovalChain, len(nodes))
	targets := make(map[AuthorityFunctionID]*requiredApprovalChain)
	for _, node := range nodes {
		chain := chains[node.Parent]
		id := view.ids[node.Key]
		if view.approvals[node.Key] {
			entry := requiredApprovalChain{approval: id, parent: chain, depth: 1}
			if chain != nil {
				entry.depth += chain.depth
			}
			chain = intern[entry]
			if chain == nil {
				chain = &entry
				intern[entry] = chain
			}
		}
		chains[node.Key] = chain
		if view.privileged[id] != "" && chain != nil {
			targets[id] = chain
		}
	}
	return targets
}

func (report *RequiredApprovalPathComparison) addRoot(base, head sourceAuthorityGraph, root AuthorityFunctionID, oldPaths, newPaths callgraph.PathTree) {
	intern := make(map[requiredApprovalChain]*requiredApprovalChain)
	before := base.requiredApprovalChains(root, oldPaths, intern)
	after := head.requiredApprovalChains(root, newPaths, intern)

	start := len(report.Changes)
	for target, old := range before {
		report.addTarget(root, target, old, after[target])
		delete(after, target)
	}
	for target, next := range after {
		report.addTarget(root, target, nil, next)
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

func (report *RequiredApprovalPathComparison) addTarget(root, target AuthorityFunctionID, before, after *requiredApprovalChain) {
	if before == after {
		return
	}
	removed := make(map[AuthorityFunctionID]bool)
	added := make(map[AuthorityFunctionID]bool)
	// Interned prefixes are shared across captures. Only inspect the suffixes
	// where the chains differ, then compare membership independently of order.
	for before != after {
		if before != nil && (after == nil || before.depth >= after.depth) {
			removed[before.approval] = true
			before = before.parent
		} else {
			added[after.approval] = true
			after = after.parent
		}
	}
	for approval := range removed {
		if !added[approval] {
			report.Changes = append(report.Changes, RequiredApprovalPathChange{Root: root, Target: target, Approval: approval, Kind: "removed"})
		}
	}
	for approval := range added {
		if !removed[approval] {
			report.Changes = append(report.Changes, RequiredApprovalPathChange{Root: root, Target: target, Approval: approval, Kind: "added"})
		}
	}
}

func addApprovalBypassWitnesses(changes []RequiredApprovalPathChange, root AuthorityFunctionID, base, head sourceAuthorityGraph, oldPaths, newPaths callgraph.PathTree) {
	// Group by capture and gate to reuse at most one extra path tree at a time.
	slices.SortFunc(changes, func(a, b RequiredApprovalPathChange) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), compareAuthorityFunctionIDs(a.Approval, b.Approval))
	})
	for first := 0; first < len(changes); {
		last := first + 1
		kind, approval := changes[first].Kind, changes[first].Approval
		for last < len(changes) && changes[last].Kind == kind && changes[last].Approval == approval {
			last++
		}
		other, paths := base, oldPaths
		if kind == "removed" {
			other, paths = head, newPaths
		}
		addGateBypasses(changes[first:last], root, approval, other, paths)
		first = last
	}
}

func addGateBypasses(changes []RequiredApprovalPathChange, root, approval AuthorityFunctionID, view sourceAuthorityGraph, paths callgraph.PathTree) {
	gate := view.privileged[approval]
	declared := view.approvals[gate]
	computed := !declared
	for i := range changes {
		target := view.privileged[changes[i].Target]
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
