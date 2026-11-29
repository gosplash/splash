package main

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	"gosplash.dev/splash/internal/compiler"
)

func TestAuthorityDiffFindsNewGateFreePathDespiteRetainedGate(t *testing.T) {
	binary := buildSplashCLI(t)
	writeCapture := func(body string) string {
		return writeSplashFile(t, t.TempDir(), "main.splash", `module warehouse
fn reserve() needs DB.write {}
approve fn gated_reserve() needs DB.write { reserve() }
agent fn restock() needs DB.write { gated_reserve() `+body+` }
`)
	}
	base, head := writeCapture(""), writeCapture("reserve()")
	root := compiler.AuthorityFunctionID{Path: "main.splash", Module: "warehouse", Name: "restock"}
	target := compiler.AuthorityFunctionID{Path: "main.splash", Module: "warehouse", Name: "reserve"}
	for _, test := range []struct{ base, head, kind string }{{base, head, "added"}, {head, base, "removed"}} {
		report, raw := runTestAuthorityPaths(t, binary, test.base, test.head)
		c := report.Comparison
		if report.Base.Verdict != "verified" || report.Head.Verdict != "verified" || c.DeclaredAuthority.Status != "unchanged" ||
			c.ApprovalDeclarations.Status != "unchanged" || c.PrivilegedReachability.Status != "unchanged" || c.InferredEffects.Complete {
			t.Fatalf("unrelated properties changed or lost uncertainty: %s", raw)
		}
		want := []testAuthorityPath{{Root: root, Target: target, Kind: test.kind, WitnessLength: 2, Witness: []compiler.AuthorityFunctionID{root, target}}}
		got := c.GateFreeReachability
		if got == nil || !got.Complete || got.Status != "changed" || !reflect.DeepEqual(got.Changes, want) {
			t.Fatalf("missing gate-free membership or witness: %s", raw)
		}
		if test.kind == "added" {
			var wire struct {
				Comparison map[string]json.RawMessage
			}
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatal(err)
			}
			const golden = `{"status":"changed","complete":true,"changes":[{"root":{"path":"main.splash","module":"warehouse","name":"restock"},"target":{"path":"main.splash","module":"warehouse","name":"reserve"},"kind":"added","witness":[{"path":"main.splash","module":"warehouse","name":"restock"},{"path":"main.splash","module":"warehouse","name":"reserve"}],"witnessLength":2,"witnessTruncated":false}]}`
			if string(wire.Comparison["gateFreeReachability"]) != golden {
				t.Fatalf("gate-free wire format changed: %s", wire.Comparison["gateFreeReachability"])
			}
		}
	}
	_, v1 := runTestAuthorityDiff(t, binary, base, head, 0)
	if bytes.Contains(v1, []byte(`"gateFreeReachability"`)) {
		t.Fatalf("legacy report gained a semantic field: %s", v1)
	}
}

func TestAuthorityDiffExcludesApprovalAtAgentRoot(t *testing.T) {
	binary := buildSplashCLI(t)
	writeCapture := func(prefix string) string {
		return writeSplashFile(t, t.TempDir(), "main.splash", `module warehouse
fn reserve() needs DB.write {}
`+prefix+`fn restock() needs Agent, DB.write { reserve() }
`)
	}
	report, raw := runTestAuthorityPaths(t, binary, writeCapture("approve "), writeCapture(""))
	c := report.Comparison
	if report.Base.Verdict != "verified" || report.Head.Verdict != "verified" ||
		c.DeclaredAuthority.Status != "unchanged" || c.PrivilegedReachability.Status != "unchanged" {
		t.Fatalf("root change affected ordinary coverage: %s", raw)
	}
	root := compiler.AuthorityFunctionID{Path: "main.splash", Module: "warehouse", Name: "restock"}
	target := compiler.AuthorityFunctionID{Path: "main.splash", Module: "warehouse", Name: "reserve"}
	want := []testAuthorityPath{
		{Root: root, Target: target, Kind: "added", WitnessLength: 2, Witness: []compiler.AuthorityFunctionID{root, target}},
		{Root: root, Target: root, Kind: "added", WitnessLength: 1, Witness: []compiler.AuthorityFunctionID{root}},
	}
	paths := c.GateFreeReachability
	if paths == nil || !paths.Complete || paths.Status != "changed" || !reflect.DeepEqual(paths.Changes, want) {
		t.Fatalf("paths through an approved root were counted as gate-free: %s", raw)
	}
}

