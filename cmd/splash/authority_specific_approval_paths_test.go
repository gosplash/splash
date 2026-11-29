package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"gosplash.dev/splash/internal/compiler"
)

func TestAuthorityDiffTracksSpecificApprovalPaths(t *testing.T) {
	binary := buildSplashCLI(t)
	writeCapture := func(operator, reviewer string) string {
		return writeSplashFile(t, t.TempDir(), "main.splash", fmt.Sprintf(`module warehouse
fn reserve() needs DB.write {}
approve fn inventory_operator() needs DB.write { %s }
approve fn shipping_reviewer() needs DB.write { %s }
agent fn restock() needs DB.write { inventory_operator() shipping_reviewer() }
`, operator, reviewer))
	}
	base, head := writeCapture("reserve()", ""), writeCapture("", "reserve()")
	report, raw := runTestAuthorityPaths(t, binary, base, head)
	c := report.Comparison
	if report.Base.Verdict != "verified" || report.Head.Verdict != "verified" ||
		c.DeclaredAuthority.Status != "unchanged" || c.PrivilegedReachability.Status != "unchanged" ||
		c.GateFreeReachability.Status != "unchanged" || c.ApprovalDeclarations.Status != "unchanged" {
		t.Fatalf("the switch must keep prior properties stable: %s", raw)
	}
	var wire struct{ Comparison map[string]json.RawMessage }
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	const root = `{"path":"main.splash","module":"warehouse","name":"restock"}`
	const target = `{"path":"main.splash","module":"warehouse","name":"reserve"}`
	const operator = `{"path":"main.splash","module":"warehouse","name":"inventory_operator"}`
	const reviewer = `{"path":"main.splash","module":"warehouse","name":"shipping_reviewer"}`
	expected := `{"status":"changed","complete":true,"changes":[` +
		`{"root":` + root + `,"target":` + target + `,"approval":` + operator + `,"kind":"removed","bypassStatus":"available",` +
		`"bypass":{"approvalDeclared":true,"witness":[` + root + "," + reviewer + "," + target + `],"witnessLength":3,"witnessTruncated":false}},` +
		`{"root":` + root + `,"target":` + target + `,"approval":` + reviewer + `,"kind":"added","bypassStatus":"available",` +
		`"bypass":{"approvalDeclared":true,"witness":[` + root + "," + operator + "," + target + `],"witnessLength":3,"witnessTruncated":false}}]}`
	if string(wire.Comparison["requiredApprovalPaths"]) != expected {
		t.Fatalf("incorrect gate-specific report: %s", raw)
	}
	_, legacy := runTestAuthorityDiff(t, binary, base, head, 0)
	if bytes.Contains(legacy, []byte(`"requiredApprovalPaths"`)) {
		t.Fatalf("v1 gained gate dependency evidence: %s", legacy)
	}
}

