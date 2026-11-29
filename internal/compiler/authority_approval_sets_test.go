package compiler

import (
	"fmt"
	"slices"
	"testing"
)

func TestApprovalSetsShareMembershipAfterGateReordering(t *testing.T) {
	const size = 1001
	index := approvalSetIndex{ids: make([]AuthorityFunctionID, size), indices: make(map[AuthorityFunctionID]int, size)}
	for i := range index.ids {
		index.ids[i] = AuthorityFunctionID{Name: fmt.Sprintf("gate_%04d", i)}
		index.indices[index.ids[i]] = i
	}
	sets := approvalSets{index: index, nodes: make(map[approvalSetNode]*approvalSetNode)}
	before, after := sets.add(nil, index.ids[0]), sets.add(nil, index.ids[1])
	before, after = sets.add(before, index.ids[1]), sets.add(after, index.ids[0])
	for _, id := range index.ids[2:] {
		if before != after {
			t.Fatalf("equal prefixes had distinct sets before adding %v", id)
		}
		before, after = sets.add(before, id), sets.add(after, id)
	}
	if before != after {
		t.Fatal("full sets with reordered approvals did not share their representation")
	}

	reduced := sets.add(nil, index.ids[0])
	reduced = sets.add(reduced, index.ids[size-1])
	var removed []AuthorityFunctionID
	sets.differences(before, reduced, 0, size, func(id AuthorityFunctionID, added bool) {
		if added {
			t.Fatalf("subset unexpectedly added %v", id)
		}
		removed = append(removed, id)
	})
	if !slices.Equal(removed, index.ids[1:size-1]) {
		t.Fatalf("incorrect subset differences: %d entries", len(removed))
	}
}
