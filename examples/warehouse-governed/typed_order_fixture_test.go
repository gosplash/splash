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

func TestTypedOrderFixtureCLI(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "warehouse-oracle")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	if output, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build oracle: %v\n%s", err, output)
	}
	expected, err := os.ReadFile("testdata/typed-order-oracle.txt")
	if err != nil {
		t.Fatal(err)
	}

	compile := func(directory string) []byte {
		t.Helper()
		verified, err := capture(directory, "commit_order.splash")
		if err != nil {
			t.Fatal(err)
		}
		data, err := verified.EmitGovernedVMBatchTool(compiler.AuthorityFunctionID{
			Path: "commit_order.splash", Module: "governed_order", Name: "commit_order",
		})
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	envelope := func(data []byte) []byte {
		t.Helper()
		out, err := json.Marshal(map[string][]byte{"commit": data})
		if err != nil {
			t.Fatal(err)
		}
		return append(out, '\n')
	}

	valid := envelope(compile("."))
	legacy, err := capture(".", "commit.splash")
	if err != nil {
		t.Fatal(err)
	}
	legacyArtifact, err := legacy.EmitGovernedVM()
	if err != nil {
		t.Fatal(err)
	}
	different := t.TempDir()
	for _, name := range []string{"catalog.splash", "planning.splash", "fulfillment.splash", "commit_order.splash"} {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if name == "commit_order.splash" {
			// The second order keeps its expected VM transcript but reports an
			// inconsistent optional result after the store returns a receipt.
			data = bytes.Replace(data, []byte("    return receipt"), []byte("    if first_sku == 1412 { return none }\n    return receipt"), 1)
		}
		if err := os.WriteFile(filepath.Join(different, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	wrongReceipt := envelope(compile(different))

	empty := t.TempDir()
	for _, fixture := range []struct {
		name, failure string
		input         []byte
	}{
		{name: "canonical envelope", input: valid},
		{name: "canonical envelope without newline", input: bytes.TrimSuffix(valid, []byte("\n"))},
		{name: "legacy profile", failure: "profile", input: envelope(legacyArtifact)},
		{name: "unknown member", failure: "canonical", input: []byte(`{"order":"AA=="}`)},
		{name: "duplicate member", failure: "canonical", input: []byte(`{"commit":"AA==","commit":"AA=="}`)},
		{name: "noncanonical base64", failure: "canonical", input: []byte(`{"commit":"AB=="}`)},
		{name: "trailing value", failure: "canonical", input: append(bytes.Clone(valid), '{')},
		{name: "oversize input", failure: "byte limit", input: bytes.Repeat([]byte("a"), 1<<20)},
		{name: "inconsistent optional result", failure: "second order", input: wrongReceipt},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			cmd := exec.Command(binary, "--typed-order-fixture")
			cmd.Dir = empty
			cmd.Env = append(os.Environ(), "PATH=")
			cmd.Stdin = bytes.NewReader(fixture.input)
			var diagnostic bytes.Buffer
			cmd.Stderr = &diagnostic
			output, err := cmd.Output()
			if fixture.failure == "" {
				if err != nil || diagnostic.Len() != 0 || !bytes.Equal(output, expected) {
					t.Fatalf("unexpected oracle result: %v\nstderr: %s\nstdout: %s", err, &diagnostic, output)
				}
			} else if err == nil || len(output) != 0 || !strings.Contains(diagnostic.String(), fixture.failure) {
				t.Fatalf("unexpected rejection: %v\nstderr: %s\nstdout: %s", err, &diagnostic, output)
			}
		})
	}
}
