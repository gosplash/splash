package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const closedVMFixture = "module verification_probe\nfn total(a: Int, b: Int) -> Int { return a + b }\nfn main() { println(total(19, 23)) }\n"
const closedVMFixtureLimits = "{\"instructions\":100,\"frames\":4,\"aggregateSlots\":16,\"outputBytes\":32}\n"

type testClosedVMSnapshot struct {
	SnapshotDigest     string
	Identity           *struct{ SourceID, AnalysisID string }
	Admission          string
	Reason             string
	BytecodeDigest     string
	SourceVerification string
}

type testClosedVMProposal struct {
	SchemaVersion   int
	CaseID          string
	Decision        string
	RequiresReplay  bool
	Reasons         []string
	Base, Candidate testClosedVMSnapshot
}

type testClosedVMExecution struct {
	Status, Output, OutputDigest, Reason, BytecodeDigest string
	OutputBytes                                          []byte `json:"outputBase64"`
}

type testClosedVMReplay struct {
	ProposalDigest      string
	ProposalMatched     bool
	MeasurementMatched  bool
	ConfirmedUnaffected bool
	Base, Candidate     testClosedVMExecution
}

func testClosedVMDir(t *testing.T, source, oracle, limits, context string) string {
	t.Helper()
	dir := t.TempDir()
	for name, value := range map[string]string{
		"main.splash": source, "oracle.txt": oracle, "limits.json": limits, "unrelated.splash": context,
	} {
		if value != "" {
			writeSplashFile(t, dir, name, value)
		}
	}
	return dir
}

func testClosedVMReportOutput(t *testing.T, binary, base, candidate string, options ...string) string {
	t.Helper()
	output := filepath.Join(t.TempDir(), "evidence")
	cmd := exec.Command(binary, append([]string{"closed-vm-evidence", base, candidate, output}, options...)...)
	cmd.Env = []string{"PATH="}
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("closed-vm-evidence: %v\n%s", err, raw)
	}
	return output
}

