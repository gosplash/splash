package main

import (
	"bytes"
	"encoding/json"
	"fmt"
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
		`{"root":` + root + `,"target":` + target + `,"approval":` + operator + `,"kind":"removed",` +
		`"bypass":{"approvalDeclared":true,"witness":[` + root + "," + reviewer + "," + target + `],"witnessLength":3,"witnessTruncated":false}},` +
		`{"root":` + root + `,"target":` + target + `,"approval":` + reviewer + `,"kind":"added",` +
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
