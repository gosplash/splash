package bytecode

import (
	"fmt"
	"io"
	"io/fs"
	"strings"
	"unicode/utf8"

	"gosplash.dev/splash/internal/hostops"
	"gosplash.dev/splash/internal/ir"
)

const (
	// GovernedArtifactVersion and GovernedArtifactProfile identify the wire format.
	GovernedArtifactVersion                 = closedArtifactVersion
	GovernedArtifactProfile                 = 2
	governedArtifactProfile artifactProfile = GovernedArtifactProfile
	governedToolEntry                       = 0xffff
	wireHostCall                            = 36
	wireInventoryLookup                     = 1
	wireInventoryBatch                      = 2
	maxGovernedToolPath                     = 1024
	maxGovernedToolName                     = 128
)

// In V1 these operation IDs permanently denote the exact version 1 contracts.
var governedImports = [...]ir.HostImport{
	wireInventoryLookup: ir.HostImportFor(hostops.InventoryLookup()),
	wireInventoryBatch:  ir.HostImportFor(hostops.InventoryReserveBatch()),
}

// EncodeGovernedApplication serializes a validated governed inventory program.
// Authentication of the emitted bytes and runtime grants are separate concerns.
func EncodeGovernedApplication(program Program) ([]byte, error) {
	if err := checkArtifactTableBounds(program); err != nil {
		return nil, err
	}
	if err := checkGovernedMetadata(program); err != nil {
		return nil, err
	}
	return encodeArtifact(program, governedArtifactProfile)
}

// DecodeGovernedApplication validates the representation and returns bytecode.
// Decoding alone conveys no trust in its provenance or authority to run it.
func DecodeGovernedApplication(source io.Reader) (Program, error) {
	return decodeArtifact(source, governedArtifactProfile)
}

func governedOperation(imp ir.HostImport) uint8 {
	for _, id := range [...]uint8{wireInventoryLookup, wireInventoryBatch} {
		if imp == governedImports[id] {
			return id
		}
	}
	return 0
}

func checkGovernedMetadata(program Program) error {
	if len(program.HostImports) != 1 {
		return fmt.Errorf("governed bytecode requires one inventory import")
	}
	if len(program.SourceApprovalGates) != 0 || program.SourceApprovalCapture != "" {
		return fmt.Errorf("governed bytecode version 1 does not support source approval metadata")
	}
	var owner ir.ToolExport
	owner.Function = -1
	switch governedOperation(program.HostImports[0]) {
	case wireInventoryLookup:
		if program.Entry != -1 || len(program.ToolExports) != 1 {
			return fmt.Errorf("governed lookup requires one tool export and no main entry")
		}
		owner = program.ToolExports[0]
		if !validGovernedToolDeclaration(owner.Declaration) {
			return fmt.Errorf("invalid governed tool declaration")
		}
	case wireInventoryBatch:
		if program.Entry < 0 || len(program.ToolExports) != 0 {
			return fmt.Errorf("governed batch requires a main entry without tool exports")
		}
	default:
		return fmt.Errorf("unsupported governed inventory contract or signature")
	}
	for index, fn := range program.Functions {
		if fn.SourceApproval != (ir.SourceDeclaration{}) {
			return fmt.Errorf("governed bytecode version 1 does not support source approval metadata")
		}
		if index != owner.Function && fn.Tool != (ir.ToolDeclaration{}) {
			return fmt.Errorf("governed bytecode contains an unexported tool owner")
		}
	}
	return nil
}

func validGovernedToolDeclaration(declaration ir.ToolDeclaration) bool {
	path := declaration.Path
	return len(path) <= maxGovernedToolPath && path != "." && fs.ValidPath(path) && !strings.ContainsAny(path, "\\:\x00") &&
		validGovernedToolName(declaration.Module) && validGovernedToolName(declaration.Name)
}

func validGovernedToolName(name string) bool {
	if name == "" || len(name) > maxGovernedToolName {
		return false
	}
	for i, char := range name {
		letter := char >= 'A' && char <= 'Z' || char >= 'a' && char <= 'z'
		digit := i > 0 && char >= '0' && char <= '9'
		if char != '_' && !letter && !digit {
			return false
		}
	}
	return true
}

func (w *closedWriter) governedMetadata(program Program) {
	w.u8(governedOperation(program.HostImports[0]))
	if len(program.ToolExports) == 0 {
		return
	}
	export := program.ToolExports[0]
	w.u16(uint16(export.Function))
	w.kind(export.Parameter)
	w.kind(export.Result)
	for _, text := range [...]string{export.Declaration.Path, export.Declaration.Module, export.Declaration.Name} {
		w.u16(uint16(len(text)))
		copy(w.reserve(len(text)), text)
	}
}

func (r *closedReader) governedMetadata(program *Program) {
	operation := r.u8()
	if r.err != nil {
		return
	}
	if operation != wireInventoryLookup && operation != wireInventoryBatch {
		r.err = fmt.Errorf("unknown governed inventory operation %d", operation)
		return
	}
	program.HostImports = []ir.HostImport{governedImports[operation]}
	if operation == wireInventoryLookup {
		export := ir.ToolExport{
			Function: int(r.u16()), Parameter: r.kind(), Result: r.kind(),
			Declaration: ir.ToolDeclaration{
				Path: r.governedText(maxGovernedToolPath), Module: r.governedText(maxGovernedToolName), Name: r.governedText(maxGovernedToolName),
			},
		}
		if r.err != nil {
			return
		}
		program.ToolExports = []ir.ToolExport{export}
		if export.Function < len(program.Functions) {
			program.Functions[export.Function].Tool = export.Declaration
		}
	}
	r.err = checkGovernedMetadata(*program)
}

func (r *closedReader) governedText(maximum int) string {
	raw := r.take(r.count(maximum, 1, "tool declaration byte"))
	if r.err == nil && !utf8.Valid(raw) {
		r.err = fmt.Errorf("governed tool declaration is not valid UTF-8")
	}
	return string(raw)
}