func testRunClosedVM(t *testing.T, binary, base, candidate string, options ...string) (testClosedVMProposal, testClosedVMReplay) {
	t.Helper()
	output := testClosedVMReportOutput(t, binary, base, candidate, options...)
	var proposal testClosedVMProposal
	proposalBytes, err := os.ReadFile(filepath.Join(output, "proposal.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(proposalBytes, &proposal); err != nil {
		t.Fatal(err)
	}
	var replay testClosedVMReplay
	replayBytes, err := os.ReadFile(filepath.Join(output, "replay.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(replayBytes, &replay); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("sha256:%x", sha256.Sum256(proposalBytes)); replay.ProposalDigest != want || !replay.ProposalMatched {
		t.Fatalf("replay did not bind the frozen proposal: %+v", replay)
	}
	return proposal, replay
}

func TestClosedVMEvidenceReplaysAnUnchangedClosedLaneAcrossOutsideChange(t *testing.T) {
	binary := buildSplashCLI(t)
	base := testClosedVMDir(t, closedVMFixture, "42\n", closedVMFixtureLimits, "module unrelated\nfn value() -> Int { return 1 }\n")
	candidate := testClosedVMDir(t, closedVMFixture, "42\n", closedVMFixtureLimits, "module unrelated\nfn value() -> Int { return 9 }\n")
	proposal, replay := testRunClosedVM(t, binary, base, candidate)
	if proposal.SchemaVersion != 1 || proposal.CaseID != "closed-vm.literal-total" ||
		proposal.Decision != "unaffected" || !proposal.RequiresReplay ||
		proposal.Base.SnapshotDigest == proposal.Candidate.SnapshotDigest ||
		proposal.Base.Identity == nil || proposal.Candidate.Identity == nil ||
		*proposal.Base.Identity != *proposal.Candidate.Identity ||
		proposal.Base.BytecodeDigest == "" || proposal.Base.BytecodeDigest != proposal.Candidate.BytecodeDigest {
		t.Fatalf("unexpected frozen proposal: %+v", proposal)
	}
	if !replay.ConfirmedUnaffected || !replay.MeasurementMatched || replay.Base.Status != "passed" || replay.Candidate.Status != "passed" ||
		replay.Base.Output != "42\n" || replay.Candidate.Output != "42\n" ||
		string(replay.Candidate.OutputBytes) != "42\n" ||
		replay.Candidate.BytecodeDigest != proposal.Candidate.BytecodeDigest {
		t.Fatalf("expected fresh executions of the same captured artifact on both sides: %+v", replay)
	}
}

func TestClosedVMEvidenceRejectsImportsAndUnsupportedWholePrograms(t *testing.T) {
	binary := buildSplashCLI(t)
	base := testClosedVMDir(t, closedVMFixture, "42\n", closedVMFixtureLimits, "")
	for _, test := range []struct {
		name, declarations, reason string
	}{
		{"unused builtin", "use std/inventory as stock\n", "source_imports_outside_closed_scope"},
		{"unlisted file", "use extra\n", "source_analysis_failed"},
		{"unused approval", "approve fn dormant(n: Int) -> Int { return n }\n", "external_vm_metadata_present"},
		{"unused tool", "tool fn dormant(n: Int) -> Int { return n }\n", "outside_vm_subset"},
		{"unused float", "fn dormant() { println(1.25) }\n", "outside_vm_subset"},
		{"unused callback", "fn dormant(cb: fn(Int) -> Int) -> Int { return cb(42) }\n", "outside_vm_subset"},
		{"source policy rejection", "redline fn dormant() {}\nagent fn invoke() { dormant() }\n", "source_not_verified"},
	} {
		t.Run(test.name, func(t *testing.T) {
			candidate := testClosedVMDir(t, "module verification_probe\n"+test.declarations+"fn main() { println(42) }\n",
				"42\n", closedVMFixtureLimits, "")
			writeSplashFile(t, candidate, "extra.splash", "module extra\nfn value() -> Int { return 42 }\n")
			if test.name == "unused builtin" {
				cmd := exec.Command(binary, "run", filepath.Join(candidate, "main.splash"), "--backend", "vm")
				if output, err := cmd.CombinedOutput(); err != nil || string(output) != "42\n" {
					t.Fatalf("ordinary VM should still admit the unused builtin: %v, %s", err, output)
				}
			}
			proposal, replay := testRunClosedVM(t, binary, base, candidate)
			if proposal.Decision != "fallback" || proposal.Candidate.Reason != test.reason ||
				replay.Base.Status != "passed" || replay.Candidate.Status != "not_run" || replay.ConfirmedUnaffected {
				t.Fatalf("unsupported whole program should stay in fallback: %+v %+v", proposal, replay)
			}
			if test.name == "source policy rejection" && proposal.Candidate.SourceVerification != "rejected" {
				t.Fatalf("expected the canonical source policy verdict: %+v", proposal.Candidate)
			}
		})
	}
}

func TestClosedVMEvidenceRequiresChangedSourcesAndReplaysFallbackObligations(t *testing.T) {
	binary := buildSplashCLI(t)
	base := testClosedVMDir(t, closedVMFixture, "42\n", closedVMFixtureLimits, "")
	for _, test := range []struct {
		name, source, oracle, limits, decision, replayStatus, replayReason string
		mandatory                                                          bool
	}{
		{"unused source edit", closedVMFixture + "fn dormant() {}\n", "42\n", closedVMFixtureLimits, "required", "passed", "", false},
		{"changed output", "module verification_probe\nfn main() { println(43) }\n", "42\n", closedVMFixtureLimits, "required", "failed", "literal_oracle_mismatch", false},
		{"changed oracle", closedVMFixture, "43\n", closedVMFixtureLimits, "fallback", "passed", "", false},
		{"missing oracle", closedVMFixture, "", closedVMFixtureLimits, "fallback", "passed", "", false},
		{"changed limits pass", closedVMFixture, "42\n", "{\"instructions\":100,\"frames\":4,\"aggregateSlots\":0,\"outputBytes\":32}", "fallback", "passed", "", false},
		{"output limit", closedVMFixture, "42\n", "{\"instructions\":100,\"frames\":4,\"aggregateSlots\":16,\"outputBytes\":1}", "fallback", "failed", "output_limit", false},
		{"instruction limit", closedVMFixture, "42\n", "{\"instructions\":1,\"frames\":4,\"aggregateSlots\":16,\"outputBytes\":32}", "fallback", "failed", "execution_failed", false},
		{"missing limits", closedVMFixture, "42\n", "", "fallback", "not_run", "limits_unavailable_or_unsupported", false},
		{"above profile cap", closedVMFixture, "42\n", "{\"instructions\":101,\"frames\":4,\"aggregateSlots\":16,\"outputBytes\":32}", "fallback", "not_run", "limits_unavailable_or_unsupported", false},
		{"different root owner", "module other\nfn main() { println(42) }\n", "42\n", closedVMFixtureLimits, "fallback", "not_run", "checked_entry_mismatch", false},
		{"missing source", "", "42\n", closedVMFixtureLimits, "fallback", "not_run", "source_unavailable", false},
		{"mandatory", closedVMFixture, "42\n", closedVMFixtureLimits, "required", "passed", "", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			candidate := testClosedVMDir(t, test.source, test.oracle, test.limits, "")
			var options []string
			if test.mandatory {
				options = append(options, "--mandatory")
			}
			proposal, replay := testRunClosedVM(t, binary, base, candidate, options...)
			if proposal.Decision != test.decision || !proposal.RequiresReplay || replay.Base.Status != "passed" ||
				replay.Candidate.Status != test.replayStatus || replay.Candidate.Reason != test.replayReason || replay.ConfirmedUnaffected {
				t.Fatalf("unexpected decision or replay: %+v %+v", proposal, replay)
			}
			if test.name == "changed oracle" && replay.Candidate.Output != "42\n" {
				t.Fatalf("changed oracle evidence must not replace the literal harness result: %+v", replay)
			}
		})
	}
}

func TestClosedVMEvidenceRefusesRedirectedInputs(t *testing.T) {
	binary := buildSplashCLI(t)
	base := testClosedVMDir(t, closedVMFixture, "42\n", closedVMFixtureLimits, "")
	candidate := testClosedVMDir(t, "", "42\n", closedVMFixtureLimits, "")
	if err := os.Symlink(filepath.Join(base, "main.splash"), filepath.Join(candidate, "main.splash")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	proposal, replay := testRunClosedVM(t, binary, base, candidate)
	if proposal.Decision != "fallback" || proposal.Candidate.Reason != "source_unavailable" ||
		replay.Candidate.Status != "not_run" || replay.Base.Status != "passed" {
		t.Fatalf("redirected source should stay unavailable: %+v %+v", proposal, replay)
	}
}

func TestClosedVMEvidenceReplaysPreparedBytecodeAfterSourceChangesOnDisk(t *testing.T) {
	dir := testClosedVMDir(t, closedVMFixture, "42\n", closedVMFixtureLimits, "")
	prepared := prepareClosedVM(dir)
	if prepared.evidence.Admission != "admitted" || prepared.evidence.BytecodeDigest == "" {
		t.Fatalf("preparation failed: %+v", prepared.evidence)
	}
	writeSplashFile(t, dir, "main.splash", "module verification_probe\nfn main() { println(43) }\n")
	result := prepared.replay()
	if result.Status != "passed" || result.Output != "42\n" || result.BytecodeDigest != prepared.evidence.BytecodeDigest {
		t.Fatalf("replay did not retain the exact prepared artifact: %+v", result)
	}
}

func TestClosedVMEvidenceFallsBackWhenIndependentExecutablePinDiffers(t *testing.T) {
	binary := buildSplashCLI(t)
	fixture := testClosedVMDir(t, closedVMFixture, "42\n", closedVMFixtureLimits, "")
	proposal, replay := testRunClosedVM(t, binary, fixture, fixture, "--expected-executable-digest", "sha256:"+strings.Repeat("0", 64))
	if proposal.Decision != "fallback" || len(proposal.Reasons) != 1 || proposal.Reasons[0] != "expected_executable_mismatch" ||
		!replay.MeasurementMatched || replay.ConfirmedUnaffected || replay.Candidate.Status != "passed" {
		t.Fatalf("a stable observed executable cannot replace the independent pin: %+v %+v", proposal, replay)
	}
}

func TestClosedVMEvidenceDetectsEditedProposalAndOutputWithinFixture(t *testing.T) {
	dir := testClosedVMDir(t, closedVMFixture, "42\n", closedVMFixtureLimits, "")
	if err := runClosedVMEvidenceCommand([]string{dir, dir, filepath.Join(dir, "new-evidence")}); err == nil ||
		!strings.Contains(err.Error(), "outside both fixture directories") {
		t.Fatalf("output should not be created within the selected fixture: %v", err)
	}
	output := t.TempDir()
	root, err := os.OpenRoot(output)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	frozen, err := writeClosedVMEvidence(root, "proposal.json", closedVMProposal{Decision: "unaffected"})
	if err != nil || !closedVMProposalMatches(root, frozen) {
		t.Fatalf("could not bind the published proposal: %v", err)
	}
	writeSplashFile(t, output, "proposal.json", strings.ReplaceAll(string(frozen), "unaffected", "restricted"))
	if closedVMProposalMatches(root, frozen) {
		t.Fatal("an edited published proposal must not confirm a replay")
	}
}

func TestClosedVMEvidenceRejectsFixtureDirectoryAliases(t *testing.T) {
	parent := t.TempDir()
	base := filepath.Join(parent, "FixtureBase")
	if err := os.Mkdir(base, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(parent, "fixturebase")
	info, err := os.Stat(base)
	if err != nil {
		t.Fatal(err)
	}
	aliased, err := os.Stat(alias)
	if err != nil || !os.SameFile(info, aliased) {
		t.Skip("fixture filesystem distinguishes case")
	}
	output := filepath.Join(alias, "new-evidence")
	err = runClosedVMEvidenceCommand([]string{base, t.TempDir(), output})
	if err == nil || !strings.Contains(err.Error(), "outside both fixture directories") {
		t.Fatalf("output should remain outside a differently spelled fixture: %v", err)
	}
	if _, err := os.Stat(output); !os.IsNotExist(err) {
		t.Fatalf("evidence directory should not exist: %v", err)
	}
}

func TestClosedVMEvidencePreservesSymlinkParentResolution(t *testing.T) {
	parent := t.TempDir()
	actual := filepath.Join(parent, "actual")
	lexical := filepath.Join(parent, "lexical")
	for _, dir := range []string{filepath.Join(actual, "nested"), filepath.Join(actual, "candidate"), filepath.Join(lexical, "candidate")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(lexical, "link")
	if err := os.Symlink(filepath.Join(actual, "nested"), link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	for dir, text := range map[string]string{
		filepath.Join(actual, "candidate"):  strings.Replace(closedVMFixture, "total(19, 23)", "total(20, 23)", 1),
		filepath.Join(lexical, "candidate"): closedVMFixture,
	} {
		writeSplashFile(t, dir, "main.splash", text)
		writeSplashFile(t, dir, "oracle.txt", "42\n")
		writeSplashFile(t, dir, "limits.json", closedVMFixtureLimits)
	}
	sep := string(filepath.Separator)
	candidate := link + sep + ".." + sep + "candidate"
	binary := buildSplashCLI(t)
	proposal, replay := testRunClosedVM(t, binary, filepath.Join(lexical, "candidate"), candidate)
	if proposal.Decision != "required" || replay.ConfirmedUnaffected || replay.Candidate.Output != "43\n" {
		t.Fatalf("expected the directory selected by the filesystem: %+v %+v", proposal, replay)
	}
	output := candidate + sep + "new-evidence"
	if err := runClosedVMEvidenceCommand([]string{filepath.Join(lexical, "candidate"), candidate, output}); err == nil ||
		!strings.Contains(err.Error(), "outside both fixture directories") {
		t.Fatalf("output should not be written into the actual candidate directory: %v", err)
	}
}

func TestClosedVMEvidenceLimitsRequireExactUniqueFields(t *testing.T) {
	if parsed := parseClosedVMLimits([]byte(closedVMFixtureLimits)); parsed == nil || *parsed != closedVMProfileLimits {
		t.Fatalf("valid limits were not read: %+v", parsed)
	}
	for _, value := range []string{
		strings.Replace(closedVMFixtureLimits, "\"instructions\":100", "\"instructions\":101,\"instructions\":100", 1),
		strings.Replace(closedVMFixtureLimits, "\"instructions\"", "\"Instructions\"", 1),
	} {
		if parsed := parseClosedVMLimits([]byte(value)); parsed != nil {
			t.Fatalf("ambiguous profile must be unavailable: %s -> %+v", value, parsed)
		}
	}
}

func TestClosedVMEvidenceDoesNotCreateAnAbsentFixtureByAlias(t *testing.T) {
	parent := t.TempDir()
	probe := filepath.Join(parent, "CaseProbe")
	if err := os.Mkdir(probe, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(parent, "caseprobe")); err != nil {
		t.Skip("fixture filesystem distinguishes case")
	}
	candidate := filepath.Join(parent, "MissingFixture")
	output := filepath.Join(parent, "missingfixture")
	err := runClosedVMEvidenceCommand([]string{testClosedVMDir(t, closedVMFixture, "42\n", closedVMFixtureLimits, ""), candidate, output})
	if err == nil || !strings.Contains(err.Error(), "outside both fixture directories") {
		t.Fatalf("output must not create the selected fixture: %v", err)
	}
	if _, err := os.Lstat(candidate); !os.IsNotExist(err) {
		t.Fatalf("the requested fixture should still be absent: %v", err)
	}
}
