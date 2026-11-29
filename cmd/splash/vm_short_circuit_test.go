package main

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestRunVMShortCircuit(t *testing.T) {
	binary := buildSplashCLI(t)
	emptyPath := t.TempDir()
	const setup = `module main
fn left(value: Bool) -> Bool { println("left") return value }
fn right(value: Bool) -> Bool { println("right") return value }
type Pair { first: Bool
 second: Bool }
fn second_if_first_is_false(first: Bool, next: Bool) -> Bool {
    if first { return false }
    return next
}
fn fault() -> Bool {
    let zero = 0
    return 1 / zero == 0
}
`
	for _, test := range []struct {
		name, source, output, diagnostic string
	}{
		{
			name: "skips and evaluates operands in order",
			source: `fn main() {
    println(left(false) && fault())
    println(left(true) || fault())
    println(left(true) && right(false))
    println(left(false) || right(true))
    println(left(true) && (left(false) || right(true)))
}
`,
			output: "left\nfalse\nleft\ntrue\nleft\nright\nfalse\nleft\nright\ntrue\nleft\nleft\nright\ntrue\n",
		},
		{
			name: "preserves prior operands across a branch",
			source: `fn main() {
    println(left(false) == (left(false) || right(true)))
    println(second_if_first_is_false(left(false), left(false) || right(true)))
    let pair = Pair { second: left(false), first: left(false) || right(true) }
    println(pair.first)
    println(pair.second)
}
`,
			output: "left\nleft\nright\nfalse\nleft\nleft\nright\ntrue\nleft\nleft\nright\ntrue\nfalse\n",
		},
		{
			name: "composes with optional branches",
			source: `fn main() {
    let missing: Bool? = none
    let present: Bool? = true
    println((missing ?? left(false)) || (present ?? fault()))
    println((present ?? fault()) || (missing ?? fault()))
}
`,
			output: "left\ntrue\ntrue\n",
		},
		{
			name:       "requires Boolean operands even when skipped",
			source:     `fn main() { println(false && 1) }`,
			diagnostic: "short-circuit operators require Bool operands",
		},
		{
			name:       "evaluated operand can fault",
			source:     `fn main() { println(true && fault()) }`,
			diagnostic: "SPLASH_RUNTIME_DIVISION_BY_ZERO",
		},
		{
			name:       "skipped operand still requires admission",
			source:     `fn main() { println(false && (1.5 < 2.5)) }`,
			diagnostic: "VM requires a resolved value type in the supported subset",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := writeSplashFile(t, t.TempDir(), "main.splash", setup+test.source)
			command := exec.Command(binary, "run", path, "--backend", "vm")
			command.Env = append(os.Environ(), "PATH="+emptyPath)
			var stdout, stderr bytes.Buffer
			command.Stdout, command.Stderr = &stdout, &stderr
			err := command.Run()
			if test.diagnostic == "" {
				if err != nil || stderr.Len() != 0 {
					t.Fatalf("run returned %v and stderr %q", err, stderr.String())
				}
			} else if err == nil || !strings.Contains(stderr.String(), test.diagnostic) {
				t.Fatalf("want diagnostic %q, got %v and stderr %q", test.diagnostic, err, stderr.String())
			}
			if stdout.String() != test.output {
				t.Fatalf("stdout = %q, want %q", stdout.String(), test.output)
			}
		})
	}
}
