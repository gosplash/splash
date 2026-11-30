package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestAuthorityPreserveChecksPinnedCapturesAndSelectedEvidence(t *testing.T) {
	binary := buildSplashCLI(t)
	const prefix = "module warehouse\n"
	base := writeSplashFile(t, t.TempDir(), "main.splash", prefix+"fn stock() needs DB.read -> Int { return 1 }\n")
	edit := writeSplashFile(t, t.TempDir(), "main.splash", prefix+"fn stock() needs DB.read -> Int { return 2 }\n")
	grant := writeSplashFile(t, t.TempDir(), "main.splash", prefix+"fn stock() needs DB.write -> Int { return 2 }\n")
	incomplete := writeSplashFile(t, t.TempDir(), "main.splash", prefix+
		"fn stock() needs DB.write -> Int { return 2 }\nfn pending(cb: fn() -> Int) -> Int { return cb() }\n")
	rejected := writeSplashFile(t, t.TempDir(), "main.splash", prefix+"fn stock() -> Int { return true }\n")
	analysisID := func(path string) string {
		t.Helper()
		_, report := makeCheckReport(path)
		if report.Identity == nil {
			t.Fatalf("missing test capture identity for %s", path)
		}
		return report.Identity.AnalysisID
	}
	baseID, editID, grantID, incompleteID := analysisID(base), analysisID(edit), analysisID(grant), analysisID(incomplete)
	for _, tc := range []struct {
		name, before, after, expectedBase, expectedHead, verdict, reason string
		properties                                                       []string
		compare                                                          bool
	}{
		{"preserved body edit", base, edit, baseID, editID, "preserved", "", []string{"publicSignatures", "declaredAuthority"}, true},
		{"complete change needs review", base, grant, baseID, grantID, "review_required", "", []string{"declaredAuthority"}, true},
		{"unselected change", base, grant, baseID, grantID, "preserved", "", []string{"publicSignatures"}, true},
		{"partial evidence with known change", base, incomplete, baseID, incompleteID, "indeterminate", "incomplete_evidence", []string{"declaredAuthority", "inferredEffects"}, true},
		{"stale baseline", edit, grant, baseID, grantID, "indeterminate", "baseline_identity_mismatch", []string{"declaredAuthority"}, false},
		{"stale candidate", base, grant, baseID, editID, "indeterminate", "candidate_identity_mismatch", []string{"declaredAuthority"}, false},
		{"rejected source", base, rejected, baseID, editID, "indeterminate", "unverified_capture", []string{"declaredAuthority"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			contract := filepath.Join(t.TempDir(), "contract.json")
			payload, err := json.Marshal(map[string]any{
				"schemaVersion": 1, "scope": "entryClosure", "baseAnalysisId": tc.expectedBase,
				"headAnalysisId": tc.expectedHead, "preserve": tc.properties,
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(contract, payload, 0600); err != nil {
				t.Fatal(err)
			}
			command := exec.Command(binary, "authority", "preserve", tc.before, tc.after, "--contract", contract, "--json")
			raw, err := command.CombinedOutput()
			var report struct {
				SchemaVersion               int
				Verdict, Reason, ContractID string
				Base, Head                  checkReport
				Properties                  []struct {
					Property, Status string
					Complete         bool
				}
				Comparison json.RawMessage
			}
			wantExit := 0
			if tc.verdict != "preserved" {
				wantExit = 1
			}
			exit := 0
			if err != nil {
				if failure, ok := err.(*exec.ExitError); ok {
					exit = failure.ExitCode()
				} else {
					t.Fatal(err)
				}
			}
			wantContract := fmt.Sprintf("splash-preservation-contract-v1:sha256:%x", sha256.Sum256(payload))
			if exit != wantExit || json.Unmarshal(raw, &report) != nil ||
				report.SchemaVersion != 1 || report.Verdict != tc.verdict || report.Reason != tc.reason ||
				report.ContractID != wantContract || len(report.Comparison) == 0 ||
				(!bytes.Equal(report.Comparison, []byte("null"))) != tc.compare {
				t.Fatalf("incorrect gate decision or evidence: exit %d %s", exit, raw)
			}
			if tc.compare && (report.Base.Identity.AnalysisID != tc.expectedBase ||
				report.Head.Identity.AnalysisID != tc.expectedHead || len(report.Properties) != len(tc.properties)) {
				t.Fatalf("report lost capture or property evidence: %s", raw)
			}
			if tc.compare {
				for i, name := range tc.properties {
					if report.Properties[i].Property != name {
						t.Fatalf("property %d must select %s: %s", i, name, raw)
					}
				}
			}
			if tc.reason == "incomplete_evidence" &&
				(report.Properties[0].Status != "changed" || report.Properties[1].Complete) {
				t.Fatalf("known change and incomplete evidence must both be visible: %s", raw)
			}
		})
	}
}

func TestAuthorityPreserveRejectsAmbiguousContracts(t *testing.T) {
	binary := buildSplashCLI(t)
	entry := writeSplashFile(t, t.TempDir(), "main.splash", "module warehouse\nfn main() {}\n")
	_, checked := makeCheckReport(entry)
	id := checked.Identity.AnalysisID
	prefix := `{"schemaVersion":1,"scope":"entryClosure","baseAnalysisId":"` + id + `","headAnalysisId":"` + id + `",`
	modulePrefix := `{"schemaVersion":2,"scope":"modules","baseAnalysisId":"` + id + `","headAnalysisId":"` + id + `","preserve":["declaredAuthority"],`
	for _, invalid := range []string{
		prefix + `"preserve":[]}`,
		prefix + `"preserve":["unrecognized"]}`,
		prefix + `"preserve":["declaredAuthority","declaredAuthority"]}`,
		prefix + `"preserve":["declaredAuthority"],"preserve":["publicSignatures"]}`,
		prefix + `"preserve":["declaredAuthority"],"approval":true}`,
		prefix + `"preserve":["declaredAuthority"]} {}`,
		prefix + `"preserve":["declaredAuthority"],"modules":null}`,
		modulePrefix + `"modules":[]}`,
		modulePrefix + `"modules":[{"module":"warehouse"}]}`,
		modulePrefix + `"modules":[{"path":"../main.splash","module":"warehouse"}]}`,
		modulePrefix + `"modules":[{"path":"main` + "\xff" + `.splash","module":"warehouse"}]}`,
		modulePrefix + `"modules":[{"path":"main.splash","path":"main.splash","module":"warehouse"}]}`,
		modulePrefix + `"modules":[{"path":"main.splash","module":"warehouse"},{"path":"main.splash","module":"warehouse"}]}`,
	} {
		contract := filepath.Join(t.TempDir(), "contract.json")
		if err := os.WriteFile(contract, []byte(invalid), 0600); err != nil {
			t.Fatal(err)
		}
		raw, err := exec.Command(binary, "authority", "preserve", entry, entry, "--contract", contract, "--json").CombinedOutput()
		var report struct{ Verdict, Reason string }
		if failure, ok := err.(*exec.ExitError); !ok || failure.ExitCode() != 1 ||
			json.Unmarshal(raw, &report) != nil || report.Verdict != "indeterminate" || report.Reason != "invalid_contract" {
			t.Fatalf("ambiguous contract must fail closed: case %s, error %v, output %s", invalid, err, raw)
		}
	}
}
