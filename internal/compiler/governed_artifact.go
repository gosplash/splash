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
	executable, err := v.lowerVMToolBytecode(ir.ToolDeclaration(declaration))
	if err != nil {
		return nil, err
	}
	return bytecode.EncodeGovernedApplication(executable)
}
