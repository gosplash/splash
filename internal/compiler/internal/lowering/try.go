package lowering

import (
	"gosplash.dev/splash/internal/ast"
	"gosplash.dev/splash/internal/ir"
)

func (b *functionBuilder) tryResult(expr *ast.UnaryExpr, successType ir.Kind) (int, error) {
	operandKind := b.kinds.value(b.module.Types[expr.Operand])
	input, foundInput := ir.EnumFor(b.kinds.enumSchemas, operandKind)
	output, foundOutput := ir.EnumFor(b.kinds.enumSchemas, b.fn.Result)
	if !b.module.ResultPropagations[expr] || !foundInput || !foundOutput ||
		input.VariantCount != 2 || output.VariantCount != 2 ||
		input.VariantPayload(0) != successType || input.VariantPayload(1) == 0 ||
		input.VariantPayload(1) != output.VariantPayload(1) {
		return -1, unsupported(expr.Pos(), "VM requires checked Result propagation with the same error payload type")
	}
	value, err := b.valueAs(expr.Operand, operandKind)
	if err != nil {
		return -1, err
	}
	source := expr.Pos()
	slot := len(b.fn.Locals)
	b.fn.Locals = append(b.fn.Locals, operandKind)
	b.emit(ir.Instruction{Op: ir.Store, Type: ir.Void, Index: slot, Args: []int{value}, Source: source})
	ok := b.emit(ir.Instruction{Op: ir.EnumIs, Type: ir.Bool, Index: 0, Args: []int{value}, Source: source})
	success, failure := b.addBlock(), b.addBlock()
	b.terminate(ir.Terminator{Op: ir.Branch, Value: ok, Target: success, Else: failure, Source: source})

	b.current = failure
	failed := b.emit(ir.Instruction{Op: ir.Load, Type: operandKind, Index: slot, Source: source})
	if operandKind != b.fn.Result {
		payload := b.emit(ir.Instruction{
			Op: ir.EnumPayload, Type: input.VariantPayload(1), Index: 1, Args: []int{failed}, Source: source,
		})
		failed = b.emit(ir.Instruction{
			Op: ir.MakeEnum, Type: b.fn.Result, Index: 1, Args: []int{payload}, Source: source,
		})
	}
	b.terminate(ir.Terminator{Op: ir.Return, Value: failed, Source: source})

	b.current = success
	passed := b.emit(ir.Instruction{Op: ir.Load, Type: operandKind, Index: slot, Source: source})
	return b.emit(ir.Instruction{Op: ir.EnumPayload, Type: successType, Index: 0, Args: []int{passed}, Source: source}), nil
}
