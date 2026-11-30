// Package warehouse prepares the three governed artifacts for the Warehouse reference host.
package warehouse

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/vm"
)

// Each V1 frame is at most 256 KiB. Include base64 expansion and envelope overhead.
const maxArtifactFixtureInput = 3*((bytecode.MaxClosedApplicationBytes+2)/3*4) + 128

// StockReaderRole is the role required by the Warehouse stock host.
const StockReaderRole = "warehouse-stock-reader"

var stockDeclaration = ir.ToolDeclaration{Path: "read.splash", Module: "governed_read", Name: "stock"}

// StockDeclaration returns the exact tool admitted for the Warehouse read role.
func StockDeclaration() ir.ToolDeclaration {
	return stockDeclaration
}

type fixtureArtifacts struct {
	Read     []byte `json:"read"`
	Commit   []byte `json:"commit"`
	Shortage []byte `json:"shortage"`
}

// FixturePrograms owns decoded, role-checked bytecode for all three fixtures.
// Its zero value is invalid. It carries no promotion provenance or host grants.
type FixturePrograms struct {
	read, commit, shortage bytecode.Program
}

// LoadArtifactFixture prepares the raw fixture envelope for the synthetic oracle.
// Use LoadPromotedFixture when the supervisor requires protected evidence.
func LoadArtifactFixture(input io.Reader) (*FixturePrograms, error) {
	data, err := io.ReadAll(io.LimitReader(input, maxArtifactFixtureInput+1))
	if err != nil {
		return nil, fmt.Errorf("read artifact fixture: %w", err)
	}
	if len(data) > maxArtifactFixtureInput {
		return nil, errors.New("artifact fixture input exceeds the byte limit")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var artifacts fixtureArtifacts
	if err := decoder.Decode(&artifacts); err != nil {
		return nil, fmt.Errorf("decode artifact fixture: %w", err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("artifact fixture expected one JSON object")
	}
	return prepareArtifacts(artifacts)
}

func prepareArtifacts(artifacts fixtureArtifacts) (*FixturePrograms, error) {
	programs := new(FixturePrograms)
	for _, fixture := range []struct {
		name        string
		data        []byte
		destination *bytecode.Program
	}{
		{name: "read", data: artifacts.Read, destination: &programs.read},
		{name: "commit", data: artifacts.Commit, destination: &programs.commit},
		{name: "shortage", data: artifacts.Shortage, destination: &programs.shortage},
	} {
		if len(fixture.data) == 0 {
			return nil, fmt.Errorf("missing %s artifact", fixture.name)
		}
		program, err := bytecode.DecodeGovernedApplication(bytes.NewReader(fixture.data))
		if err != nil {
			return nil, fmt.Errorf("%s artifact: %w", fixture.name, err)
		}
		*fixture.destination = program
	}
	if len(programs.read.ToolExports) != 1 || programs.read.ToolExports[0].Declaration != stockDeclaration {
		return nil, errors.New("read artifact does not export the Warehouse stock tool")
	}
	if programs.commit.Entry < 0 || programs.shortage.Entry < 0 {
		return nil, errors.New("commit and shortage artifacts require batch main entries")
	}
	return programs, nil
}

// NewReadRuntime creates an isolated runtime for the decoded stock tool.
func (programs *FixturePrograms) NewReadRuntime(output io.Writer, limits vm.Limits) (*vm.Runtime, error) {
	return vm.New(programs.read, output, limits)
}

// NewCommitRuntime creates an isolated runtime for the decoded commit fixture.
func (programs *FixturePrograms) NewCommitRuntime(output io.Writer, limits vm.Limits) (*vm.Runtime, error) {
	return vm.New(programs.commit, output, limits)
}

// NewShortageRuntime creates an isolated runtime for the decoded shortage fixture.
func (programs *FixturePrograms) NewShortageRuntime(output io.Writer, limits vm.Limits) (*vm.Runtime, error) {
	return vm.New(programs.shortage, output, limits)
}
