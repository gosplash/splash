package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"reflect"
	"testing"
)

type testAuthorityReport struct {
	SchemaVersion int
	Base, Head    struct {
		Verdict        string
		Identity       *struct{ AnalysisID string }
		EffectCoverage *struct{ Status string }
		Diagnostics    []checkTestDiagnostic
	}
	Comparison *struct {
		DeclaredAuthority struct {
			Status  string
			Changes []struct {
				Function       struct{ Path, Module, Name string }
				Kind           string
				Added, Removed []string
				Before, After  *struct{ Line, Column int }
			}
		}
		PublicSignatures struct {
			Complete bool
			Status   string
			Changes  []struct {
				Function      struct{ Path, Module, Name string }
				Reason        string
				Kind          string
				Before, After *struct {
					Parameters []struct{ TypeIdentity *testTypeIdentity }
				}
			}
		}
	}
}

func runTestAuthorityDiff(t *testing.T, binary, base, head string, wantExit int) (testAuthorityReport, []byte) {
	t.Helper()
	cmd := exec.Command(binary, "authority", "diff", base, head, "--json")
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
	var report testAuthorityReport
	if exit != wantExit || stderr.Len() != 0 || json.Unmarshal(raw, &report) != nil || report.SchemaVersion != 1 {
		t.Fatalf("authority diff exit %d, want %d: %s, stderr %s", exit, wantExit, raw, stderr.String())
	}
	return report, raw
}

func TestAuthorityDiffPreservesDeclarationOwnershipAndNominalBindings(t *testing.T) {
	binary := buildSplashCLI(t)
	create := func(t *testing.T, selected, grant string) string {
		t.Helper()
		dir := t.TempDir()
		writeSplashFile(t, dir, "books.splash", "module shared\nexpose Item\ntype Item { count: Int }\nfn fetch() needs "+grant+" {}\n")
		writeSplashFile(t, dir, "warehouse.splash", "module shared\nexpose Item\ntype Item { count: Int }\nfn fetch() needs Net {}\n")
		return writeSplashFile(t, dir, "main.splash", "module app\nuse books as left\nuse warehouse as right\nfn receive(item: "+selected+".Item) -> Int { return item.count }\n")
	}
	base, head := create(t, "left", "Net"), create(t, "right", "DB.read")
	report, raw := runTestAuthorityDiff(t, binary, base, head, 0)
	if report.Comparison == nil || report.Base.Verdict != "verified" || report.Head.Verdict != "verified" ||
		report.Base.Identity == nil || report.Head.Identity == nil || report.Base.Identity.AnalysisID == report.Head.Identity.AnalysisID {
		t.Fatalf("wrong verification evidence: %s", raw)
	}
	authority, signatures := report.Comparison.DeclaredAuthority, report.Comparison.PublicSignatures
	if authority.Status != "changed" || len(authority.Changes) != 1 || signatures.Status != "changed" || len(signatures.Changes) != 1 {
		t.Fatalf("expected one authority and one signature change: %s", raw)
	}
	grant := authority.Changes[0]
	if grant.Function.Path != "books.splash" || grant.Function.Module != "shared" || grant.Function.Name != "fetch" ||
		!reflect.DeepEqual(grant.Added, []string{"DB.read"}) || !reflect.DeepEqual(grant.Removed, []string{"Net"}) ||
		grant.Before == nil || grant.After == nil || grant.Before.Line != 4 || grant.After.Line != 4 {
		t.Fatalf("authority was attributed to the wrong declaration: %s", raw)
	}
	signature := signatures.Changes[0]
	if signature.Kind != "modified" || signature.Function.Path != "main.splash" ||
		signature.Function.Name != "receive" || signature.Before == nil || signature.After == nil ||
		len(signature.Before.Parameters) != 1 || len(signature.After.Parameters) != 1 ||
		signature.Before.Parameters[0].TypeIdentity == nil || signature.After.Parameters[0].TypeIdentity == nil ||
		signature.Before.Parameters[0].TypeIdentity.Path != "books.splash" ||
		signature.After.Parameters[0].TypeIdentity.Path != "warehouse.splash" {
		t.Fatalf("nominal type rebinding was not reported: %s", raw)
	}
	if _, again := runTestAuthorityDiff(t, binary, base, head, 0); !bytes.Equal(raw, again) {
		t.Fatal("authority diff produced nondeterministic output")
	}
}

