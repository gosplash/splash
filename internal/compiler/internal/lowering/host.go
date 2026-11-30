package lowering

import (
	"slices"

	"gosplash.dev/splash/internal/ast"
	"gosplash.dev/splash/internal/hostops"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/types"
)

func (b *functionBuilder) hostCall(call *ast.CallExpr, op ir.Instruction, descriptor hostops.Descriptor) (int, error) {
	signature, ok := b.module.Types[call.Callee].(*types.FunctionType)
	if !ok || len(signature.Params) != 1 || len(call.Args) != 1 {
		return -1, unsupported(call.Pos(), "VM requires a checked host call signature")
	}
	imp := ir.HostImport{
		Contract: descriptor.Contract, Capability: descriptor.Capability,
		Parameter: b.kinds.value(signature.Params[0]), Result: b.kinds.value(signature.Return),
	}
	if !imp.IsInventoryLookup() || op.Type != imp.Result || b.kinds.value(b.module.Types[call.Args[0]]) != imp.Parameter {
		return -1, unsupported(call.Pos(), "VM requires the exact inventory.lookup contract and operand types")
	}
	argument, err := b.valueAs(call.Args[0], imp.Parameter)
	if err != nil {
		return -1, err
	}
	index := slices.Index(b.kinds.hostImports, imp)
	if index < 0 {
		index = len(b.kinds.hostImports)
		b.kinds.hostImports = append(b.kinds.hostImports, imp)
	}
	op.Op, op.Index, op.Args = ir.HostCall, index, []int{argument}
	return b.emit(op), nil
}
