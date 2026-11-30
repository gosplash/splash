package compiler

import (
	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/ir"
)

// EmitGovernedVM encodes the verified application's inventory batch program.
// The returned bytes describe execution and require separate authentication.
func (v *VerifiedProgram) EmitGovernedVM() ([]byte, error) {
	executable, err := v.lowerBytecode()
	if err != nil {
		return nil, err
	}
	return bytecode.EncodeGovernedApplication(executable)
}

// EmitGovernedVMTool encodes one exact verified inventory lookup declaration.
// The tool artifact does not carry a role or a grant for later invocation.
func (v *VerifiedProgram) EmitGovernedVMTool(declaration AuthorityFunctionID) ([]byte, error) {
	executable, err := v.lowerVMToolBytecode(ir.ToolDeclaration(declaration), ir.InventoryLookupTool)
	if err != nil {
		return nil, err
	}
	return bytecode.EncodeGovernedApplication(executable)
}

// EmitGovernedVMBatchTool encodes one exact checked inventory order export.
// The compiler establishes its shape and effects. The host authenticates the
// artifact, supplies the order and obtains an independent durable approval.
func (v *VerifiedProgram) EmitGovernedVMBatchTool(declaration AuthorityFunctionID) ([]byte, error) {
	if v == nil || v.verified == nil {
		return nil, ErrUnverifiedProgram
	}
	if !v.effectsComplete {
		return nil, errGovernedEffectCoverage
	}
	executable, err := v.lowerVMToolBytecode(ir.ToolDeclaration(declaration), ir.InventoryBatchOrderTool)
	if err != nil {
		return nil, err
	}
	return bytecode.EncodeGovernedBatchTool(executable)
}