func TestAuthorityDiffUsesCheckedEffectsAndMarksUnmodeledSignatureEvidence(t *testing.T) {
	binary := buildSplashCLI(t)
	create := func(t *testing.T, alias, grant string, generic bool) string {
		t.Helper()
		dir := t.TempDir()
		writeSplashFile(t, dir, "lib.splash", "module stock\ntype Item { count: Int }\n")
		source := "module app\nuse lib as " + alias + "\nfn get(item: " + alias + ".Item) needs " + grant + " -> Int { return item.count }\n"
		if generic {
			source += "fn identity<T>(value: T) -> T { return value }\n"
		}
		return writeSplashFile(t, dir, "main.splash", source)
	}
	for _, generic := range []bool{false, true} {
		base := create(t, "first", "DB", generic)
		head := create(t, "other", "DB.read, DB.write", generic)
		report, raw := runTestAuthorityDiff(t, binary, base, head, 0)
		if report.Comparison == nil || report.Comparison.DeclaredAuthority.Status != "unchanged" {
			t.Fatalf("equivalent effect contracts must compare equal: %s", raw)
		}
		signatures := report.Comparison.PublicSignatures
		if !generic && signatures.Status != "unchanged" {
			t.Fatalf("alias spelling changed the checked signature identity: %s", raw)
		}
		if generic && (signatures.Status != "indeterminate" || len(signatures.Changes) != 1 ||
			signatures.Changes[0].Kind != "indeterminate" || signatures.Changes[0].Function.Name != "identity") {
			t.Fatalf("unsupported signature comparison must be explicit: %s", raw)
		}
	}
}

