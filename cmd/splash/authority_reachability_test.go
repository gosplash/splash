package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os/exec"
	"reflect"
	"testing"

	"gosplash.dev/splash/internal/compiler"
)

type testAuthorityPath struct {
	Root, Target     compiler.AuthorityFunctionID
	Kind             string
	WitnessLength    int
	WitnessTruncated bool
	Witness          []compiler.AuthorityFunctionID
}

type testAuthorityGate struct {
	Function      compiler.AuthorityFunctionID
	Before, After bool
}

type testAuthorityPathsReport struct {
	SchemaVersion int
	Base, Head    struct{ Verdict string }
	Comparison    *struct {
		DeclaredAuthority, PublicSignatures struct{ Status string }
		InferredEffects                     struct {
			Status   string
			Complete bool
		}
		PrivilegedReachability *struct {
			Status   string
			Complete bool
			Changes  []testAuthorityPath
		}
		ApprovalDeclarations *struct {
			Status  string
			Changes []testAuthorityGate
		}
	}
}

func runTestAuthorityPaths(t *testing.T, binary, base, head string) (testAuthorityPathsReport, []byte) {
	t.Helper()
	command := exec.Command(binary, "authority", "diff", base, head, "--json", "--semantic")
	raw, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("authority comparison returned %v: %s", err, raw)
	}
	var report testAuthorityPathsReport
	if err := json.Unmarshal(raw, &report); err != nil || report.SchemaVersion != 2 || report.Comparison == nil {
		t.Fatalf("invalid semantic report: %v, %s", err, raw)
	}
	return report, raw
}

func TestAuthorityDiffTracksPrivilegedReachabilityPerResolvedRoot(t *testing.T) {
	binary := buildSplashCLI(t)
	writeCapture := func(selected string) string {
		dir := t.TempDir()
		for _, name := range []string{"backup.splash", "supplier.splash"} {
			writeSplashFile(t, dir, name, "module shared\nfn commit() needs DB.write {}\n")
		}
		return writeSplashFile(t, dir, "main.splash", `module warehouse
use supplier as primary
use backup as reserve
fn route() needs DB.write { `+selected+`.commit() }
agent fn restock() needs DB.write { route() }
agent fn audit() needs DB.write { reserve.commit() }
`)
	}
	base, head := writeCapture("reserve"), writeCapture("primary")
	report, raw := runTestAuthorityPaths(t, binary, base, head)
	c := report.Comparison
	if report.Base.Verdict != "verified" || report.Head.Verdict != "verified" || c.DeclaredAuthority.Status != "unchanged" ||
		c.PublicSignatures.Status != "unchanged" || c.InferredEffects.Status != "unchanged" ||
		c.ApprovalDeclarations == nil || c.ApprovalDeclarations.Status != "unchanged" ||
		c.PrivilegedReachability == nil || c.PrivilegedReachability.Status != "changed" || !c.PrivilegedReachability.Complete {
		t.Fatalf("expected an independent privileged-reachability change: %s", raw)
	}
	root := compiler.AuthorityFunctionID{Path: "main.splash", Module: "warehouse", Name: "restock"}
	via := compiler.AuthorityFunctionID{Path: "main.splash", Module: "warehouse", Name: "route"}
	reserve := compiler.AuthorityFunctionID{Path: "backup.splash", Module: "shared", Name: "commit"}
	primary := compiler.AuthorityFunctionID{Path: "supplier.splash", Module: "shared", Name: "commit"}
	want := []testAuthorityPath{
		{Root: root, Target: reserve, Kind: "removed", WitnessLength: 3, Witness: []compiler.AuthorityFunctionID{root, via, reserve}},
		{Root: root, Target: primary, Kind: "added", WitnessLength: 3, Witness: []compiler.AuthorityFunctionID{root, via, primary}},
	}
	if !reflect.DeepEqual(c.PrivilegedReachability.Changes, want) {
		t.Fatalf("incorrect changes or witnesses: %s", raw)
	}
	if _, repeat := runTestAuthorityPaths(t, binary, base, head); !bytes.Equal(raw, repeat) {
		t.Fatalf("unstable semantic report: %s\n%s", raw, repeat)
	}
	_, v1 := runTestAuthorityDiff(t, binary, base, head, 0)
	if bytes.Contains(v1, []byte(`"privilegedReachability"`)) || bytes.Contains(v1, []byte(`"approvalDeclarations"`)) {
		t.Fatalf("v1 gained semantic fields: %s", v1)
	}
}

func TestAuthorityDiffReportsApprovalDeclarationRemovalAlongsideIncompleteEffects(t *testing.T) {
	binary := buildSplashCLI(t)
	writeCapture := func(marker string) string {
		return writeSplashFile(t, t.TempDir(), "main.splash", "module warehouse\n"+marker+`fn confirm() {}
agent fn restock() { confirm() }
`)
	}
	base, head := writeCapture("approve "), writeCapture("")
	report, raw := runTestAuthorityPaths(t, binary, base, head)
	c := report.Comparison
	gate := compiler.AuthorityFunctionID{Path: "main.splash", Module: "warehouse", Name: "confirm"}
	want := []testAuthorityGate{{Function: gate, Before: true, After: false}}
	if report.Base.Verdict != "verified" || report.Head.Verdict != "verified" || c.DeclaredAuthority.Status != "unchanged" ||
		c.InferredEffects.Status != "indeterminate" || c.InferredEffects.Complete ||
		c.ApprovalDeclarations == nil || c.ApprovalDeclarations.Status != "changed" || !reflect.DeepEqual(c.ApprovalDeclarations.Changes, want) {
		t.Fatalf("missing independent approval declaration change: %s", raw)
	}
	if c.PrivilegedReachability == nil || c.PrivilegedReachability.Status != "changed" || !c.PrivilegedReachability.Complete ||
		len(c.PrivilegedReachability.Changes) != 1 || c.PrivilegedReachability.Changes[0].Target != gate ||
		c.PrivilegedReachability.Changes[0].Kind != "removed" {
		t.Fatalf("expected the now ordinary callee to leave privileged reachability: %s", raw)
	}
}

func TestAuthorityDiffBoundsPrivilegedReachabilityWitness(t *testing.T) {
	var source bytes.Buffer
	fmt.Fprintln(&source, "module warehouse\nfn commit() needs DB.write {}")
	const hops = 12
	target := "commit"
	for i := hops - 1; i >= 0; i-- {
		name := fmt.Sprintf("hop%d", i)
		fmt.Fprintf(&source, "fn %s() needs DB.write { %s() }\n", name, target)
		target = name
	}
	prefix := source.String() + "agent fn restock() needs DB.write "
	base := writeSplashFile(t, t.TempDir(), "main.splash", prefix+"{}\n")
	head := writeSplashFile(t, t.TempDir(), "main.splash", prefix+"{ hop0() }\n")
	report, raw := runTestAuthorityPaths(t, buildSplashCLI(t), base, head)
	if report.Comparison.PrivilegedReachability == nil {
		t.Fatalf("missing privileged reachability: %s", raw)
	}
	for _, change := range report.Comparison.PrivilegedReachability.Changes {
		if change.Target.Name != "commit" {
			continue
		}
		if change.Kind != "added" || change.WitnessLength != hops+2 || !change.WitnessTruncated || len(change.Witness) != 8 ||
			change.Witness[0].Name != "restock" || change.Witness[1].Name != "hop6" || change.Witness[7] != change.Target {
			t.Fatalf("bad bounded witness: %s", raw)
		}
		return
	}
	t.Fatalf("missing reachable commit declaration: %s", raw)
}
