package main

import (
	"bytes"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	"gosplash.dev/splash/internal/compiler"
)

func TestAuthorityDiffComparesKnownInferredEffects(t *testing.T) {
	binary := buildSplashCLI(t)
	writeCapture := func(operation string, incomplete bool) string {
		dir := t.TempDir()
		writeSplashFile(t, dir, "supplier.splash", `module supplier
use std/ai
fn recommendation() needs AI -> Int { return `+operation+` }
`)
		entry := `module warehouse
use supplier
fn quote() needs AI -> Int { return supplier.recommendation() }
`
		if incomplete {
			entry += "fn pending(cb: fn() -> Int) -> Int { return cb() }\n"
		}
		return writeSplashFile(t, dir, "main.splash", entry)
	}
	base := writeCapture("0", true)
	head := writeCapture(`ai.prompt<Int>("recommend quantities")`, true)
	complete := writeCapture(`ai.prompt<Int>("recommend quantities")`, false)
	_, original := runTestAuthorityDiff(t, binary, base, head, 0)
	if bytes.Contains(original, []byte(`"inferredEffects"`)) {
		t.Fatalf("the original schema gained an inferred comparison: %s", original)
	}
	type effect struct {
		Label         string
		WitnessLength int
		Witness       []struct {
			Target string
			Site   struct{ Path string }
		}
	}
	for _, pair := range []struct {
		name, base, head, status string
		added, removed           int
		complete                 bool
	}{
		{"addition", base, head, "changed", 1, 0, false},
		{"removal", head, base, "changed", 0, 1, false},
		{"incomplete equality", head, head, "indeterminate", 0, 0, false},
		{"complete equality", complete, complete, "unchanged", 0, 0, true},
	} {
		t.Run(pair.name, func(t *testing.T) {
			command := func() []byte {
				raw, err := exec.Command(binary, "authority", "diff", pair.base, pair.head, "--json", "--semantic").CombinedOutput()
				if err != nil {
					t.Fatalf("authority diff returned %v: %s", err, raw)
				}
				return raw
			}
			raw := command()
			var report struct {
				SchemaVersion int
				Base, Head    struct{ Verdict string }
				Comparison    struct {
					DeclaredAuthority, PublicSignatures struct{ Status string }
					InferredEffects                     struct {
						Status   string
						Complete bool
						Changes  []struct {
							Function                 struct{ Path, Name string }
							AddedKnown, RemovedKnown []effect
							BeforeGap, AfterGap      *struct{ Reason string }
						}
					}
				}
			}
			if err := json.Unmarshal(raw, &report); err != nil {
				t.Fatalf("invalid report: %v, %s", err, raw)
			}
			summary := report.Comparison.InferredEffects
			if report.SchemaVersion != 2 || report.Base.Verdict != "verified" || report.Head.Verdict != "verified" ||
				report.Comparison.DeclaredAuthority.Status != "unchanged" || report.Comparison.PublicSignatures.Status != "unchanged" ||
				summary.Status != pair.status || summary.Complete != pair.complete {
				t.Fatalf("wrong independent properties or inferred coverage: %s", raw)
			}
			var uncertainty, quote bool
			for _, change := range summary.Changes {
				if change.Function.Name == "pending" {
					uncertainty = change.BeforeGap != nil && change.AfterGap != nil &&
						strings.Contains(change.BeforeGap.Reason, "unresolved call") &&
						len(change.AddedKnown) == 0 && len(change.RemovedKnown) == 0
				}
				if change.Function.Name != "quote" {
					continue
				}
				quote = true
				if len(change.AddedKnown) != pair.added || len(change.RemovedKnown) != pair.removed {
					t.Fatalf("wrong known effect delta: %s", raw)
				}
				for _, got := range append(change.AddedKnown, change.RemovedKnown...) {
					if got.Label != "AI" || got.WitnessLength != 2 || len(got.Witness) != 2 ||
						got.Witness[0].Target != "recommendation" || got.Witness[0].Site.Path != "main.splash" ||
						got.Witness[1].Target != "std/ai.prompt" || got.Witness[1].Site.Path != "supplier.splash" {
						t.Fatalf("wrong modeled origin or resolved witness: %s", raw)
					}
				}
			}
			if uncertainty == pair.complete || quote != (pair.added+pair.removed > 0) || !bytes.Equal(raw, command()) {
				t.Fatalf("lost uncertainty, known changes, or deterministic output: %s", raw)
			}
		})
	}
	rejected := writeSplashFile(t, t.TempDir(), "main.splash", "module app\nredline fn denied() {}\nagent fn report() { denied() }")
	command := exec.Command(binary, "authority", "diff", base, rejected, "--json", "--semantic")
	raw, err := command.Output()
	if process, ok := err.(*exec.ExitError); !ok || process.ExitCode() != 1 ||
		!bytes.Contains(raw, []byte(`"schemaVersion":2`)) || !bytes.Contains(raw, []byte(`"comparison":null`)) {
		t.Fatalf("semantic report used a rejected capture: %v, %s", err, raw)
	}
}

func TestAuthorityDiffAttributesInferredEffectsToResolvedNominalOwner(t *testing.T) {
	binary := buildSplashCLI(t)
	writeCapture := func(call string) string {
		dir := t.TempDir()
		writeSplashFile(t, dir, "supplier.splash", `module shared
use std/ai
type Stock { quantity: Int }
fn recommendation(item: Stock) needs AI -> Int { return ai.prompt<Int>("recommend quantities") }
`)
		writeSplashFile(t, dir, "reserve.splash", `module shared
type Stock { quantity: Int }
fn recommendation(item: Stock) needs AI -> Int { return item.quantity }
`)
		return writeSplashFile(t, dir, "main.splash", `module warehouse
use supplier as primary
use reserve as backup
fn quote(active: primary.Stock, reserve: backup.Stock) needs AI -> Int { return `+call+` }
`)
	}
	base := writeCapture("backup.recommendation(reserve)")
	head := writeCapture("primary.recommendation(active)")
	raw, err := exec.Command(binary, "authority", "diff", base, head, "--json", "--semantic").CombinedOutput()
	if err != nil {
		t.Fatalf("authority diff returned %v: %s", err, raw)
	}
	var report struct {
		Comparison compiler.AuthorityComparison
	}
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatalf("invalid report: %v, %s", err, raw)
	}
	comparison := report.Comparison
	inferred := comparison.InferredEffects
	if inferred == nil || !inferred.Complete || inferred.Status != compiler.ComparisonChanged || len(inferred.Changes) != 1 ||
		comparison.DeclaredAuthority.Status != compiler.ComparisonUnchanged || comparison.PublicSignatures.Status != compiler.ComparisonUnchanged {
		t.Fatalf("expected only one inferred change: %s", raw)
	}
	quote := inferred.Changes[0]
	if quote.Function != (compiler.AuthorityFunctionID{Path: "main.splash", Module: "warehouse", Name: "quote"}) ||
		len(quote.AddedKnown) != 1 || len(quote.RemovedKnown) != 0 {
		t.Fatalf("wrong declaration or effect set: %s", raw)
	}
	added := quote.AddedKnown[0]
	if added.Label != "AI" || len(added.Witness) != 2 || added.Witness[0].Declaration == nil ||
		added.Witness[0].Declaration.Path != "supplier.splash" || added.Witness[1].Site.Path != "supplier.splash" {
		t.Fatalf("expected a witness through the selected nominal owner: %s", raw)
	}
}
