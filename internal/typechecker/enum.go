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

// MatchPattern records a variant of the checked subject and its lexical binding.
type MatchPattern struct {
	Index   int
	Payload types.Type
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
	return ok && len(named.TypeArgs) == 0 && supportsVariantPayload(payload)
}

func supportsVariantPayload(payload types.Type) bool {
	switch payload {
	case types.Int, types.Bool, types.String:
		return true
	}
	record, ok := payload.(*types.NamedType)
	return ok && record.Declaration != nil && !record.ErasedTypeArguments && len(record.Declaration.TypeParams) == 0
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

func patternMember(expr ast.Expr) (*ast.MemberExpr, *ast.CallExpr, bool) {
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
	return member, call, nested
}

// checkEnumPattern resolves explicit variants before treating a pattern as
// legacy. A qualified call with the wrong variant or arity is still an error.
func (tc *TypeChecker) checkEnumPattern(expr ast.Expr, enum *types.EnumType, env *Env, typed *TypedFile, typeParams map[string]types.Type) (*MatchPattern, bool) {
	member, call, nested := patternMember(expr)
	if member == nil {
		if _, binding := expr.(*ast.Ident); binding || enum.Payloads != nil {
			return nil, true
		}
		tc.checkExpr(expr, env, typed, typeParams)
		return nil, false
	}

	tc.checkExprInContext(member, env, typed, typeParams, patternExpr)
	variant, resolved := typed.EnumVariants[member]
	if !resolved {
		return nil, enum.Payloads != nil
	}
	if variant.Declaration != enum.Declaration {
		tc.enumErrorf(expr.Pos(), "match pattern belongs to a different enum")
		return nil, false
	}
	if call == nil {
		if variant.Payload != nil {
			tc.enumErrorf(expr.Pos(), "enum variant %q has a payload and its pattern requires one binding", member.Member)
			return nil, false
		}
		return &MatchPattern{Index: variant.Index}, false
	}
	if variant.Payload == nil {
		tc.enumErrorf(expr.Pos(), "unit enum variant %q is a value and cannot be called", member.Member)
		return nil, false
	}
	if nested {
		tc.enumErrorf(expr.Pos(), "enum variant %q pattern cannot contain nested calls", member.Member)
		return nil, false
	}
	if len(call.Args) != 1 || len(call.TypeArgs) != 0 {
		tc.enumErrorf(expr.Pos(), "enum variant %q pattern requires exactly one payload argument and no type arguments", member.Member)
		return nil, false
	}
	bound, binding := call.Args[0].(*ast.Ident)
	if !binding || !supportsEnumPayload(enum.Declaration.Variants[variant.Index].Payload, variant.Payload) {
		return nil, true
	}
	if bound.Name == "_" {
		bound = nil
	}
	return &MatchPattern{Index: variant.Index, Payload: variant.Payload, Binding: bound}, false
}

func (tc *TypeChecker) checkMatch(expr *ast.MatchExpr, env *Env, typed *TypedFile, typeParams map[string]types.Type) types.Type {
	facts, diagnostics := *tc.currentFacts, len(tc.diags)
	subject := tc.checkExprInContext(expr.Subject, env, typed, typeParams, namespaceExpr)
	var names []string
	var subjectName string
	var checkPattern func(ast.Expr) (*MatchPattern, bool)
	var matchErrorf func(token.Position, string, ...any)
	var legacy bool
	switch subject := subject.(type) {
	case *types.EnumType:
		names = make([]string, len(subject.Declaration.Variants))
		legacy = len(names) == 0
		for index, variant := range subject.Declaration.Variants {
			names[index] = variant.Name
			if variant.Payload != nil && !supportsEnumPayload(variant.Payload, subject.Payloads[index]) {
				legacy = true
			}
		}
		if enumNamespace(expr.Subject, subject, env, typed) != nil {
			tc.enumErrorf(expr.Subject.Pos(), "enum type %s is not a value", subject.TypeName())
		}
		subjectName = subject.TypeName()
		matchErrorf = tc.enumErrorf
		checkPattern = func(pattern ast.Expr) (*MatchPattern, bool) {
			return tc.checkEnumPattern(pattern, subject, env, typed, typeParams)
		}
	case *types.ResultType:
		if !supportsResult(subject) {
			return tc.markOpaqueMatch(expr.Pos(), facts, diagnostics)
		}
		names = resultVariantNames[:]
		subjectName = "Result"
		matchErrorf = tc.resultErrorf
		checkPattern = func(pattern ast.Expr) (*MatchPattern, bool) {
			return tc.checkResultPattern(pattern, subject, env)
		}
	default:
		return tc.markOpaqueMatch(expr.Pos(), facts, diagnostics)
	}
	subjectFacts, patternDiagnostics := *tc.currentFacts, len(tc.diags)
	patterns := make([]*MatchPattern, len(expr.Arms))
	hasCheckedArm := false
	for index, arm := range expr.Arms {
		pattern, opaque := checkPattern(arm.Pattern)
		patterns[index] = pattern
		legacy = legacy || opaque
		hasCheckedArm = hasCheckedArm || pattern != nil
	}
	if legacy {
		if !hasCheckedArm {
			return tc.markOpaqueMatch(expr.Pos(), facts, diagnostics)
		}
		// Legacy lowering never evaluates the probed pattern expressions.
		*tc.currentFacts = subjectFacts
		tc.retainCheckedExpressionDiagnostics(patternDiagnostics)
	}
	if typed.CheckedMatches == nil {
		typed.CheckedMatches = make(map[*ast.MatchExpr]bool)
	}
	typed.CheckedMatches[expr] = true
	seen := make([]bool, len(names))
	var result types.Type
	// Variant-only matches contribute every arm to source verification.
	// With legacy patterns, probe only the explicit variant arms for errors.
	for index, arm := range expr.Arms {
		pattern := patterns[index]
		if legacy && pattern == nil {
			continue
		}
		armEnv := env
		if pattern != nil && pattern.Binding != nil {
			armEnv = NewEnv(env)
			armEnv.symbols[pattern.Binding.Name] = binding{typ: pattern.Payload, local: LocalBinding{Match: pattern.Binding}}
		}
		body := tc.checkExpr(arm.Body, armEnv, typed, typeParams)
		switch {
		case pattern == nil:
			if _, isEnum := subject.(*types.EnumType); isEnum {
				tc.enumErrorf(arm.Pos, "match pattern must name a unit enum variant")
			}
		case seen[pattern.Index]:
			matchErrorf(arm.Pos, "duplicate match pattern for %q", names[pattern.Index])
		default:
			seen[pattern.Index] = true
			if !legacy {
				if typed.MatchPatterns == nil {
					typed.MatchPatterns = make(map[ast.Expr]MatchPattern)
				}
				typed.MatchPatterns[arm.Pattern] = *pattern
			}
		}
		if legacy {
			continue
		}
		if !resolvedMatchResult(body) {
			tc.markEffectGap(arm.Body.Pos(), "unresolved match arm result")
		} else if body == types.Void {
			matchErrorf(arm.Body.Pos(), "match arms must produce a value")
		} else if result == nil {
			result = body
		} else if !body.IsAssignableTo(result) || !result.IsAssignableTo(body) {
			matchErrorf(arm.Body.Pos(), "cannot use %s as match arm result of type %s", body.TypeName(), result.TypeName())
		} else {
			result = retainErasedTypeArguments(result, body)
		}
	}
	if legacy {
		tc.markEffectGap(expr.Pos(), "unsupported expression")
		return types.Unknown
	}
	for index, covered := range seen {
		if !covered {
			matchErrorf(expr.Pos(), "nonexhaustive match, missing %s.%s", subjectName, names[index])
			return types.Unknown
		}
	}
	if result == nil {
		return types.Unknown
	}
	if len(tc.diags) == diagnostics && len(tc.currentFacts.Gaps) == len(facts.Gaps) {
		if typed.ExhaustiveMatches == nil {
			typed.ExhaustiveMatches = make(map[*ast.MatchExpr]int)
		}
		typed.ExhaustiveMatches[expr] = len(names)
	}
	return result
}

// Keep the caller's selected facts and specific checked expression diagnostics from
// the probe. The remaining legacy expression leaves coverage incomplete.
func (tc *TypeChecker) markOpaqueMatch(pos token.Position, facts effects.FunctionFacts, diagnostics int) types.Type {
	*tc.currentFacts = facts
	tc.retainCheckedExpressionDiagnostics(diagnostics)
	tc.markEffectGap(pos, "unsupported expression")
	return types.Unknown
}

func (tc *TypeChecker) retainCheckedExpressionDiagnostics(diagnostics int) {
	keep := tc.diags[:diagnostics]
	for _, diag := range tc.diags[diagnostics:] {
		switch diag.Code {
		case diagnostic.InvalidEnumExpression, diagnostic.InvalidResultExpression, diagnostic.InvalidHostExpression:
			keep = append(keep, diag)
		}
	}
	tc.diags = keep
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
