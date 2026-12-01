package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/compiler"
	"gosplash.dev/splash/internal/vm"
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
		fixture := filepath.Join("..", "..", "testdata", "governed")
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
		for _, flags := range [][]string{nil, {"--max-output-bytes", "262144"}} {
			var stdout, stderr bytes.Buffer
			cmd := exec.Command(binary, append([]string{"run", artifact, "--backend", "vm"}, flags...)...)
			cmd.Env = []string{"PATH="}
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			if err := cmd.Run(); err == nil ||
				!strings.Contains(stderr.String(), "SPLASH_VM_OUTPUT_ERROR: portable VM output limit exceeded") {
				t.Fatalf("expected output-limit failure with %v, got %q, %v", flags, &stderr, err)
			}
			if got := stdout.Len(); got != (128*1024)/(line+1)*(line+1) {
				t.Fatalf("partial output with %v: got %d bytes", flags, got)
			}
		}
		if output, err := run("run", source, "--backend", "vm"); err != nil || len(output) != 150*(line+1) {
			t.Fatalf("source run with default output budget = %d bytes, %v", len(output), err)
		}
	})
}

func TestVMCLIOutputByteBudget(t *testing.T) {
	binary := buildSplashCLI(t)
	dir := t.TempDir()
	source := writeSplashFile(t, dir, "limits.splash", "module main\nfn print_first() { println(\"é\") }\nfn main() { print_first()\nprintln(\"😀\") }\n")
	artifact := filepath.Join(dir, "limits.spb")
	build := exec.Command(binary, "build", source, "--target", "vm", "-o", artifact)
	build.Env = []string{"PATH="}
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("portable build = %q, %v", output, err)
	}
	for _, input := range []struct {
		name, path, limitError string
	}{
		{"source", source, "SPLASH_VM_OUTPUT_LIMIT"},
		{"portable", artifact, "SPLASH_VM_OUTPUT_ERROR: portable VM output limit exceeded"},
	} {
		t.Run(input.name, func(t *testing.T) {
			for _, test := range []struct {
				name, budget, stdout, errorText string
			}{
				{"default", "", "é\n😀\n", ""},
				{"exact UTF-8 bytes", "8", "é\n😀\n", ""},
				{"one byte short", "7", "é\n", input.limitError},
				{"zero bytes", "0", "", input.limitError},
				{"negative bytes", "-1", "", "invalid value"},
				{"overflowing bytes", "18446744073709551616", "", "value out of range"},
			} {
				t.Run(test.name, func(t *testing.T) {
					args := []string{"run", input.path, "--backend", "vm"}
					if test.budget != "" {
						args = append(args, "--max-output-bytes", test.budget)
					}
					cmd := exec.Command(binary, args...)
					cmd.Env = []string{"PATH="}
					var stdout, stderr bytes.Buffer
					cmd.Stdout, cmd.Stderr = &stdout, &stderr
					err := cmd.Run()
					if stdout.String() != test.stdout || (err == nil) != (test.errorText == "") ||
						test.errorText == "" && stderr.Len() != 0 || !strings.Contains(stderr.String(), test.errorText) {
						t.Fatalf("stdout %q, stderr %q, error %v", &stdout, &stderr, err)
					}
				})
			}
		})
	}
}

func TestPortableVMRetainsSinkWriteErrors(t *testing.T) {
	dir := t.TempDir()
	source := writeSplashFile(t, dir, "output.splash", "module main\nfn main() { println(42) }\n")
	artifact := filepath.Join(dir, "output.spb")
	if err := buildVMArtifact(source, artifact); err != nil {
		t.Fatal(err)
	}
	var sink failingPortableSink
	err := runVMArtifact(artifact, &sink, vm.Limits{Instructions: 20, Frames: 1})
	var fault *vm.Error
	if !errors.As(err, &fault) || fault.Code != vm.OutputError ||
		fault.Detail != "fixture sink failure" || sink.Len() != 0 {
		t.Fatalf("portable sink received %q with error %v", sink.String(), err)
	}
}

type failingPortableSink struct {
	bytes.Buffer
}

func (*failingPortableSink) Write([]byte) (int, error) {
	return 0, errors.New("fixture sink failure")
}
