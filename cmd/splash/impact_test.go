package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"
)

type impactTestDeclaration struct{ Path, Module, Kind, Name string }

type impactTestChange struct {
	Declaration impactTestDeclaration
	Kind        string
	Reasons     []string
}

type impactTestReason struct {
	Capture, Kind string
	Via           impactTestDeclaration
}

type impactTestAffected struct {
	Declaration impactTestDeclaration
	Reasons     []impactTestReason
}

type impactTestCoverage struct {
	Complete, CallEdgesComplete, TypeEdgesComplete, SourceStructureComplete bool
	TotalGaps                                                               int
	Gaps                                                                    []struct{ Kind, Scope, Path string }
}

type impactTestCapture struct {
	Verdict              string
	Identity             *struct{ SourceID, AnalysisID string }
	Diagnostics          []json.RawMessage
	DiagnosticProjection struct {
		Limit, Total int
		Truncated    bool
	}
}

type impactTestReport struct {
	SchemaVersion      int
	AuthorityRequested bool
	Base, Candidate    impactTestCapture
	Result             *struct {
		Changes       []impactTestChange
		Affected      []impactTestAffected
		SourceChanges []struct {
			Path, Kind string
			Reasons    []string
		}
		Coverage struct {
			Complete        bool
			Base, Candidate impactTestCoverage
		}
		Projection struct {
			Limit, TotalChanges, TotalAffected, TotalSourceChanges int
			Truncated                                              bool
		}
		Authority *struct {
			Totals     map[string]int
			Truncated  bool
			Comparison struct {
				DeclaredAuthority, InferredEffects, PrivilegedReachability, ApprovalDeclarations struct {
					Status   string
					Complete bool
					Changes  []json.RawMessage
				}
			}
		}
		RequiresFullSuite bool
	}
}

