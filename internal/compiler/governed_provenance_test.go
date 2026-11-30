package compiler_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"gosplash.dev/splash/internal/compiler"
)

func TestGovernedVMProvenanceBindsExactOutputAndSelection(t *testing.T) {
	fixture := "../../examples/warehouse-governed"
	tool := compiler.AuthorityFunctionID{Path: "read.splash", Module: "governed_read", Name: "stock"}
	digest := sha256.Sum256([]byte("pinned verifier"))
	for _, test := range []struct {
		entry string
		tool  *compiler.AuthorityFunctionID
	}{
		{entry: "commit.splash"},
		{entry: "shortage.splash"},
		{entry: "read.splash", tool: &tool},
	} {
		t.Run(test.entry, func(t *testing.T) {
			capture := analyze(t, filepath.Join(fixture, test.entry))
			verified := verify(t, capture)
			artifact, evidence, err := verified.EmitGovernedVMWithProvenance(digest, test.tool)
			if err != nil {
				t.Fatal(err)
			}
			var expected []byte
			if test.tool == nil {
				expected, err = verified.EmitGovernedVM()
			} else {
				expected, err = verified.EmitGovernedVMTool(*test.tool)
			}
			if err != nil || !bytes.Equal(artifact.Bytes, expected) || artifact.Selection.Entry != test.entry ||
				!reflect.DeepEqual(artifact.Selection.Tool, test.tool) {
				t.Fatalf("artifact selection or bytes mismatch: %+v, %v", artifact.Selection, err)
			}
			if artifact.Kind != "splash-vm-governed-bytecode" || artifact.FormatVersion != 1 || artifact.Profile != 2 ||
				artifact.Size != len(expected) || artifact.Digest != fmt.Sprintf("sha256:%x", sha256.Sum256(expected)) {
				t.Fatalf("incorrect artifact identity fields: %+v", artifact)
			}
			if evidence.AnalysisIdentity != capture.Identity() || evidence.EffectCoverage != "complete" ||
				evidence.CompilerDigest != fmt.Sprintf("sha256:%x", digest) || evidence.RulesVersion != "1" ||
				evidence.Scope != "required-source-policies" {
				t.Fatalf("incorrect verification: %+v", evidence)
			}
			verificationID := independentGovernedID("splash-verification-v1:sha256:",
				evidence.AnalysisID, evidence.CompilerDigest, evidence.RulesVersion, evidence.Scope, evidence.EffectCoverage)
			fields := []string{verificationID, artifact.Kind, strconv.Itoa(int(artifact.FormatVersion)), strconv.Itoa(int(artifact.Profile)), artifact.Selection.Entry}
			if test.tool == nil {
				fields = append(fields, "main")
			} else {
				fields = append(fields, "tool", tool.Path, tool.Module, tool.Name)
			}
			fields = append(fields, strconv.Itoa(artifact.Size), artifact.Digest)
			if evidence.VerificationID != verificationID || artifact.ArtifactID != independentGovernedID("splash-governed-vm-artifact-v1:sha256:", fields...) {
				t.Fatalf("receipt identities disagree with independent manifest encoding: %s %s", evidence.VerificationID, artifact.ArtifactID)
			}
		})
	}
}

