package bytecode

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"strings"
	"testing"

	"gosplash.dev/splash/internal/hostops"
	"gosplash.dev/splash/internal/ir"
)

func inventoryToolProgram() Program {
	declaration := ir.ToolDeclaration{Path: "read.splash", Module: "governed_read", Name: "stock"}
	return Program{
		Entry:       -1,
		HostImports: []ir.HostImport{ir.HostImportFor(hostops.InventoryLookup())},
		ToolExports: []ir.ToolExport{{Declaration: declaration, Function: 0, Parameter: ir.Int, Result: ir.IntOptional}},
		Functions: []Function{{
			Tool: declaration, Result: ir.IntOptional, Params: []ir.Kind{ir.Int}, Locals: []ir.Kind{ir.Int},
			Code: []Instruction{{Op: Load}, {Op: HostCall}, {Op: Return}},
		}},
	}
}

func TestGovernedWireRejectsInvalidMetadata(t *testing.T) {
	raw, err := EncodeGovernedApplication(inventoryToolProgram())
	if err != nil {
		t.Fatal(err)
	}
	// Byte offsets follow the fixed one-function fixture in TestGovernedToolWireFrame.
	for _, test := range []struct {
		name, detail string
		offset       int
		value        byte
	}{
		{"unknown operation", "unknown governed inventory operation", 37, 3},
		{"batch with tool entry", "requires a main entry", 37, wireInventoryBatch},
		{"host operand", "invalid host call operands", 34, 1},
		{"tool target", "invalid tool export declaration or function index", 38, 1},
		{"tool result", "does not match its owned function and signature", 42, 6},
		{"tool path length", "tool declaration byte count exceeds", 45, 5},
		{"tool path UTF-8", "not valid UTF-8", 46, 0xff},
		{"absolute tool path", "invalid governed tool declaration", 46, '/'},
	} {
		t.Run(test.name, func(t *testing.T) {
			modified := bytes.Clone(raw)
			modified[test.offset] = test.value
			if _, err := DecodeGovernedApplication(bytes.NewReader(modified)); err == nil || !strings.Contains(err.Error(), test.detail) {
				t.Fatalf("decode error = %v, want %q", err, test.detail)
			}
		})
	}
	bounded := bytes.Clone(raw)
	binary.LittleEndian.PutUint32(bounded[8:12], MaxClosedApplicationBytes)
	if _, err := DecodeGovernedApplication(bytes.NewReader(bounded)); err == nil || !strings.Contains(err.Error(), "size limit") {
		t.Fatalf("decoded oversized governed frame: %v", err)
	}
	withSuffix := append(bytes.Clone(raw), 0)
	if _, err := DecodeGovernedApplication(bytes.NewReader(withSuffix)); err == nil || !strings.Contains(err.Error(), "trailing data") {
		t.Fatalf("decoded governed frame with trailing bytes: %v", err)
	}
	relabelled := bytes.Clone(raw)
	binary.LittleEndian.PutUint16(relabelled[6:8], closedArtifactProfile)
	if _, err := DecodeClosedApplication(bytes.NewReader(relabelled)); err == nil || !strings.Contains(err.Error(), "opcode 36") {
		t.Fatalf("decoded governed instructions as closed: %v", err)
	}
}

func TestGovernedEncoderRejectsUnsupportedMetadata(t *testing.T) {
	for _, test := range []struct {
		name, detail string
		change       func(*Program)
	}{
		{"another contract", "unsupported governed inventory contract", func(p *Program) {
			p.HostImports[0] = ir.HostImportFor(hostops.InventoryReserve())
		}},
		{"incorrect version", "unsupported governed inventory contract", func(p *Program) {
			p.HostImports[0].Contract.Version++
		}},
		{"incorrect capability", "unsupported governed inventory contract", func(p *Program) {
			p.HostImports[0].Capability = hostops.WriteStock
		}},
		{"incorrect signature", "unsupported governed inventory contract", func(p *Program) {
			p.HostImports[0].Params[0] = ir.Bool
		}},
		{"multiple imports", "requires one inventory import", func(p *Program) {
			p.HostImports = append(p.HostImports, ir.HostImportFor(hostops.InventoryReserveBatch()))
		}},
		{"source approval gate", "does not support source approval metadata", func(p *Program) {
			p.SourceApprovalGates = []ir.SourceApprovalGate{{}}
		}},
		{"source approval owner", "does not support source approval metadata", func(p *Program) {
			p.Functions[0].SourceApproval = ir.SourceDeclaration{Path: "read.splash", Module: "governed_read", Name: "stock"}
		}},
		{"tool and main", "requires one tool export and no main entry", func(p *Program) {
			p.Entry = 0
		}},
		{"mismatched owner", "does not match its owned function and signature", func(p *Program) {
			p.Functions[0].Tool.Name = "other"
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			program := inventoryToolProgram()
			test.change(&program)
			if raw, err := EncodeGovernedApplication(program); raw != nil || err == nil || !strings.Contains(err.Error(), test.detail) {
				t.Fatalf("encode = %x, %v, want %q", raw, err, test.detail)
			}
		})
	}
}

func TestGovernedToolWireFrame(t *testing.T) {
	program := inventoryToolProgram()
	raw, err := EncodeGovernedApplication(program)
	if err != nil {
		t.Fatal(err)
	}
	const expected = "535042430100020043000000" + // Header and payload length.
		"000000000100ffff0500010001000200030002000024000017" + // Common body with tool-only entry and HostCall.
		"01000002000500" + // Lookup operation, function 0, Int parameter, optional Int result.
		"0b00726561642e73706c6173680d00676f7665726e65645f72656164050073746f636b"
	if hex.EncodeToString(raw) != expected {
		t.Fatalf("governed frame = %x, want %s", raw, expected)
	}
	loaded, err := DecodeGovernedApplication(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Entry != -1 || loaded.HostImports[0] != program.HostImports[0] || loaded.ToolExports[0] != program.ToolExports[0] ||
		loaded.Functions[0].Tool != program.Functions[0].Tool {
		t.Fatalf("lost typed inventory binding: %+v", loaded)
	}
	if _, err := DecodeClosedApplication(bytes.NewReader(raw)); err == nil || !strings.Contains(err.Error(), "profile") {
		t.Fatalf("closed decoder admitted governed frame: %v", err)
	}
	for length := range len(raw) {
		if _, err := DecodeGovernedApplication(bytes.NewReader(raw[:length])); err == nil {
			t.Fatalf("accepted truncated frame of length %d", length)
		}
	}
}

func TestGovernedV1InventoryOperationIDs(t *testing.T) {
	// Pin the wire ABI independently of the current source-level descriptors.
	want := [...]ir.HostImport{
		1: {
			Contract: hostops.Contract{Name: "inventory.lookup", Version: 1},
			Params:   [2]ir.Kind{ir.Int}, Result: ir.IntOptional, Capability: "DB.read",
		},
		2: {
			Contract: hostops.Contract{Name: "inventory.reserve_batch", Version: 1},
			Params:   [2]ir.Kind{ir.ListKind(ir.Int), ir.ListKind(ir.Int)}, Result: ir.IntOptional, Capability: "DB.write",
		},
	}
	if governedImports != want || wireInventoryLookup != 1 || wireInventoryBatch != 2 {
		t.Fatalf("governed V1 operation IDs changed: got %+v, want %+v", governedImports, want)
	}
}
