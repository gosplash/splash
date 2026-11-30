package vm_test

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"gosplash.dev/splash/internal/compiler"
	"gosplash.dev/splash/vm"
)

func closedArtifact(t *testing.T, source string) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "main.splash")
	if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := verifiedFixture(t, path).EmitClosedVM()
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func verifiedFixture(t *testing.T, path string) *compiler.VerifiedProgram {
	t.Helper()
	analyzed, diagnostics, err := compiler.Analyze(path)
	if err != nil {
		t.Fatalf("analyze fixture: %v (%v)", err, diagnostics)
	}
	verified, report, err := compiler.Verify(analyzed)
	if err != nil {
		t.Fatalf("verify fixture: %v (%+v)", err, report)
	}
	return verified
}

func TestClosedApplicationOwnsArtifactAndRunOutput(t *testing.T) {
	data := closedArtifact(t, `module app
fn main() { println("hello") }
`)
	app, err := vm.LoadClosed(data)
	if err != nil {
		t.Fatal(err)
	}
	clear(data)
	first, err := app.Instantiate(vm.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	second, err := app.Instantiate(vm.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	run := func(instance *vm.Instance) []byte {
		t.Helper()
		output, err := instance.Run(context.Background())
		if err != nil || string(output) != "hello\n" {
			t.Fatalf("output = %q, error = %v", output, err)
		}
		return output
	}
	hello := run(first)
	hello[0] = 'H'
	if got := run(first); string(hello) != "Hello\n" {
		t.Fatalf("previous output %q was changed by %q", hello, got)
	}
	run(second)
}

func TestLoadClosedRejectsMalformedAndGovernedArtifacts(t *testing.T) {
	closed := closedArtifact(t, `module app
fn main() { println("hello") }
`)
	governed, err := verifiedFixture(t, filepath.Join("..", "examples", "warehouse-governed", "commit.splash")).EmitGovernedVM()
	if err != nil {
		t.Fatal(err)
	}
	overLimit := append([]byte(nil), closed...)
	binary.LittleEndian.PutUint32(overLimit[8:12], 256*1024)
	for _, test := range []struct {
		name string
		data []byte
	}{
		{"missing", nil},
		{"unframed", []byte("plain text")},
		{"short header", closed[:7]},
		{"truncated payload", closed[:len(closed)-1]},
		{"trailing bytes", append(append([]byte(nil), closed...), 0)},
		{"over-declared profile limit", overLimit},
		{"governed Warehouse batch", governed},
	} {
		t.Run(test.name, func(t *testing.T) {
			app, err := vm.LoadClosed(test.data)
			if app != nil || !errors.Is(err, vm.ErrInvalidArtifact) {
				t.Fatalf("app = %v, error = %v", app, err)
			}
		})
	}
}
