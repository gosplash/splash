package main

import (
	"bytes"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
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
		added, removed, complete bool
	}{
		{"addition", base, head, "changed", true, false, false},
		{"removal", head, base, "changed", false, true, false},
		{"incomplete equality", head, head, "indeterminate", false, false, false},
		{"complete equality", complete, complete, "unchanged", false, false, true},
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
				if (len(change.AddedKnown) == 1) != pair.added || (len(change.RemovedKnown) == 1) != pair.removed {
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
			if uncertainty == pair.complete || quote != (pair.added || pair.removed) || !bytes.Equal(raw, command()) {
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