func TestAuthorityDiffRequiresBothCapturesToVerify(t *testing.T) {
	binary := buildSplashCLI(t)
	base := writeSplashFile(t, t.TempDir(), "main.splash", "module app\nfn main() {}")
	for _, tc := range []struct{ source, verdict string }{
		{"module app\nredline fn denied() {}\nagent fn report() { denied() }", "rejected"},
		{"module app\nagent fn report(cb: fn() -> Int) -> Int { return cb() }", "indeterminate"},
	} {
		head := writeSplashFile(t, t.TempDir(), "main.splash", tc.source)
		report, raw := runTestAuthorityDiff(t, binary, base, head, 1)
		if report.Base.Verdict != "verified" || report.Head.Verdict != tc.verdict ||
			report.Comparison != nil || !bytes.Contains(raw, []byte(`"comparison":null`)) || len(report.Head.Diagnostics) == 0 {
			t.Fatalf("unverified source yielded a comparison: %s", raw)
		}
		reversed, raw := runTestAuthorityDiff(t, binary, head, base, 1)
		if reversed.Base.Verdict != tc.verdict || reversed.Head.Verdict != "verified" ||
			reversed.Comparison != nil || !bytes.Contains(raw, []byte(`"comparison":null`)) || len(reversed.Base.Diagnostics) == 0 {
			t.Fatalf("unverified base yielded a comparison: %s", raw)
		}
	}
	for _, args := range [][]string{{"authority"}, {"authority", "diff", base}} {
		cmd := exec.Command(binary, args...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		raw, err := cmd.Output()
		var exit *exec.ExitError
		const usage = "usage: splash authority diff <base.splash> <head.splash> --json\n"
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || len(raw) != 0 || stderr.String() != usage {
			t.Fatalf("expected usage failure: %s (%v), stderr %s", raw, err, stderr.String())
		}
	}
}

func TestAuthorityDiffKeepsKnownChangesAlongsideUncertainty(t *testing.T) {
	binary := buildSplashCLI(t)
	const source = `module app
expose %s, identity
fn add() needs Net {}
fn removed() needs DB.read {}
fn identity<T>(value: T) -> T { return value }
`
	base := writeSplashFile(t, t.TempDir(), "main.splash", fmt.Sprintf(source, "removed"))
	head := writeSplashFile(t, t.TempDir(), "main.splash", fmt.Sprintf(source, "add"))
	report, raw := runTestAuthorityDiff(t, binary, base, head, 0)
	if report.Comparison == nil || report.Comparison.DeclaredAuthority.Status != "unchanged" {
		t.Fatalf("visibility is independent of declared grants: %s", raw)
	}
	signatures := report.Comparison.PublicSignatures
	if signatures.Complete || signatures.Status != "changed" || len(signatures.Changes) != 3 {
		t.Fatalf("expected known changes and incomplete evidence: %s", raw)
	}
	kinds := make(map[string]string)
	for _, change := range signatures.Changes {
		kinds[change.Function.Name] = change.Kind
	}
	if !reflect.DeepEqual(kinds, map[string]string{"add": "added", "removed": "removed", "identity": "indeterminate"}) {
		t.Fatalf("wrong public signature changes: %s", raw)
	}
}

func TestAuthorityDiffReportsPrivateDeclarationMovesWithEmptyGrants(t *testing.T) {
	binary := buildSplashCLI(t)
	source := "module app\nexpose main\nfn main() {}\nfn %s() {}\n"
	base := writeSplashFile(t, t.TempDir(), "main.splash", fmt.Sprintf(source, "old_helper"))
	head := writeSplashFile(t, t.TempDir(), "main.splash", fmt.Sprintf(source, "new_helper"))
	report, raw := runTestAuthorityDiff(t, binary, base, head, 0)
	if report.Comparison == nil || report.Comparison.PublicSignatures.Status != "unchanged" {
		t.Fatalf("private movement changed public signatures: %s", raw)
	}
	authority := report.Comparison.DeclaredAuthority
	if authority.Status != "changed" || len(authority.Changes) != 2 {
		t.Fatalf("expected separate declaration additions and removals: %s", raw)
	}
	added, removed := authority.Changes[0], authority.Changes[1]
	if added.Kind != "added" || added.Function.Name != "new_helper" || added.Before != nil || added.After == nil ||
		removed.Kind != "removed" || removed.Function.Name != "old_helper" || removed.Before == nil || removed.After != nil ||
		len(added.Added)+len(added.Removed)+len(removed.Added)+len(removed.Removed) != 0 {
		t.Fatalf("declaration changes must be distinguishable from grant changes: %s", raw)
	}
}

func TestAuthorityDiffKeepsKnownChangeOnAnUncertainSignature(t *testing.T) {
	binary := buildSplashCLI(t)
	source := "module app\nfn identity<T>(%[1]s: T) -> T { return %[1]s }"
	base := writeSplashFile(t, t.TempDir(), "main.splash", fmt.Sprintf(source, "before"))
	head := writeSplashFile(t, t.TempDir(), "main.splash", fmt.Sprintf(source, "after"))
	report, raw := runTestAuthorityDiff(t, binary, base, head, 0)
	if report.Comparison == nil {
		t.Fatalf("expected verified comparison: %s", raw)
	}
	signatures := report.Comparison.PublicSignatures
	if signatures.Status != "changed" || signatures.Complete || len(signatures.Changes) != 1 ||
		signatures.Changes[0].Kind != "modified" || signatures.Changes[0].Reason == "" {
		t.Fatalf("expected a known change with an uncertainty reason: %s", raw)
	}
}

func TestAuthorityDiffReportsKnownSignatureFields(t *testing.T) {
	binary := buildSplashCLI(t)
	for _, tc := range []struct{ name, base, head string }{
		{"result", "fn compute() -> Int { return 1 }", "fn compute() -> Bool { return true }"},
		{"argument order", "fn compute(left: Int, right: Bool) {}", "fn compute(right: Bool, left: Int) {}"},
		{"default presence", "fn compute(value: Int) {}", "fn compute(value: Int = 1) {}"},
		{"variadic", "fn compute(values: Int) {}", "fn compute(...values: Int) {}"},
		{"async", "fn compute() {}", "async fn compute() {}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := writeSplashFile(t, t.TempDir(), "main.splash", "module app\n"+tc.base)
			head := writeSplashFile(t, t.TempDir(), "main.splash", "module app\n"+tc.head)
			report, raw := runTestAuthorityDiff(t, binary, base, head, 0)
			if report.Comparison == nil || report.Comparison.DeclaredAuthority.Status != "unchanged" {
				t.Fatalf("unexpected authority change: %s", raw)
			}
			signatures := report.Comparison.PublicSignatures
			if signatures.Status != "changed" || !signatures.Complete || len(signatures.Changes) != 1 ||
				signatures.Changes[0].Kind != "modified" {
				t.Fatalf("expected one known signature change: %s", raw)
			}
		})
	}
}

