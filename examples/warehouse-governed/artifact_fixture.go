package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/vm"
)

// Each V1 frame is at most 256 KiB. Include base64 expansion and envelope overhead.
const maxArtifactFixtureInput = 3*((bytecode.MaxClosedApplicationBytes+2)/3*4) + 128

type fixtureArtifacts struct {
	Read     []byte `json:"read"`
	Commit   []byte `json:"commit"`
	Shortage []byte `json:"shortage"`
}

func gradeArtifactFixture(input io.Reader, output io.Writer) error {
	data, err := io.ReadAll(io.LimitReader(input, maxArtifactFixtureInput+1))
	if err != nil {
		return fmt.Errorf("read artifact fixture: %w", err)
	}
	if len(data) > maxArtifactFixtureInput {
		return errors.New("artifact fixture input exceeds the byte limit")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var artifacts fixtureArtifacts
	if err := decoder.Decode(&artifacts); err != nil {
		return fmt.Errorf("decode artifact fixture: %w", err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("artifact fixture expected one JSON object")
	}
	return gradeArtifacts(artifacts, output)
}

func gradeArtifacts(artifacts fixtureArtifacts, output io.Writer) error {
	var programs [3]bytecode.Program
	for index, fixture := range []struct {
		name string
		data []byte
	}{
		{name: "read", data: artifacts.Read},
		{name: "commit", data: artifacts.Commit},
		{name: "shortage", data: artifacts.Shortage},
	} {
		if len(fixture.data) == 0 {
			return fmt.Errorf("missing %s artifact", fixture.name)
		}
		program, err := bytecode.DecodeGovernedApplication(bytes.NewReader(fixture.data))
		if err != nil {
			return fmt.Errorf("%s artifact: %w", fixture.name, err)
		}
		programs[index] = program
	}
	if len(programs[0].ToolExports) != 1 || programs[0].ToolExports[0].Declaration != readDeclaration {
		return errors.New("read artifact does not export the Warehouse stock tool")
	}
	if programs[1].Entry < 0 || programs[2].Entry < 0 {
		return errors.New("commit and shortage artifacts require batch main entries")
	}

	read := new(readProgram)
	tool, err := vm.New(programs[0], &read.output, limits)
	if err != nil {
		return fmt.Errorf("read artifact runtime: %w", err)
	}
	read.invoke = func(role, selector string, args []vm.Value, access vm.InventoryAccess) (vm.ToolResult, error) {
		if role != readRole || selector != readSelector {
			return vm.ToolResult{}, &vm.Error{Code: vm.ToolInvocationDenied}
		}
		return tool.InvokeInventoryTool(readDeclaration, args, access)
	}
	commit, err := newWriteProgram(programs[1], "commit artifact")
	if err != nil {
		return err
	}
	shortage, err := newWriteProgram(programs[2], "shortage artifact")
	if err != nil {
		return err
	}
	return gradePrepared(read, commit, shortage, output)
}
