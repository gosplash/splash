package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func buildSplashCLI(t testing.TB) string {
	t.Helper()
	name := "splash"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	binary := filepath.Join(t.TempDir(), name)
	if output, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build Splash CLI: %v\n%s", err, output)
	}
	return binary
}

func TestRunVMCli(t *testing.T) {
	binary := buildSplashCLI(t)
	workspace := t.TempDir()
	emptyPath := t.TempDir()
	t.Run("help", func(t *testing.T) {
		output, err := exec.Command(binary, "run", "--help").CombinedOutput()
		if err != nil || !strings.Contains(string(output), "--backend vm") ||
			!strings.Contains(string(output), "1000000") || !strings.Contains(string(output), "256") ||
			!strings.Contains(string(output), "--max-aggregate-slots") || !strings.Contains(string(output), "--max-output-bytes") {
			t.Fatalf("run help = %q, %v", output, err)
		}
	})
	const hello = `println("hello")`
	const list = `println([42][0])`
	const emptyList = "let empty: List<Int> = []\nprintln(42)"
	analyticError := `let value: Int = "no"`
	for _, test := range []struct {
		name, body        string
		options           []string
		stdout, wantError string
	}{
		{name: "without Go", body: hello, stdout: "hello\n"},
		{name: "required backend", body: hello, options: []string{}, wantError: "--backend vm"},
		{name: "unknown backend", body: hello, options: []string{"--backend", "go"}, wantError: "unsupported backend"},
		{name: "extra argument", body: hello, options: []string{"--backend", "vm", "extra"}, wantError: "unexpected argument"},
		{name: "negative limit", body: hello, options: []string{"--backend", "vm", "--max-frames", "-1"}, wantError: "--max-frames"},
		{name: "source analysis", body: analyticError, wantError: "source analysis:"},
		{name: "admission", body: "println(1.5)", wantError: "SPLASH_VM_UNSUPPORTED_SOURCE"},
		{name: "IR validation", body: "println(1 + true)", wantError: "SPLASH_VM_INVALID_IR"},
		{name: "runtime", body: "println(4 / 0)", wantError: "SPLASH_RUNTIME_DIVISION_BY_ZERO"},
		{name: "instruction limit", body: hello, options: []string{"--backend", "vm", "--max-instructions", "0"}, wantError: "SPLASH_VM_INSTRUCTION_LIMIT"},
		{name: "frame limit", body: hello, options: []string{"--backend", "vm", "--max-frames", "0"}, wantError: "SPLASH_VM_FRAME_LIMIT"},
		{name: "default aggregate limit", body: list, stdout: "42\n"},
		{name: "exact aggregate limit", body: list, options: []string{"--backend", "vm", "--max-aggregate-slots", "2"}, stdout: "42\n"},
		{name: "aggregate slot limit", body: list, options: []string{"--backend", "vm", "--max-aggregate-slots", "1"}, wantError: "SPLASH_VM_AGGREGATE_SLOT_LIMIT"},
		{name: "empty list needs one slot", body: emptyList, options: []string{"--backend", "vm", "--max-aggregate-slots", "1"}, stdout: "42\n"},
		{name: "zero slots reject empty list", body: emptyList, options: []string{"--backend", "vm", "--max-aggregate-slots", "0"}, wantError: "SPLASH_VM_AGGREGATE_SLOT_LIMIT"},
		{name: "zero slots allow scalars", body: hello, options: []string{"--backend", "vm", "--max-aggregate-slots", "0"}, stdout: "hello\n"},
		{name: "negative aggregate limit", body: hello, options: []string{"--backend", "vm", "--max-aggregate-slots", "-1"}, wantError: "invalid value \"-1\" for flag -max-aggregate-slots"},
		{name: "overflowing aggregate limit", body: hello, options: []string{"--backend", "vm", "--max-aggregate-slots", "18446744073709551616"}, wantError: "value out of range"},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := writeSplashFile(t, workspace, "main.splash", "module main\nfn main() {\n"+test.body+"\n}\n")
			options := test.options
			if options == nil {
				options = []string{"--backend", "vm"}
			}
			command := exec.Command(binary, append([]string{"run", path}, options...)...)
			command.Env = append(os.Environ(), "PATH="+emptyPath)
			var stdout, stderr bytes.Buffer
			command.Stdout = &stdout
			command.Stderr = &stderr
			err := command.Run()
			if test.wantError == "" {
				if err != nil || stderr.Len() != 0 {
					t.Fatalf("run returned %v and stderr %q", err, stderr.String())
				}
			} else if err == nil || !strings.Contains(stderr.String(), test.wantError) {
				t.Fatalf("want error containing %q, got %v and stderr %q", test.wantError, err, stderr.String())
			}
			if stdout.String() != test.stdout {
				t.Fatalf("stdout = %q, want %q", stdout.String(), test.stdout)
			}
		})
	}
}