func TestAuthorityDiffReportsSeparateGrantsAndScopedEffectCoverage(t *testing.T) {
	binary := buildSplashCLI(t)
	const common = "module app\nfn helper(cb: fn() -> Int) -> Int { return cb() }\n"
	base := writeSplashFile(t, t.TempDir(), "main.splash", common+"fn queue() needs Queue {}\nfn first() needs DB.read {}\n")
	head := writeSplashFile(t, t.TempDir(), "main.splash", common+"agent fn queue() {}\nfn first() needs DB {}\n")
	report, raw := runTestAuthorityDiff(t, binary, base, head, 0)
	if report.Comparison == nil || report.Base.EffectCoverage == nil || report.Head.EffectCoverage == nil ||
		report.Base.EffectCoverage.Status != "incomplete" || report.Head.EffectCoverage.Status != "incomplete" {
		t.Fatalf("missing scoped effect coverage: %s", raw)
	}
	if report.Comparison.PublicSignatures.Status != "unchanged" {
		t.Fatalf("grants and callable signatures are separate properties: %s", raw)
	}
	authority := report.Comparison.DeclaredAuthority
	if authority.Status != "changed" || len(authority.Changes) != 2 {
		t.Fatalf("expected two declared-label changes: %s", raw)
	}
	first, queue := authority.Changes[0], authority.Changes[1]
	if first.Function.Name != "first" || first.Kind != "modified" ||
		!reflect.DeepEqual(first.Added, []string{"DB.write"}) || len(first.Removed) != 0 ||
		queue.Function.Name != "queue" || queue.Kind != "modified" ||
		!reflect.DeepEqual(queue.Added, []string{"Agent"}) || !reflect.DeepEqual(queue.Removed, []string{"Queue"}) {
		t.Fatalf("labels must be sorted and reported separately: %s", raw)
	}
}

func TestAuthorityDiffKeepsConcreteChangesWithinSymbolicTypes(t *testing.T) {
	binary := buildSplashCLI(t)
	for _, tc := range []struct{ name, baseType, headType string }{
		{"callback results", "fn(T) -> Int", "fn(T) -> Bool"},
		{"result type arguments", "Result<T, Int>", "Result<T, Bool>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const source = "module app\nfn handle<T>(value: %s) {}"
			base := writeSplashFile(t, t.TempDir(), "main.splash", fmt.Sprintf(source, tc.baseType))
			head := writeSplashFile(t, t.TempDir(), "main.splash", fmt.Sprintf(source, tc.headType))
			report, raw := runTestAuthorityDiff(t, binary, base, head, 0)
			if report.Comparison == nil {
				t.Fatalf("expected verified comparison: %s", raw)
			}
			signatures := report.Comparison.PublicSignatures
			if signatures.Status != "changed" || signatures.Complete || len(signatures.Changes) != 1 ||
				signatures.Changes[0].Kind != "modified" || signatures.Changes[0].Reason == "" {
				t.Fatalf("expected a concrete type change and generic uncertainty: %s", raw)
			}
		})
	}
}

