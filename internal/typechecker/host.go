package typechecker

import (
	"gosplash.dev/splash/internal/ast"
	"gosplash.dev/splash/internal/diagnostic"
	"gosplash.dev/splash/internal/effects"
	"gosplash.dev/splash/internal/hostops"
	"gosplash.dev/splash/internal/token"
	"gosplash.dev/splash/internal/types"
)

func (tc *TypeChecker) hostErrorf(pos token.Position, format string, args ...any) {
	tc.diags = append(tc.diags, diagnostic.Errorf(pos, format, args...).WithCode(diagnostic.InvalidHostExpression))
}

func hostSourceType(kind hostops.Kind) types.Type {
	switch kind {
	case hostops.Int:
		return types.Int
	case hostops.OptionalInt:
		return &types.OptionalType{Inner: types.Int}
	case hostops.IntList:
		return &types.ListType{Element: types.Int}
	default:
		return types.Unknown
	}
}

// checkHostCall recognizes the built-in by its lexical binding. A local or
// user module with the same spelling retains normal call semantics.
func (tc *TypeChecker) checkHostCall(call *ast.CallExpr, env *Env, typed *TypedFile, typeParams map[string]types.Type) (types.Type, bool) {
	member, ok := call.Callee.(*ast.MemberExpr)
	if !ok {
		return nil, false
	}
	object, ok := member.Object.(*ast.Ident)
	if !ok {
		return nil, false
	}
	adapter, ok := env.lookup(object.Name)
	if !ok || !adapter.inventory || adapter.ambiguous {
		return nil, false
	}

	typed.Types[object] = adapter.typ
	descriptor, known := hostops.InventoryMember(member.Member)
	arguments := make([]types.Type, len(call.Args))
	for index, arg := range call.Args {
		arguments[index] = tc.checkExpr(arg, env, typed, typeParams)
	}
	if !known {
		tc.hostErrorf(member.Pos(), "inventory has no operation %q", member.Member)
		return types.Unknown, true
	}

	parameters := descriptor.Parameters()
	if member.Optional || len(call.TypeArgs) != 0 || len(call.Args) != len(parameters) {
		arity := "one Int argument"
		if len(parameters) == 2 {
			arity = "two " + string(parameters[0]) + " arguments"
		}
		tc.hostErrorf(call.Pos(), "%s requires %s and a static member with no type arguments", descriptor.Name, arity)
		return types.Unknown, true
	}
	parameterTypes := make([]types.Type, len(parameters))
	for index, parameter := range parameters {
		parameterTypes[index] = hostSourceType(parameter)
		arg := call.Args[index]
		actual := contextualizeLiteral(typed, arg, arguments[index], parameterTypes[index])
		matches := actual == parameterTypes[index]
		if parameter == hostops.IntList {
			list, ok := actual.(*types.ListType)
			matches = ok && list.Element == types.Int
			if literal, ok := arg.(*ast.ListLiteral); matches && ok {
				for _, element := range literal.Elements {
					if elementType := typed.Types[element]; elementType != types.Int {
						tc.hostErrorf(element.Pos(), "%s requires Int list elements, got %s", descriptor.Name, elementType.TypeName())
						return types.Unknown, true
					}
				}
			}
		}
		if !matches {
			tc.hostErrorf(arg.Pos(), "%s requires %s, got %s", descriptor.Name, parameterTypes[index].TypeName(), actual.TypeName())
			return types.Unknown, true
		}
	}

	result := hostSourceType(descriptor.Result)
	typed.Types[member] = &types.FunctionType{Params: parameterTypes, Return: result}
	if typed.HostCalls == nil {
		typed.HostCalls = make(map[*ast.CallExpr]hostops.Descriptor)
	}
	typed.HostCalls[call] = descriptor
	effect, _ := effects.Lookup(string(descriptor.Capability))
	tc.currentFacts.Operations = append(tc.currentFacts.Operations, effects.Operation{
		Effects: effect, Name: descriptor.String(), Position: call.Pos(), End: call.End,
	})
	return result, true
}
