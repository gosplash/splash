package compiler

import (
	"maps"
	"slices"
)

type approvalSetIndex struct {
	ids     []AuthorityFunctionID
	indices map[AuthorityFunctionID]int
}

func newApprovalSetIndex(base, head sourceAuthorityGraph) approvalSetIndex {
	ids := make(map[AuthorityFunctionID]struct{})
	for key := range base.approvals {
		ids[base.ids[key]] = struct{}{}
	}
	for key := range head.approvals {
		ids[head.ids[key]] = struct{}{}
	}
	order := slices.SortedFunc(maps.Keys(ids), compareAuthorityFunctionIDs)
	result := approvalSetIndex{ids: order, indices: make(map[AuthorityFunctionID]int, len(order))}
	for i, id := range order {
		result.indices[id] = i
	}
	return result
}

type approvalSetNode struct {
	left, right *approvalSetNode
}

// approvalSets interns immutable sets in a fixed tree over approval IDs. A set
// has the same pointer regardless of its insertion order. Copying a changed
// path takes logarithmic work, and comparisons skip identical subtrees.
type approvalSets struct {
	index approvalSetIndex
	nodes map[approvalSetNode]*approvalSetNode
	leaf  approvalSetNode
}

func (sets *approvalSets) add(set *approvalSetNode, id AuthorityFunctionID) *approvalSetNode {
	return sets.addAt(set, sets.index.indices[id], 0, len(sets.index.ids))
}

func (sets *approvalSets) addAt(set *approvalSetNode, index, low, high int) *approvalSetNode {
	if high-low == 1 {
		return &sets.leaf
	}
	next := approvalSetChildren(set)
	middle := low + (high-low)/2
	if index < middle {
		next.left = sets.addAt(next.left, index, low, middle)
	} else {
		next.right = sets.addAt(next.right, index, middle, high)
	}
	if existing := sets.nodes[next]; existing != nil {
		return existing
	}
	sets.nodes[next] = &next
	return &next
}

func approvalSetChildren(node *approvalSetNode) approvalSetNode {
	if node == nil {
		return approvalSetNode{}
	}
	return *node
}

func (sets *approvalSets) differences(before, after *approvalSetNode, low, high int, visit func(AuthorityFunctionID, bool)) {
	if before == after {
		return
	}
	if high-low == 1 {
		visit(sets.index.ids[low], after != nil)
		return
	}
	old, next := approvalSetChildren(before), approvalSetChildren(after)
	middle := low + (high-low)/2
	sets.differences(old.left, next.left, low, middle, visit)
	sets.differences(old.right, next.right, middle, high, visit)
}
