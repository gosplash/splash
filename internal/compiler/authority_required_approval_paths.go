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
	Root         AuthorityFunctionID    `json:"root"`
	Target       AuthorityFunctionID    `json:"target"`
	Approval     AuthorityFunctionID    `json:"approval"`
	Kind         string                 `json:"kind"`
	BypassStatus string                 `json:"bypassStatus"`
	Bypass       *ApprovalBypassWitness `json:"bypass,omitempty"`
}

type ApprovalBypassWitness struct {
	ApprovalDeclared bool                  `json:"approvalDeclared"`
	Witness          []AuthorityFunctionID `json:"witness"`
	WitnessLength    int                   `json:"witnessLength"`
	WitnessTruncated bool                  `json:"witnessTruncated"`
}

const approvalBypassWorkLimit = 100_000

const (
	approvalBypassAvailable        = "available"
	approvalBypassNoPath           = "no_path"
	approvalBypassWorkLimitReached = "work_limit"
)

type approvalBypassWork struct {
	remaining          int
	baseKeys, headKeys map[AuthorityFunctionID]string
}

type approvalSuccessorPair struct {
	base, head   string
	rootSelected bool
}

type approvalChangeSpan struct {
	start, end       int
	evidenceCost     int
	evidenceComplete bool
}

type approvalPathWork struct {
	scope                    authorityModuleScope
	index                    approvalSetIndex
	bypass                   approvalBypassWork
	baseEntries, headEntries map[string]string
	changesBySuccessorPair   map[approvalSuccessorPair]approvalChangeSpan
}

func newApprovalPathWork(base, head sourceAuthorityGraph) approvalPathWork {
	return approvalPathWork{
		index:                  newApprovalSetIndex(base, head),
		bypass:                 approvalBypassWork{remaining: approvalBypassWorkLimit},
		baseEntries:            independentApprovalRootSuccessors(base),
		headEntries:            independentApprovalRootSuccessors(head),
		changesBySuccessorPair: make(map[approvalSuccessorPair]approvalChangeSpan),
	}
}

// A plain root with one successor and no incoming call can appear only as the
// first node of its own paths. Roots with the same successor therefore have
// identical required approval relationships below the first node.
func independentApprovalRootSuccessors(view sourceAuthorityGraph) map[string]string {
	if len(view.roots) < 2 {
		return nil
	}
	entries := make(map[string]string)
	for _, root := range view.roots {
		if !view.approvals[root] {
			callees := view.graph.Node(root).Callees()
			if len(callees) == 1 {
				entries[root] = callees[0]
			}
		}
	}
	if len(entries) < 2 {
		return nil
	}
	for _, node := range view.graph.Nodes() {
		for _, callee := range node.Callees() {
			delete(entries, callee)
		}
	}
	return entries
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

func (report *RequiredApprovalPathComparison) addRoot(base, head sourceAuthorityGraph, root AuthorityFunctionID, oldPaths, newPaths callgraph.PathTree, work *approvalPathWork) {
	entry := approvalSuccessorPair{
		base: work.baseEntries[base.roots[root]], head: work.headEntries[head.roots[root]],
		rootSelected: work.scope.includesFunction(root),
	}
	reusable := entry.base != "" && entry.head != ""
	start := len(report.Changes)
	span, found := work.changesBySuccessorPair[entry]
	reuseEvidence := found && span.evidenceComplete && span.evidenceCost <= work.bypass.remaining
	if found {
		for _, row := range report.Changes[span.start:span.end] {
			row.Root = root
			if !reuseEvidence {
				row.BypassStatus = ""
				row.Bypass = nil
			} else if row.Bypass != nil {
				witness := *row.Bypass
				witness.Witness = slices.Clone(witness.Witness)
				witness.Witness[0] = root
				row.Bypass = &witness
			}
			report.Changes = append(report.Changes, row)
		}
	} else {
		sets := approvalSets{index: work.index, nodes: make(map[approvalSetNode]*approvalSetNode)}
		before := base.requiredApprovalSets(root, oldPaths, &sets)
		after := head.requiredApprovalSets(root, newPaths, &sets)
		for target, old := range before {
			report.addTarget(root, target, &sets, old, after[target], work.scope)
			delete(after, target)
		}
		for target, next := range after {
			report.addTarget(root, target, &sets, nil, next, work.scope)
		}
	}
	changes := report.Changes[start:]
	if reuseEvidence {
		// The rooted searches differ only in the first node. Charge the same
		// work as a fresh search to preserve partial evidence at the limit.
		work.bypass.remaining -= span.evidenceCost
		return
	}
	remaining := work.bypass.remaining
	if len(changes) != 0 {
		report.Status = ComparisonChanged
		work.bypass.addWitnesses(changes, root, base, head, oldPaths, newPaths)
		slices.SortFunc(changes, func(a, b RequiredApprovalPathChange) int {
			return cmp.Or(compareAuthorityFunctionIDs(a.Target, b.Target), compareAuthorityFunctionIDs(a.Approval, b.Approval))
		})
	}
	if reusable && !found {
		work.changesBySuccessorPair[entry] = approvalChangeSpan{
			start: start, end: len(report.Changes),
			evidenceCost: remaining - work.bypass.remaining,
			evidenceComplete: !slices.ContainsFunc(changes, func(row RequiredApprovalPathChange) bool {
				return row.BypassStatus == approvalBypassWorkLimitReached
			}),
		}
	}
}

func (report *RequiredApprovalPathComparison) addTarget(root, target AuthorityFunctionID, sets *approvalSets, before, after *approvalSetNode, scope authorityModuleScope) {
	selectedEndpoint := scope.includesFunction(root) || scope.includesFunction(target)
	sets.differences(before, after, 0, len(sets.index.ids), func(approval AuthorityFunctionID, added bool) {
		if !selectedEndpoint && !scope.includesFunction(approval) {
			return
		}
		kind := "removed"
		if added {
			kind = "added"
		}
		report.Changes = append(report.Changes, RequiredApprovalPathChange{Root: root, Target: target, Approval: approval, Kind: kind})
	})
}

func (work *approvalBypassWork) addWitnesses(changes []RequiredApprovalPathChange, root AuthorityFunctionID, base, head sourceAuthorityGraph, oldPaths, newPaths callgraph.PathTree) {
	// Assign the search budget in stable order and share one search per capture and gate.
	slices.SortFunc(changes, func(a, b RequiredApprovalPathChange) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind),
			compareAuthorityFunctionIDs(a.Approval, b.Approval), compareAuthorityFunctionIDs(a.Target, b.Target))
	})
	if work.baseKeys == nil {
		work.baseKeys, work.headKeys = approvalWitnessKeys(base), approvalWitnessKeys(head)
	}
	for first := 0; first < len(changes); {
		last := first + 1
		kind, approval := changes[first].Kind, changes[first].Approval
		for last < len(changes) && changes[last].Kind == kind && changes[last].Approval == approval {
			last++
		}
		other, paths, keys := base, oldPaths, work.baseKeys
		if kind == "removed" {
			other, paths, keys = head, newPaths, work.headKeys
		}
		work.addGateBypasses(changes[first:last], root, approval, other, paths, keys)
		first = last
	}
}

