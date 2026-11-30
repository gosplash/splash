package compiler_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"gosplash.dev/splash/internal/compiler"
)

func TestCompareImpactUsesImmutableCapturesAndExactAuthorityHandles(t *testing.T) {
	makeCapture := func(value string) (*compiler.AnalyzedProgram, *compiler.VerifiedProgram, string) {
		t.Helper()
		dir := t.TempDir()
		path := writeSource(t, dir, "main.splash", "module app\nuse numbers as local\nfn run() -> String { return local.get() }\n")
		writeSource(t, dir, "numbers.splash", "module values\nfn get() -> String { return \""+value+"\" }\n")
		analyzed, diagnostics, err := compiler.AnalyzeForImpact(path)
		if err != nil {
			t.Fatalf("analyze for impact: %v, diagnostics: %v", err, diagnostics)
		}
		if ordinary := analyze(t, path); ordinary.Identity() != analyzed.Identity() {
			t.Fatal("retaining impact facts changed the analysis identity")
		}
		return analyzed, verify(t, analyzed), dir
	}
	base, baseVerified, baseDir := makeCapture("é")
	candidate, candidateVerified, candidateDir := makeCapture("雪")
	report, err := compiler.CompareImpact(base, candidate, baseVerified, candidateVerified, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Changes) != 1 || report.Changes[0].Declaration.Name != "get" ||
		!reflect.DeepEqual(report.Changes[0].Reasons, []string{"body"}) || len(report.Affected) != 2 ||
		report.Authority == nil {
		t.Fatalf("unexpected captured body impact: %+v", report)
	}
	want, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}

	report.Changes[0].Reasons[0] = "mutated"
	report.Changes[0].Before.Line = 100
	report.Affected[0].Reasons[0].Kind = "mutated"
	report.Authority.Totals["declaredAuthority"] = 100
	writeSource(t, baseDir, "numbers.splash", "invalid source after capture")
	writeSource(t, candidateDir, "main.splash", "changed entry after capture")
	fresh, err := compiler.CompareImpact(base, candidate, baseVerified, candidateVerified, 20)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(fresh)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("impact changed after disk and projection edits:\n%s\n%s", want, got)
	}
	if _, err := compiler.CompareImpact(base, candidate, candidateVerified, baseVerified, 20); err == nil {
		t.Fatal("impact accepted authority evidence borrowed from the other captures")
	}
	for range 4 {
		t.Run("borrow snapshots concurrently", func(t *testing.T) {
			t.Parallel()
			fresh, err := compiler.CompareImpact(base, candidate, baseVerified, candidateVerified, 20)
			if err != nil {
				t.Fatal(err)
			}
			got, err := json.Marshal(fresh)
			if err != nil || string(got) != string(want) {
				t.Fatalf("parallel impact differs: %v\n%s\n%s", err, want, got)
			}
		})
	}
}
