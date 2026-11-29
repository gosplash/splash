package main

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestAuthorityDiffTracksContainmentByOwningModule(t *testing.T) {
	binary := buildSplashCLI(t)
	writeCapture := func(primary, backup, body string) string {
		dir := t.TempDir()
		writeSplashFile(t, dir, "backup.splash", backup+"module supplier\nfn reserve() -> Int { return 1 }\n")
		writeSplashFile(t, dir, "primary.splash", primary+"module supplier\nfn reserve() -> Int { return 1 }\n")
		return writeSplashFile(t, dir, "main.splash", `module warehouse
use primary as stock
use backup as secondary
agent fn quote() -> Int { return `+body+` }
`)
	}
	const none = "@containment(agent: \"none\")\n"
	const readOnly = "@containment(agent: \"read_only\")\n"
	const approved = "@containment(agent: \"approved_only\")\n"
	base, head := writeCapture(none, readOnly, "42"), writeCapture("", approved, "42")
	report, raw := runTestAuthorityPaths(t, binary, base, head)
	if report.Base.Verdict != "verified" || report.Head.Verdict != "verified" ||
		report.Comparison.DeclaredAuthority.Status != "unchanged" || report.Comparison.PrivilegedReachability.Status != "unchanged" {
		t.Fatalf("containment change affected unrelated evidence: %s", raw)
	}
	var wire struct{ Comparison map[string]json.RawMessage }
	const expected = `{"status":"changed","changes":[{"module":{"path":"backup.splash","module":"supplier"},"before":"read_only","after":"approved_only"},{"module":{"path":"primary.splash","module":"supplier"},"before":"none","after":"unrestricted"}]}`
	if err := json.Unmarshal(raw, &wire); err != nil || string(wire.Comparison["moduleContainment"]) != expected {
		t.Fatalf("incorrect containment delta: %v, %s", err, raw)
	}
	_, legacy := runTestAuthorityDiff(t, binary, base, head, 0)
	if bytes.Contains(legacy, []byte(`"moduleContainment"`)) {
		t.Fatalf("v1 gained containment evidence: %s", legacy)
	}
	protected := writeCapture(none, readOnly, "stock.reserve()")
	diags, raw := readCheckJSON(t, binary, protected, "rejected")
	if len(diags) != 1 || diags[0].PolicyRuleID != "containment.none" {
		t.Fatalf("protected import did not reject the agent call: %s", raw)
	}
	readCheckJSON(t, binary, writeCapture("", approved, "stock.reserve()"), "verified")
}
