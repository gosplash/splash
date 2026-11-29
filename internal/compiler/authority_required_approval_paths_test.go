package compiler

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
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

func TestRequiredApprovalPathReusePreservesRootOrderAndWitnesses(t *testing.T) {
	capture := func(detour, incoming, fromAlternate, toAlternate, rootApproval string) (*VerifiedProgram, sourceAuthorityGraph) {
		return approvalPathCapture(t, fmt.Sprintf(`module warehouse
fn reserve() needs DB.write {}
approve fn alternate_gate() needs DB.write { reserve() }
fn alternate() needs DB.write { alternate_gate() }
approve fn gate() needs DB.write { reserve() %s }
fn detour() needs DB.write { %s }
fn entry() needs DB.write { gate() detour() }
%s fn root_with_approval() needs Agent, DB.write { entry() }
agent fn root_to_alternate_b() needs DB.write { %s() }
agent fn root_to_alternate_a() needs DB.write { %s() }
agent fn root_from_alternate() needs DB.write { %s() }
agent fn root_called() needs DB.write { entry() }
agent fn root_b() needs DB.write { entry() }
agent fn root_a() needs DB.write { entry() }
`, incoming, detour, rootApproval, toAlternate, toAlternate, fromAlternate))
	}
	base, before := capture("", "root_called()", "alternate", "entry", "approve")
	head, after := capture("reserve()", "", "entry", "alternate", "")
	want, wantWork := compareRequiredApprovalPathsForTest(before, after, approvalBypassWorkLimit, false)
	got, gotWork := compareRequiredApprovalPathsForTest(before, after, approvalBypassWorkLimit, true)
	assertRequiredApprovalPathEquality(t, "reuse", got, want)
	if gotWork != wantWork {
		t.Errorf("reuse left %d budget units, ordinary traversal left %d", gotWork, wantWork)
	}

	public, err := CompareSemanticAuthority(base, head)
	if err != nil {
		t.Fatal(err)
	}
	if public.RequiredApprovalPaths == nil {
		t.Fatal("public comparison omitted required approval paths")
	}
	assertRequiredApprovalPathEquality(t, "public comparison", *public.RequiredApprovalPaths, want)

	var rootOrder []string
	for _, row := range public.RequiredApprovalPaths.Changes {
		if len(rootOrder) == 0 || rootOrder[len(rootOrder)-1] != row.Root.Name {
			rootOrder = append(rootOrder, row.Root.Name)
		}
		if row.Bypass != nil && (len(row.Bypass.Witness) == 0 || row.Bypass.Witness[0] != row.Root) {
			t.Errorf("witness for %s has the wrong root: %v", row.Root.Name, row.Bypass.Witness)
		}
	}
	wantRoots := []string{"root_a", "root_b", "root_called", "root_from_alternate",
		"root_to_alternate_a", "root_to_alternate_b", "root_with_approval"}
	if !slices.Equal(rootOrder, wantRoots) {
		t.Errorf("root order = %v, want %v", rootOrder, wantRoots)
	}
}

