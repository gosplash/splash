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
	// GovernedBatchToolArtifactProfile uses the V1 frame with a four-Int batch tool.
	GovernedBatchToolArtifactProfile                 = 3
	governedBatchToolProfile         artifactProfile = GovernedBatchToolArtifactProfile
	governedToolEntry                                = 0xffff
	wireHostCall                                     = 36
	wireInventoryLookup                              = 1
	wireInventoryBatch                               = 2
	maxGovernedToolPath                              = 1024
	maxGovernedToolName                              = 128
)

// In V1 these operation IDs permanently denote the exact version 1 contracts.
var governedImports = [...]ir.HostImport{
	wireInventoryLookup: ir.HostImportFor(hostops.InventoryLookup()),
	wireInventoryBatch:  ir.HostImportFor(hostops.InventoryReserveBatch()),
}

// EncodeGovernedApplication serializes a validated governed inventory program.
// Authentication of the emitted bytes and runtime grants are separate concerns.
func EncodeGovernedApplication(program Program) ([]byte, error) {
	return encodeGoverned(program, governedArtifactProfile)
}

// EncodeGovernedBatchTool serializes one validated inventory batch order export.
func EncodeGovernedBatchTool(program Program) ([]byte, error) {
	return encodeGoverned(program, governedBatchToolProfile)
}

func encodeGoverned(program Program, profile artifactProfile) ([]byte, error) {
	if err := checkArtifactTableBounds(program); err != nil {
		return nil, err
	}
	if err := checkGovernedMetadata(program, profile); err != nil {
		return nil, err
	}
	return encodeArtifact(program, profile)
}

// DecodeGovernedApplication validates the representation and returns bytecode.
// Decoding alone conveys no trust in its provenance or authority to run it.
func DecodeGovernedApplication(source io.Reader) (Program, error) {
	return decodeArtifact(source, governedArtifactProfile)
}

// DecodeGovernedBatchTool validates the batch tool representation. Admission by
// a trusted host still requires authentication of the exact bytes and export.
func DecodeGovernedBatchTool(source io.Reader) (Program, error) {
	return decodeArtifact(source, governedBatchToolProfile)
}

func (profile artifactProfile) governed() bool {
	return profile == governedArtifactProfile || profile == governedBatchToolProfile
}

func governedOperation(imp ir.HostImport) uint8 {
	for _, id := range [...]uint8{wireInventoryLookup, wireInventoryBatch} {
		if imp == governedImports[id] {
			return id
		}
	}
	return 0
}

func checkGovernedMetadata(program Program, profile artifactProfile) error {
	if len(program.HostImports) != 1 {
		return fmt.Errorf("governed bytecode requires one inventory import")
	}
	if len(program.SourceApprovalGates) != 0 || program.SourceApprovalCapture != "" {
		return fmt.Errorf("governed bytecode version 1 does not support source approval metadata")
	}
	owner := -1
	operation := governedOperation(program.HostImports[0])
	if profile == governedBatchToolProfile {
		if operation != wireInventoryBatch || program.Entry != -1 || len(program.ToolExports) != 1 ||
			program.ToolExports[0].ABI != ir.InventoryBatchOrderTool {
			return fmt.Errorf("governed batch tool requires one batch order export, the batch import and no main entry")
		}
		owner = program.ToolExports[0].Function
	} else {
		switch operation {
		case wireInventoryLookup:
			if program.Entry != -1 || len(program.ToolExports) != 1 || program.ToolExports[0].ABI != ir.InventoryLookupTool {
				return fmt.Errorf("governed lookup requires one tool export and no main entry")
			}
			owner = program.ToolExports[0].Function
		case wireInventoryBatch:
			if program.Entry < 0 || len(program.ToolExports) != 0 {
				return fmt.Errorf("governed batch requires a main entry without tool exports")
			}
		default:
			return fmt.Errorf("unsupported governed inventory contract or signature")
		}
	}
	if len(program.ToolExports) != 0 && !validGovernedToolDeclaration(program.ToolExports[0].Declaration) {
		return fmt.Errorf("invalid governed tool declaration")
	}
	for index, fn := range program.Functions {
		if fn.SourceApproval != (ir.SourceDeclaration{}) {
			return fmt.Errorf("governed bytecode version 1 does not support source approval metadata")
		}
		if index != owner && fn.Tool != (ir.ToolDeclaration{}) {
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
	abi := ir.InventoryLookupTool
	if r.profile == governedBatchToolProfile {
		if operation != wireInventoryBatch {
			r.err = fmt.Errorf("governed batch tool requires the batch import")
			return
		}
		abi = ir.InventoryBatchOrderTool
	}
	if operation == wireInventoryLookup || r.profile == governedBatchToolProfile {
		export := ir.ToolExport{
			Function: int(r.u16()), ABI: abi, Parameter: r.kind(), Result: r.kind(),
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
	r.err = checkGovernedMetadata(*program, r.profile)
}

func (r *closedReader) governedText(maximum int) string {
	raw := r.take(r.count(maximum, 1, "tool declaration byte"))
	if r.err == nil && !utf8.Valid(raw) {
		r.err = fmt.Errorf("governed tool declaration is not valid UTF-8")
	}
	return string(raw)
}
