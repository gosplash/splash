package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"gosplash.dev/splash/internal/compiler"
)

func parseEmitArgs(args []string) (path string, jsonMode, executable bool, err error) {
	executableIndex := -1
	for index, arg := range args {
		if arg == "--" {
			break
		}
		// Keep the historical interpretation of a single file operand.
		if len(args) > 1 && arg == "--executable" {
			if executableIndex >= 0 {
				return "", false, false, fmt.Errorf("unexpected emit option %q", arg)
			}
			executableIndex = index
		}
	}
	if executableIndex >= 0 {
		flags := make([]string, 0, len(args)-1)
		flags = append(flags, args[:executableIndex]...)
		args = append(flags, args[executableIndex+1:]...)
	}
	path, jsonMode, err = parseJSONFileArgs("emit", args)
	executable = executableIndex >= 0
	if err == nil && executable && !jsonMode {
		err = fmt.Errorf("emit --executable requires --json")
	}
	return path, jsonMode, executable, err
}

func runEmitJSON(path string, executable bool, output io.Writer) error {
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
	emit := verified.EmitGoWithProvenance
	if executable {
		emit = verified.EmitExecutableGoWithProvenance
	}
	artifact, verification, err := emit(digest)
	if err != nil {
		return err
	}
	report := struct {
		SchemaVersion int                             `json:"schemaVersion"`
		Verification  compiler.VerificationProvenance `json:"verification"`
		Artifact      compiler.GoSourceArtifact       `json:"artifact"`
	}{SchemaVersion: 1, Verification: verification, Artifact: artifact}
	if err := json.NewEncoder(output).Encode(report); err != nil {
		return fmt.Errorf("write emission report: %w", err)
	}
	return nil
}

func executableDigest() ([sha256.Size]byte, error) {
	var sum [sha256.Size]byte
	path, err := os.Executable()
	if err != nil {
		return sum, err
	}
	executable, err := os.Open(path)
	if err != nil {
		return sum, err
	}
	defer executable.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, executable); err != nil {
		return sum, err
	}
	copy(sum[:], digest.Sum(nil))
	return sum, nil
}
