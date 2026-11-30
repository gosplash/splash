package main

import (
	"fmt"
	"io"

	"gosplash.dev/splash/examples/warehouse-governed/internal/warehouse"
	"gosplash.dev/splash/internal/vm"
)

func gradeArtifactFixture(input io.Reader, output io.Writer) error {
	programs, err := warehouse.LoadArtifactFixture(input)
	if err != nil {
		return err
	}
	return gradeArtifactPrograms(programs, output)
}

type artifactRuntimes interface {
	NewReadRuntime(io.Writer, vm.Limits) (*vm.Runtime, error)
	NewCommitRuntime(io.Writer, vm.Limits) (*vm.Runtime, error)
	NewShortageRuntime(io.Writer, vm.Limits) (*vm.Runtime, error)
}

func gradeArtifactPrograms(programs artifactRuntimes, output io.Writer) error {
	read := new(readProgram)
	tool, err := programs.NewReadRuntime(&read.output, limits)
	if err != nil {
		return fmt.Errorf("read artifact runtime: %w", err)
	}
	read.invoke = func(role, selector string, args []vm.Value, access vm.InventoryAccess) (vm.ToolResult, error) {
		if role != readRole || selector != readSelector {
			return vm.ToolResult{}, &vm.Error{Code: vm.ToolInvocationDenied}
		}
		return tool.InvokeInventoryTool(readDeclaration, args, access)
	}
	commit, err := newWriteProgram("commit artifact", programs.NewCommitRuntime)
	if err != nil {
		return err
	}
	shortage, err := newWriteProgram("shortage artifact", programs.NewShortageRuntime)
	if err != nil {
		return err
	}
	return gradePrepared(read, commit, shortage, output)
}
