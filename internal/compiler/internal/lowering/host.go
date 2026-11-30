package lowering

import (
	"slices"

	"gosplash.dev/splash/internal/ast"
	"gosplash.dev/splash/internal/hostops"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/types"
)

func (b *functionBuilder) hostCall(call *ast.CallExpr, op ir.Instruction, descriptor hostops.Descriptor) (int, error) {
	imp := ir.HostImportFor(descriptor)
	parameters := imp.Parameters()
	signature, ok := b.module.Types[call.Callee].(*types.FunctionType)
	if !ok || len(signature.Params) != len(parameters) || len(call.Args) != len(parameters) ||
		b.kinds.value(signature.Return) != imp.Result || op.Type != imp.Result {
		return -1, unsupported(call.Pos(), "VM requires a checked host call signature")
	}
	arguments := make([]int, len(parameters))
	for index, parameter := range parameters {
		arg := call.Args[index]
		if b.kinds.value(signature.Params[index]) != parameter || b.kinds.value(b.module.Types[arg]) != parameter {
			return -1, unsupported(arg.Pos(), "VM requires the exact host operand type")
		}
		argument, err := b.valueAs(arg, parameter)
		if err != nil {
			return -1, err
		}
		arguments[index] = argument
	}
	index := slices.Index(b.kinds.hostImports, imp)
	if index < 0 {
		index = len(b.kinds.hostImports)
		b.kinds.hostImports = append(b.kinds.hostImports, imp)
	}
	op.Op, op.Index, op.Args = ir.HostCall, index, arguments
	return b.emit(op), nil
}