func TestRunVMStaticSandbox(t *testing.T) {
	binary := buildSplashCLI(t)
	emptyPath := t.TempDir()
	for _, tt := range []struct {
		name, annotation, signature, moduleSource, wantOutput, wantError string
	}{
		{name: "verified imported sandbox", annotation: "@sandbox(allow: [DB.read], deny: [Net])", signature: "fn quote() -> Int { return 42 }", wantOutput: "42\n"},
		{name: "closed sandbox", annotation: "@sandbox(allow: [])", signature: "fn quote() -> Int { return 42 }", wantOutput: "42\n"},
		{name: "verified policy denial", annotation: "@sandbox(deny: [DB.write])", signature: "fn quote() needs DB.write -> Int { return 42 }", moduleSource: " needs DB.write", wantError: "uses denied effect DB.write"},
		{name: "unknown effect", annotation: "@sandbox(allow: [DB.unknown])", signature: "fn quote() -> Int { return 42 }", wantError: "DB.unknown"},
		{name: "unknown argument", annotation: "@sandbox(alow: [DB.read])", signature: "fn quote() -> Int { return 42 }", wantError: "unknown @sandbox argument"},
		{name: "missing arguments", annotation: "@sandbox", signature: "fn quote() -> Int { return 42 }", wantError: "SPLASH_VM_UNSUPPORTED_SOURCE"},
		{name: "budget still requires runtime support", annotation: "@sandbox(allow: [DB.read])\n@budget(max_calls: 1)", signature: "fn quote() -> Int { return 42 }", wantError: "SPLASH_VM_UNSUPPORTED_SOURCE"},
		{name: "approval requires trusted host", annotation: "@sandbox(allow: [DB.read])", signature: "approve fn quote() -> Int { println(42)\nreturn 42 }", wantError: "SPLASH_VM_SOURCE_APPROVAL_DENIED"},
		{name: "tool export still requires runtime support", annotation: "@sandbox(allow: [DB.read])", signature: "tool fn quote() -> Int { return 42 }", wantError: "SPLASH_VM_UNSUPPORTED_SOURCE"},
		{name: "declared external authority remains outside admission", annotation: "@sandbox(allow: [DB.read])", signature: "fn quote() needs DB.read -> Int { return 42 }", moduleSource: " needs DB.read", wantError: "SPLASH_VM_UNSUPPORTED_SOURCE"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			workspace := t.TempDir()
			writeSplashFile(t, workspace, "pricing.splash", "module pricing\n"+tt.annotation+"\n"+tt.signature+"\n")
			entry := writeSplashFile(t, workspace, "main.splash", "module main\nuse pricing as prices\nfn main()"+tt.moduleSource+" { let value = prices.quote()\nprintln(value) }\n")
			command := exec.Command(binary, "run", entry, "--backend", "vm")
			command.Env = append(os.Environ(), "PATH="+emptyPath)
			var stdout, stderr bytes.Buffer
			command.Stdout, command.Stderr = &stdout, &stderr
			err := command.Run()
			if tt.wantError == "" {
				if err != nil || stderr.Len() != 0 {
					t.Fatalf("run returned %v and stderr %q", err, stderr.String())
				}
			} else if err == nil || !strings.Contains(stderr.String(), tt.wantError) {
				t.Fatalf("want error containing %q, got %v and stderr %q", tt.wantError, err, stderr.String())
			}
			if stdout.String() != tt.wantOutput {
				t.Fatalf("stdout = %q, want %q", stdout.String(), tt.wantOutput)
			}
		})
	}
}
