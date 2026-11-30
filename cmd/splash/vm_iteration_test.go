package main

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestRunVMListIteration(t *testing.T) {
	binary := buildSplashCLI(t)
	emptyPath := t.TempDir()
	for _, test := range []struct {
		name, source, output, diagnostic string
		limits                           []string
	}{
		{
			name: "empty and nested loops respect lexical bindings",
			source: `module main
fn source() -> List<Int> {
    println("source")
    return [2, 4]
}
fn first(values: List<Int>) -> Int {
    for value in values { return value }
    return -1
}
fn main() {
    let value = 77
    let empty: List<Int> = []
    for value in empty { println("unreachable") }
    for value in source() {
        println(value)
        for value in [5] { println(value) }
        println(value)
    }
    println(value)
    println(first(empty))
    println(first([9]))
}
`,
			output: "source\n2\n5\n2\n4\n5\n4\n77\n-1\n9\n",
		},
		{
			name: "nominal record elements",
			source: `module main
type Stock { quantity: Int }
fn main() {
    for item in [Stock { quantity: 3 }, Stock { quantity: 7 }] {
        println(item.quantity)
    }
}
`,
			output: "3\n7\n",
		},
		{
			name: "iteration itself consumes the instruction budget",
			source: `module main
fn main() {
    for item in [1, 2, 3, 4, 5, 6, 7, 8] { println(item) }
    println("done")
}
`,
			limits:     []string{"--max-instructions", "90"},
			output:     "1\n",
			diagnostic: "SPLASH_VM_INSTRUCTION_LIMIT",
		},
		{
			name: "requires a checked compatible collection",
			source: `module main
fn main() { println("before") for item in 7 { println("unreachable") } }
`,
			diagnostic: "VM iteration requires a supported list",
		},
		{
			name: "source verification checks loop body even for empty input",
			source: `module main
fn external() needs Net {}
fn main() {
    let empty: List<Int> = []
    println("before")
    for item in empty { external() }
}
`,
			diagnostic: `missing declared effect Net for call to "external"`,
		},
		{
			name: "VM admission checks loop body even for empty input",
			source: `module main
fn main() {
    let empty: List<Int> = []
    println("before")
    for item in empty { 1 }
}
`,
			diagnostic: "VM supports calls and checked try expressions as statements",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			entry := writeSplashFile(t, t.TempDir(), "main.splash", test.source)
			run := func() (stdout, stderr string, err error) {
				args := append([]string{"run", entry, "--backend", "vm"}, test.limits...)
				command := exec.Command(binary, args...)
				command.Env = append(os.Environ(), "PATH="+emptyPath)
				var out, diagnostics bytes.Buffer
				command.Stdout, command.Stderr = &out, &diagnostics
				err = command.Run()
				return out.String(), diagnostics.String(), err
			}
			stdout, stderr, err := run()
			if test.diagnostic == "" {
				if err != nil || stderr != "" {
					t.Fatalf("run returned %v and stderr %q", err, stderr)
				}
			} else if err == nil || !strings.Contains(stderr, test.diagnostic) {
				t.Fatalf("want diagnostic containing %q, got %v and stderr %q", test.diagnostic, err, stderr)
			}
			if len(test.limits) != 0 {
				againOut, againErr, againRunErr := run()
				if againRunErr == nil || againOut != stdout || againErr != stderr {
					t.Fatalf("repeated run = %q, %q, %v, want deterministic exhaustion", againOut, againErr, againRunErr)
				}
			}
			if stdout != test.output {
				t.Fatalf("stdout = %q, want %q", stdout, test.output)
			}
		})
	}
}

func TestListIterationMatchesIndependentOutputAcrossBackends(t *testing.T) {
	entry := writeSplashFile(t, t.TempDir(), "main.splash", `module main
fn main() { for item in [3, 5, 8] { println(item) } }
`)
	program, err := analyzeProgram(entry)
	if err != nil {
		t.Fatal(err)
	}
	verified := requireVerified(t, program)
	const want = "3\n5\n8\n"
	if got := runVM003(t, verified); got != want {
		t.Fatalf("VM output = %q, want %q", got, want)
	}
	if got := runVM003GeneratedGo(t, verified); got != want {
		t.Fatalf("Go output = %q, want %q", got, want)
	}
}
