package main

import (
	"encoding/json"
	"reflect"
	"testing"
)

type impactTestRootCapture struct {
	Status, Membership            string
	Complete                      bool
	Alternative                   *impactTestDeclaration
	KnownReasons, WideningReasons []impactTestReason
}

type impactTestRoot struct {
	Declaration     impactTestDeclaration
	Base, Candidate impactTestRootCapture
}

func testImpactRoot(t *testing.T, raw []byte) *impactTestRoot {
	t.Helper()
	var report struct {
		Result struct{ Root *impactTestRoot }
	}
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatal(err)
	}
	return report.Result.Root
}

func TestImpactRootSurvivesOneRowProjectionWithoutChangingTheDefaultReport(t *testing.T) {
	binary := buildSplashCLI(t)
	const prefix = "module app\nfn a() -> Int { return "
	const suffix = " }\nfn main() { println(a()) }\n"
	base := writeSplashFile(t, t.TempDir(), "app.splash", prefix+"1"+suffix)
	candidate := writeSplashFile(t, t.TempDir(), "app.splash", prefix+"2"+suffix)
	_, ordinary := runTestImpact(t, binary, base, candidate, 0, "--limit", "1")
	report, raw := runTestImpact(t, binary, base, candidate, 0, "--limit", "1", "--root", "app.splash", "app", "main")
	if !report.Result.Projection.Truncated || len(report.Result.Affected) != 1 || report.Result.Affected[0].Declaration.Name != "a" {
		t.Fatalf("the general projection should contain only a: %s", raw)
	}
	root := testImpactRoot(t, raw)
	want := impactTestDeclaration{Path: "app.splash", Module: "app", Kind: "function", Name: "main"}
	if root == nil || root.Declaration != want {
		t.Fatalf("missing exact root: %s", raw)
	}
	for side, evidence := range map[string]impactTestRootCapture{"base": root.Base, "candidate": root.Candidate} {
		if evidence.Status != "matched" || !evidence.Complete || evidence.Membership != "affected" ||
			len(evidence.KnownReasons) != 1 || len(evidence.WideningReasons) != 0 ||
			evidence.KnownReasons[0].Capture != side || evidence.KnownReasons[0].Kind != "call_dependency" ||
			evidence.KnownReasons[0].Via.Name != "a" {
			t.Fatalf("%s checked root membership should survive truncation: %s", side, raw)
		}
	}
	var usual, withRoot struct {
		Result map[string]json.RawMessage
	}
	if err := json.Unmarshal(ordinary, &usual); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &withRoot); err != nil {
		t.Fatal(err)
	}
	delete(withRoot.Result, "root")
	if !reflect.DeepEqual(usual.Result, withRoot.Result) {
		t.Fatalf("query changed the existing report fields: %s\n%s", ordinary, raw)
	}
}

func TestImpactRootKeepsMatchingNamesInTheirOwners(t *testing.T) {
	binary := buildSplashCLI(t)
	create := func(value string, both bool) string {
		t.Helper()
		dir := t.TempDir()
		writeSplashFile(t, dir, "right.splash", "module common\nfn calc() -> Int { return 3 }\ntype Record { units: Int }\n")
		uses := "use right as y\n"
		if both {
			writeSplashFile(t, dir, "left.splash", "module common\nfn calc() -> Int { return "+value+" }\n")
			uses += "use left as x\n"
		}
		return writeSplashFile(t, dir, "entry.splash", "module app\n"+uses+"fn main() {}\n")
	}
	base, candidate := create("1", true), create("2", true)

	_, raw := runTestImpact(t, binary, base, candidate, 0, "--root", "right.splash", "common", "calc")
	root := testImpactRoot(t, raw)
	if root == nil || root.Base.Membership != "not_affected" || root.Candidate.Membership != "not_affected" ||
		!root.Base.Complete || !root.Candidate.Complete {
		t.Fatalf("the unmodified same-named function should remain distinct: %s", raw)
	}

	_, raw = runTestImpact(t, binary, base, candidate, 0, "--root", "missing.splash", "common", "calc")
	root = testImpactRoot(t, raw)
	if root == nil || root.Base.Status != "ambiguous" || root.Candidate.Status != "ambiguous" ||
		root.Base.Complete || root.Candidate.Complete || root.Candidate.Alternative != nil {
		t.Fatalf("the missing exact owner must not be replaced by an ambiguous name: %s", raw)
	}

	_, raw = runTestImpact(t, binary, base, create("", false), 0, "--root", "left.splash", "common", "calc")
	root = testImpactRoot(t, raw)
	if root == nil || root.Base.Status != "matched" || root.Candidate.Status != "owner_mismatch" ||
		root.Candidate.Membership != "unavailable" || root.Candidate.Alternative == nil ||
		root.Candidate.Alternative.Path != "right.splash" || len(root.Candidate.KnownReasons) != 0 {
		t.Fatalf("the candidate must keep the missing exact owner explicit: %s", raw)
	}

	_, raw = runTestImpact(t, binary, base, candidate, 0, "--root", "right.splash", "common", "Record")
	root = testImpactRoot(t, raw)
	if root == nil || root.Base.Status != "missing" || root.Candidate.Status != "missing" {
		t.Fatalf("a record cannot match a function query: %s", raw)
	}
}

