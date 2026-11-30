package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/compiler"
)

func TestPortableVMCLI(t *testing.T) {
	binary := buildSplashCLI(t)
	dir := t.TempDir()
	run := func(args ...string) ([]byte, error) {
		cmd := exec.Command(binary, args...)
		cmd.Dir = dir
		cmd.Env = []string{"PATH="}
		return cmd.CombinedOutput()
	}
	t.Run("standalone artifact", func(t *testing.T) {
		source := writeSplashFile(t, dir, "simple.splash", "module main\nfn main() { println(42) }\n")
		artifact := filepath.Join(dir, "simple.spb")
		if output, err := run("build", source, "--target", "vm", "-o", artifact); err != nil || len(output) != 0 {
			t.Fatalf("portable build = %q, %v", output, err)
		}
		raw, err := os.ReadFile(artifact)
		if err != nil || !bytes.HasPrefix(raw, []byte("SPBC")) {
			t.Fatalf("portable artifact: %v", err)
		}
		if err := os.Remove(source); err != nil {
			t.Fatal(err)
		}
		if output, err := run("run", artifact, "--backend", "vm"); err != nil || string(output) != "42\n" {
			t.Fatalf("portable run = %q, %v", output, err)
		}
		if output, err := run("run", artifact, "--backend", "vm", "--max-frames", "0"); err == nil ||
			!bytes.Contains(output, []byte("SPLASH_VM_FRAME_LIMIT")) {
			t.Fatalf("portable run with zero frames = %q, %v", output, err)
		}
		bad := writeSplashFile(t, dir, "bad.spb", string(append(raw, 0)))
		large := writeSplashFile(t, dir, "large.spb", "")
		if err := os.Truncate(large, bytecode.MaxClosedApplicationBytes+1); err != nil {
			t.Fatal(err)
		}
		folder := filepath.Join(dir, "folder.spb")
		if err := os.Mkdir(folder, 0700); err != nil {
			t.Fatal(err)
		}
		for _, rejected := range []string{bad, large, folder} {
			cmd := exec.Command(binary, "run", rejected, "--backend", "vm")
			cmd.Env = []string{"PATH="}
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			if err := cmd.Run(); err == nil || stdout.Len() != 0 || !strings.Contains(stderr.String(), "SPLASH_VM_INVALID_BYTECODE") {
				t.Fatalf("rejected %s gave stdout %q, stderr %q, error %v", rejected, &stdout, &stderr, err)
			}
		}
	})
	t.Run("verification before publication", func(t *testing.T) {
		source := writeSplashFile(t, dir, "unverified.splash",
			"module main\nredline fn dormant() {}\nagent fn invoke() { dormant() }\nfn main() { println(42) }\n")
		artifact := writeSplashFile(t, dir, "existing.spb", "original")
		output, err := run("build", source, "--target", "vm", "-o", artifact)
		if err == nil || !strings.Contains(string(output), "redline") {
			t.Fatalf("expected source verification rejection, got %q, %v", output, err)
		}
		raw, err := os.ReadFile(artifact)
		if err != nil || string(raw) != "original" {
			t.Fatalf("failed build replaced existing artifact: %q, %v", raw, err)
		}
	})
	t.Run("closed loader rejects governed profiles", func(t *testing.T) {
		fixture := filepath.Join("..", "..", "examples", "warehouse-governed")
		for _, entry := range []string{"read.splash", "commit.splash", "shortage.splash"} {
			program, err := analyzeProgram(filepath.Join(fixture, entry))
			if err != nil {
				t.Fatal(err)
			}
			verified, err := verifyProgram(program)
			if err != nil {
				t.Fatal(err)
			}
			var raw []byte
			if entry == "read.splash" {
				raw, err = verified.EmitGovernedVMTool(compiler.AuthorityFunctionID{Path: entry, Module: "governed_read", Name: "stock"})
			} else {
				raw, err = verified.EmitGovernedVM()
			}
			if err != nil {
				t.Fatal(err)
			}
			path := writeSplashFile(t, dir, entry+".spb", string(raw))
			cmd := exec.Command(binary, "run", path, "--backend", "vm")
			cmd.Env = []string{"PATH="}
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			if err := cmd.Run(); err == nil || stdout.Len() != 0 ||
				!strings.Contains(stderr.String(), "SPLASH_VM_INVALID_BYTECODE: unsupported closed bytecode profile") {
				t.Fatalf("raw load of %s gave stdout %q, stderr %q, error %v", entry, &stdout, &stderr, err)
			}
		}
	})
	t.Run("bounded output", func(t *testing.T) {
		const line = 1050
		body := strings.Repeat("println(\""+strings.Repeat("x", line)+"\")\n", 150)
		source := writeSplashFile(t, dir, "many.splash", "module main\nfn main() {\n"+body+"}\n")
		artifact := filepath.Join(dir, "many.spb")
		if output, err := run("build", source, "--target", "vm"); err != nil {
			t.Fatalf("build with default portable filename: %q, %v", output, err)
		}
		var stdout, stderr bytes.Buffer
		cmd := exec.Command(binary, "run", artifact, "--backend", "vm")
		cmd.Env = []string{"PATH="}
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err == nil ||
			!strings.Contains(stderr.String(), "SPLASH_VM_OUTPUT_ERROR: portable VM output limit exceeded") {
			t.Fatalf("expected output-limit failure, got %q, %v", &stderr, err)
		}
		if got := stdout.Len(); got != (128*1024)/(line+1)*(line+1) {
			t.Fatalf("partial output: got %d bytes", got)
		}
	})
}