func runTestImpact(t *testing.T, binary, base, candidate string, wantExit int, options ...string) (impactTestReport, []byte) {
	t.Helper()
	cmd := exec.Command(binary, append([]string{"impact", base, candidate, "--json"}, options...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	raw, err := cmd.Output()
	exit := 0
	if err != nil {
		var process *exec.ExitError
		if !errors.As(err, &process) {
			t.Fatal(err)
		}
		exit = process.ExitCode()
	}
	var report impactTestReport
	if exit != wantExit || stderr.Len() != 0 || json.Unmarshal(raw, &report) != nil || report.SchemaVersion != 1 {
		t.Fatalf("impact exit %d, want %d: %s, stderr %s", exit, wantExit, raw, stderr.String())
	}
	if (report.Result != nil) != (wantExit == 0) {
		t.Fatalf("unexpected impact availability: %s", raw)
	}
	return report, raw
}

func TestImpactReportsBodyChangeThroughBothCaptures(t *testing.T) {
	binary := buildSplashCLI(t)
	const prefix = "module app\nfn calculate() -> Int { return "
	const suffix = " }\nfn report() -> Int { return calculate() }\nfn independent() -> Int { return 9 }\n"
	base := writeSplashFile(t, t.TempDir(), "main.splash", prefix+"1"+suffix)
	candidate := writeSplashFile(t, t.TempDir(), "main.splash", prefix+"2"+suffix)
	report, raw := runTestImpact(t, binary, base, candidate, 0)
	calculate := impactTestDeclaration{Path: "main.splash", Module: "app", Kind: "function", Name: "calculate"}
	caller := impactTestDeclaration{Path: "main.splash", Module: "app", Kind: "function", Name: "report"}
	if want := []impactTestChange{{Declaration: calculate, Kind: "modified", Reasons: []string{"body"}}}; !reflect.DeepEqual(report.Result.Changes, want) {
		t.Fatalf("expected one body-only change\n%s", raw)
	}
	affected := report.Result.Affected
	if len(affected) != 2 || affected[0].Declaration != calculate || affected[1].Declaration != caller {
		t.Fatalf("expected calculate and its caller to be affected\n%s", raw)
	}
	wantReasons := []impactTestReason{
		{Capture: "base", Kind: "call_dependency", Via: calculate},
		{Capture: "candidate", Kind: "call_dependency", Via: calculate},
	}
	if !reflect.DeepEqual(affected[1].Reasons, wantReasons) {
		t.Fatalf("expected a caller reason from each graph\n%s", raw)
	}
	if !report.Result.Coverage.Complete || !report.Result.RequiresFullSuite || report.Result.Projection.Truncated ||
		report.Base.Verdict != "verified" || report.Candidate.Verdict != "verified" ||
		report.Base.Identity == nil || report.Candidate.Identity == nil ||
		report.Base.Identity.SourceID == report.Candidate.Identity.SourceID ||
		report.Base.Identity.AnalysisID == report.Candidate.Identity.AnalysisID {
		t.Fatalf("expected distinct verified captures with complete source coverage: %s", raw)
	}
}

func TestImpactPreservesDeletedAndAddedEdges(t *testing.T) {
	binary := buildSplashCLI(t)
	create := func(target string) string {
		return writeSplashFile(t, t.TempDir(), "main.splash", "module app\nfn "+target+"() -> Int { return 1 }\n"+
			"fn report() -> Int { return "+target+"() }\nfn caller() -> Int { return report() }\n")
	}
	base, candidate := create("old_total"), create("new_total")
	report, raw := runTestImpact(t, binary, base, candidate, 0)
	old := impactTestDeclaration{Path: "main.splash", Module: "app", Kind: "function", Name: "old_total"}
	next := impactTestDeclaration{Path: "main.splash", Module: "app", Kind: "function", Name: "new_total"}
	bridge := impactTestDeclaration{Path: "main.splash", Module: "app", Kind: "function", Name: "report"}
	for _, affected := range report.Result.Affected {
		if affected.Declaration == bridge &&
			(!slices.Contains(affected.Reasons, impactTestReason{Capture: "base", Kind: "call_dependency", Via: old}) ||
				!slices.Contains(affected.Reasons, impactTestReason{Capture: "candidate", Kind: "call_dependency", Via: next})) {
			t.Fatalf("expected deleted and added edge reasons at the same bridge: %s", raw)
		}
	}
	var changed []string
	for _, row := range report.Result.Changes {
		changed = append(changed, row.Declaration.Name+":"+row.Kind)
	}
	if want := []string{"new_total:added", "old_total:removed", "report:modified"}; !slices.Equal(changed, want) {
		t.Fatalf("wrong declaration changes: %s", raw)
	}
	if len(report.Result.Affected) != 4 || report.Result.Affected[0].Declaration.Name != "caller" ||
		!slices.Contains(report.Result.Affected[0].Reasons, impactTestReason{Capture: "base", Kind: "call_dependency", Via: bridge}) ||
		!slices.Contains(report.Result.Affected[0].Reasons, impactTestReason{Capture: "candidate", Kind: "call_dependency", Via: bridge}) {
		t.Fatalf("expected transitive paths through both captures: %s", raw)
	}
	if _, repeated := runTestImpact(t, binary, base, candidate, 0); !bytes.Equal(raw, repeated) {
		t.Fatalf("nondeterministic output:\n%s\n%s", raw, repeated)
	}
}

func TestImpactUsesNominalTypeConsumersAndLocalAliases(t *testing.T) {
	binary := buildSplashCLI(t)
	create := func(changed bool) string {
		t.Helper()
		dir := t.TempDir()
		record := "type Item { count: Int }\n"
		enum := "enum State { Ready }\n"
		if changed {
			record = "type Item {\n    count: Int\n    label: String\n}\n"
			enum = "enum State { Ready Waiting }\n"
		}
		writeSplashFile(t, dir, "west.splash", "module shared\n"+record+enum)
		writeSplashFile(t, dir, "east.splash", "module shared\ntype Item { count: Int }\nenum State { Ready }\n")
		writeSplashFile(t, dir, "build.splash", "module build\nuse west as local\n"+
			"fn construct() -> Int { let item = local.Item { count: 1 }; return item.count }\n"+
			"fn tag() { let value = local.State.Ready }\n")
		writeSplashFile(t, dir, "consume.splash", "module consume\nuse east as local\n"+
			"fn untouched(item: local.Item) -> Int { return item.count }\n"+
			"fn unchanged(state: local.State) {}\n")
		return writeSplashFile(t, dir, "main.splash", "module app\nuse build as builder\nuse consume as other\n"+
			"fn run() -> Int { return builder.construct() }\n")
	}
	base, candidate := create(false), create(true)
	report, raw := runTestImpact(t, binary, base, candidate, 0)
	record := impactTestDeclaration{Path: "west.splash", Module: "shared", Kind: "record", Name: "Item"}
	enum := impactTestDeclaration{Path: "west.splash", Module: "shared", Kind: "enum", Name: "State"}
	construct := impactTestDeclaration{Path: "build.splash", Module: "build", Kind: "function", Name: "construct"}
	var names []string
	for _, affected := range report.Result.Affected {
		names = append(names, affected.Declaration.Name)
		target, kind := impactTestDeclaration{}, "type_dependency"
		switch affected.Declaration.Name {
		case "construct":
			target = record
		case "tag":
			target = enum
		case "run":
			target, kind = construct, "call_dependency"
		default:
			continue
		}
		for _, capture := range []string{"base", "candidate"} {
			if !slices.Contains(affected.Reasons, impactTestReason{Capture: capture, Kind: kind, Via: target}) {
				t.Fatalf("expected %s dependency on %s through %s: %s", affected.Declaration.Name, target.Name, capture, raw)
			}
		}
	}
	if want := []string{"construct", "tag", "run", "Item", "State"}; !slices.Equal(names, want) || !report.Result.Coverage.Complete {
		t.Fatalf("wrong nominal type impact: %s", raw)
	}
}

func TestImpactReportsClosureChangesWithoutDeclarationEdits(t *testing.T) {
	binary := buildSplashCLI(t)
	create := func(imported string) string {
		t.Helper()
		dir := t.TempDir()
		writeSplashFile(t, dir, imported+".splash", "module empty\n")
		return writeSplashFile(t, dir, "main.splash", "module app\nuse "+imported+"\nfn untouched() {}\n")
	}
	base, candidate := create("old"), create("new")
	report, raw := runTestImpact(t, binary, base, candidate, 0)
	var paths []string
	for _, row := range report.Result.SourceChanges {
		paths = append(paths, row.Path+":"+row.Kind)
		if row.Path == "main.splash" && !slices.Contains(row.Reasons, "imports") {
			t.Fatalf("missing importer change: %s", raw)
		}
	}
	if want := []string{"main.splash:modified", "new.splash:added", "old.splash:removed"}; !slices.Equal(paths, want) ||
		len(report.Result.Changes) != 0 || len(report.Result.Affected) != 1 ||
		report.Result.Affected[0].Declaration.Name != "untouched" ||
		report.Result.Coverage.Base.SourceStructureComplete || report.Result.Coverage.Candidate.SourceStructureComplete {
		t.Fatalf("expected source closure and structure impact: %s", raw)
	}
}

func TestImpactWidensFromUnresolvedOwnersAndPreservesCoverageWhenLimited(t *testing.T) {
	binary := buildSplashCLI(t)
	create := func(literal string) string {
		t.Helper()
		return writeSplashFile(t, t.TempDir(), "main.splash", "module app\nfn edited() -> Int { return "+literal+" }\n"+
			"fn dynamic(cb: fn() -> Int) -> Int { return cb() }\n"+
			"fn route(cb: fn() -> Int) -> Int { return dynamic(cb) }\n"+
			"fn second(cb: fn() -> Int) -> Int { return cb() }\n"+
			"fn unrelated() -> Int { return 99 }\n")
	}
	base, candidate := create("1"), create("2")
	full, raw := runTestImpact(t, binary, base, candidate, 0)
	var names []string
	for _, affected := range full.Result.Affected {
		names = append(names, affected.Declaration.Name)
		if affected.Declaration.Name == "route" {
			want := impactTestReason{Capture: "candidate", Kind: "coverage_fallback_dependency",
				Via: impactTestDeclaration{Path: "main.splash", Module: "app", Kind: "function", Name: "dynamic"}}
			if !slices.Contains(affected.Reasons, want) {
				t.Fatalf("caller of unresolved owner lacked fallback evidence: %s", raw)
			}
		}
	}
	if want := []string{"dynamic", "edited", "route", "second"}; !slices.Equal(names, want) || full.Result.Projection.Truncated {
		t.Fatalf("unresolved impact must widen through callers of both owners: %s", raw)
	}
	limited, bounded := runTestImpact(t, binary, base, candidate, 0, "--limit", "1")
	cov := limited.Result.Coverage
	if cov.Complete || cov.Base.CallEdgesComplete || cov.Candidate.CallEdgesComplete ||
		cov.Base.TotalGaps != 2 || cov.Candidate.TotalGaps != 2 || len(cov.Candidate.Gaps) != 1 ||
		cov.Candidate.Gaps[0].Scope != "entry_closure" || cov.Candidate.Gaps[0].Kind != "unresolved_call" ||
		!limited.Result.Projection.Truncated || limited.Result.Projection.TotalAffected != 4 || len(limited.Result.Affected) != 1 {
		t.Fatalf("incomplete coverage must be prominent under projection: %s", bounded)
	}
}

func TestImpactKeepsSourceVerificationAndAuthoritySeparate(t *testing.T) {
	binary := buildSplashCLI(t)
	base := writeSplashFile(t, t.TempDir(), "main.splash", "module app\nfn granted() needs Net {}\nfn called() needs Net { granted() }\n")
	candidate := writeSplashFile(t, t.TempDir(), "main.splash", "module app\nfn granted() {}\nfn called() { granted() }\n")
	defaultReport, raw := runTestImpact(t, binary, base, candidate, 0, "--limit", "1")
	if defaultReport.AuthorityRequested || defaultReport.Result.Authority != nil ||
		defaultReport.Base.Verdict != "verified" || defaultReport.Candidate.Verdict != "verified" {
		t.Fatalf("expected verified captures without an implicit authority comparison: %s", raw)
	}
	report, raw := runTestImpact(t, binary, base, candidate, 0, "--limit", "1", "--authority")
	authority := report.Result.Authority
	if !report.AuthorityRequested || authority == nil || !authority.Truncated || authority.Totals["declaredAuthority"] != 2 ||
		authority.Comparison.DeclaredAuthority.Status != "changed" || len(authority.Comparison.DeclaredAuthority.Changes) != 1 ||
		authority.Comparison.InferredEffects.Status != "unchanged" || !authority.Comparison.InferredEffects.Complete ||
		authority.Comparison.PrivilegedReachability.Status != "unchanged" || !authority.Comparison.PrivilegedReachability.Complete {
		t.Fatalf("expected independently scoped declared effects, inferred effects and reachability: %s", raw)
	}
	indeterminate := writeSplashFile(t, t.TempDir(), "main.splash", "module app\nagent fn call(cb: fn() -> Int) -> Int { return cb() }\n")
	report, raw = runTestImpact(t, binary, base, indeterminate, 0, "--authority", "--limit", "1")
	if !report.AuthorityRequested || report.Candidate.Identity == nil || report.Candidate.Verdict != "indeterminate" ||
		report.Result.Authority != nil || report.Result.Coverage.Candidate.CallEdgesComplete {
		t.Fatalf("expected impact for an analyzed but unverified capture: %s", raw)
	}
	invalid := writeSplashFile(t, t.TempDir(), "main.splash", "module app\nfn")
	report, raw = runTestImpact(t, binary, base, invalid, 1)
	if report.Candidate.Identity != nil || report.Candidate.Verdict != "rejected" {
		t.Fatalf("expected unavailable impact after parse rejection: %s", raw)
	}
}

func TestImpactBoundsCaptureDiagnosticsWithAndWithoutResult(t *testing.T) {
	binary := buildSplashCLI(t)
	verified := writeSplashFile(t, t.TempDir(), "main.splash", "module app\nfn allowed() {}\n")
	rejected := writeSplashFile(t, t.TempDir(), "main.splash", "module app\n"+
		"agent fn one(cb: fn()) { cb() }\nagent fn two(cb: fn()) { cb() }\n")
	invalid := writeSplashFile(t, t.TempDir(), "main.splash", "module app\n"+
		strings.Repeat("fn broken() -> Int { return true }\n", 2))
	for _, fixture := range []struct {
		name, candidate, verdict string
		exit                     int
	}{{"checked", rejected, "indeterminate", 0}, {"type error", invalid, "rejected", 1}} {
		t.Run(fixture.name, func(t *testing.T) {
			full, _ := runTestImpact(t, binary, verified, fixture.candidate, fixture.exit)
			limited, raw := runTestImpact(t, binary, verified, fixture.candidate, fixture.exit, "--limit", "1")
			diagnostics := limited.Candidate
			projection := diagnostics.DiagnosticProjection
			if diagnostics.Verdict != fixture.verdict || projection.Limit != 1 || projection.Total < 2 ||
				projection.Total != len(full.Candidate.Diagnostics) || !projection.Truncated ||
				len(diagnostics.Diagnostics) != 1 || !bytes.Equal(diagnostics.Diagnostics[0], full.Candidate.Diagnostics[0]) {
				t.Fatalf("expected a counted diagnostic prefix after a %s capture: %s", fixture.name, raw)
			}
		})
	}
}

func TestImpactScopesExportChangesToImporters(t *testing.T) {
	binary := buildSplashCLI(t)
	create := func(exposed string) string {
		t.Helper()
		dir := t.TempDir()
		writeSplashFile(t, dir, "catalog.splash", "module catalog\nexpose "+exposed+"\nfn one() {}\nfn two() {}\n")
		writeSplashFile(t, dir, "other.splash", "module other\nfn independent() {}\n")
		return writeSplashFile(t, dir, "main.splash", "module app\nuse catalog as stock\nuse other\nfn import_user() {}\n")
	}
	report, raw := runTestImpact(t, binary, create("one"), create("two"), 0)
	if len(report.Result.SourceChanges) != 1 || report.Result.SourceChanges[0].Path != "catalog.splash" ||
		!slices.Contains(report.Result.SourceChanges[0].Reasons, "exports") || len(report.Result.Changes) != 0 {
		t.Fatalf("expected a source-only export change: %s", raw)
	}
	var got []string
	for _, row := range report.Result.Affected {
		got = append(got, row.Declaration.Name)
	}
	if want := []string{"one", "two", "import_user"}; !slices.Equal(got, want) {
		t.Fatalf("expected the owning module and importer to be affected: %s", raw)
	}
}
