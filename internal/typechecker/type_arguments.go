package typechecker

import "gosplash.dev/splash/internal/types"

// retainErasedTypeArguments keeps evidence of unresolved applications when
// expressions of the same nominal type contribute to an inferred result.
func retainErasedTypeArguments(result, alternative types.Type) types.Type {
	switch resultType := result.(type) {
	case *types.NamedType:
		if other, ok := alternative.(*types.NamedType); ok && other.ErasedTypeArguments &&
			!resultType.ErasedTypeArguments && other.IsAssignableTo(resultType) {
			withErasure := *resultType
			withErasure.ErasedTypeArguments = true
			return &withErasure
		}
	case *types.ResultType:
		if other, ok := alternative.(*types.ResultType); ok && other.ErasedTypeArguments &&
			!resultType.ErasedTypeArguments && other.IsAssignableTo(resultType) {
			withErasure := *resultType
			withErasure.ErasedTypeArguments = true
			return &withErasure
		}
	case *types.ListType:
		if other, ok := alternative.(*types.ListType); ok {
			element := retainErasedTypeArguments(resultType.Element, other.Element)
			if element != resultType.Element {
				return &types.ListType{Element: element}
			}
		}
	case *types.OptionalType:
		if other, ok := alternative.(*types.OptionalType); ok {
			alternative = other.Inner
		}
		inner := retainErasedTypeArguments(resultType.Inner, alternative)
		if inner != resultType.Inner {
			return &types.OptionalType{Inner: inner}
		}
	}
	return result
}
