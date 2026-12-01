package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/vm"
)

const maxPortableVMOutput uint64 = 128 * 1024

func isVMArtifact(path string) bool {
	return strings.EqualFold(filepath.Ext(path), ".spb")
}

func runBuildCommand(path string, args []string) error {
	options := flag.NewFlagSet("splash build", flag.ContinueOnError)
	options.SetOutput(io.Discard)
	target := options.String("target", "native", "native or vm")
	output := options.String("o", "", "output path")
	if err := options.Parse(args); err != nil {
		return fmt.Errorf("build: %w", err)
	}
	if options.NArg() != 0 {
		return fmt.Errorf("build: unexpected argument %q", options.Arg(0))
	}
	if *target != "native" && *target != "vm" {
		return fmt.Errorf("build: unsupported target %q", *target)
	}
	if *output == "" {
		*output = strings.TrimSuffix(filepath.Base(path), ".splash")
		if *target == "vm" {
			*output += ".spb"
		}
	}
	if *target == "native" {
		return runBuild(path, *output)
	}
	if !isVMArtifact(*output) {
		return errors.New("build: VM artifact output requires a .spb filename")
	}
	return buildVMArtifact(path, *output)
}

func buildVMArtifact(path, out string) error {
	program, err := analyzeProgram(path)
	if err != nil {
		return fmt.Errorf("source analysis: %w", err)
	}
	verified, err := verifyProgram(program)
	if err != nil {
		return err
	}
	encoded, err := verified.EmitClosedVM()
	if err != nil {
		return fmt.Errorf("build VM artifact: %w", err)
	}

	file, err := os.CreateTemp(filepath.Dir(out), ".splash-artifact-*")
	if err != nil {
		return fmt.Errorf("create VM artifact: %w", err)
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(encoded)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return fmt.Errorf("write VM artifact: %w", err)
	}
	if err := os.Rename(file.Name(), out); err != nil {
		return fmt.Errorf("publish VM artifact: %w", err)
	}
	return nil
}

func checkPortableVMFile(info os.FileInfo, err error) error {
	if err != nil {
		return fmt.Errorf("inspect VM artifact: %w", err)
	}
	if !info.Mode().IsRegular() {
		return &vm.Error{Code: vm.InvalidBytecode, Detail: "portable artifact must be a regular file"}
	}
	if info.Size() > bytecode.MaxClosedApplicationBytes {
		return &vm.Error{Code: vm.InvalidBytecode, Detail: "closed bytecode artifact size limit exceeded"}
	}
	return nil
}

func openPortableVMFile(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|portableVMReadFlags, 0)
	if err != nil {
		return nil, fmt.Errorf("open VM artifact: %w", err)
	}
	if err := checkPortableVMFile(file.Stat()); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

func runVMArtifact(path string, output io.Writer, limits vm.Limits) error {
	if err := checkPortableVMFile(os.Stat(path)); err != nil {
		return err
	}
	file, err := openPortableVMFile(path)
	if err != nil {
		return err
	}
	defer file.Close()
	loaded, err := bytecode.DecodeClosedApplication(file)
	if err != nil {
		return &vm.Error{Code: vm.InvalidBytecode, Detail: err.Error()}
	}
	if limits.OutputBytes == nil || *limits.OutputBytes > maxPortableVMOutput {
		maximum := maxPortableVMOutput
		limits.OutputBytes = &maximum
	}
	if output != nil {
		// Portable execution has always sent stdout through the sink's Write.
		output = struct{ io.Writer }{output}
	}
	runtime, err := vm.New(loaded, output, limits)
	if err != nil {
		return err
	}
	err = runtime.RunMain()
	var fault *vm.Error
	if errors.As(err, &fault) && fault.Code == vm.OutputLimit {
		// Keep the portable CLI's existing limit diagnostic.
		legacy := *fault
		legacy.Code, legacy.Detail = vm.OutputError, "portable VM output limit exceeded"
		return &legacy
	}
	return err
}
