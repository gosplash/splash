package vm

import (
	"context"

	"gosplash.dev/splash/internal/ir"
)

// ToolResult is the checked Int? result of the read-only inventory tool.
type ToolResult struct {
	Quantity int64
	Found    bool
}

// InvokeInventoryTool executes an exact owned export in a validated artifact.
// The trusted caller supplies the authorized declaration and invocation scope.
func (runtime *Runtime) InvokeInventoryTool(declaration ir.ToolDeclaration, args []Value, inventory InventoryAccess) (ToolResult, error) {
	return runtime.invokeInventoryTool(nil, declaration, args, inventory)
}

// InvokeInventoryToolContext supplies ctx to the exact owned, scoped lookup.
// The adapter must return before the VM can finish observing cancellation.
func (runtime *Runtime) InvokeInventoryToolContext(ctx context.Context, declaration ir.ToolDeclaration, args []Value, inventory InventoryAccessContext) (ToolResult, error) {
	if ctx == nil {
		return ToolResult{}, &Error{Code: InvalidInvocation, Detail: "nil invocation context"}
	}
	access := InventoryAccess{GrantedSKU: inventory.GrantedSKU}
	if inventory.Lookup != nil {
		access.Lookup = func(sku int64) (int64, bool, error) {
			return inventory.Lookup(ctx, sku)
		}
	}
	return runtime.invokeInventoryTool(ctx, declaration, args, access)
}

func (runtime *Runtime) invokeInventoryTool(ctx context.Context, declaration ir.ToolDeclaration, args []Value, inventory InventoryAccess) (ToolResult, error) {
	exports := runtime.program.ToolExports
	if len(exports) != 1 || exports[0].ABI != ir.InventoryLookupTool || exports[0].Declaration != declaration {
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
	value, err := runtime.run(functionID, fn, checkedArgument[:], HostAccess{Inventory: inventory}, ctx, nil)
	if err != nil {
		return ToolResult{}, err
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return ToolResult{}, err
		}
	}
	return ToolResult{Quantity: value.Int, Found: value.present}, nil
}
