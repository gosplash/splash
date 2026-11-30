package lowering

import (
	"gosplash.dev/splash/internal/ast"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/typechecker"
	"gosplash.dev/splash/internal/types"
)

func enumFor(module *typechecker.TypedFile, declaration *ast.EnumDecl, kinds *valueKinds) (ir.Enum, error) {
	enum := ir.Enum{VariantCount: uint32(len(declaration.Variants))}
	for index, variant := range declaration.Variants {
		if variant.Payload == nil {
			continue
		}
		named, ok := variant.Payload.(*ast.NamedTypeExpr)
		if !ok || len(named.TypeArgs) != 0 {
			return ir.Enum{}, unsupported(variant.Pos, "VM enum payload requires a scalar or a plain nominal record")
		}
		kind := kinds.annotation(module, named)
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

func (kinds *valueKinds) result(result *types.ResultType) ir.Kind {
	if result.ErasedTypeArguments {
		return 0
	}
	var pair [2]ir.Kind
	for i, payload := range []types.Type{result.Ok, result.Err} {
		switch payload := payload.(type) {
		case *types.PrimitiveType:
			pair[i] = kinds.value(payload)
			if !ir.IsPrimitiveValue(pair[i]) {
				return 0
			}
		case *types.NamedType:
			pair[i] = kinds.records[payload.Declaration]
			if pair[i] == 0 || payload.ErasedTypeArguments {
				return 0
			}
		default:
			return 0
		}
	}
	if kind := kinds.results[pair]; kind != 0 {
		return kind
	}
	kind := ir.EnumKind(len(kinds.enumSchemas))
	if kind != 0 {
		if kinds.results == nil {
			kinds.results = make(map[[2]ir.Kind]ir.Kind)
		}
		kinds.results[pair] = kind
		kinds.enumSchemas = append(kinds.enumSchemas, ir.Enum{VariantCount: 2, Payloads: pair[:]})
	}
	return kind
}

func (b *functionBuilder) makeVariant(call *ast.CallExpr, op ir.Instruction, index int, payload ir.Kind) (int, error) {
	if len(call.Args) != 1 || payload == 0 || b.kinds.value(b.module.Types[call.Args[0]]) != payload {
		return -1, unsupported(call.Pos(), "VM requires the exact constructor payload type")
	}
	value, err := b.valueAs(call.Args[0], payload)
	if err != nil {
		return -1, err
	}
	op.Op, op.Index, op.Args = ir.MakeEnum, index, []int{value}
	return b.emit(op), nil
}

func (b *functionBuilder) matchVariants(expr *ast.MatchExpr, result ir.Kind) (int, error) {
	expected := b.module.ExhaustiveMatches[expr]
	kind := b.kinds.value(b.module.Types[expr.Subject])
	if expected == 0 || !ir.IsEnumKind(kind) || result == 0 || result == ir.Void || len(expr.Arms) != expected {
		return -1, unsupported(expr.Pos(), "VM requires a checked exhaustive variant match and a supported result type")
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
		pattern, ok := b.module.MatchPatterns[arm.Pattern]
		if !ok {
			return -1, unsupported(arm.Pos, "VM requires a checked variant pattern of the subject")
		}
		next := -1
		if index+1 < len(expr.Arms) {
			loaded := b.emit(ir.Instruction{Op: ir.Load, Type: kind, Index: subjectSlot, Source: arm.Pos})
			var test int
			if pattern.Payload == nil {
				tag := b.emit(ir.Instruction{Op: ir.EnumConst, Type: kind, Index: pattern.Index, Source: arm.Pos})
				test = b.emit(ir.Instruction{Op: ir.EnumEqual, Type: ir.Bool, Args: []int{loaded, tag}, Source: arm.Pos})
			} else {
				test = b.emit(ir.Instruction{Op: ir.EnumIs, Type: ir.Bool, Index: pattern.Index, Args: []int{loaded}, Source: arm.Pos})
			}
			selected := b.addBlock()
			next = b.addBlock()
			b.terminate(ir.Terminator{Op: ir.Branch, Value: test, Target: selected, Else: next, Source: arm.Pos})
			b.current = selected
		}
		// The final arm covers the sole remaining ordinal. All compiled enum
		// constructors and host values have already established valid ordinals.
		if pattern.Binding != nil {
			payload := b.kinds.value(pattern.Payload)
			if payload == 0 {
				return -1, unsupported(arm.Pos, "VM requires a supported matched payload type")
			}
			loaded := b.emit(ir.Instruction{Op: ir.Load, Type: kind, Index: subjectSlot, Source: arm.Pos})
			value := b.emit(ir.Instruction{Op: ir.EnumPayload, Type: payload, Index: pattern.Index, Args: []int{loaded}, Source: arm.Pos})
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