func TestImpactRootSeparatesWideningFromCheckedMembership(t *testing.T) {
	binary := buildSplashCLI(t)
	const original = "module app\nfn main() {}\n"
	base := writeSplashFile(t, t.TempDir(), "app.splash", original)
	candidate := writeSplashFile(t, t.TempDir(), "app.splash", original+"\n// source structure changed\n")
	_, raw := runTestImpact(t, binary, base, candidate, 0, "--limit", "1", "--root", "app.splash", "app", "main")
	root := testImpactRoot(t, raw)
	if root == nil {
		t.Fatalf("missing exact root: %s", raw)
	}
	for _, side := range []impactTestRootCapture{root.Base, root.Candidate} {
		if side.Status != "matched" || side.Complete || side.Membership != "widened" ||
			len(side.KnownReasons) != 0 || len(side.WideningReasons) != 1 || side.WideningReasons[0].Kind != "module_scope" {
			t.Fatalf("conservative membership must remain separate: %s", raw)
		}
	}
}

func TestImpactRootDoesNotInferAbsenceFromIncompleteCoverage(t *testing.T) {
	binary := buildSplashCLI(t)
	const source = "module app\nfn main() {}\nfn invoke(callback: fn() -> Int) -> Int { return callback() }\n"
	entry := writeSplashFile(t, t.TempDir(), "app.splash", source)
	_, raw := runTestImpact(t, binary, entry, entry, 0, "--root", "app.splash", "app", "main")
	root := testImpactRoot(t, raw)
	if root == nil {
		t.Fatalf("missing exact root: %s", raw)
	}
	for _, side := range []impactTestRootCapture{root.Base, root.Candidate} {
		if side.Status != "matched" || side.Complete || side.Membership != "indeterminate" ||
			len(side.KnownReasons) != 0 || len(side.WideningReasons) != 0 {
			t.Fatalf("an absent reason does not establish absence under incomplete coverage: %s", raw)
		}
	}
}

func TestImpactRootAcceptsTheEmittedDashLeadingPath(t *testing.T) {
	binary := buildSplashCLI(t)
	const prefix = "module app\nfn main() -> Int { return "
	base := writeSplashFile(t, t.TempDir(), "-ordinary.splash", prefix+"1 }\n")
	candidate := writeSplashFile(t, t.TempDir(), "-ordinary.splash", prefix+"2 }\n")
	ordinary, raw := runTestImpact(t, binary, base, candidate, 0)
	if len(ordinary.Result.Affected) != 1 || ordinary.Result.Affected[0].Declaration.Path != "-ordinary.splash" {
		t.Fatalf("expected a canonical dash-leading declaration path: %s", raw)
	}
	id := ordinary.Result.Affected[0].Declaration
	_, raw = runTestImpact(t, binary, base, candidate, 0, "--root", id.Path, id.Module, id.Name)
	root := testImpactRoot(t, raw)
	if root == nil || root.Declaration != id || root.Base.Membership != "affected" || root.Candidate.Membership != "affected" {
		t.Fatalf("the emitted path must round-trip verbatim: %s", raw)
	}
}