func TestGovernedVMProvenanceUsesImmutableCaptureAndVerifier(t *testing.T) {
	source := os.DirFS("../../examples/warehouse-governed")
	dirs := []string{filepath.Join(t.TempDir(), "warehouse"), filepath.Join(t.TempDir(), "warehouse")}
	for _, dir := range dirs {
		if err := os.CopyFS(dir, source); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dirs[0], "read.splash")
	tool := compiler.AuthorityFunctionID{Path: "read.splash", Module: "governed_read", Name: "stock"}
	digest := sha256.Sum256([]byte("pinned verifier"))
	captured := verify(t, analyze(t, path))
	want, wantEvidence, err := captured.EmitGovernedVMWithProvenance(digest, &tool)
	if err != nil {
		t.Fatal(err)
	}
	relocated, relocatedEvidence, err := verify(t, analyze(t, filepath.Join(dirs[1], "read.splash"))).EmitGovernedVMWithProvenance(digest, &tool)
	if err != nil || !reflect.DeepEqual(want, relocated) || wantEvidence != relocatedEvidence {
		t.Fatalf("relocation changed receipt: %v", err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(content, []byte("\n// Captured source identity changes without changing bytecode.\n")...), 0600); err != nil {
		t.Fatal(err)
	}
	changed, changedEvidence, err := verify(t, analyze(t, path)).EmitGovernedVMWithProvenance(digest, &tool)
	if err != nil || changed.Digest != want.Digest || changed.ArtifactID == want.ArtifactID || changedEvidence.AnalysisIdentity == wantEvidence.AnalysisIdentity {
		t.Fatalf("source-only change was not bound: %v", err)
	}
	repeat, repeatEvidence, err := captured.EmitGovernedVMWithProvenance(digest, &tool)
	if err != nil || !reflect.DeepEqual(want, repeat) || wantEvidence != repeatEvidence {
		t.Fatalf("edited files changed the original capture: %v", err)
	}
	repeat.Bytes[0] = 0
	repeat.Selection.Tool.Path = "renamed.splash"
	otherDigest := sha256.Sum256([]byte("another build"))
	other, otherEvidence, err := captured.EmitGovernedVMWithProvenance(otherDigest, &tool)
	if err != nil || !bytes.Equal(other.Bytes, want.Bytes) || other.ArtifactID == want.ArtifactID ||
		otherEvidence.AnalysisIdentity != wantEvidence.AnalysisIdentity || otherEvidence.VerificationID == wantEvidence.VerificationID {
		t.Fatalf("verifier-only change was not bound: %v", err)
	}
}

func TestGovernedVMProvenanceRequiresCompleteVerifiedInput(t *testing.T) {
	digest := sha256.Sum256([]byte("pinned verifier"))
	tool := compiler.AuthorityFunctionID{Path: "warehouse.splash", Module: "warehouse", Name: "stock"}
	for _, handle := range []*compiler.VerifiedProgram{nil, {}} {
		artifact, evidence, err := handle.EmitGovernedVMWithProvenance(digest, &tool)
		if !errors.Is(err, compiler.ErrUnverifiedProgram) || artifact.Bytes != nil || evidence != (compiler.VerificationProvenance{}) {
			t.Fatalf("unverified handle produced evidence: %v", err)
		}
	}
	src := warehouseToolSource + "\nfn apply(cb: fn() -> Int) -> Int { return cb() }\n"
	incomplete := verify(t, analyze(t, writeSource(t, t.TempDir(), "warehouse.splash", src)))
	artifact, evidence, err := incomplete.EmitGovernedVMWithProvenance(digest, &tool)
	if err == nil || !strings.Contains(err.Error(), "complete effect coverage") || artifact.Bytes != nil || evidence != (compiler.VerificationProvenance{}) {
		t.Fatalf("incomplete capture produced evidence: %v", err)
	}
	verified := verify(t, analyze(t, writeSource(t, t.TempDir(), "warehouse.splash", warehouseToolSource)))
	tool.Path = "wrong.splash"
	artifact, evidence, err = verified.EmitGovernedVMWithProvenance(digest, &tool)
	if err == nil || artifact.Bytes != nil || evidence != (compiler.VerificationProvenance{}) {
		t.Fatalf("missing tool produced evidence: %v", err)
	}
}

func independentGovernedID(prefix string, fields ...string) string {
	digest := sha256.New()
	for _, field := range append([]string{prefix}, fields...) {
		var length [binary.MaxVarintLen64]byte
		n := binary.PutUvarint(length[:], uint64(len(field)))
		digest.Write(length[:n])
		digest.Write([]byte(field))
	}
	return fmt.Sprintf("%s%x", prefix, digest.Sum(nil))
}

func TestGovernedVMProvenanceRequiresUTF8CaptureEntry(t *testing.T) {
	fixture := "../../examples/warehouse-governed"
	dir := filepath.Join(t.TempDir(), "warehouse")
	if err := os.CopyFS(dir, os.DirFS(fixture)); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(filepath.Join(dir, "commit.splash"))
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("pinned verifier"))
	for _, test := range []struct {
		label, name string
		valid       bool
	}{
		{"valid Unicode", "commit-倉庫.splash", true},
		{"invalid UTF-8", "commit-\xff.splash", false},
	} {
		t.Run(test.label, func(t *testing.T) {
			path := filepath.Join(dir, test.name)
			if err := os.WriteFile(path, content, 0600); err != nil {
				if !test.valid {
					t.Skipf("filesystem does not accept the non-UTF-8 filename: %v", err)
				}
				t.Fatal(err)
			}
			verified := verify(t, analyze(t, path))
			artifact, evidence, err := verified.EmitGovernedVMWithProvenance(digest, nil)
			if test.valid {
				if err != nil || artifact.Selection.Entry != test.name {
					t.Fatalf("Unicode entry was not preserved: %+v, %v", artifact.Selection, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "entry is not valid UTF-8") ||
				artifact.Bytes != nil || evidence != (compiler.VerificationProvenance{}) {
				t.Fatalf("non-UTF-8 entry produced evidence: %v", err)
			}
		})
	}
}
