package typechecker

import (
	"gosplash.dev/splash/internal/ast"
	"gosplash.dev/splash/internal/effects"
	"gosplash.dev/splash/internal/hostops"
	"gosplash.dev/splash/internal/types"
)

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
	var argument types.Type
	for _, arg := range call.Args {
		argument = tc.checkExpr(arg, env, typed, typeParams)
	}
	switch {
	case member.Member != hostops.InventoryMember:
		tc.errorf(member.Pos(), "inventory has no operation %q", member.Member)
	case member.Optional || len(call.TypeArgs) != 0 || len(call.Args) != 1:
		tc.errorf(call.Pos(), "inventory.lookup requires one Int argument and a static member with no type arguments")
	case argument != types.Int:
		tc.errorf(call.Args[0].Pos(), "inventory.lookup requires Int, got %s", argument.TypeName())
	default:
		contract := hostops.InventoryLookup()
		result := &types.OptionalType{Inner: types.Int}
		typed.Types[member] = &types.FunctionType{Params: []types.Type{types.Int}, Return: result}
		if typed.HostCalls == nil {
			typed.HostCalls = make(map[*ast.CallExpr]hostops.Contract)
		}
		typed.HostCalls[call] = contract
		tc.currentFacts.Operations = append(tc.currentFacts.Operations, effects.Operation{
			Effects: hostops.InventoryLookupEffect, Name: contract.String(), Position: call.Pos(), End: call.End,
		})
		return result, true
	}
	return types.Unknown, true
}
