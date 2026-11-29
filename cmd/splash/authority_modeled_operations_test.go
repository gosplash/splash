package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"gosplash.dev/splash/internal/compiler"
)

func TestAuthorityDiffComparesModeledOperationsByRoot(t *testing.T) {
	binary := buildSplashCLI(t)
	writeCapture := func(alias, quote, audit, toolMarker string) string {
		dir := t.TempDir()
		writeSplashFile(t, dir, "supplier.splash", `module shared
use std/ai
fn recommendation() needs AI -> Int { return follow() }
fn follow() needs AI -> Int {
    if false { return recommendation() }
    return ai.prompt<Int>("recommend quantities")
}
`)
		writeSplashFile(t, dir, "reserve.splash", `module shared
fn recommendation() needs AI -> Int { return 0 }
`)
		return writeSplashFile(t, dir, "main.splash", `module warehouse
use supplier as `+alias+`
use reserve as backup
agent fn quote() needs AI -> Int { return `+quote+`.recommendation() }
`+toolMarker+`fn audit() needs AI -> Int { return `+audit+`.recommendation() }
fn pending(cb: fn() -> Int) -> Int { return cb() }
`)
	}
	base := writeCapture("primary", "backup", "primary", "tool ")
	head := writeCapture("primary", "primary", "primary", "tool ")
	alias := writeCapture("supplier_alias", "supplier_alias", "supplier_alias", "tool ")
	toolChanged := writeCapture("primary", "primary", "backup", "tool ")
	toolRemoved := writeCapture("primary", "primary", "primary", "")
	_, v1 := runTestAuthorityDiff(t, binary, base, head, 0)
	if bytes.Contains(v1, []byte(`"modeledOperationReachability"`)) {
		t.Fatalf("the original schema gained a modeled operation comparison: %s", v1)
	}

	for _, pair := range []struct {
		name, before, after, root, kind string
	}{
		{"addition", base, head, "quote", "added"},
		{"removal", head, base, "quote", "removed"},
		{"tool route removal", head, toolChanged, "audit", "removed"},
		{"tool root removal", head, toolRemoved, "audit", "removed"},
		{"tool root addition", toolRemoved, head, "audit", "added"},
		{"alias-only", head, alias, "", ""},
		{"identical", head, head, "", ""},
	} {
		t.Run(pair.name, func(t *testing.T) {
			report := func() []byte {
				t.Helper()
				raw, err := exec.Command(binary, "authority", "diff", pair.before, pair.after, "--json", "--semantic").CombinedOutput()
				if err != nil {
					t.Fatalf("authority diff returned %v: %s", err, raw)
				}
				return raw
			}
			raw := report()
			var result struct{ Comparison compiler.AuthorityComparison }
			if err := json.Unmarshal(raw, &result); err != nil {
				t.Fatal(err)
			}
			comparison := result.Comparison
			modeled := comparison.ModeledOperationReachability
			if modeled == nil || !modeled.Complete || comparison.InferredEffects.Complete ||
				comparison.DeclaredAuthority.Status != compiler.ComparisonUnchanged || !bytes.Equal(raw, report()) {
				t.Fatalf("missing scope, deterministic output, or independent coverage: %s", raw)
			}
			if pair.kind == "" {
				if modeled.Status != compiler.ComparisonUnchanged || modeled.Changes == nil || len(modeled.Changes) != 0 {
					t.Fatalf("operation membership should be unchanged: %s", raw)
				}
				return
			}
			if modeled.Status != compiler.ComparisonChanged || len(modeled.Changes) != 1 {
				t.Fatalf("expected only the %s root to change: %s", pair.root, raw)
			}
			row := modeled.Changes[0]
			root := compiler.AuthorityFunctionID{Path: "main.splash", Module: "warehouse", Name: pair.root}
			owner := compiler.AuthorityFunctionID{Path: "supplier.splash", Module: "shared", Name: "follow"}
			wantWitness := []compiler.AuthorityFunctionID{
				root, {Path: "supplier.splash", Module: "shared", Name: "recommendation"}, owner,
			}
			if row.Root != root || row.Function != owner || row.Operation != "std/ai.prompt" || row.Kind != pair.kind ||
				row.Site.Path != owner.Path || row.Site.Line != 6 || row.End.Path != owner.Path ||
				row.End.Column <= row.Site.Column || row.WitnessLength != 3 || row.WitnessTruncated || !slices.Equal(row.Witness, wantWitness) {
				t.Fatalf("incorrect resolved operation or witness: %s", raw)
			}
		})
	}
}

func TestAuthorityDiffModeledOperationWitnessIsBoundedAndDeterministic(t *testing.T) {
	binary := buildSplashCLI(t)
	writeCapture := func(alpha, omega string) string {
		var source strings.Builder
		source.WriteString(`module warehouse
use std/ai
agent fn quote() needs AI -> Int {
    if false { return omega() }
    return hop_0()
}
`)
		for i := range 11 {
			fmt.Fprintf(&source, "fn hop_%d() needs AI -> Int { return hop_%d() }\n", i, i+1)
		}
		source.WriteString("fn hop_11() needs AI -> Int { return alpha() }\n")
		fmt.Fprintf(&source, "fn alpha() needs AI -> Int { return %s }\n", alpha)
		fmt.Fprintf(&source, "fn omega() needs AI -> Int { return %s }\n", omega)
		return writeSplashFile(t, t.TempDir(), "main.splash", source.String())
	}
	const prompt = `ai.prompt<Int>("recommend quantities")`
	base := writeCapture("0", "0")
	head := writeCapture(prompt, prompt)
	moved := writeCapture("0", prompt)
	compare := func(base, head string) *compiler.ModeledOperationReachabilityComparison {
		t.Helper()
		raw, err := exec.Command(binary, "authority", "diff", base, head, "--json", "--semantic").CombinedOutput()
		if err != nil {
			t.Fatalf("authority diff returned %v: %s", err, raw)
		}
		var report struct{ Comparison compiler.AuthorityComparison }
		if err := json.Unmarshal(raw, &report); err != nil {
			t.Fatal(err)
		}
		return report.Comparison.ModeledOperationReachability
	}
	change := compare(base, head)
	if change == nil || !change.Complete || change.Status != compiler.ComparisonChanged || len(change.Changes) != 1 {
		t.Fatalf("expected one canonical membership row for two sites: %+v", change)
	}
	row := change.Changes[0]
	want := []string{"quote", "hop_6", "hop_7", "hop_8", "hop_9", "hop_10", "hop_11", "alpha"}
	var actual []string
	for _, function := range row.Witness {
		actual = append(actual, function.Name)
	}
	if row.Function.Name != "alpha" || row.WitnessLength != 14 || !row.WitnessTruncated || !slices.Equal(actual, want) {
		t.Fatalf("incorrect canonical witness: %+v", row)
	}
	equal := compare(head, moved)
	if equal == nil || !equal.Complete || equal.Status != compiler.ComparisonUnchanged || len(equal.Changes) != 0 {
		t.Fatalf("moving the operation changed its root membership: %+v", equal)
	}
}
