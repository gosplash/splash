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

	"gosplash.dev/splash/internal/compiler"
)

func TestEmitGovernedVMJSON(t *testing.T) {
	binary := buildSplashCLI(t)
	compilerBytes, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	fixtures := filepath.Join("..", "..", "examples", "warehouse-governed")
	tool := compiler.AuthorityFunctionID{Path: "read.splash", Module: "governed_read", Name: "stock"}
	for _, test := range []struct {
		entry string
		tool  string
	}{
		{entry: "commit.splash"},
		{entry: "read.splash", tool: "read.splash:governed_read:stock"},
	} {
		t.Run(test.entry, func(t *testing.T) {
			args := []string{"emit-governed-vm", filepath.Join(fixtures, test.entry)}
			if test.tool != "" {
				args = append(args, "--tool", test.tool)
			}
			output, err := exec.Command(binary, args...).Output()
			if err != nil {
				t.Fatalf("governed emission: %v", err)
			}
			var report struct {
				SchemaVersion int
				Verification  compiler.VerificationProvenance
				Artifact      compiler.GovernedVMArtifact
			}
			if err := json.Unmarshal(output, &report); err != nil || report.SchemaVersion != 1 {
				t.Fatalf("governed emission report: %v", err)
			}
			artifact := report.Artifact
			if len(artifact.Bytes) < 12 || !bytes.Equal(artifact.Bytes[:8], []byte{'S', 'P', 'B', 'C', 1, 0, 2, 0}) ||
				artifact.Selection.Entry != test.entry || artifact.Size != len(artifact.Bytes) ||
				artifact.Digest != fmt.Sprintf("sha256:%x", sha256.Sum256(artifact.Bytes)) ||
				report.Verification.CompilerDigest != fmt.Sprintf("sha256:%x", sha256.Sum256(compilerBytes)) {
				t.Fatalf("governed emission did not report the actual bytes or compiler")
			}
			if test.tool == "" && artifact.Selection.Tool != nil ||
				test.tool != "" && (artifact.Selection.Tool == nil || *artifact.Selection.Tool != tool) {
				t.Fatalf("unexpected tool selection: %+v", artifact.Selection.Tool)
			}
		})
	}
	for _, args := range [][]string{
		{"emit-governed-vm", filepath.Join(fixtures, "read.splash"), "--tool", "read.splash:governed_read"},
		{"emit-governed-vm", filepath.Join(fixtures, "read.splash"), "--tool", "read.splash:governed_read:other"},
		{"emit-governed-vm", filepath.Join(fixtures, "read.splash"), "--tool", "read.splash:governed_read:stock", "--tool", "read.splash:governed_read:stock"},
	} {
		output, err := exec.Command(binary, args...).Output()
		if err == nil || len(output) != 0 {
			t.Fatalf("invalid selection returned a report: %v, %s", err, output)
		}
	}
}

func TestEmitGovernedBatchToolJSON(t *testing.T) {
	const selector = "commit_order.splash:governed_order:commit_order"
	path := filepath.Join("..", "..", "examples", "warehouse-governed", "commit_order.splash")
	var output bytes.Buffer
	if err := runGovernedEmit(path, []string{"--batch-tool", selector}, &output); err != nil {
		t.Fatal(err)
	}
	var report struct {
		SchemaVersion int
		Verification  compiler.VerificationProvenance
		Artifact      compiler.GovernedVMArtifact
	}
	if err := json.Unmarshal(output.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	artifact := report.Artifact
	if report.SchemaVersion != 1 || artifact.FormatVersion != 1 || artifact.Profile != 3 ||
		artifact.Selection.Entry != "commit_order.splash" || artifact.Selection.Tool == nil ||
		*artifact.Selection.Tool != (compiler.AuthorityFunctionID{Path: "commit_order.splash", Module: "governed_order", Name: "commit_order"}) ||
		len(artifact.Bytes) < 12 || !bytes.Equal(artifact.Bytes[:8], []byte{'S', 'P', 'B', 'C', 1, 0, 3, 0}) ||
		artifact.Size != len(artifact.Bytes) || artifact.Digest != fmt.Sprintf("sha256:%x", sha256.Sum256(artifact.Bytes)) {
		t.Fatalf("invalid governed batch tool report: %+v", artifact.Selection)
	}
}