func TestAuthorityDiffExcludesApprovedTarget(t *testing.T) {
	binary := buildSplashCLI(t)
	writeCapture := func(prefix string) string {
		return writeSplashFile(t, t.TempDir(), "main.splash", `module warehouse
`+prefix+`fn reserve() needs DB.write {}
agent fn restock() needs DB.write { reserve() }
`)
	}
	base, head := writeCapture(""), writeCapture("approve ")
	report, raw := runTestAuthorityPaths(t, binary, base, head)
	if report.Comparison.PrivilegedReachability.Status != "unchanged" {
		t.Fatalf("ordinary target membership changed: %s", raw)
	}
	root := compiler.AuthorityFunctionID{Path: "main.splash", Module: "warehouse", Name: "restock"}
	target := compiler.AuthorityFunctionID{Path: "main.splash", Module: "warehouse", Name: "reserve"}
	want := []testAuthorityPath{{Root: root, Target: target, Kind: "removed", WitnessLength: 2, Witness: []compiler.AuthorityFunctionID{root, target}}}
	got := report.Comparison.GateFreeReachability
	if got == nil || !got.Complete || got.Status != "changed" || !reflect.DeepEqual(got.Changes, want) {
		t.Fatalf("approved target was counted as gate-free: %s", raw)
	}

	_, raw = runTestAuthorityPaths(t, binary, head, head)
	var identical struct {
		Comparison map[string]json.RawMessage
	}
	if err := json.Unmarshal(raw, &identical); err != nil {
		t.Fatal(err)
	}
	const golden = `{"status":"unchanged","complete":true,"changes":[]}`
	if string(identical.Comparison["gateFreeReachability"]) != golden {
		t.Fatalf("empty gate-free wire format changed: %s", raw)
	}
}

func TestAuthorityDiffFindsGateFreePathWhenGatedPathIsShorter(t *testing.T) {
	binary := buildSplashCLI(t)
	writeCapture := func(body string) string {
		return writeSplashFile(t, t.TempDir(), "main.splash", `module warehouse
fn reserve() needs DB.write {}
fn alternate() needs DB.write { reserve() }
approve fn gated_reserve() needs DB.write { reserve() alternate() }
fn route() needs DB.write { `+body+` }
agent fn restock() needs DB.write { gated_reserve() route() }
`)
	}
	base, head := writeCapture(""), writeCapture("alternate()")
	report, raw := runTestAuthorityPaths(t, binary, base, head)
	if report.Comparison.PrivilegedReachability.Status != "unchanged" || report.Comparison.ApprovalDeclarations.Status != "unchanged" {
		t.Fatalf("ordinary reachability or gate declarations changed: %s", raw)
	}
	paths := report.Comparison.GateFreeReachability
	if paths == nil || paths.Status != "changed" || !paths.Complete || len(paths.Changes) != 2 {
		t.Fatalf("expected two new gate-free targets: %s", raw)
	}
	for _, change := range paths.Changes {
		if change.Target.Name != "reserve" {
			continue
		}
		var names []string
		for _, id := range change.Witness {
			names = append(names, id.Name)
		}
		if change.Kind != "added" || change.WitnessLength != 4 || !reflect.DeepEqual(names, []string{"restock", "route", "alternate", "reserve"}) {
			t.Fatalf("shorter gated path masked the gate-free witness: %s", raw)
		}
		return
	}
	t.Fatalf("missing reserve target: %s", raw)
}
