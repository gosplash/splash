package compiler

import (
	"context"
	"io"
	"slices"
	"strconv"

	"gosplash.dev/splash/internal/ast"
	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/compiler/internal/lowering"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/vm"
)

// VMToolPermission is trusted host policy for one role and exact declaration.
type VMToolPermission struct {
	Role        string
	Declaration AuthorityFunctionID
}

// VMToolRuntime retains one compiler-verified tool and its trusted role binding.
type VMToolRuntime struct {
	runtime     *vm.Runtime
	declaration ir.ToolDeclaration
	role        string
}

// BindVMTool gives the trusted host an invocation handle for one verified tool.
// The handle exposes only the exact namespaced selector and does not retain SKU access.
func (v *VerifiedProgram) BindVMTool(output io.Writer, limits vm.Limits, permission VMToolPermission) (*VMToolRuntime, error) {
	if v == nil || v.verified == nil {
		return nil, ErrUnverifiedProgram
	}
	if permission.Role == "" {
		return nil, &vm.Error{Code: vm.ToolInvocationDenied, Detail: "requested role is unavailable"}
	}
	declaration := ir.ToolDeclaration(permission.Declaration)
	executable, err := v.lowerVMToolBytecode(declaration, ir.InventoryLookupTool)
	if err != nil {
		return nil, err
	}
	runtime, err := vm.New(executable, output, limits)
	if err != nil {
		return nil, err
	}
	return &VMToolRuntime{runtime: runtime, declaration: declaration, role: permission.Role}, nil
}

// Invoke checks the trusted caller role and selector before entering the VM.
// The host supplies fresh inventory scope for each invocation.
func (tool *VMToolRuntime) Invoke(role, selector string, args []vm.Value, inventory vm.InventoryAccess) (vm.ToolResult, error) {
	if err := tool.checkInvoker(role, selector); err != nil {
		return vm.ToolResult{}, err
	}
	return tool.runtime.InvokeInventoryTool(tool.declaration, args, inventory)
}

// InvokeContext checks the same role and selector and uses the caller's context
// for the scoped read. Inventory access belongs to this invocation.
func (tool *VMToolRuntime) InvokeContext(ctx context.Context, role, selector string, args []vm.Value, inventory vm.InventoryAccessContext) (vm.ToolResult, error) {
	if err := tool.checkInvoker(role, selector); err != nil {
		return vm.ToolResult{}, err
	}
	return tool.runtime.InvokeInventoryToolContext(ctx, tool.declaration, args, inventory)
}

func (tool *VMToolRuntime) checkInvoker(role, selector string) error {
	if tool == nil || tool.runtime == nil || role != tool.role || selector != tool.declaration.Selector() {
		return &vm.Error{Code: vm.ToolInvocationDenied, Detail: "requested role or tool is unavailable"}
	}
	return nil
}

func (v *VerifiedProgram) lowerVMToolBytecode(selected ir.ToolDeclaration, abi ir.ToolABI) (bytecode.Program, error) {
	program, err := v.lowerVMTools(selected, abi)
	if err != nil {
		return bytecode.Program{}, err
	}
	return bytecode.Lower(program)
}

func (v *VerifiedProgram) lowerVMTools(selected ir.ToolDeclaration, abi ir.ToolABI) (ir.Program, error) {
	if v == nil || v.verified == nil {
		return ir.Program{}, ErrUnverifiedProgram
	}
	var function *ast.FunctionDecl
	selector := selected.Selector()
	matches := 0
	for _, module := range v.verified.modules {
		file := module.File
		if file.Module == nil {
			continue
		}
		for _, declaration := range file.Declarations {
			fn, ok := declaration.(*ast.FunctionDecl)
			if !ok || !slices.ContainsFunc(fn.Annotations, func(ann ast.Annotation) bool { return ann.Kind == ast.AnnotTool }) ||
				len(file.Exposes) != 0 && !slices.Contains(file.Exposes, fn.Name) {
				continue
			}
			id := ir.ToolDeclaration{Path: v.verified.sourcePath(fn.Pos().File), Module: file.Module.Name, Name: fn.Name}
			if id.Selector() != selector {
				continue
			}
			matches++
			if selected == id {
				function = fn
			}
		}
	}
	if function == nil {
		return ir.Program{}, &vm.Error{Code: vm.ToolInvocationDenied, Detail: "requested tool is unavailable"}
	}
	if matches != 1 {
		return ir.Program{}, &vm.Error{Code: vm.ToolInvocationDenied, Detail: "duplicate tool export selector " + strconv.Quote(selector)}
	}
	return lowering.LowerVM(v.verified.modules, v.verified.effects, &lowering.VMToolBinding{Function: function, Declaration: selected, ABI: abi}, nil)
}
