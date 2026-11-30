package compiler

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/ir"
)

func TestToolArtifactValidatorsCheckOwnedExportSignature(t *testing.T) {
	entry := filepath.Join(t.TempDir(), "warehouse.splash")
	if err := os.WriteFile(entry, []byte(`module warehouse
use std/inventory
fn private_stock(sku: Int) needs DB.read -> Int? { return inventory.lookup(sku) }
tool fn stock(sku: Int) needs DB.read -> Int? { return private_stock(sku) }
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
			program, err := verified.lowerVMTools(declaration)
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
