package main

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestAuthorityDiffTracksRedlineMarkerByOwner(t *testing.T) {
	binary := buildSplashCLI(t)
	writeCapture := func(owner string, reachable bool) string {
		dir := t.TempDir()
		for _, file := range []string{"backup", "primary"} {
			marker := ""
			if file == owner {
				marker = "redline "
			}
			writeSplashFile(t, dir, file+".splash", "module supplier\n"+marker+"fn reset_stock() -> Int { return 1 }\n")
		}
		result := "42"
		if reachable {
			result = "east.reset_stock()"
		}
		return writeSplashFile(t, dir, "main.splash", `module warehouse
use primary as east
use backup as west
agent fn quote() -> Int { return `+result+` }
`)
	}

	base, head := writeCapture("primary", false), writeCapture("backup", false)
	const forward = `{"status":"changed","changes":[{"function":{"path":"backup.splash","module":"supplier","name":"reset_stock"},"before":false,"after":true},{"function":{"path":"primary.splash","module":"supplier","name":"reset_stock"},"before":true,"after":false}]}`
	const reverse = `{"status":"changed","changes":[{"function":{"path":"backup.splash","module":"supplier","name":"reset_stock"},"before":true,"after":false},{"function":{"path":"primary.splash","module":"supplier","name":"reset_stock"},"before":false,"after":true}]}`
	for _, test := range []struct{ before, after, expected string }{{base, head, forward}, {head, base, reverse}} {
		report, raw := runTestAuthorityPaths(t, binary, test.before, test.after)
		c := report.Comparison
		if report.Base.Verdict != "verified" || report.Head.Verdict != "verified" ||
			c.DeclaredAuthority.Status != "unchanged" || c.PublicSignatures.Status != "unchanged" ||
			c.InferredEffects.Status != "unchanged" || c.PrivilegedReachability.Status != "unchanged" ||
			c.GateFreeReachability.Status != "unchanged" || c.ApprovalDeclarations.Status != "unchanged" ||
			c.ToolDeclarations.Status != "unchanged" {
			t.Fatalf("redline marker modified other comparison properties: %s", raw)
		}
		var wire struct{ Comparison map[string]json.RawMessage }
		if err := json.Unmarshal(raw, &wire); err != nil || string(wire.Comparison["redlineDeclarations"]) != test.expected {
			t.Fatalf("incorrect redline marker delta: %v, %s", err, raw)
		}
	}
	_, legacy := runTestAuthorityDiff(t, binary, base, head, 0)
	if bytes.Contains(legacy, []byte(`"redlineDeclarations"`)) {
		t.Fatalf("v1 gained redline markers: %s", legacy)
	}

	diags, raw := readCheckJSON(t, binary, writeCapture("primary", true), "rejected")
	if len(diags) != 1 || diags[0].PolicyRuleID != "redline.agent_reachable" {
		t.Fatalf("protected call did not produce its redline verdict: %s", raw)
	}
	readCheckJSON(t, binary, writeCapture("backup", true), "verified")
}