func TestAuthorityDiffKeepsConcreteChangesWithinErasedTypeApplications(t *testing.T) {
	binary := buildSplashCLI(t)
	for _, tc := range []struct{ name, baseType, headType, status, kind string }{
		{"result arm", "Result<Int<Missing>, Int>", "Result<Int<Missing>, Bool>", "changed", "modified"},
		{"callback result", "fn(List<Int<Missing>>) -> Int", "fn(List<Int<Missing>>) -> Bool", "changed", "modified"},
		{"erased arguments only", "Result<Int<Missing>, Int>", "Result<Int<Other>, Int>", "indeterminate", "indeterminate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const source = "module app\nfn handle(value: %s) {}\n"
			base := writeSplashFile(t, t.TempDir(), "main.splash", fmt.Sprintf(source, tc.baseType))
			head := writeSplashFile(t, t.TempDir(), "main.splash", fmt.Sprintf(source, tc.headType))
			report, raw := runTestAuthorityDiff(t, binary, base, head, 0)
			if report.Comparison == nil {
				t.Fatalf("missing comparison: %s", raw)
			}
			signatures := report.Comparison.PublicSignatures
			if signatures.Status != tc.status || signatures.Complete ||
				len(signatures.Changes) != 1 || signatures.Changes[0].Kind != tc.kind ||
				signatures.Changes[0].Reason == "" {
				t.Fatalf("wrong comparison for an incomplete signature: %s", raw)
			}
			change := signatures.Changes[0]
			if change.Before == nil || change.After == nil ||
				len(change.Before.Parameters) != 1 || len(change.After.Parameters) != 1 ||
				change.Before.Parameters[0].TypeIdentity != nil || change.After.Parameters[0].TypeIdentity != nil {
				t.Fatalf("serialized an incomplete type identity: %s", raw)
			}
		})
	}
}

func TestAuthorityDiffReportsPrivilegedMovesAndGrantChangesWithIncompleteSignatures(t *testing.T) {
	binary := buildSplashCLI(t)
	makeCapture := func(t *testing.T, moduleFile, grant, extra string) string {
		t.Helper()
		dir := t.TempDir()
		writeSplashFile(t, dir, moduleFile+".splash", "module inventory\nexpose Item\ntype Item { count: Int }\n"+
			"fn replenish() needs Net, DB.write {}\n"+extra+"\n")
		return writeSplashFile(t, dir, "main.splash", "module app\nexpose identity\nuse "+moduleFile+" as stock\n"+
			"fn identity<T>(value: T) -> T { return value }\nfn adjust() needs "+grant+" {}\n")
	}
	base := makeCapture(t, "old_ops", "DB.read", "fn retire() needs DB.read {}")
	head := makeCapture(t, "new_ops", "DB", "fn propose() needs Queue {}")
	report, raw := runTestAuthorityDiff(t, binary, base, head, 0)
	if report.Comparison == nil || report.Comparison.PublicSignatures.Status != "indeterminate" ||
		report.Comparison.PublicSignatures.Complete || report.Comparison.DeclaredAuthority.Status != "changed" {
		t.Fatalf("incomplete signature evidence obscured known declared changes: %s", raw)
	}
	changes := report.Comparison.DeclaredAuthority.Changes
	want := []struct {
		path, name, kind string
		added, removed   []string
	}{
		{"main.splash", "adjust", "modified", []string{"DB.write"}, []string{}},
		{"new_ops.splash", "propose", "added", []string{"Queue"}, []string{}},
		{"new_ops.splash", "replenish", "added", []string{"DB.write", "Net"}, []string{}},
		{"old_ops.splash", "replenish", "removed", []string{}, []string{"DB.write", "Net"}},
		{"old_ops.splash", "retire", "removed", []string{}, []string{"DB.read"}},
	}
	if len(changes) != len(want) {
		t.Fatalf("missing declaration or grant changes: %s", raw)
	}
	for i, change := range changes {
		expected := want[i]
		if change.Function.Path != expected.path || change.Function.Name != expected.name ||
			change.Kind != expected.kind || !reflect.DeepEqual(change.Added, expected.added) ||
			!reflect.DeepEqual(change.Removed, expected.removed) {
			t.Fatalf("declaration change %d = %+v, want %+v", i, change, expected)
		}
	}
}

