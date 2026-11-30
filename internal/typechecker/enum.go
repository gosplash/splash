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
	Payload     types.Type
}

// EnumPattern records the resolved variant and optional lexical binding.
type EnumPattern struct {
	Variant EnumVariantRef
	Binding *ast.Ident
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

func (tc *TypeChecker) checkEnumDecl(decl *ast.EnumDecl, typed *TypedFile) {
	enum, _ := typed.Types[decl].(*types.EnumType)
	if enum == nil {
		return
	}
	for index, variant := range decl.Variants {
		if variant.Payload == nil {
			continue
		}
		if enum.Payloads == nil {
			enum.Payloads = make([]types.Type, len(decl.Variants))
		}
		payload := tc.resolveTypeExpr(variant.Payload, nil, false)
		enum.Payloads[index] = payload
		typed.Types[variant.Payload] = payload
	}
}

func supportsEnumPayload(syntax ast.TypeExpr, payload types.Type) bool {
	named, ok := syntax.(*ast.NamedTypeExpr)
	if !ok || len(named.TypeArgs) != 0 {
		return false
	}
	switch payload {
	case types.Int, types.Bool, types.String:
		return true
	}
	record, ok := payload.(*types.NamedType)
	return ok && record.Declaration != nil && len(record.Declaration.TypeParams) == 0
}

func (tc *TypeChecker) checkEnumVariant(expr *ast.MemberExpr, enum *types.EnumType, typed *TypedFile, context exprContext) types.Type {
	index := slices.IndexFunc(enum.Declaration.Variants, func(variant ast.EnumVariant) bool {
		return variant.Name == expr.Member
	})
	var payload types.Type
	if index >= 0 && enum.Payloads != nil {
		payload = enum.Payloads[index]
	}
	switch {
	case expr.Optional:
		tc.enumErrorf(expr.Pos(), "enum variant selection requires a static member")
	case index < 0:
		tc.enumErrorf(expr.Pos(), "enum %s has no variant %q", enum.TypeName(), expr.Member)
	case payload != nil && context != patternExpr && !supportsEnumPayload(enum.Declaration.Variants[index].Payload, payload):
		tc.errorf(expr.Pos(), "enum variant %q has a payload outside the supported subset", expr.Member)
	case payload != nil && context != calleeExpr && context != patternExpr:
		tc.enumErrorf(expr.Pos(), "enum variant %q has a payload and requires one argument", expr.Member)
	default:
		if typed.EnumVariants == nil {
			typed.EnumVariants = make(map[*ast.MemberExpr]EnumVariantRef)
		}
		typed.EnumVariants[expr] = EnumVariantRef{Declaration: enum.Declaration, Index: index, Payload: payload}
	}
	// Keep the owning type on invalid expressions so the match checker
	// can report the bad variant rather than assuming an opaque subject.
	return enum
}

func (tc *TypeChecker) checkEnumConstructor(call *ast.CallExpr, member *ast.MemberExpr, variant EnumVariantRef, args []types.Type, typed *TypedFile) {
	switch {
	case variant.Payload == nil:
		tc.enumErrorf(call.Pos(), "unit enum variant %q is a value and cannot be called", member.Member)
	case len(call.TypeArgs) != 0 || len(args) != 1:
		tc.enumErrorf(call.Pos(), "enum variant %q requires exactly one payload argument and no type arguments", member.Member)
	case args[0] == types.Unknown || !args[0].IsAssignableTo(variant.Payload):
		tc.enumErrorf(call.Args[0].Pos(), "enum variant %q requires the exact declared payload type %s, got %s",
			member.Member, variant.Payload.TypeName(), args[0].TypeName())
	default:
		if record, ok := args[0].(*types.NamedType); ok && record.ErasedTypeArguments {
			tc.enumErrorf(call.Args[0].Pos(), "enum variant %q payload argument has unresolved type arguments", member.Member)
			return
		}
		if typed.EnumConstructors == nil {
			typed.EnumConstructors = make(map[*ast.CallExpr]EnumVariantRef)
		}
		typed.EnumConstructors[call] = variant
	}
}

// checkEnumPattern resolves explicit variants before treating a pattern as
// legacy. A qualified call with the wrong variant or arity is still an error.
func (tc *TypeChecker) checkEnumPattern(expr ast.Expr, enum *types.EnumType, env *Env, typed *TypedFile, typeParams map[string]types.Type) (EnumPattern, bool) {
	member, _ := expr.(*ast.MemberExpr)
	call, called := expr.(*ast.CallExpr)
	nested := false
	if called {
		callee := call.Callee
		for {
			inner, ok := callee.(*ast.CallExpr)
			if !ok {
				break
			}
			nested = true
			callee = inner.Callee
		}
		member, _ = callee.(*ast.MemberExpr)
	}
	if member == nil {
		if _, binding := expr.(*ast.Ident); binding || enum.Payloads != nil {
			return EnumPattern{}, true
		}
		tc.checkExpr(expr, env, typed, typeParams)
		return EnumPattern{}, false
	}

	tc.checkExprInContext(member, env, typed, typeParams, patternExpr)
	variant, resolved := typed.EnumVariants[member]
	if !resolved {
		return EnumPattern{}, enum.Payloads != nil
	}
	if variant.Declaration != enum.Declaration {
		tc.enumErrorf(expr.Pos(), "match pattern belongs to a different enum")
		return EnumPattern{}, false
	}
	if !called {
		if variant.Payload != nil {
			tc.enumErrorf(expr.Pos(), "enum variant %q has a payload and its pattern requires one binding", member.Member)
			return EnumPattern{}, false
		}
		return EnumPattern{Variant: variant}, false
	}
	if variant.Payload == nil {
		tc.enumErrorf(expr.Pos(), "unit enum variant %q is a value and cannot be called", member.Member)
		return EnumPattern{}, false
	}
	if nested {
		tc.enumErrorf(expr.Pos(), "enum variant %q pattern cannot contain nested calls", member.Member)
		return EnumPattern{}, false
	}
	if len(call.Args) != 1 || len(call.TypeArgs) != 0 {
		tc.enumErrorf(expr.Pos(), "enum variant %q pattern requires exactly one payload argument and no type arguments", member.Member)
		return EnumPattern{}, false
	}
	bound, binding := call.Args[0].(*ast.Ident)
	if !binding || !supportsEnumPayload(enum.Declaration.Variants[variant.Index].Payload, variant.Payload) {
		return EnumPattern{}, true
	}
	if bound.Name == "_" {
		bound = nil
	}
	return EnumPattern{Variant: variant, Binding: bound}, false
}

func (tc *TypeChecker) checkMatch(expr *ast.MatchExpr, env *Env, typed *TypedFile, typeParams map[string]types.Type) types.Type {
	facts, diagnostics := *tc.currentFacts, len(tc.diags)
	subject := tc.checkExprInContext(expr.Subject, env, typed, typeParams, namespaceExpr)
	subjectFacts := *tc.currentFacts
	enum, isEnum := subject.(*types.EnumType)
	if !isEnum {
		return tc.markOpaqueMatch(expr.Pos(), facts, diagnostics)
	}
	legacy := len(enum.Declaration.Variants) == 0
	for index, payload := range enum.Payloads {
		if payload != nil && !supportsEnumPayload(enum.Declaration.Variants[index].Payload, payload) {
			legacy = true
			break
		}
	}
	if enumNamespace(expr.Subject, subject, env, typed) != nil {
		tc.enumErrorf(expr.Subject.Pos(), "enum type %s is not a value", enum.TypeName())
	}
	patterns := make([]EnumPattern, len(expr.Arms))
	hasCheckedArm := false
	for index, arm := range expr.Arms {
		pattern, opaque := tc.checkEnumPattern(arm.Pattern, enum, env, typed, typeParams)
		patterns[index] = pattern
		legacy = legacy || opaque
		hasCheckedArm = hasCheckedArm || pattern.Variant.Declaration != nil
	}
	keepCheckedArms := legacy && enum.Payloads != nil && hasCheckedArm
	if keepCheckedArms {
		// Pattern probes can see expressions the legacy lowering never evaluates.
		*tc.currentFacts = subjectFacts
	}
	if !legacy || keepCheckedArms {
		if typed.EnumMatches == nil {
			typed.EnumMatches = make(map[*ast.MatchExpr]*ast.EnumDecl)
		}
		typed.EnumMatches[expr] = enum.Declaration
	}
	seen := make([]bool, len(enum.Declaration.Variants))
	var result types.Type
	// Variant-only matches contribute every arm to source verification.
	// With legacy patterns, probe only the explicit variant arms for errors.
	for index, arm := range expr.Arms {
		pattern := patterns[index]
		variant := pattern.Variant
		if legacy && variant.Declaration == nil {
			continue
		}
		armEnv := env
		if pattern.Binding != nil {
			armEnv = NewEnv(env)
			armEnv.symbols[pattern.Binding.Name] = binding{typ: variant.Payload, local: LocalBinding{Match: pattern.Binding}}
		}
		body := tc.checkExpr(arm.Body, armEnv, typed, typeParams)
		switch {
		case variant.Declaration == nil:
			tc.enumErrorf(arm.Pos, "match pattern must name a unit enum variant")
		case seen[variant.Index]:
			tc.enumErrorf(arm.Pos, "duplicate match pattern for %q", variant.Declaration.Variants[variant.Index].Name)
		default:
			seen[variant.Index] = true
			if !legacy {
				if typed.EnumPatterns == nil {
					typed.EnumPatterns = make(map[ast.Expr]EnumPattern)
				}
				typed.EnumPatterns[arm.Pattern] = pattern
			}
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
		} else if record, ok := body.(*types.NamedType); ok && record.ErasedTypeArguments {
			// Nominal assignability tolerates erased applications for Go
			// compatibility. Keep the unresolved evidence for consumers of the result.
			result = record
		}
	}
	if legacy {
		if keepCheckedArms {
			facts = *tc.currentFacts
		}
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

// Keep the caller's selected facts and any specific enum diagnostics from
// the probe. The remaining legacy expression leaves coverage incomplete.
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
