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
	descriptor := hostops.InventoryLookup()
	parameter := hostSourceType(descriptor.Parameter)
	var argument types.Type
	for _, arg := range call.Args {
		argument = tc.checkExpr(arg, env, typed, typeParams)
	}
	switch {
	case member.Member != hostops.InventoryMember:
		tc.hostErrorf(member.Pos(), "inventory has no operation %q", member.Member)
	case member.Optional || len(call.TypeArgs) != 0 || len(call.Args) != 1:
		tc.hostErrorf(call.Pos(), "%s requires one %s argument and a static member with no type arguments", descriptor.Name, parameter.TypeName())
	case argument != parameter:
		tc.hostErrorf(call.Args[0].Pos(), "%s requires %s, got %s", descriptor.Name, parameter.TypeName(), argument.TypeName())
	default:
		result := hostSourceType(descriptor.Result)
		typed.Types[member] = &types.FunctionType{Params: []types.Type{parameter}, Return: result}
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
	return types.Unknown, true
}
