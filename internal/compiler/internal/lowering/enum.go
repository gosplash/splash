package lowering

import (
	"gosplash.dev/splash/internal/ast"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/typechecker"
)

func enumFor(module *typechecker.TypedFile, declaration *ast.EnumDecl, kinds *valueKinds) (ir.Enum, error) {
	enum := ir.Enum{VariantCount: uint32(len(declaration.Variants))}
	for index, variant := range declaration.Variants {
		if variant.Payload == nil {
			continue
		}
		kind := kinds.annotation(module, variant.Payload)
		if !ir.IsPrimitiveValue(kind) && (kind < ir.RecordBase || kind >= ir.EnumBase) {
			return ir.Enum{}, unsupported(variant.Pos, "VM enum payload requires a scalar or a plain nominal record")
		}
		if enum.Payloads == nil {
			enum.Payloads = make([]ir.Kind, len(declaration.Variants))
		}
		enum.Payloads[index] = kind
	}
	return enum, nil
}

func (b *functionBuilder) matchEnum(expr *ast.MatchExpr, result ir.Kind) (int, error) {
	declaration := b.module.ExhaustiveMatches[expr]
	kind := b.kinds.enums[declaration]
	if kind == 0 || result == 0 || result == ir.Void || len(expr.Arms) != len(declaration.Variants) {
		return -1, unsupported(expr.Pos(), "VM requires a checked exhaustive enum match and a supported result type")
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
		pattern, ok := b.module.EnumPatterns[arm.Pattern]
		variant := pattern.Variant
		if !ok || variant.Declaration != declaration {
			return -1, unsupported(arm.Pos, "VM requires a checked variant pattern of the subject enum")
		}
		next := -1
		if index+1 < len(expr.Arms) {
			loaded := b.emit(ir.Instruction{Op: ir.Load, Type: kind, Index: subjectSlot, Source: arm.Pos})
			var test int
			if variant.Payload == nil {
				tag := b.emit(ir.Instruction{Op: ir.EnumConst, Type: kind, Index: variant.Index, Source: arm.Pos})
				test = b.emit(ir.Instruction{Op: ir.EnumEqual, Type: ir.Bool, Args: []int{loaded, tag}, Source: arm.Pos})
			} else {
				test = b.emit(ir.Instruction{Op: ir.EnumIs, Type: ir.Bool, Index: variant.Index, Args: []int{loaded}, Source: arm.Pos})
			}
			selected := b.addBlock()
			next = b.addBlock()
			b.terminate(ir.Terminator{Op: ir.Branch, Value: test, Target: selected, Else: next, Source: arm.Pos})
			b.current = selected
		}
		// The final arm covers the sole remaining ordinal. All compiled enum
		// constructors and host values have already established valid ordinals.
		if pattern.Binding != nil {
			payload := b.kinds.value(variant.Payload)
			if payload == 0 {
				return -1, unsupported(arm.Pos, "VM requires a supported matched payload type")
			}
			loaded := b.emit(ir.Instruction{Op: ir.Load, Type: kind, Index: subjectSlot, Source: arm.Pos})
			value := b.emit(ir.Instruction{Op: ir.EnumPayload, Type: payload, Index: variant.Index, Args: []int{loaded}, Source: arm.Pos})
			slot := len(b.fn.Locals)
			b.fn.Locals = append(b.fn.Locals, payload)
			b.slots[typechecker.LocalBinding{Match: pattern.Binding}] = slot
			b.emit(ir.Instruction{Op: ir.Store, Type: ir.Void, Index: slot, Args: []int{value}, Source: arm.Pos})
		}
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
