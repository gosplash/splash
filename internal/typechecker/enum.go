package typechecker

import (
	"slices"

	"gosplash.dev/splash/internal/ast"
	"gosplash.dev/splash/internal/effects"
	"gosplash.dev/splash/internal/types"
)

// EnumVariantRef identifies a variant in a checked, module-owned declaration.
type EnumVariantRef struct {
	Declaration *ast.EnumDecl
	Index       int
}

// Inspect detached defaults for newly defined match semantics. Keep their
// ordinary enum references, diagnostics and effects outside the executable
// capture. Go historically ignored those defaults.
func (tc *TypeChecker) inspectEnumDefault(expr ast.Expr, env *Env, typed *TypedFile, typeParams map[string]types.Type) {
	if expr == nil || literalDefault(expr) {
		return
	}
	inspection := *tc
	inspection.diags = nil
	inspection.currentFacts = &effects.FunctionFacts{}
	capture := newTypedFile(typed.File)
	inspection.checkExpr(expr, env, capture, typeParams)
	for match := range capture.ExhaustiveMatches {
		if typed.FirstDefaultUnitMatch == nil || match.Pos().Offset < typed.FirstDefaultUnitMatch.Pos().Offset {
			typed.FirstDefaultUnitMatch = match
		}
	}
}

// The transitional Go representation accepts nil as an interface value.
// Leave the literal unresolved so VM admission can reject it.
func acceptsGoNilEnum(expr ast.Expr, expected types.Type) bool {
	_, enum := expected.(*types.EnumType)
	_, none := expr.(*ast.NoneLiteral)
	return enum && none
}

// enumNamespace distinguishes a type reference from a value of that type.
func enumNamespace(expr ast.Expr, typ types.Type, env *Env, typed *TypedFile) *types.EnumType {
	enum, ok := typ.(*types.EnumType)
	if !ok {
		return nil
	}
	switch ref := expr.(type) {
	case *ast.Ident:
		if b, ok := env.lookup(ref.Name); ok && b.enum == enum.Declaration {
			return enum
		}
	case *ast.MemberExpr:
		if id, ok := ref.Object.(*ast.Ident); ok {
			if _, module := typed.Types[id].(*types.ModuleType); module {
				if b, ok := env.lookup(id.Name); ok && b.local == (LocalBinding{}) {
					return enum
				}
			}
		}
	}
	return nil
}

func (tc *TypeChecker) checkEnumVariant(expr *ast.MemberExpr, enum *types.EnumType, typed *TypedFile) types.Type {
	index := slices.IndexFunc(enum.Declaration.Variants, func(variant ast.EnumVariant) bool {
		return variant.Name == expr.Member
	})
	switch {
	case expr.Optional:
		tc.errorf(expr.Pos(), "enum variant selection requires a static member")
	case index < 0:
		tc.errorf(expr.Pos(), "enum %s has no variant %q", enum.TypeName(), expr.Member)
	case enum.Declaration.Variants[index].Payload != nil:
		tc.errorf(expr.Pos(), "enum variant %q has a payload", expr.Member)
	default:
		if typed.EnumVariants == nil {
			typed.EnumVariants = make(map[*ast.MemberExpr]EnumVariantRef)
		}
		typed.EnumVariants[expr] = EnumVariantRef{Declaration: enum.Declaration, Index: index}
		return enum
	}
	// Keep the owning type on the invalid expression so a match can
	// report the bad constructor without treating it as a legacy subject.
	return enum
}

func (tc *TypeChecker) checkMatch(expr *ast.MatchExpr, env *Env, typed *TypedFile, typeParams map[string]types.Type) types.Type {
	facts, diagnostics := *tc.currentFacts, len(tc.diags)
	subject := tc.checkExprInContext(expr.Subject, env, typed, typeParams, true)
	enum, isEnum := subject.(*types.EnumType)
	unitEnum := isEnum && len(enum.Declaration.Variants) != 0 &&
		!slices.ContainsFunc(enum.Declaration.Variants, func(variant ast.EnumVariant) bool { return variant.Payload != nil })
	if !unitEnum {
		// The subject probe establishes which match form is supported.
		// Legacy patterns can introduce bindings, so their arms and
		// execution remain incomplete for source policy verification.
		*tc.currentFacts = facts
		tc.diags = tc.diags[:diagnostics]
		tc.markEffectGap(expr.Pos(), "unsupported expression")
		return types.Unknown
	}
	if enumNamespace(expr.Subject, subject, env, typed) != nil {
		tc.errorf(expr.Subject.Pos(), "enum type %s is not a value", enum.TypeName())
	}
	seen := make([]bool, len(enum.Declaration.Variants))
	var result types.Type
	// Every arm contributes evidence to source verification, regardless of
	// whether its body can execute in a particular invocation.
	for _, arm := range expr.Arms {
		if id, ok := arm.Pattern.(*ast.Ident); !ok || id.Name != "_" {
			tc.checkExpr(arm.Pattern, env, typed, typeParams)
		}
		body := tc.checkExpr(arm.Body, env, typed, typeParams)
		member, _ := arm.Pattern.(*ast.MemberExpr)
		variant, resolved := typed.EnumVariants[member]
		switch {
		case !resolved:
			tc.errorf(arm.Pos, "match pattern must name a unit enum variant")
		case variant.Declaration != enum.Declaration:
			tc.errorf(arm.Pos, "match pattern belongs to a different enum")
		case seen[variant.Index]:
			tc.errorf(arm.Pos, "duplicate match pattern for %q", member.Member)
		default:
			seen[variant.Index] = true
		}
		if body == types.Unknown {
			tc.markEffectGap(arm.Body.Pos(), "unresolved match arm result")
		} else if body == types.Void {
			tc.errorf(arm.Body.Pos(), "match arms must produce a value")
		} else if result == nil {
			result = body
		} else if !body.IsAssignableTo(result) || !result.IsAssignableTo(body) {
			tc.typeMismatch(arm.Body.Pos(), result, body, "cannot use %s as match arm result of type %s")
		}
	}
	for index, covered := range seen {
		if !covered {
			tc.errorf(expr.Pos(), "nonexhaustive match, missing %s.%s", enum.TypeName(), enum.Declaration.Variants[index].Name)
			return types.Unknown
		}
	}
	if result == nil {
		return types.Unknown
	}
	if typed.ExhaustiveMatches == nil {
		typed.ExhaustiveMatches = make(map[*ast.MatchExpr]*ast.EnumDecl)
	}
	typed.ExhaustiveMatches[expr] = enum.Declaration
	return result
}