func TestAuthorityDiffDistinguishesRemovingAnUnavoidableApprovalMarker(t *testing.T) {
	binary := buildSplashCLI(t)
	writeCapture := func(marker string) string {
		return writeSplashFile(t, t.TempDir(), "main.splash", `module warehouse
fn reserve() needs DB.write {}
`+marker+`fn inventory_operator() needs DB.write { reserve() }
agent fn restock() needs DB.write { inventory_operator() }
`)
	}
	base, head := writeCapture("approve "), writeCapture("")
	_, raw := runTestAuthorityPaths(t, binary, base, head)
	var wire struct {
		Comparison compiler.AuthorityComparison
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	report := wire.Comparison.RequiredApprovalPaths
	if report == nil || report.Status != "changed" || !report.Complete || len(report.Changes) != 2 {
		t.Fatalf("missing required-gate removals: %s", raw)
	}
	for _, row := range report.Changes {
		if row.Kind != "removed" || row.Approval.Name != "inventory_operator" ||
			row.Bypass == nil || row.Bypass.ApprovalDeclared || len(row.Bypass.Witness) < 2 ||
			row.Bypass.Witness[1].Name != row.Approval.Name {
			t.Fatalf("the path still visits the formerly gated declaration: %s", raw)
		}
	}
}

func TestAuthorityDiffFindsLongerBypassOfASpecificGate(t *testing.T) {
	binary := buildSplashCLI(t)
	writeCapture := func(secondary string) string {
		return writeSplashFile(t, t.TempDir(), "main.splash", fmt.Sprintf(`module warehouse
fn reserve() needs DB.write {}
fn detour() needs DB.write { reserve() }
approve fn operator() needs DB.write { reserve() }
approve fn reviewer() needs DB.write { %s }
agent fn restock() needs DB.write { operator() reviewer() }
`, secondary))
	}
	_, raw := runTestAuthorityPaths(t, binary, writeCapture(""), writeCapture("detour()"))
	var wire struct {
		Comparison compiler.AuthorityComparison
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	report := wire.Comparison.RequiredApprovalPaths
	for _, row := range report.Changes {
		if row.Target.Name != "reserve" || row.Approval.Name != "operator" || row.Kind != "removed" {
			continue
		}
		if row.Bypass == nil || !row.Bypass.ApprovalDeclared || row.Bypass.WitnessLength != 4 ||
			row.Bypass.Witness[1].Name != "reviewer" || row.Bypass.Witness[2].Name != "detour" {
			t.Fatalf("expected longer path around operator: %s", raw)
		}
		return
	}
	t.Fatalf("shorter gated route hid a longer bypass: %s", raw)
}

func TestAuthorityDiffKeepsBypassForReachableTargetWithNoRemainingGrant(t *testing.T) {
	binary := buildSplashCLI(t)
	writeCapture := func(marker string) string {
		return writeSplashFile(t, t.TempDir(), "main.splash", `module warehouse
`+marker+`fn confirm() {}
fn reserve() needs DB.write {}
agent fn restock() needs DB.write { confirm() reserve() }
`)
	}
	_, raw := runTestAuthorityPaths(t, binary, writeCapture("approve "), writeCapture(""))
	var wire struct {
		Comparison compiler.AuthorityComparison
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	report := wire.Comparison.RequiredApprovalPaths
	if report == nil || len(report.Changes) != 1 {
		t.Fatalf("expected one removed relationship: %s", raw)
	}
	row := report.Changes[0]
	if row.Kind != "removed" || row.Target.Name != "confirm" || row.Approval != row.Target ||
		row.Bypass == nil || row.Bypass.ApprovalDeclared || row.Bypass.WitnessLength != 2 || row.Bypass.Witness[1] != row.Target {
		t.Fatalf("reachable target lost its bypass evidence: %s", raw)
	}
}

type testRequiredApprovalChanges struct {
	Status   string
	Complete bool
	Changes  []struct {
		Root, Target, Approval compiler.AuthorityFunctionID
		Kind, BypassStatus     string
		Bypass                 *compiler.ApprovalBypassWitness
	}
}

func readRequiredApprovalChanges(t *testing.T, raw []byte) *testRequiredApprovalChanges {
	t.Helper()
	var report struct {
		Comparison struct {
			RequiredApprovalPaths *testRequiredApprovalChanges
		}
	}
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatal(err)
	}
	if report.Comparison.RequiredApprovalPaths == nil {
		t.Fatalf("missing required approval paths: %s", raw)
	}
	return report.Comparison.RequiredApprovalPaths
}

func TestAuthorityDiffKeepsBypassWhenCaptureHasNoPrivilegedDeclarations(t *testing.T) {
	binary := buildSplashCLI(t)
	writeCapture := func(marker string) string {
		return writeSplashFile(t, t.TempDir(), "main.splash", "module warehouse\n"+
			marker+"fn confirm() {}\nagent fn restock() { confirm() }\n")
	}
	_, raw := runTestAuthorityPaths(t, binary, writeCapture("approve "), writeCapture(""))
	changes := readRequiredApprovalChanges(t, raw).Changes
	if len(changes) != 1 {
		t.Fatalf("expected the removed marker relationship: %s", raw)
	}
	row := changes[0]
	if row.BypassStatus != "available" || row.Bypass == nil || row.Bypass.ApprovalDeclared ||
		row.Bypass.WitnessLength != 2 || row.Bypass.Witness[1].Name != "confirm" {
		t.Fatalf("expected reachable unmarked declaration: %s", raw)
	}
}

func TestAuthorityDiffReportsNoBypassForStillDominatedTargetLosingGrant(t *testing.T) {
	binary := buildSplashCLI(t)
	writeCapture := func(grant string) string {
		return writeSplashFile(t, t.TempDir(), "main.splash", fmt.Sprintf(`module warehouse
fn reserve() %s {}
approve fn confirm() needs DB.write { reserve() }
agent fn restock() needs DB.write { confirm() }
`, grant))
	}
	_, raw := runTestAuthorityPaths(t, binary, writeCapture("needs DB.write"), writeCapture(""))
	changes := readRequiredApprovalChanges(t, raw).Changes
	if len(changes) != 1 {
		t.Fatalf("expected the removed relationship to reserve: %s", raw)
	}
	row := changes[0]
	if row.Kind != "removed" || row.Target.Name != "reserve" || row.Approval.Name != "confirm" ||
		row.BypassStatus != "no_path" || row.Bypass != nil {
		t.Fatalf("expected no path around the retained approval: %s", raw)
	}
}

func TestAuthorityDiffBoundsBypassWorkAcrossRoots(t *testing.T) {
	binary := buildSplashCLI(t)
	const gates = 144
	writeCapture := func(bypass bool) string {
		var source, rootCalls, bypassCalls strings.Builder
		source.WriteString("module warehouse\n")
		for i := range gates {
			fmt.Fprintf(&source, "fn target_%03d() needs DB.write {}\napprove fn gate_%03d() needs DB.write { target_%03d() }\n", i, i, i)
			fmt.Fprintf(&rootCalls, "gate_%03d() ", i)
			if bypass {
				fmt.Fprintf(&bypassCalls, "target_%03d() ", i)
			}
		}
		fmt.Fprintf(&source, "approve fn zz_bypass() needs DB.write { %s }\n", bypassCalls.String())
		for i := range 2 {
			fmt.Fprintf(&source, "agent fn root_%d() needs DB.write { %s zz_bypass() }\n", i, rootCalls.String())
		}
		return writeSplashFile(t, t.TempDir(), "main.splash", source.String())
	}
	base, head := writeCapture(false), writeCapture(true)
	_, raw := runTestAuthorityPaths(t, binary, base, head)
	paths := readRequiredApprovalChanges(t, raw)
	if paths.Status != "changed" || !paths.Complete || len(paths.Changes) != 2*gates {
		t.Fatalf("expected %d exact required approval removals", 2*gates)
	}
	var exhausted int
	for i, row := range paths.Changes {
		if row.Root.Name != fmt.Sprintf("root_%d", i/gates) || row.Target.Name != fmt.Sprintf("target_%03d", i%gates) ||
			row.Approval.Name != fmt.Sprintf("gate_%03d", i%gates) || row.Kind != "removed" {
			t.Fatalf("unexpected semantic change at row %d: %+v", i, row)
		}
		switch row.BypassStatus {
		case "available":
			if exhausted != 0 || row.Bypass == nil || len(row.Bypass.Witness) != 3 ||
				row.Bypass.Witness[1].Name != "zz_bypass" || row.Bypass.Witness[2] != row.Target {
				t.Fatalf("unexpected witness at row %d: %+v", i, row)
			}
		case "work_limit":
			if i < gates || row.Bypass != nil {
				t.Fatalf("unexpected budget exhaustion at row %d: %+v", i, row)
			}
			exhausted++
		default:
			t.Fatalf("unexpected status at row %d: %+v", i, row)
		}
	}
	if exhausted == 0 {
		t.Fatal("second root did not share the work budget")
	}
	if _, repeated := runTestAuthorityPaths(t, binary, base, head); !bytes.Equal(raw, repeated) {
		t.Fatal("evidence report varied between runs")
	}
}

func TestAuthorityDiffPreservesWitnessBudgetForEquivalentEntries(t *testing.T) {
	binary := buildSplashCLI(t)
	const roots = 40
	writeCapture := func(bypass bool) string {
		var source strings.Builder
		source.WriteString("module warehouse\nfn reserve() needs DB.write {}\n")
		source.WriteString("approve fn gate() needs DB.write { reserve() }\n")
		source.WriteString("fn entry() needs DB.write { gate() chain_0() }\n")
		for i := range 1400 {
			body := ""
			if i < 1399 {
				body = fmt.Sprintf("chain_%d()", i+1)
			} else if bypass {
				body = "reserve()"
			}
			fmt.Fprintf(&source, "fn chain_%d() needs DB.write { %s }\n", i, body)
		}
		for i := range roots {
			fmt.Fprintf(&source, "agent fn root_%02d() needs DB.write { entry() }\n", i)
		}
		return writeSplashFile(t, t.TempDir(), "main.splash", source.String())
	}
	base, head := writeCapture(false), writeCapture(true)
	_, raw := runTestAuthorityPaths(t, binary, base, head)
	paths := readRequiredApprovalChanges(t, raw)
	if !paths.Complete || len(paths.Changes) != roots {
		t.Fatalf("expected a complete comparison with %d removals", roots)
	}
	var exhausted int
	for i, row := range paths.Changes {
		if row.Root.Name != fmt.Sprintf("root_%02d", i) || row.Target.Name != "reserve" ||
			row.Approval.Name != "gate" || row.Kind != "removed" {
			t.Fatalf("incorrect relationship at row %d: %+v", i, row)
		}
		switch row.BypassStatus {
		case "available":
			if exhausted != 0 || row.Bypass == nil || row.Bypass.Witness[0] != row.Root ||
				row.Bypass.WitnessLength != 1403 || !row.Bypass.WitnessTruncated {
				t.Fatalf("incorrect root-relative evidence at row %d: %+v", i, row)
			}
		case "work_limit":
			if row.Bypass != nil {
				t.Fatalf("omitted evidence at row %d has a witness: %+v", i, row)
			}
			exhausted++
		default:
			t.Fatalf("unexpected evidence status at row %d: %+v", i, row)
		}
	}
	if exhausted == 0 || exhausted == roots {
		t.Fatalf("expected evidence before and after the shared search limit, got %d omitted witnesses", exhausted)
	}
	if _, repeated := runTestAuthorityPaths(t, binary, base, head); !bytes.Equal(raw, repeated) {
		t.Fatal("root-relative evidence varied between runs")
	}
}

func TestAuthorityDiffDistinguishesEntryThatCanBeCalled(t *testing.T) {
	binary := buildSplashCLI(t)
	writeCapture := func(body string) string {
		return writeSplashFile(t, t.TempDir(), "main.splash", fmt.Sprintf(`module warehouse
fn reserve() needs DB.write {}
approve fn gate() needs DB.write { reserve() %s }
fn entry() needs DB.write { gate() }
agent fn root_a() needs DB.write { entry() }
agent fn root_b() needs DB.write { entry() }
`, body))
	}
	_, raw := runTestAuthorityPaths(t, binary, writeCapture("root_a()"), writeCapture(""))
	paths := readRequiredApprovalChanges(t, raw)
	if !paths.Complete || len(paths.Changes) != 1 {
		t.Fatalf("expected only root_b's removed requirement for calls to root_a: %s", raw)
	}
	row := paths.Changes[0]
	if row.Root.Name != "root_b" || row.Target.Name != "root_a" || row.Approval.Name != "gate" ||
		row.Kind != "removed" || row.BypassStatus != "no_path" || row.Bypass != nil {
		t.Fatalf("root_a is its own entry and root_b's former target: %+v", row)
	}
}

func TestAuthorityDiffIncludesApprovedRootOnRecursivePaths(t *testing.T) {
	binary := buildSplashCLI(t)
	writeCapture := func(marker string) string {
		return writeSplashFile(t, t.TempDir(), "main.splash", `module warehouse
fn reserve() needs DB.write {}
fn loop_a() needs DB.write { loop_b() reserve() }
fn loop_b() needs DB.write { loop_a() }
`+marker+`fn restock() needs Agent, DB.write { loop_a() }
`)
	}
	_, raw := runTestAuthorityPaths(t, binary, writeCapture("approve "), writeCapture(""))
	var wire struct {
		Comparison compiler.AuthorityComparison
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	report := wire.Comparison.RequiredApprovalPaths
	if report == nil || len(report.Changes) != 4 {
		t.Fatalf("expected approval change for root and all recursive targets: %s", raw)
	}
	for _, row := range report.Changes {
		if row.Kind != "removed" || row.Root.Name != "restock" || row.Approval != row.Root ||
			row.Bypass == nil || row.Bypass.ApprovalDeclared || row.Bypass.Witness[0] != row.Root {
			t.Fatalf("root approval did not dominate recursive reachability: %s", raw)
		}
	}
}
