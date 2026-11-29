package typechecker

import (
	"slices"

	"gosplash.dev/splash/internal/ast"
	"gosplash.dev/splash/internal/diagnostic"
	"gosplash.dev/splash/internal/effects"
	"gosplash.dev/splash/internal/token"
	"gosplash.dev/splash/internal/types"
)

// EnumVariantRef identifies a variant in a checked, module-owned declaration.
type EnumVariantRef struct {
	Declaration *ast.EnumDecl
	Index       int
}

func (tc *TypeChecker) enumErrorf(pos token.Position, format string, args ...any) {
	tc.diags = append(tc.diags, diagnostic.Errorf(pos, format, args...).WithCode(diagnostic.InvalidEnumExpression))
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
		tc.enumErrorf(expr.Pos(), "enum variant selection requires a static member")
	case index < 0:
		tc.enumErrorf(expr.Pos(), "enum %s has no variant %q", enum.TypeName(), expr.Member)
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
		return tc.markOpaqueMatch(expr.Pos(), facts, diagnostics)
	}
	if enumNamespace(expr.Subject, subject, env, typed) != nil {
		tc.enumErrorf(expr.Subject.Pos(), "enum type %s is not a value", enum.TypeName())
	}
	legacy := slices.ContainsFunc(expr.Arms, func(arm ast.MatchArm) bool {
		_, binding := arm.Pattern.(*ast.Ident)
		return binding
	})
	if !legacy {
		if typed.UnitMatches == nil {
			typed.UnitMatches = make(map[*ast.MatchExpr]*ast.EnumDecl)
		}
		typed.UnitMatches[expr] = enum.Declaration
	}
	seen := make([]bool, len(enum.Declaration.Variants))
	var result types.Type
	// Variant-only matches contribute every arm to source verification.
	// With legacy patterns, probe only the explicit variant arms for errors.
	for _, arm := range expr.Arms {
		member, memberPattern := arm.Pattern.(*ast.MemberExpr)
		if legacy && !memberPattern {
			continue
		}
		tc.checkExpr(arm.Pattern, env, typed, typeParams)
		variant, resolved := typed.EnumVariants[member]
		if legacy && !resolved {
			continue
		}
		body := tc.checkExpr(arm.Body, env, typed, typeParams)
		switch {
		case !resolved:
			tc.enumErrorf(arm.Pos, "match pattern must name a unit enum variant")
		case variant.Declaration != enum.Declaration:
			tc.enumErrorf(arm.Pos, "match pattern belongs to a different enum")
		case seen[variant.Index]:
			tc.enumErrorf(arm.Pos, "duplicate match pattern for %q", member.Member)
		default:
			seen[variant.Index] = true
		}
		if legacy {
			continue
		}
		if !resolvedMatchResult(body) {
			tc.markEffectGap(arm.Body.Pos(), "unresolved match arm result")
		} else if body == types.Void {
			tc.enumErrorf(arm.Body.Pos(), "match arms must produce a value")
		} else if result == nil {
			result = body
		} else if !body.IsAssignableTo(result) || !result.IsAssignableTo(body) {
			tc.enumErrorf(arm.Body.Pos(), "cannot use %s as match arm result of type %s", body.TypeName(), result.TypeName())
		}
	}
	if legacy {
		return tc.markOpaqueMatch(expr.Pos(), facts, diagnostics)
	}
	for index, covered := range seen {
		if !covered {
			tc.enumErrorf(expr.Pos(), "nonexhaustive match, missing %s.%s", enum.TypeName(), enum.Declaration.Variants[index].Name)
			return types.Unknown
		}
	}
	if result == nil {
		return types.Unknown
	}
	if len(tc.diags) == diagnostics && len(tc.currentFacts.Gaps) == len(facts.Gaps) {
		if typed.ExhaustiveMatches == nil {
			typed.ExhaustiveMatches = make(map[*ast.MatchExpr]*ast.EnumDecl)
		}
		typed.ExhaustiveMatches[expr] = enum.Declaration
	}
	return result
}

// Legacy matches have no analyzed binding scope. Retain specific enum
// errors from the probe while leaving the match opaque to policy and lowering.
func (tc *TypeChecker) markOpaqueMatch(pos token.Position, facts effects.FunctionFacts, diagnostics int) types.Type {
	*tc.currentFacts = facts
	keep := tc.diags[:diagnostics]
	for _, diag := range tc.diags[diagnostics:] {
		if diag.Code == diagnostic.InvalidEnumExpression {
			keep = append(keep, diag)
		}
	}
	tc.diags = keep
	tc.markEffectGap(pos, "unsupported expression")
	return types.Unknown
}

func resolvedMatchResult(typ types.Type) bool {
	switch typ := typ.(type) {
	case *types.OptionalType:
		return resolvedMatchResult(typ.Inner)
	case *types.ListType:
		return resolvedMatchResult(typ.Element)
	case *types.ResultType:
		return resolvedMatchResult(typ.Ok) && resolvedMatchResult(typ.Err)
	case *types.FunctionType:
		for _, param := range typ.Params {
			if !resolvedMatchResult(param) {
				return false
			}
		}
		return typ.Return == nil || resolvedMatchResult(typ.Return)
	default:
		return typ != nil && typ != types.Unknown
	}
}
