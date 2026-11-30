package main

import (
	"slices"
	"testing"
)

func TestImpactExplicitNestedTypeCoverage(t *testing.T) {
	binary := buildSplashCLI(t)
	for _, tc := range []struct {
		name, declaration string
		complete          bool
	}{
		{"list", "fn consume(items: List<Missing>) {}", false},
		{"function", "fn consume(action: fn(List<Missing>) -> Int) {}", false},
		{"result", "fn consume(value: Result<Int, Missing>) {}", false},
		{"optional", "fn consume(value: Missing?) {}", false},
		{"erased application", "fn consume(value: List<Int<Missing>>) {}", false},
		{"type parameter", "fn consume<T>(action: fn(List<T>) -> Result<T, String>) {}", true},
		{"inferred literals", "fn consume() { let optional = none; let values = [] }", true},
		{"checked call type argument", "fn consume() needs AI -> Int { return ai.prompt<Int>(\"hi\") }", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := "module app\nuse std/ai\n" + tc.declaration + "\n"
			base := writeSplashFile(t, t.TempDir(), "main.splash", source+"fn edited() -> Int { return 1 }\n")
			candidate := writeSplashFile(t, t.TempDir(), "main.splash", source+"fn edited() -> Int { return 2 }\n")
			report, raw := runTestImpact(t, binary, base, candidate, 0)
			if report.Base.Verdict != "verified" || report.Candidate.Verdict != "verified" {
				t.Fatalf("expected an analyzed and verified program: %s", raw)
			}
			coverage := report.Result.Coverage
			if coverage.Base.TypeEdgesComplete != tc.complete || coverage.Candidate.TypeEdgesComplete != tc.complete {
				t.Fatalf("type coverage complete, want %t: %s", tc.complete, raw)
			}
			affected := slices.ContainsFunc(report.Result.Affected, func(row impactTestAffected) bool {
				return row.Declaration.Name == "consume"
			})
			if affected == tc.complete {
				t.Fatalf("type coverage should affect consume only when incomplete: %s", raw)
			}
		})
	}
}

func TestImpactWidensForUncheckedCallTypeArguments(t *testing.T) {
	binary := buildSplashCLI(t)
	create := func(fields string) string {
		t.Helper()
		dir := t.TempDir()
		writeSplashFile(t, dir, "catalog.splash", "module catalog\ntype Quote { "+fields+" }\n")
		writeSplashFile(t, dir, "consumer.splash", "module consumer\nuse catalog\n"+
			"fn pick<T>() -> Int { return 1 }\n"+
			"fn use_quote() -> Int { return pick<Quote>() }\n")
		return writeSplashFile(t, dir, "main.splash", "module app\nuse consumer as consumer\n"+
			"fn run() -> Int { return consumer.use_quote() }\n")
	}
	base, candidate := create("cents: Int"), create("cents: Int\n    currency: String")
	report, raw := runTestImpact(t, binary, base, candidate, 0)
	coverage := report.Result.Coverage
	if coverage.Base.TypeEdgesComplete || coverage.Candidate.TypeEdgesComplete ||
		!coverage.Base.CallEdgesComplete || !coverage.Candidate.CallEdgesComplete {
		t.Fatalf("expected checked ordinary call edges and missing type argument evidence: %s", raw)
	}
	for _, name := range []string{"Quote", "use_quote", "run"} {
		if !slices.ContainsFunc(report.Result.Affected, func(row impactTestAffected) bool {
			return row.Declaration.Name == name
		}) {
			t.Fatalf("expected affected declaration %s: %s", name, raw)
		}
	}
}
