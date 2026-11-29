package main

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestAuthorityDiffTracksAgentPermissionsByCheckedOwner(t *testing.T) {
	binary := buildSplashCLI(t)
	writeCapture := func(markedOwner, result string) string {
		dir := t.TempDir()
		for _, owner := range []string{"primary", "backup"} {
			marker := ""
			if owner == markedOwner {
				marker = "@agent_allowed\n"
			}
			writeSplashFile(t, dir, owner+".splash", `@containment(agent: "approved_only")
module supplier
expose reserve
`+marker+`fn reserve() -> Int { return 42 }
`)
		}
		return writeSplashFile(t, dir, "main.splash", `module warehouse
use primary as stock
use backup as secondary
agent fn quote() -> Int { return `+result+` }
`)
	}
	base, head := writeCapture("backup", "42"), writeCapture("primary", "42")
	const forward = `{"status":"changed","changes":[{"function":{"path":"backup.splash","module":"supplier","name":"reserve"},"before":true,"after":false},{"function":{"path":"primary.splash","module":"supplier","name":"reserve"},"before":false,"after":true}]}`
	const reverse = `{"status":"changed","changes":[{"function":{"path":"backup.splash","module":"supplier","name":"reserve"},"before":false,"after":true},{"function":{"path":"primary.splash","module":"supplier","name":"reserve"},"before":true,"after":false}]}`
	for _, test := range []struct{ base, head, expected string }{{base, head, forward}, {head, base, reverse}} {
		report, raw := runTestAuthorityPaths(t, binary, test.base, test.head)
		c := report.Comparison
		if report.Base.Verdict != "verified" || report.Head.Verdict != "verified" ||
			c.DeclaredAuthority.Status != "unchanged" || c.PublicSignatures.Status != "unchanged" ||
			c.PrivilegedReachability.Status != "unchanged" || c.ApprovalDeclarations.Status != "unchanged" {
			t.Fatalf("permission changed another comparison: %s", raw)
		}
		var wire struct{ Comparison map[string]json.RawMessage }
		if err := json.Unmarshal(raw, &wire); err != nil || string(wire.Comparison["agentAllowedDeclarations"]) != test.expected {
			t.Fatalf("incorrect agent permission comparison: %v, %s", err, raw)
		}
		if string(wire.Comparison["moduleContainment"]) != `{"status":"unchanged","changes":[]}` {
			t.Fatalf("permission changes should leave the module policy intact: %s", raw)
		}
	}
	_, legacy := runTestAuthorityDiff(t, binary, base, head, 0)
	if bytes.Contains(legacy, []byte(`"agentAllowedDeclarations"`)) {
		t.Fatalf("v1 gained agent permissions: %s", legacy)
	}
	diags, raw := readCheckJSON(t, binary, writeCapture("backup", "stock.reserve()"), "rejected")
	if len(diags) != 1 || diags[0].PolicyRuleID != "containment.approved_only" {
		t.Fatalf("unpermitted inbound call did not fail containment: %s", raw)
	}
	readCheckJSON(t, binary, writeCapture("primary", "stock.reserve()"), "verified")
}
