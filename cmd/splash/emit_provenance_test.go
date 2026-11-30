package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestExecutableGoProvenanceUsesNativeBuildSource(t *testing.T) {
	binary := buildSplashCLI(t)
	dir := t.TempDir()
	path := writeSplashFile(t, dir, "main.splash", `module warehouse
use stock
fn main() { println("captured", stock.total()) }
`)
	writeSplashFile(t, dir, "stock.splash", "module stock\nfn total() -> Int { return 7 }\n")

	type emission struct {
		SchemaVersion int
		Artifact      struct{ Kind, Source, Digest, ArtifactID string }
		Verification  struct{ VerificationID string }
	}
	read := func(args ...string) (emission, []byte) {
		t.Helper()
		raw, err := exec.Command(binary, append([]string{"emit"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("emit %v: %v, %s", args, err, raw)
		}
		assertProvenanceKeys(t, raw)
		var report emission
		if err := json.Unmarshal(raw, &report); err != nil || report.SchemaVersion != 1 {
			t.Fatalf("invalid emission report: %v: %s", err, raw)
		}
		return report, raw
	}
	packaged, _ := read(path, "--json")
	executable, raw := read(path, "--json", "--executable")
	_, reordered := read("--executable", "--json", path)
	if !bytes.Equal(raw, reordered) || packaged.Verification != executable.Verification {
		t.Fatalf("executable evidence changed for the same capture or flag order: %s", raw)
	}
	if packaged.Artifact.Kind != "go-source" || !strings.HasPrefix(packaged.Artifact.Source, "package warehouse\n") ||
		executable.Artifact.Kind != "go-executable-source" || !strings.HasPrefix(executable.Artifact.Source, "package main\n") ||
		executable.Artifact.ArtifactID == packaged.Artifact.ArtifactID {
		t.Fatalf("incorrect emission modes: %s", raw)
	}
	assertManifestID(t, "splash-artifact-v1:sha256:", executable.Artifact.ArtifactID,
		executable.Verification.VerificationID, "go-executable-source", executable.Artifact.Digest)
	realGo, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	tools := t.TempDir()
	recorderPath := filepath.Join(tools, "record.go")
	recorder := `package main

import (
    "log"
    "os"
    "os/exec"
)

func main() {
    source, err := os.ReadFile("main.go")
    if err != nil {
        log.Fatal(err)
    }
    if err := os.WriteFile(os.Getenv("SPLASH_TEST_CAPTURE"), source, 0600); err != nil {
        log.Fatal(err)
    }
    build := exec.Command(os.Getenv("SPLASH_TEST_REAL_GO"), os.Args[1:]...)
    build.Stdout, build.Stderr = os.Stdout, os.Stderr
    if err := build.Run(); err != nil {
        log.Fatal(err)
    }
}
`
	if err := os.WriteFile(recorderPath, []byte(recorder), 0600); err != nil {
		t.Fatal(err)
	}
	recorderExe := filepath.Join(tools, "go")
	native := filepath.Join(dir, "warehouse")
	if runtime.GOOS == "windows" {
		recorderExe += ".exe"
		native += ".exe"
	}
	if output, err := exec.Command(realGo, "build", "-o", recorderExe, recorderPath).CombinedOutput(); err != nil {
		t.Fatalf("build source recorder: %v: %s", err, output)
	}
	capture := filepath.Join(dir, "captured.go")
	build := exec.Command(binary, "build", path, "-o", native)
	build.Env = append(os.Environ(), "PATH="+tools+string(os.PathListSeparator)+os.Getenv("PATH"),
		"SPLASH_TEST_CAPTURE="+capture, "SPLASH_TEST_REAL_GO="+realGo)
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("native build: %v: %s", err, output)
	}
	captured, err := os.ReadFile(capture)
	if err != nil || string(captured) != executable.Artifact.Source ||
		executable.Artifact.Digest != fmt.Sprintf("sha256:%x", sha256.Sum256(captured)) {
		t.Fatalf("evidence does not identify the exact native build input: %v: %s", err, raw)
	}
	if output, err := exec.Command(native).CombinedOutput(); err != nil || string(output) != "captured 7\n" {
		t.Fatalf("unexpected native output: %q (%v)", output, err)
	}
}

func TestEmitJSONBindsVerifiedCaptureAndExactArtifactBytes(t *testing.T) {
	executablePath := buildSplashCLI(t)
	dir := t.TempDir()
	path := writeSplashFile(t, dir, "main.splash", `module app
fn main() { println("captured") }
`)
	read := func() (map[string]string, string) {
		t.Helper()
		raw, err := exec.Command(executablePath, "emit", path, "--json").Output()
		if err != nil {
			t.Fatal(err)
		}
		var report struct {
			SchemaVersion int
			Artifact      struct {
				Kind, Source, Digest, ArtifactID string
			}
			Verification struct {
				SourceID, AnalysisID, VerificationID, CompilerDigest, RulesVersion, Scope, EffectCoverage string
			}
		}
		if err := json.Unmarshal(raw, &report); err != nil || report.SchemaVersion != 1 {
			t.Fatalf("invalid emission report: %s (%v)", raw, err)
		}
		assertProvenanceKeys(t, raw)
		executable, err := os.ReadFile(executablePath)
		if err != nil {
			t.Fatal(err)
		}
		plainSource, err := exec.Command(executablePath, "emit", path).Output()
		if err != nil {
			t.Fatal(err)
		}
		artifact, verification := report.Artifact, report.Verification
		if artifact.Kind != "go-source" || artifact.Source != string(plainSource) ||
			artifact.Digest != fmt.Sprintf("sha256:%x", sha256.Sum256(plainSource)) ||
			verification.CompilerDigest != fmt.Sprintf("sha256:%x", sha256.Sum256(executable)) ||
			verification.Scope != "required-source-policies" || verification.RulesVersion != "1" ||
			verification.EffectCoverage != "complete" ||
			verification.SourceID == "" || verification.AnalysisID == "" ||
			verification.VerificationID == "" || artifact.ArtifactID == "" {
			t.Fatalf("wrong artifact provenance: %s", raw)
		}
		assertManifestID(t, "splash-verification-v1:sha256:", verification.VerificationID,
			verification.AnalysisID, verification.CompilerDigest, verification.RulesVersion, verification.Scope, verification.EffectCoverage)
		assertManifestID(t, "splash-artifact-v1:sha256:", artifact.ArtifactID,
			verification.VerificationID, artifact.Kind, artifact.Digest)
		return map[string]string{
			"source": verification.SourceID, "analysis": verification.AnalysisID,
			"verification": verification.VerificationID, "artifact": artifact.ArtifactID,
		}, string(raw)
	}
	before, raw := read()
	if _, again := read(); again != raw {
		t.Fatal("JSON evidence differs for an identical compiler and capture")
	}
	writeSplashFile(t, dir, "main.splash", "module app\nfn main() { println(\"edited\") }\n")
	after, _ := read()
	for kind, id := range before {
		if after[kind] == id {
			t.Errorf("%s identity did not change with the captured source", kind)
		}
	}
}

func assertManifestID(t *testing.T, prefix, got string, fields ...string) {
	t.Helper()
	hash := sha256.New()
	var length [binary.MaxVarintLen64]byte
	for _, field := range append([]string{prefix}, fields...) {
		n := binary.PutUvarint(length[:], uint64(len(field)))
		hash.Write(length[:n])
		io.WriteString(hash, field)
	}
	if expected := fmt.Sprintf("%s%x", prefix, hash.Sum(nil)); got != expected {
		t.Fatalf("identity %q, want %q", got, expected)
	}
}

func TestEmitJSONRejectsBeforeReportingArtifact(t *testing.T) {
	binary := buildSplashCLI(t)
	dir := t.TempDir()
	for _, tc := range []struct{ source, diagnostic string }{
		{"@containment(agent: \"invalid\")\nmodule app\nfn main() {}", "unknown @containment agent policy"},
		{"module app\nagent fn report(cb: fn() -> Int) -> Int { return cb() }", "unresolved"},
		{"module app\nredline fn denied() {}\nagent fn report() { denied() }", "redline"},
	} {
		path := writeSplashFile(t, dir, "main.splash", tc.source)
		for _, mode := range [][]string{{"--json"}, {"--json", "--executable"}} {
			stdout, err := exec.Command(binary, append([]string{"emit", path}, mode...)...).Output()
			exit, ok := err.(*exec.ExitError)
			if !ok || exit.ExitCode() != 1 || len(stdout) != 0 || !strings.Contains(string(exit.Stderr), tc.diagnostic) {
				t.Fatalf("%v: want diagnostic %q and no artifact, got %q (%v)", mode, tc.diagnostic, stdout, err)
			}
		}
	}
}

func TestEmitJSONArguments(t *testing.T) {
	binary := buildSplashCLI(t)
	path := writeSplashFile(t, t.TempDir(), "main.splash", "module app\nfn main() {}")
	trailing, err := exec.Command(binary, "emit", path, "--json").Output()
	if err != nil {
		t.Fatal(err)
	}
	leading, err := exec.Command(binary, "emit", "--json", path).Output()
	if err != nil || string(leading) != string(trailing) {
		t.Errorf("leading --json must select the same artifact report: %q (%v)", leading, err)
	}
	for _, flags := range [][]string{{"--json", "--json"}, {"--json", "extra"}, {"--bogus", "--json"},
		{"--json", "--executable", "--executable"}, {"--json", "--executable", "--bogus"}} {
		args := append([]string{"emit", path}, flags...)
		output, err := exec.Command(binary, args...).Output()
		exit, ok := err.(*exec.ExitError)
		if !ok || exit.ExitCode() != 1 || len(output) != 0 || !strings.Contains(string(exit.Stderr), "unexpected emit") {
			t.Errorf("malformed emit request %v produced %q (%v)", flags, output, err)
		}
	}
	output, err := exec.Command(binary, "emit", path, "--executable").Output()
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 || len(output) != 0 ||
		!strings.Contains(string(exit.Stderr), "requires --json") {
		t.Fatalf("executable emission requires a JSON report: %q (%v)", output, err)
	}
	dashPath := writeSplashFile(t, t.TempDir(), "--executable", "module app\nfn main() {}")
	endOptions := exec.Command(binary, "emit", "--json", "--", filepath.Base(dashPath))
	endOptions.Dir = filepath.Dir(dashPath)
	if output, err := endOptions.CombinedOutput(); err != nil || !bytes.Contains(output, []byte(`"kind":"go-source"`)) {
		t.Fatalf("end-of-options file operand treated as a mode: %q (%v)", output, err)
	}
}

func assertProvenanceKeys(t *testing.T, raw []byte) {
	t.Helper()
	keys := func(raw []byte, want ...string) map[string]json.RawMessage {
		t.Helper()
		var object map[string]json.RawMessage
		if err := json.Unmarshal(raw, &object); err != nil {
			t.Fatal(err)
		}
		if got := slices.Sorted(maps.Keys(object)); !slices.Equal(got, want) {
			t.Fatalf("unexpected v1 keys: %v, want %v", got, want)
		}
		return object
	}
	report := keys(raw, "artifact", "schemaVersion", "verification")
	keys(report["artifact"], "artifactId", "digest", "kind", "source")
	keys(report["verification"], "analysisId", "compilerDigest", "effectCoverage", "rulesVersion", "scope", "sourceId", "verificationId")
}
