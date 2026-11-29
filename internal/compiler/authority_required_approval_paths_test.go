package compiler

import (
	"slices"
	"testing"
)

func TestApprovalBypassWitnessForRootNeedsNoSearch(t *testing.T) {
	root := AuthorityFunctionID{Path: "main.splash", Module: "warehouse", Name: "restock"}
	head := sourceAuthorityGraph{
		ids:   map[string]AuthorityFunctionID{"restock": root},
		roots: map[AuthorityFunctionID]string{root: "restock"},
	}
	changes := []RequiredApprovalPathChange{{Root: root, Target: root, Approval: root, Kind: "removed"}}
	work := approvalBypassWork{remaining: 0}
	work.addWitnesses(changes, root, sourceAuthorityGraph{}, head, nil, nil)

	row := changes[0]
	if row.BypassStatus != "available" || row.Bypass == nil {
		t.Fatalf("expected a root witness with no search budget, got %+v", row)
	}
	witness := row.Bypass
	if witness.ApprovalDeclared || witness.WitnessTruncated || witness.WitnessLength != 1 ||
		!slices.Equal(witness.Witness, []AuthorityFunctionID{root}) {
		t.Fatalf("expected a one-node unmarked root witness, got %+v", witness)
	}
}