func approvalWitnessKeys(view sourceAuthorityGraph) map[AuthorityFunctionID]string {
	keys := make(map[AuthorityFunctionID]string, len(view.ids))
	for key, id := range view.ids {
		keys[id] = key
	}
	return keys
}

func (work *approvalBypassWork) addGateBypasses(changes []RequiredApprovalPathChange, root, approval AuthorityFunctionID, view sourceAuthorityGraph, paths callgraph.PathTree, keys map[AuthorityFunctionID]string) {
	rootKey := view.roots[root]
	gate := view.privileged[approval]
	declared := view.approvals[gate]
	if !declared {
		gate = ""
	}
	var targets map[string]struct{}
	for i := range changes {
		row := &changes[i]
		target := keys[row.Target]
		_, reachable := paths[target]
		// A capture with no privileged declarations has no cached paths.
		// Its ordinary source reachability can still yield a witness.
		switch {
		case rootKey == "" || target == "" || rootKey == gate || target == gate || (paths != nil && !reachable):
			row.BypassStatus = approvalBypassNoPath
		case rootKey == target:
			row.BypassStatus = approvalBypassAvailable
			row.Bypass = &ApprovalBypassWitness{
				ApprovalDeclared: declared, Witness: []AuthorityFunctionID{root}, WitnessLength: 1,
			}
		case reachable && !declared:
			row.setBypass(view, paths, target, declared)
		default:
			row.BypassStatus = approvalBypassWorkLimitReached
			if work.remaining > 0 {
				if targets == nil {
					targets = make(map[string]struct{})
				}
				targets[target] = struct{}{}
			}
		}
	}
	if len(targets) == 0 {
		return
	}
	found, complete := view.graph.BoundedPathsAvoiding(rootKey, gate, targets, &work.remaining)
	for i := range changes {
		row := &changes[i]
		target := keys[row.Target]
		if _, requested := targets[target]; !requested {
			continue
		}
		if _, reached := found[target]; reached {
			row.setBypass(view, found, target, declared)
		} else if complete {
			row.BypassStatus = approvalBypassNoPath
		}
	}
}

func (row *RequiredApprovalPathChange) setBypass(view sourceAuthorityGraph, paths callgraph.PathTree, target string, declared bool) {
	keys, length := paths.PathExcerpt(target, diagnostic.WitnessLimit)
	witness := make([]AuthorityFunctionID, len(keys))
	for index, key := range keys {
		witness[index] = view.ids[key]
	}
	row.BypassStatus = approvalBypassAvailable
	row.Bypass = &ApprovalBypassWitness{
		ApprovalDeclared: declared, Witness: witness, WitnessLength: length, WitnessTruncated: len(keys) < length,
	}
}
