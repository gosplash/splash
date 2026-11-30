package bytecode

import (
	"bytes"
	"encoding/hex"
	"strings"
	"testing"

	"gosplash.dev/splash/internal/hostops"
	"gosplash.dev/splash/internal/ir"
)

func batchOrderToolProgram() Program {
	declaration := ir.ToolDeclaration{Path: "order.splash", Module: "order", Name: "commit"}
	return Program{
		Entry:       -1,
		HostImports: []ir.HostImport{ir.HostImportFor(hostops.InventoryReserveBatch())},
		ToolExports: []ir.ToolExport{{
			Declaration: declaration, ABI: ir.InventoryBatchOrderTool, Parameter: ir.Int, Result: ir.IntOptional,
		}},
		Functions: []Function{{
			Tool: declaration, Result: ir.IntOptional,
			Params: []ir.Kind{ir.Int, ir.Int, ir.Int, ir.Int},
			Locals: []ir.Kind{ir.Int, ir.Int, ir.Int, ir.Int},
			Code: []Instruction{
				{Op: Load}, {Op: Load, Index: 2}, {Op: MakeList, Kind: ir.ListKind(ir.Int), Index: 2},
				{Op: Load, Index: 1}, {Op: Load, Index: 3}, {Op: MakeList, Kind: ir.ListKind(ir.Int), Index: 2},
				{Op: HostCall}, {Op: Return},
			},
		}},
	}
}

func TestGovernedBatchToolWireFrame(t *testing.T) {
	program := batchOrderToolProgram()
	raw, err := EncodeGovernedBatchTool(program)
	if err != nil {
		t.Fatal(err)
	}
	const expected = "535042430100030056000000" +
		"000000000100ffff05000400040002000200020002000800" +
		"0200000202001c080002000201000203001c0800020024000017" +
		"02000002000500" +
		"0c006f726465722e73706c61736805006f726465720600636f6d6d6974"
	if hex.EncodeToString(raw) != expected {
		t.Fatalf("governed batch tool frame = %x, want %s", raw, expected)
	}
	decoded, err := DecodeGovernedBatchTool(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Entry != -1 || decoded.ToolExports[0] != program.ToolExports[0] ||
		decoded.HostImports[0] != program.HostImports[0] || decoded.Functions[0].Tool != program.Functions[0].Tool {
		t.Fatal("batch tool frame lost owned declaration, ABI or operation")
	}
	for length := range len(raw) {
		if _, err := DecodeGovernedBatchTool(bytes.NewReader(raw[:length])); err == nil {
			t.Fatalf("accepted truncated frame of length %d", length)
		}
	}
}

func TestGovernedBatchToolRequiresExactEntryAndImport(t *testing.T) {
	for _, test := range []struct {
		name, detail string
		change       func(*Program)
	}{
		{"main", "one batch order export", func(p *Program) { p.Entry = 0 }},
		{"unbound", "one batch order export", func(p *Program) { p.ToolExports = nil }},
		{"lookup ABI", "one batch order export", func(p *Program) { p.ToolExports[0].ABI = ir.InventoryLookupTool }},
		{"lookup import", "the batch import", func(p *Program) { p.HostImports[0] = ir.HostImportFor(hostops.InventoryLookup()) }},
		{"additional import", "one inventory import", func(p *Program) {
			p.HostImports = append(p.HostImports, ir.HostImportFor(hostops.InventoryLookup()))
		}},
		{"different parameter kind", "owned function and signature", func(p *Program) {
			p.Functions[0].Params[2] = ir.Bool
			p.Functions[0].Locals[2] = ir.Bool
		}},
		{"different declaration owner", "owned function and signature", func(p *Program) { p.Functions[0].Tool.Name = "other" }},
		{"source approval", "does not support source approval metadata", func(p *Program) { p.SourceApprovalCapture = "other" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			program := batchOrderToolProgram()
			test.change(&program)
			if raw, err := EncodeGovernedBatchTool(program); raw != nil || err == nil || !strings.Contains(err.Error(), test.detail) {
				t.Fatalf("encoded modified tool = %x, %v, want %q", raw, err, test.detail)
			}
		})
	}
}
