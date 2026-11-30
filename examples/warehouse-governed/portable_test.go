package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/compiler"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/vm"
)

func TestWarehouseGovernedPortableOracle(t *testing.T) {
	decl := compiler.AuthorityFunctionID{Path: "read.splash", Module: "governed_read", Name: "stock"}
	entries := [...]string{"read.splash", "commit.splash", "shortage.splash"}
	var sourceEvidence, portableEvidence bytes.Buffer
	if err := grade(".", &sourceEvidence); err != nil {
		t.Fatal(err)
	}
	var artifacts [len(entries)][]byte
	for i := range 2 {
		dir := filepath.Join(t.TempDir(), "source")
		if err := os.CopyFS(dir, os.DirFS(".")); err != nil {
			t.Fatal(err)
		}
		for index, entry := range entries {
			verified, err := capture(dir, entry)
			if err != nil {
				t.Fatal(err)
			}
			var raw []byte
			if entry == decl.Path {
				raw, err = verified.EmitGovernedVMTool(decl)
			} else {
				raw, err = verified.EmitGovernedVM()
			}
			if err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				artifacts[index] = raw
				t.Logf("%s: %d bytes, sha256:%x", entry, len(raw), sha256.Sum256(raw))
			} else if !bytes.Equal(raw, artifacts[index]) {
				t.Fatalf("%s changed after relocation", entry)
			}
		}
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
	}
	var executable [len(entries)]bytecode.Program
	for index, raw := range artifacts {
		loaded, err := bytecode.DecodeGovernedApplication(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := bytecode.DecodeClosedApplication(bytes.NewReader(raw)); err == nil {
			t.Fatalf("closed decoder accepted %s", entries[index])
		}
		executable[index] = loaded
	}
	read := new(readProgram)
	if len(executable[0].ToolExports) != 1 || executable[0].ToolExports[0].Declaration != ir.ToolDeclaration(decl) {
		t.Fatalf("decoded tool did not retain the exact declaration: %+v", executable[0].ToolExports)
	}
	tool, err := vm.New(executable[0], &read.output, limits)
	if err != nil {
		t.Fatal(err)
	}
	read.invoke = func(role, selector string, args []vm.Value, access vm.InventoryAccess) (vm.ToolResult, error) {
		// This fixture owns the binding. The decoded program supplies no role or grant.
		if role != readRole || selector != readSelector {
			return vm.ToolResult{}, &vm.Error{Code: vm.ToolInvocationDenied}
		}
		return tool.InvokeInventoryTool(ir.ToolDeclaration(decl), args, access)
	}
	commit, shortage := new(writeProgram), new(writeProgram)
	for index, target := range []*writeProgram{commit, shortage} {
		target.runtime, err = vm.New(executable[index+1], &target.output, limits)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := gradePrepared(read, commit, shortage, &portableEvidence); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(sourceEvidence.Bytes(), portableEvidence.Bytes()) {
		t.Fatalf("source and portable oracle evidence differ\n%s\n%s", &sourceEvidence, &portableEvidence)
	}
	for _, test := range []struct {
		limits vm.Limits
		code   vm.ErrorCode
	}{
		{vm.Limits{Frames: 12}, vm.InstructionLimit},
		{vm.Limits{Instructions: 4096}, vm.FrameLimit},
	} {
		runtime, err := vm.New(executable[1], io.Discard, test.limits)
		if err != nil {
			t.Fatal(err)
		}
		var fault *vm.Error
		if err := runtime.RunMain(); !errors.As(err, &fault) || fault.Code != test.code || fault.InstructionCount != 0 {
			t.Fatalf("decoded application limit %s: %v", test.code, err)
		}
	}
}
