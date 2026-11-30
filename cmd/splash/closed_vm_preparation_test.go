package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func testClosedVMExecutablePin(t *testing.T, binary string) string {
	t.Helper()
	data, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("sha256:%x", sha256.Sum256(data))
}

func testClosedVMReport(t *testing.T, output, name string) map[string]json.RawMessage {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(output, name))
	if err != nil {
		t.Fatal(err)
	}
	var report map[string]json.RawMessage
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	return report
}

func testClosedVMPreparationOnly(t *testing.T, directory string) map[string]json.RawMessage {
	t.Helper()
	files, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].Name() != "preparation.json" || files[0].IsDir() {
		t.Fatalf("expected only preparation.json, got %v", files)
	}
	return testClosedVMReport(t, directory, "preparation.json")
}

func TestClosedVMPreparationMatchesShadowSnapshots(t *testing.T) {
	binary := buildSplashCLI(t)
	pin := testClosedVMExecutablePin(t, binary)
	base := testClosedVMDir(t, closedVMFixture, "42\n", closedVMFixtureLimits, "outside base")
	faultingSource := "module verification_probe\nfn main() { println(4 / 0) }\n"
	for _, test := range []struct {
		name, source, replayStatus string
		mandatory                  bool
	}{
		{"literal pass", closedVMFixture, "passed", false},
		{"admitted runtime fault", faultingSource, "failed", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			candidate := testClosedVMDir(t, test.source, "42\n", closedVMFixtureLimits, "outside candidate")
			options := []string{"--expected-executable-digest", pin}
			if test.mandatory {
				options = append(options, "--mandatory")
			}
			shadow := testClosedVMReportOutput(t, binary, base, candidate, options...)
			proposal := testClosedVMReport(t, shadow, "proposal.json")
			prepareOptions := append(slices.Clone(options), "--prepare-only")
			prepareDir := testClosedVMReportOutput(t, binary, base, candidate, prepareOptions...)
			preparation := testClosedVMPreparationOnly(t, prepareDir)
			shared := []string{"schemaVersion", "caseId", "requiresReplay", "mandatory", "oracleDigest",
				"expectedExecutableDigest", "measurement", "base", "candidate"}
			if len(preparation) != len(shared)+3 {
				t.Fatalf("unexpected preparation fields: %v", preparation)
			}
			for _, field := range shared {
				if value := preparation[field]; len(value) == 0 || !bytes.Equal(value, proposal[field]) {
					t.Fatalf("preparation %s = %s, shadow %s = %s", field, value, field, proposal[field])
				}
			}
			for field, want := range map[string]string{
				"schemaVersion": "1", "caseId": `"closed-vm.literal-total"`, "requiresReplay": "true",
				"mode": `"prepare_only"`, "status": `"prepared"`, "reasons": "[]",
				"expectedExecutableDigest": fmt.Sprintf("%q", pin),
			} {
				if got := string(preparation[field]); got != want {
					t.Fatalf("preparation %s = %s, want %s", field, got, want)
				}
			}
			var snapshot testClosedVMSnapshot
			if err := json.Unmarshal(preparation["candidate"], &snapshot); err != nil {
				t.Fatal(err)
			}
			if snapshot.Admission != "admitted" || snapshot.BytecodeDigest == "" {
				t.Fatalf("candidate preparation = %+v", snapshot)
			}
			var replay testClosedVMExecution
			if err := json.Unmarshal(testClosedVMReport(t, shadow, "replay.json")["candidate"], &replay); err != nil {
				t.Fatal(err)
			}
			if replay.Status != test.replayStatus || (replay.Status == "failed" && replay.Reason != "execution_failed") {
				t.Fatalf("default shadow replay = %+v, want %s", replay, test.replayStatus)
			}

			again := testClosedVMReportOutput(t, binary, base, candidate, prepareOptions...)
			first, err := os.ReadFile(filepath.Join(prepareDir, "preparation.json"))
			if err != nil {
				t.Fatal(err)
			}
			second, err := os.ReadFile(filepath.Join(again, "preparation.json"))
			if err != nil || !bytes.Equal(first, second) {
				t.Fatalf("same inputs produced nondeterministic preparation: %v", err)
			}
		})
	}
}

