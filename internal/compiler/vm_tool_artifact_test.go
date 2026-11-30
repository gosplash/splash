package compiler

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/vm"
)

func TestToolArtifactValidatorsCheckOwnedExportSignature(t *testing.T) {
	entry := filepath.Join(t.TempDir(), "warehouse.splash")
	if err := os.WriteFile(entry, []byte(`module warehouse
use std/inventory
fn private_stock(sku: Int) needs DB.read -> Int? { return inventory.lookup(sku) }
tool fn stock(sku: Int) needs DB.read -> Int? { return private_stock(sku) }
fn main() {}
`), 0600); err != nil {
		t.Fatal(err)
	}
	analysis, diagnostics, err := Analyze(entry)
	if err != nil {
		t.Fatalf("analysis returned %v, %v", diagnostics, err)
	}
	verified, report, err := Verify(analysis)
	if err != nil {
		t.Fatalf("verification returned %+v, %v", report, err)
	}
	declaration := ir.ToolDeclaration{Path: "warehouse.splash", Module: "warehouse", Name: "stock"}
	program, err := verified.lowerVMTools(declaration, ir.InventoryLookupTool)
	if err != nil {
		t.Fatal(err)
	}
	code, err := bytecode.Lower(program)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("ordinary main entry", func(t *testing.T) {
		withMain, withMainCode := program, code
		withMain.Entry, withMainCode.Entry = len(program.Functions)-1, len(code.Functions)-1
		const detail = "tool exports require a tool-only VM artifact"
		if err := ir.Validate(withMain); err == nil || !strings.Contains(err.Error(), detail) {
			t.Fatalf("IR validation = %v, want %q", err, detail)
		}
		if err := bytecode.Validate(withMainCode); err == nil || !strings.Contains(err.Error(), detail) {
			t.Fatalf("bytecode validation = %v, want %q", err, detail)
		}
	})
	t.Run("duplicate selector", func(t *testing.T) {
		withDuplicate, withDuplicateCode := program, code
		export := program.ToolExports[0]
		withDuplicate.ToolExports = []ir.ToolExport{export, export}
		withDuplicateCode.ToolExports = []ir.ToolExport{export, export}
		const detail = "duplicate tool export selector"
		if err := ir.Validate(withDuplicate); err == nil || !strings.Contains(err.Error(), detail) {
			t.Fatalf("IR validation = %v, want %q", err, detail)
		}
		if err := bytecode.Validate(withDuplicateCode); err == nil || !strings.Contains(err.Error(), detail) {
			t.Fatalf("bytecode validation = %v, want %q", err, detail)
		}
	})
	t.Run("owned invocation", func(t *testing.T) {
		var output bytes.Buffer
		runtime, err := vm.New(code, &output, vm.Limits{Instructions: 100, Frames: 2})
		if err != nil {
			t.Fatal(err)
		}
		args := []vm.Value{{Kind: ir.Int, Int: 7}}
		_, err = runtime.Invoke(code.ToolExports[0].Function, args)
		var fault *vm.Error
		if !errors.As(err, &fault) || fault.Code != vm.InvalidInvocation || fault.InstructionCount != 0 || output.Len() != 0 {
			t.Fatalf("numeric invocation output=%q error=%v", output.String(), err)
		}
	})
	for _, test := range []struct {
		name, diagnostic string
		edit             func(*ir.ToolExport)
	}{
		{"function index", "invalid tool export declaration or function index", func(e *ir.ToolExport) { e.Function = 99 }},
		{"private target with same signature", "does not match its owned function and signature", func(e *ir.ToolExport) { e.Function = 0 }},
		{"signature", "does not match its owned function and signature", func(e *ir.ToolExport) { e.Result = ir.BoolOptional }},
		{"owner", "does not match its owned function and signature", func(e *ir.ToolExport) { e.Declaration.Path = "other.splash" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			program, err := verified.lowerVMTools(declaration, ir.InventoryLookupTool)
			if err != nil {
				t.Fatal(err)
			}
			code, err := bytecode.Lower(program)
			if err != nil {
				t.Fatal(err)
			}
			if program.Entry != -1 || code.Entry != -1 || len(program.ToolExports) != 1 || len(code.ToolExports) != 1 ||
				program.ToolExports[0] != code.ToolExports[0] || code.ToolExports[0].Declaration != declaration {
				t.Fatalf("tool artifact lost its entry or exact owned export: %+v / %+v", program.ToolExports, code.ToolExports)
			}
			test.edit(&program.ToolExports[0])
			if err := ir.Validate(program); err == nil || !strings.Contains(err.Error(), test.diagnostic) {
				t.Fatalf("IR validation = %v, want %q", err, test.diagnostic)
			}
			if err := bytecode.Validate(code); err != nil {
				t.Fatalf("bytecode export changed with IR: %v", err)
			}
			test.edit(&code.ToolExports[0])
			if err := bytecode.Validate(code); err == nil || !strings.Contains(err.Error(), test.diagnostic) {
				t.Fatalf("bytecode validation = %v, want %q", err, test.diagnostic)
			}
		})
	}
}
