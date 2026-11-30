package vm

import "gosplash.dev/splash/internal/ir"

// ToolResult is the checked Int? result of the read-only inventory tool.
type ToolResult struct {
	Quantity int64
	Found    bool
}

// InvokeInventoryTool executes an exact owned export in a validated artifact.
// The trusted caller supplies the authorized declaration and invocation scope.
func (runtime *Runtime) InvokeInventoryTool(declaration ir.ToolDeclaration, args []Value, inventory InventoryAccess) (ToolResult, error) {
	exports := runtime.program.ToolExports
	if len(exports) != 1 || exports[0].Declaration != declaration {
		return ToolResult{}, &Error{Code: ToolInvocationDenied, Detail: "requested tool is unavailable"}
	}
	functionID := exports[0].Function
	fn := &runtime.program.Functions[functionID]
	if len(args) != 1 {
		return ToolResult{}, &Error{Code: InvalidInvocation, Source: fn.Source, Detail: "tool requires one argument"}
	}
	checkedArgument := [1]Value{args[0]}
	if err := runtime.checkArguments(fn, checkedArgument[:]); err != nil {
		return ToolResult{}, err
	}
	sku := checkedArgument[0].Int
	if sku <= 0 {
		return ToolResult{}, &Error{Code: HostInvalidRequest, Source: fn.Source, Detail: "inventory tool requires a positive SKU"}
	}
	if inventory.GrantedSKU != sku {
		return ToolResult{}, &Error{Code: HostOperationDenied, Source: fn.Source, Detail: "inventory tool requires a grant for the requested SKU"}
	}
	value, err := runtime.run(functionID, fn, checkedArgument[:], HostAccess{Inventory: inventory}, nil)
	if err != nil {
		return ToolResult{}, err
	}
	return ToolResult{Quantity: value.Int, Found: value.present}, nil
}
