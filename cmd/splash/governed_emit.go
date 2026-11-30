package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"gosplash.dev/splash/internal/compiler"
)

func runGovernedEmit(path string, args []string, output io.Writer) error {
	var tool *compiler.AuthorityFunctionID
	var batchTool bool
	if len(args) != 0 {
		const usage = "usage: splash emit-governed-vm <file.splash> [--tool path:module:name | --batch-tool path:module:name]"
		if len(args) != 2 || args[0] != "--tool" && args[0] != "--batch-tool" {
			return errors.New(usage)
		}
		fields := strings.Split(args[1], ":")
		if len(fields) != 3 || fields[0] == "" || fields[1] == "" || fields[2] == "" {
			return errors.New(usage)
		}
		batchTool = args[0] == "--batch-tool"
		tool = &compiler.AuthorityFunctionID{Path: fields[0], Module: fields[1], Name: fields[2]}
	}
	program, err := analyzeProgram(path)
	if err != nil {
		return err
	}
	verified, err := verifyProgram(program)
	if err != nil {
		return err
	}
	digest, err := executableDigest()
	if err != nil {
		return fmt.Errorf("measure compiler executable: %w", err)
	}
	var artifact compiler.GovernedVMArtifact
	var verification compiler.VerificationProvenance
	if batchTool {
		artifact, verification, err = verified.EmitGovernedVMBatchToolWithProvenance(digest, *tool)
	} else {
		artifact, verification, err = verified.EmitGovernedVMWithProvenance(digest, tool)
	}
	if err != nil {
		return err
	}
	report := struct {
		SchemaVersion int                             `json:"schemaVersion"`
		Verification  compiler.VerificationProvenance `json:"verification"`
		Artifact      compiler.GovernedVMArtifact     `json:"artifact"`
	}{SchemaVersion: 1, Verification: verification, Artifact: artifact}
	if err := json.NewEncoder(output).Encode(report); err != nil {
		return fmt.Errorf("write governed emission report: %w", err)
	}
	return nil
}