func TestAuthorityDiffIgnoresDeclarationAndLabelOrdering(t *testing.T) {
	binary := buildSplashCLI(t)
	const first = "module inventory\nfn retain() needs DB.read, DB.write, Net {}\nfn count() -> Int { return 1 }\n"
	const reordered = "module inventory\nfn count() -> Int { return 1 }\nfn retain() needs Net, DB.write, DB.read {}\n"
	base := writeSplashFile(t, t.TempDir(), "main.splash", first)
	head := writeSplashFile(t, t.TempDir(), "main.splash", reordered)
	for _, tc := range []struct {
		name, head string
		identical  bool
	}{
		{"identical", base, true},
		{"reordered", head, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report, raw := runTestAuthorityDiff(t, binary, base, tc.head, 0)
			if report.Comparison == nil || report.Base.Identity == nil || report.Head.Identity == nil ||
				(report.Base.Identity.AnalysisID == report.Head.Identity.AnalysisID) != tc.identical {
				t.Fatalf("wrong capture identity: %s", raw)
			}
			authority, signatures := report.Comparison.DeclaredAuthority, report.Comparison.PublicSignatures
			if authority.Status != "unchanged" || len(authority.Changes) != 0 ||
				signatures.Status != "unchanged" || !signatures.Complete || len(signatures.Changes) != 0 {
				t.Fatalf("ordering created semantic changes: %s", raw)
			}
			if _, again := runTestAuthorityDiff(t, binary, base, tc.head, 0); !bytes.Equal(raw, again) {
				t.Fatalf("comparison was nondeterministic: %s vs %s", raw, again)
			}
		})
	}
}

func TestAuthorityDiffScopesUnchangedGrantsDespiteNewReachability(t *testing.T) {
	binary := buildSplashCLI(t)
	const source = "module inventory\nfn record() needs DB.write {}\nagent fn reconcile() needs DB.write { %s }\n"
	base := writeSplashFile(t, t.TempDir(), "main.splash", fmt.Sprintf(source, ""))
	head := writeSplashFile(t, t.TempDir(), "main.splash", fmt.Sprintf(source, "record()"))
	before, beforeRaw := readDependencies(t, binary, "callees", base, "reconcile", "--transitive")
	after, afterRaw := readDependencies(t, binary, "callees", head, "reconcile", "--transitive")
	if before.Result == nil || len(before.Result.Relationships) != 0 || before.Result.Coverage.Status != "complete" ||
		after.Result == nil || len(after.Result.Relationships) != 1 || after.Result.Coverage.Status != "complete" ||
		after.Result.Relationships[0].Function.Symbol != "inventory.record" {
		t.Fatalf("control did not add a resolved reachable declaration: %s vs %s", beforeRaw, afterRaw)
	}

	report, raw := runTestAuthorityDiff(t, binary, base, head, 0)
	if report.Comparison == nil || report.Base.Identity == nil || report.Head.Identity == nil ||
		report.Base.Identity.AnalysisID == report.Head.Identity.AnalysisID ||
		report.Comparison.DeclaredAuthority.Status != "unchanged" ||
		report.Comparison.PublicSignatures.Status != "unchanged" {
		t.Fatalf("expected equal modeled properties on distinct captures: %s", raw)
	}
	var wire struct {
		Comparison map[string]json.RawMessage
	}
	if err := json.Unmarshal(raw, &wire); err != nil || len(wire.Comparison) != 2 ||
		wire.Comparison["declaredAuthority"] == nil || wire.Comparison["publicSignatures"] == nil {
		t.Fatalf("comparison claimed additional properties: %s (%v)", raw, err)
	}
}
