package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gosplash.dev/splash/internal/compiler"
)

func TestArtifactFixtureCLI(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "warehouse-oracle")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	if output, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build oracle: %v\n%s", err, output)
	}
	var expected bytes.Buffer
	if err := grade(".", &expected); err != nil {
		t.Fatal(err)
	}
	entries := make(map[string][]byte, 3)
	for _, name := range []string{"read", "commit", "shortage"} {
		verified, err := capture(".", name+".splash")
		if err != nil {
			t.Fatal(err)
		}
		if name == "read" {
			entries[name], err = verified.EmitGovernedVMTool(compiler.AuthorityFunctionID{
				Path: "read.splash", Module: "governed_read", Name: "stock",
			})
		} else {
			entries[name], err = verified.EmitGovernedVM()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	marshal := func(entries map[string][]byte) []byte {
		t.Helper()
		encoded, err := json.Marshal(entries)
		if err != nil {
			t.Fatal(err)
		}
		return encoded
	}
	input := marshal(entries)
	entries["commit"], entries["shortage"] = entries["shortage"], entries["commit"]
	swapped := marshal(entries)
	delete(entries, "read")
	missing := marshal(entries)
	tooLarge := bytes.Repeat([]byte(" "), 2<<20)
	for _, fixture := range []struct {
		name  string
		input []byte
		want  string
	}{
		{name: "matches source oracle", input: input},
		{name: "different order", input: swapped, want: "approval: output"},
		{name: "missing read", input: missing, want: "missing read artifact"},
		{name: "trailing JSON", input: append(bytes.Clone(input), []byte(" {}")...), want: "expected one JSON object"},
		{name: "input limit", input: tooLarge, want: "artifact fixture input exceeds"},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			cmd := exec.Command(binary, "--artifact-fixture")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "PATH=")
			cmd.Stdin = bytes.NewReader(fixture.input)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			output, err := cmd.Output()
			if fixture.want == "" {
				if err != nil || stderr.Len() != 0 || !bytes.Equal(output, expected.Bytes()) {
					t.Fatalf("unexpected oracle result: %v\n%s\n%s", err, stderr.String(), output)
				}
			} else if err == nil || len(output) != 0 || !strings.Contains(stderr.String(), fixture.want) {
				t.Fatalf("unexpected rejection: %v\n%s\n%s", err, stderr.String(), output)
			}
		})
	}
}