func TestClosedVMPreparationRecordsFallback(t *testing.T) {
	binary := buildSplashCLI(t)
	pin := testClosedVMExecutablePin(t, binary)
	base := testClosedVMDir(t, closedVMFixture, "42\n", closedVMFixtureLimits, "")
	for _, test := range []struct {
		name, source, oracle, limits, pin, admission, sideReason, reason string
	}{
		{"missing source", "", "42\n", closedVMFixtureLimits, pin,
			"unavailable", "source_unavailable", "candidate:source_unavailable"},
		{"unsupported limit", closedVMFixture, "42\n", strings.Replace(closedVMFixtureLimits, "100", "101", 1), pin,
			"unavailable", "limits_unavailable_or_unsupported", "candidate:limits_unavailable_or_unsupported"},
		{"out-of-profile limit", closedVMFixture, "42\n", strings.Replace(closedVMFixtureLimits, "100", "0", 1), pin,
			"admitted", "", "candidate:limits_outside_closed_profile"},
		{"changed oracle", closedVMFixture, "43\n", closedVMFixtureLimits, pin,
			"admitted", "", "candidate:oracle_outside_closed_profile"},
		{"closed-scope import", "module verification_probe\nuse std/inventory as stock\nfn main() { println(42) }\n",
			"42\n", closedVMFixtureLimits, pin, "unavailable", "source_imports_outside_closed_scope", "candidate:source_imports_outside_closed_scope"},
		{"mismatched worker", closedVMFixture, "42\n", closedVMFixtureLimits, "sha256:" + strings.Repeat("0", 64),
			"admitted", "", "expected_executable_mismatch"},
	} {
		t.Run(test.name, func(t *testing.T) {
			candidate := testClosedVMDir(t, test.source, test.oracle, test.limits, "")
			output := testClosedVMReportOutput(t, binary, base, candidate, "--prepare-only", "--expected-executable-digest", test.pin)
			preparation := testClosedVMPreparationOnly(t, output)
			var snapshot testClosedVMSnapshot
			var reasons []string
			if err := json.Unmarshal(preparation["candidate"], &snapshot); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(preparation["reasons"], &reasons); err != nil {
				t.Fatal(err)
			}
			if string(preparation["status"]) != `"fallback"` || string(preparation["requiresReplay"]) != "true" ||
				snapshot.Admission != test.admission || snapshot.Reason != test.sideReason || !slices.Contains(reasons, test.reason) {
				t.Fatalf("expected %s, got %s and %+v", test.reason, preparation["reasons"], snapshot)
			}
		})
	}
}

func TestClosedVMPreparationRequiresPinAndSafeOutput(t *testing.T) {
	fixture := testClosedVMDir(t, closedVMFixture, "42\n", closedVMFixtureLimits, "")
	pin := "sha256:" + strings.Repeat("0", 64)
	for _, test := range []struct {
		name   string
		output string
		pin    []string
		want   string
	}{
		{"missing pin", filepath.Join(t.TempDir(), "evidence"), nil, "--prepare-only requires --expected-executable-digest"},
		{"malformed pin", filepath.Join(t.TempDir(), "evidence"), []string{"--expected-executable-digest", "bad"}, "64 lowercase hex digits"},
		{"fixture overlap", filepath.Join(fixture, "evidence"), []string{"--expected-executable-digest", pin}, "outside both fixture directories"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := runClosedVMEvidenceCommand(append([]string{fixture, fixture, test.output, "--prepare-only"}, test.pin...))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("preparation error = %v, want %q", err, test.want)
			}
			if _, err := os.Lstat(test.output); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("preparation directory created after rejection: %v", err)
			}
		})
	}

	existing := t.TempDir()
	writeSplashFile(t, existing, "preparation.json", "retained")
	err := runClosedVMEvidenceCommand([]string{fixture, fixture, existing, "--prepare-only", "--expected-executable-digest", pin})
	if err == nil || !strings.Contains(err.Error(), "create evidence directory") {
		t.Fatalf("preparation must refuse an existing evidence directory: %v", err)
	}
	if retained, err := os.ReadFile(filepath.Join(existing, "preparation.json")); err != nil || string(retained) != "retained" {
		t.Fatalf("existing preparation evidence changed: %q, %v", retained, err)
	}
}
