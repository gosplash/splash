package typechecker

import (
	"gosplash.dev/splash/internal/ast"
	"gosplash.dev/splash/internal/diagnostic"
	"gosplash.dev/splash/internal/token"
	"gosplash.dev/splash/internal/types"
)

var resultVariantNames = [...]string{"Ok", "Err"}

func (tc *TypeChecker) resultErrorf(pos token.Position, format string, args ...any) {
	tc.diags = append(tc.diags, diagnostic.Errorf(pos, format, args...).WithCode(diagnostic.InvalidResultExpression))
}

func supportsResult(result *types.ResultType) bool {
	return !result.ErasedTypeArguments && supportsVariantPayload(result.Ok) && supportsVariantPayload(result.Err)
}

func isAssignable(actual, expected types.Type) bool {
	if target, ok := expected.(*types.ResultType); ok && supportsResult(target) {
		result, ok := actual.(*types.ResultType)
		return ok && supportsResult(result) && result.IsAssignableTo(target)
	}
	return actual.IsAssignableTo(expected)
}

func builtinResultMember(member *ast.MemberExpr, env *Env) bool {
	if member == nil {
		return false
	}
	name, ok := member.Object.(*ast.Ident)
	if !ok || name.Name != "Result" {
		return false
	}
	_, bound := env.lookup(name.Name)
	return !bound
}

func (tc *TypeChecker) resultVariant(member *ast.MemberExpr, result *types.ResultType) (int, types.Type) {
	if member.Optional {
		tc.resultErrorf(member.Pos(), "Result variant selection requires a static member")
		return 0, nil
	}
	switch member.Member {
	case "Ok":
		return 0, result.Ok
	case "Err":
		return 1, result.Err
	default:
		tc.resultErrorf(member.Pos(), "Result has no variant %q", member.Member)
		return 0, nil
	}
}

func (tc *TypeChecker) checkResultReturn(expr ast.Expr, result *types.ResultType, env *Env, typed *TypedFile, typeParams map[string]types.Type) bool {
	member, call, nested := patternMember(expr)
	if !builtinResultMember(member, env) {
		return false
	}

	index, payload := tc.resultVariant(member, result)
	switch {
	case payload == nil:
	case !supportsResult(result):
		tc.resultErrorf(expr.Pos(), "Result requires two resolved scalar or plain nominal record payload types")
	case call == nil || nested || len(call.TypeArgs) != 0 || len(call.Args) != 1:
		tc.resultErrorf(expr.Pos(), "Result.%s requires exactly one payload argument and no type arguments", member.Member)
	default:
		actual := tc.checkExpr(call.Args[0], env, typed, typeParams)
		if !supportsVariantPayload(actual) || !actual.IsAssignableTo(payload) || !payload.IsAssignableTo(actual) {
			tc.resultErrorf(call.Args[0].Pos(), "Result.%s requires the exact declared payload type %s, got %s",
				member.Member, payload.TypeName(), actual.TypeName())
			break
		}
		if typed.ResultConstructors == nil {
			typed.ResultConstructors = make(map[*ast.CallExpr]int)
		}
		typed.ResultConstructors[call] = index
		typed.Types[call] = result
	}
	return true
}

func (tc *TypeChecker) checkResultPattern(expr ast.Expr, result *types.ResultType, env *Env) (*MatchPattern, bool) {
	member, call, nested := patternMember(expr)
	if !builtinResultMember(member, env) {
		return nil, true
	}
	index, payload := tc.resultVariant(member, result)
	if payload == nil {
		return nil, false
	}
	if nested || call == nil || len(call.TypeArgs) != 0 || len(call.Args) != 1 {
		tc.resultErrorf(expr.Pos(), "Result.%s pattern requires one binding and no type arguments", member.Member)
		return nil, false
	}
	binding, ok := call.Args[0].(*ast.Ident)
	if !ok {
		return nil, true
	}
	if binding.Name == "_" {
		binding = nil
	}
	return &MatchPattern{Index: index, Payload: payload, Binding: binding}, false
}

func (tc *TypeChecker) checkTry(expr *ast.UnaryExpr, operand types.Type, typed *TypedFile) types.Type {
	input, ok := operand.(*types.ResultType)
	if !ok || !supportsResult(input) {
		tc.resultErrorf(expr.Pos(), "try requires a supported Result operand, got %s", operand.TypeName())
		return types.Unknown
	}
	returnType, ok := typed.Types[tc.currentFacts.Function.ReturnType].(*types.ResultType)
	if !ok || !supportsResult(returnType) {
		tc.resultErrorf(expr.Pos(), "try requires a function returning a supported Result")
		return types.Unknown
	}
	if !input.Err.IsAssignableTo(returnType.Err) || !returnType.Err.IsAssignableTo(input.Err) {
		tc.resultErrorf(expr.Pos(), "try requires the same error payload type in the operand and function return (%s and %s)",
			input.Err.TypeName(), returnType.Err.TypeName())
		return types.Unknown
	}
	if typed.ResultPropagations == nil {
		typed.ResultPropagations = make(map[*ast.UnaryExpr]bool)
	}
	typed.ResultPropagations[expr] = true
	return input.Ok
}
