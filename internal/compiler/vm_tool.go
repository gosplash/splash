package compiler

import (
	"io"
	"slices"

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

// BindVMTool gives the trusted host an invocation handle for one verified tool.
// The handle exposes only the exact namespaced selector and does not retain SKU access.
func (v *VerifiedProgram) BindVMTool(output io.Writer, limits vm.Limits, permission VMToolPermission) (*vm.ToolRuntime, error) {
	program, err := v.lowerVMTools(ir.ToolDeclaration(permission.Declaration))
	if err != nil {
		return nil, err
	}
	executable, err := bytecode.Lower(program)
	if err != nil {
		return nil, err
	}
	return vm.NewToolRuntime(executable, output, limits, permission.Role, ir.ToolDeclaration(permission.Declaration))
}

func (v *VerifiedProgram) lowerVMTools(selected ir.ToolDeclaration) (ir.Program, error) {
	if v == nil || v.verified == nil {
		return ir.Program{}, ErrUnverifiedProgram
	}
	tools := make(map[*ast.FunctionDecl]ir.ToolDeclaration)
	found := false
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
			tools[fn] = id
			found = found || selected == id
		}
	}
	if !found {
		return ir.Program{}, &vm.Error{Code: vm.ToolInvocationDenied, Detail: "requested tool is unavailable"}
	}
	return lowering.LowerVM(v.verified.modules, v.verified.effects, tools)
}
