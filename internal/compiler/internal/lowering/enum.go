package lowering

import (
	"gosplash.dev/splash/internal/ast"
	"gosplash.dev/splash/internal/ir"
)

func (b *functionBuilder) matchEnum(expr *ast.MatchExpr, result ir.Kind) (int, error) {
	declaration := b.module.ExhaustiveMatches[expr]
	kind := b.kinds.enums[declaration]
	if kind == 0 || result == 0 || result == ir.Void || len(expr.Arms) != len(declaration.Variants) {
		return -1, unsupported(expr.Pos(), "VM requires a checked exhaustive unit enum match and a supported result type")
	}
	subject, err := b.valueAs(expr.Subject, kind)
	if err != nil {
		return -1, err
	}
	source := expr.Pos()
	subjectSlot := len(b.fn.Locals)
	resultSlot := subjectSlot + 1
	b.fn.Locals = append(b.fn.Locals, kind, result)
	b.emit(ir.Instruction{Op: ir.Store, Type: ir.Void, Index: subjectSlot, Args: []int{subject}, Source: source})
	join := b.addBlock()
	for index, arm := range expr.Arms {
		pattern, _ := arm.Pattern.(*ast.MemberExpr)
		variant, ok := b.module.EnumVariants[pattern]
		if !ok || variant.Declaration != declaration {
			return -1, unsupported(arm.Pos, "VM requires a checked unit variant pattern of the subject enum")
		}
		next := -1
		if index+1 < len(expr.Arms) {
			loaded := b.emit(ir.Instruction{Op: ir.Load, Type: kind, Index: subjectSlot, Source: arm.Pos})
			tag := b.emit(ir.Instruction{Op: ir.EnumConst, Type: kind, Index: variant.Index, Source: arm.Pos})
			test := b.emit(ir.Instruction{Op: ir.EnumEqual, Type: ir.Bool, Args: []int{loaded, tag}, Source: arm.Pos})
			selected := b.addBlock()
			next = b.addBlock()
			b.terminate(ir.Terminator{Op: ir.Branch, Value: test, Target: selected, Else: next, Source: arm.Pos})
			b.current = selected
		}
		// The final arm covers the sole remaining ordinal. All compiled enum
		// constructors and host values have already established valid ordinals.
		value, err := b.valueAs(arm.Body, result)
		if err != nil {
			return -1, err
		}
		b.emit(ir.Instruction{Op: ir.Store, Type: ir.Void, Index: resultSlot, Args: []int{value}, Source: arm.Pos})
		b.terminate(ir.Terminator{Op: ir.Jump, Target: join, Source: arm.Pos})
		b.current = next
	}
	b.current = join
	return b.emit(ir.Instruction{Op: ir.Load, Type: result, Index: resultSlot, Source: source}), nil
}