func TestRequiredApprovalPathReusePreservesSearchBudget(t *testing.T) {
	capture := func(bypass bool) sourceAuthorityGraph {
		var source strings.Builder
		source.WriteString(`module warehouse
fn reserve() needs DB.write {}
approve fn gate() needs DB.write { reserve() }
fn entry() needs DB.write { gate() step_0() }
agent fn root_c() needs DB.write { entry() }
agent fn root_b() needs DB.write { entry() }
agent fn root_a() needs DB.write { entry() }
`)
		for i := range 9 {
			var next string
			if i < 8 {
				next = fmt.Sprintf("step_%d()", i+1)
			} else if bypass {
				next = "reserve()"
			}
			fmt.Fprintf(&source, "fn step_%d() needs DB.write { %s }\n", i, next)
		}
		_, graph := approvalPathCapture(t, source.String())
		return graph
	}
	base, head := capture(false), capture(true)
	id := func(name string) AuthorityFunctionID {
		return AuthorityFunctionID{Path: "main.splash", Module: "warehouse", Name: name}
	}

	// The search expands the root (2 units), entry (3 units), and nine chain
	// nodes (2 units each) before finding reserve by the 12-node bypass.
	const searchCost = 23
	for _, test := range []struct {
		name      string
		budget    int
		available int
		remaining int
	}{
		{name: "exhausted before search"},
		{name: "first witness exactly", budget: searchCost, available: 1},
		{name: "second witness one unit short", budget: 2*searchCost - 1, available: 1},
		{name: "all witnesses exactly", budget: 3 * searchCost, available: 3},
		{name: "one unit left", budget: 3*searchCost + 1, available: 3, remaining: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			want := RequiredApprovalPathComparison{Status: ComparisonChanged, Complete: true}
			for i, name := range []string{"root_a", "root_b", "root_c"} {
				root, reserve := id(name), id("reserve")
				row := RequiredApprovalPathChange{
					Root: root, Target: reserve, Approval: id("gate"), Kind: "removed", BypassStatus: "work_limit",
				}
				if i < test.available {
					row.BypassStatus = "available"
					row.Bypass = &ApprovalBypassWitness{
						ApprovalDeclared: true,
						Witness: []AuthorityFunctionID{root, id("step_3"), id("step_4"), id("step_5"),
							id("step_6"), id("step_7"), id("step_8"), reserve},
						WitnessLength: 12, WitnessTruncated: true,
					}
				}
				want.Changes = append(want.Changes, row)
			}
			ordinary, ordinaryWork := compareRequiredApprovalPathsForTest(base, head, test.budget, false)
			assertRequiredApprovalPathEquality(t, "ordinary traversal", ordinary, want)
			if ordinaryWork != test.remaining {
				t.Fatalf("ordinary traversal left %d budget units, want %d", ordinaryWork, test.remaining)
			}
			reused, reusedWork := compareRequiredApprovalPathsForTest(base, head, test.budget, true)
			assertRequiredApprovalPathEquality(t, "reuse", reused, ordinary)
			if reusedWork != ordinaryWork {
				t.Errorf("reuse left %d budget units, ordinary traversal left %d", reusedWork, ordinaryWork)
			}
		})
	}
}

func approvalPathCapture(t *testing.T, source string) (*VerifiedProgram, sourceAuthorityGraph) {
	t.Helper()
	entry := filepath.Join(t.TempDir(), "main.splash")
	if err := os.WriteFile(entry, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	program, diagnostics, err := Analyze(entry)
	if err != nil {
		t.Fatalf("analyze capture: %v (%v)", err, diagnostics)
	}
	verified, result, err := Verify(program)
	if err != nil {
		t.Fatalf("verify capture: %v (%+v)", err, result)
	}
	facts, err := verified.verified.authorityFacts()
	if err != nil {
		t.Fatal(err)
	}
	return verified, verified.verified.authorityGraph(facts)
}

func compareRequiredApprovalPathsForTest(base, head sourceAuthorityGraph, budget int, reuse bool) (RequiredApprovalPathComparison, int) {
	work := newApprovalPathWork(base, head)
	work.bypass.remaining = budget
	if !reuse {
		work.baseEntries, work.headEntries = nil, nil
	}
	roots := maps.Clone(base.roots)
	maps.Copy(roots, head.roots)
	report := RequiredApprovalPathComparison{Status: ComparisonUnchanged, Complete: true, Changes: []RequiredApprovalPathChange{}}
	for _, root := range slices.SortedFunc(maps.Keys(roots), compareAuthorityFunctionIDs) {
		report.addRoot(base, head, root, base.paths(root, nil), head.paths(root, nil), &work)
	}
	return report, work.bypass.remaining
}

func assertRequiredApprovalPathEquality(t *testing.T, label string, got, want RequiredApprovalPathComparison) {
	t.Helper()
	if reflect.DeepEqual(got, want) {
		return
	}
	if got.Status != want.Status || got.Complete != want.Complete || len(got.Changes) != len(want.Changes) {
		t.Errorf("%s reported %s, complete=%t, %d rows, want %s, complete=%t, %d rows",
			label, got.Status, got.Complete, len(got.Changes), want.Status, want.Complete, len(want.Changes))
		return
	}
	for i, gotRow := range got.Changes {
		wantRow := want.Changes[i]
		if !reflect.DeepEqual(gotRow, wantRow) {
			gotJSON, _ := json.Marshal(gotRow)
			wantJSON, _ := json.Marshal(wantRow)
			t.Errorf("%s changed row %d\n got %s\nwant %s", label, i, gotJSON, wantJSON)
			return
		}
	}
	t.Errorf("%s changed the comparison from %+v to %+v", label, want, got)
}
