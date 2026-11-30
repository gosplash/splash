package vm

import (
	"io"
	"slices"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/ir"
)

// ToolResult is the checked Int? result of the read-only inventory tool.
type ToolResult struct {
	Quantity int64
	Found    bool
}

// ToolRuntime retains one trusted role binding and a validated tool artifact.
// It resolves only that tool, and every call supplies its own inventory access.
type ToolRuntime struct {
	runtime *Runtime
	export  ir.ToolExport
	role    string
}

// NewToolRuntime is the internal artifact seam for a verified compiler caller.
func NewToolRuntime(program bytecode.Program, output io.Writer, limits Limits, role string, declaration ir.ToolDeclaration) (*ToolRuntime, error) {
	runtime, err := New(program, output, limits)
	if err != nil {
		return nil, err
	}
	index := slices.IndexFunc(runtime.program.ToolExports, func(export ir.ToolExport) bool {
		return export.Declaration == declaration
	})
	if role == "" || index < 0 {
		return nil, &Error{Code: ToolInvocationDenied, Detail: "requested role or tool is unavailable"}
	}
	return &ToolRuntime{runtime: runtime, export: runtime.program.ToolExports[index], role: role}, nil
}

// Invoke checks the trusted caller role and the exact selector before invoking
// the tool with one checked value. It never exposes executable function IDs.
func (tool *ToolRuntime) Invoke(role, selector string, args []Value, inventory InventoryAccess) (ToolResult, error) {
	if tool == nil || tool.runtime == nil || role != tool.role || selector != tool.export.Declaration.Selector() {
		return ToolResult{}, &Error{Code: ToolInvocationDenied, Detail: "requested role or tool is unavailable"}
	}
	if len(args) != 1 {
		return ToolResult{}, &Error{Code: InvalidInvocation, Detail: "tool requires one argument"}
	}
	checkedArgument := [1]Value{args[0]}
	value, err := tool.runtime.invoke(tool.export.Function, checkedArgument[:], inventory, true)
	if err != nil {
		return ToolResult{}, err
	}
	return ToolResult{Quantity: value.Int, Found: value.present}, nil
}
