package main

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestAuthorityDiffTracksSandboxAllowPresence(t *testing.T) {
	binary := buildSplashCLI(t)
	writeCapture := func(args string) string {
		return writeSplashFile(t, t.TempDir(), "main.splash", `module warehouse
@sandbox(`+args+`)
agent fn quote() -> Int { return 42 }
`)
	}
	base := writeCapture("deny: []")
	head := writeCapture("allow: [], deny: []")
	report, raw := runTestAuthorityPaths(t, binary, base, head)
	if report.Base.Verdict != "verified" || report.Head.Verdict != "verified" ||
		report.Comparison.DeclaredAuthority.Status != "unchanged" || report.Comparison.InferredEffects.Status != "unchanged" {
		t.Fatalf("unrelated authority properties changed: %s", raw)
	}
	var wire struct{ Comparison map[string]json.RawMessage }
	const expected = `{"status":"changed","changes":[{"function":{"path":"main.splash","module":"warehouse","name":"quote"},"before":{"deny":[]},"after":{"allow":[],"deny":[]}}]}`
	if err := json.Unmarshal(raw, &wire); err != nil || string(wire.Comparison["sandboxPolicies"]) != expected {
		t.Fatalf("missing explicit empty allow difference: %v, %s", err, raw)
	}
	_, legacy := runTestAuthorityDiff(t, binary, base, head, 0)
	if bytes.Contains(legacy, []byte(`"sandboxPolicies"`)) {
		t.Fatalf("v1 gained sandbox evidence: %s", legacy)
	}
}

func TestAuthorityDiffTracksSandboxPolicyWithoutReachableEffects(t *testing.T) {
	binary := buildSplashCLI(t)
	writeCapture := func(annotation, signature string) string {
		return writeSplashFile(t, t.TempDir(), "main.splash", `module warehouse
fn shipping() needs Net -> Int { return 42 }
`+annotation+`agent fn quote() `+signature+`
`)
	}
	const narrow = "@sandbox(allow: [DB.read])\n"
	const wide = "@sandbox(allow: [DB.read, Net], deny: [DB.admin])\n"
	const equivalent = "@sandbox(allow: [Agent, Net, DB.read], deny: [Agent, DB.admin])\n"
	const pure = "-> Int { return 42 }"
	const reachable = "needs Net -> Int { return shipping() }"
	base, head := writeCapture(narrow, pure), writeCapture(wide, pure)
	assertPolicy := func(base, head, expected string) {
		t.Helper()
		report, raw := runTestAuthorityPaths(t, binary, base, head)
		if report.Base.Verdict != "verified" || report.Head.Verdict != "verified" ||
			report.Comparison.DeclaredAuthority.Status != "unchanged" || report.Comparison.PrivilegedReachability.Status != "unchanged" {
			t.Fatalf("unexpected authority properties: %s", raw)
		}
		var wire struct{ Comparison map[string]json.RawMessage }
		if err := json.Unmarshal(raw, &wire); err != nil || string(wire.Comparison["sandboxPolicies"]) != expected {
			t.Fatalf("incorrect sandbox projection: %v, %s", err, raw)
		}
	}
	const changed = `{"status":"changed","changes":[{"function":{"path":"main.splash","module":"warehouse","name":"quote"},"before":{"allow":["DB.read"],"deny":[]},"after":{"allow":["DB.read","Net"],"deny":["DB.admin"]}}]}`
	assertPolicy(base, head, changed)
	assertPolicy(head, writeCapture(equivalent, pure), `{"status":"unchanged","changes":[]}`)
	const removed = `{"status":"changed","changes":[{"function":{"path":"main.splash","module":"warehouse","name":"quote"},"before":{"allow":["DB.read","Net"],"deny":["DB.admin"]}}]}`
	assertPolicy(head, writeCapture("", pure), removed)

	diags, raw := readCheckJSON(t, binary, writeCapture(narrow, reachable), "rejected")
	for _, diag := range diags {
		if diag.PolicyRuleID == "sandbox.effect_not_allowed" {
			readCheckJSON(t, binary, writeCapture(wide, reachable), "verified")
			return
		}
	}
	t.Fatalf("narrow sandbox did not reject its new effect: %s", raw)
}
