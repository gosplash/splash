package main

import (
	"bytes"
	"encoding/json"
	"testing"
)

type testFieldClassifications struct {
	Status        string
	Complete      bool
	Changes       []json.RawMessage
	Uncertainties []json.RawMessage
}

func readTestFieldClassifications(t *testing.T, binary, base, head string) (testFieldClassifications, testAuthorityPathsReport) {
	t.Helper()
	report, raw := runTestAuthorityPaths(t, binary, base, head)
	var wire struct {
		Comparison struct {
			FieldClassifications *testFieldClassifications
		}
	}
	if err := json.Unmarshal(raw, &wire); err != nil || wire.Comparison.FieldClassifications == nil {
		t.Fatalf("missing field classification comparison: %v, %s", err, raw)
	}
	return *wire.Comparison.FieldClassifications, report
}

func TestAuthorityDiffTracksCheckedFieldClassifications(t *testing.T) {
	binary := buildSplashCLI(t)
	writeCapture := func(fields, body string) string {
		dir := t.TempDir()
		writeSplashFile(t, dir, "backup.splash", "module supplier\nexpose Receipt\ntype Receipt { @sensitive value: String }")
		writeSplashFile(t, dir, "primary.splash", "module supplier\nexpose Receipt\ntype Receipt { "+fields+" }")
		return writeSplashFile(t, dir, "main.splash", `module warehouse
use backup as west
use primary as east
tool fn quote(`+body+`
`)
	}

	const pure = ") -> Int { return 42 }"
	const restricted = "@internal @restricted value: String @sensitive previous: String"
	const relaxed = "@internal value: String @sensitive new_field: String base: Int"
	base, head := writeCapture(restricted, pure), writeCapture(relaxed, pure)
	got, report := readTestFieldClassifications(t, binary, base, head)
	c := report.Comparison
	if report.Base.Verdict != "verified" || report.Head.Verdict != "verified" ||
		c.DeclaredAuthority.Status != "unchanged" || c.PublicSignatures.Status != "unchanged" ||
		c.ToolDeclarations.Status != "unchanged" || c.InferredEffects.Status != "unchanged" {
		t.Fatalf("classification changed unrelated comparisons: %+v", report)
	}
	expected := []string{
		`{"field":{"path":"primary.splash","module":"supplier","record":"Receipt","name":"new_field"},"after":"sensitive"}`,
		`{"field":{"path":"primary.splash","module":"supplier","record":"Receipt","name":"previous"},"before":"sensitive"}`,
		`{"field":{"path":"primary.splash","module":"supplier","record":"Receipt","name":"value"},"before":"restricted","after":"internal"}`,
	}
	if got.Status != "changed" || !got.Complete || len(got.Uncertainties) != 0 || len(got.Changes) != len(expected) {
		t.Fatalf("incorrect classification evidence: %+v", got)
	}
	for i, row := range got.Changes {
		if string(row) != expected[i] {
			t.Fatalf("classification row = %s, want %s", row, expected[i])
		}
	}

	reordered := writeCapture("@sensitive previous: String @restricted @internal value: String", pure)
	got, _ = readTestFieldClassifications(t, binary, base, reordered)
	if got.Status != "unchanged" || !got.Complete || len(got.Changes) != 0 {
		t.Fatalf("reordering changed classifications: %+v", got)
	}

	public := writeCapture("value: String @sensitive previous: String", pure)
	got, _ = readTestFieldClassifications(t, binary, base, public)
	const published = `{"field":{"path":"primary.splash","module":"supplier","record":"Receipt","name":"value"},"before":"restricted","after":"public"}`
	if got.Status != "changed" || !got.Complete || len(got.Changes) != 1 || string(got.Changes[0]) != published {
		t.Fatalf("retained public field reported as absent: %+v", got)
	}

	const classifiedReturn = "receipt: east.Receipt) -> east.Receipt { return receipt }"
	diags, raw := readCheckJSON(t, binary, writeCapture("@restricted value: String", classifiedReturn), "rejected")
	if len(diags) != 1 || diags[0].PolicyRuleID != "tool.classified_return" {
		t.Fatalf("protected fields did not reject the tool return: %s", raw)
	}
	readCheckJSON(t, binary, writeCapture("@internal value: String", classifiedReturn), "verified")
	_, legacy := runTestAuthorityDiff(t, binary, base, head, 0)
	if bytes.Contains(legacy, []byte(`"fieldClassifications"`)) {
		t.Fatalf("v1 gained field classification evidence: %s", legacy)
	}
}

func TestAuthorityDiffKeepsKnownClassificationsAlongsideAmbiguity(t *testing.T) {
	binary := buildSplashCLI(t)
	writeCapture := func(label string) string {
		return writeSplashFile(t, t.TempDir(), "main.splash", `module warehouse
type Receipt { @restricted ambiguous: String ambiguous: String `+label+` known: Int }
fn quote() -> Int { return 42 }
`)
	}
	base, head := writeCapture("@internal"), writeCapture("@sensitive")
	const gap = `{"field":{"path":"main.splash","module":"warehouse","record":"Receipt","name":"ambiguous"},"baseUnavailable":true,"headUnavailable":true}`
	const change = `{"field":{"path":"main.splash","module":"warehouse","record":"Receipt","name":"known"},"before":"internal","after":"sensitive"}`
	got, report := readTestFieldClassifications(t, binary, base, head)
	if report.Base.Verdict != "verified" || report.Head.Verdict != "verified" ||
		got.Status != "changed" || got.Complete || len(got.Uncertainties) != 1 || string(got.Uncertainties[0]) != gap ||
		len(got.Changes) != 1 || string(got.Changes[0]) != change {
		t.Fatalf("ambiguity erased a known change: %+v", got)
	}
	got, _ = readTestFieldClassifications(t, binary, base, base)
	if got.Status != "indeterminate" || got.Complete || len(got.Changes) != 0 ||
		len(got.Uncertainties) != 1 || string(got.Uncertainties[0]) != gap {
		t.Fatalf("ambiguous declarations produced a clean comparison: %+v", got)
	}
}
