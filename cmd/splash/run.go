package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"

	"gosplash.dev/splash/internal/vm"
)

func runVMCommand(args []string, output io.Writer) error {
	const usage = "usage: splash run <file.splash|file.spb> --backend vm [--max-instructions N] [--max-frames N] [--max-aggregate-slots N] [--max-output-bytes N]"
	options := flag.NewFlagSet("splash run", flag.ContinueOnError)
	options.SetOutput(io.Discard)
	backend := options.String("backend", "", "execution backend (vm required)")
	instructions := options.Uint64("max-instructions", 1_000_000, "maximum dispatched VM instructions")
	frames := options.Int("max-frames", 256, "maximum active VM frames, including main")
	aggregateSlots := options.Uint64("max-aggregate-slots", vm.DefaultAggregateSlots, "maximum logical aggregate allocation slots per invocation")
	var outputBytes *uint64
	options.Func("max-output-bytes", "maximum stdout bytes per invocation (portable maximum 128 KiB)", func(raw string) error {
		limit, err := strconv.ParseUint(raw, 0, 64)
		if err != nil {
			return err
		}
		outputBytes = &limit
		return nil
	})
	help := func() {
		fmt.Fprintln(output, usage)
		options.SetOutput(output)
		options.PrintDefaults()
	}
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-help" || args[0] == "-h") {
		help()
		return nil
	}
	if len(args) == 0 || args[0] == "" || strings.HasPrefix(args[0], "-") {
		return errors.New(usage)
	}
	if err := options.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			help()
			return nil
		}
		return fmt.Errorf("run: %w", err)
	}
	if options.NArg() != 0 {
		return fmt.Errorf("run: unexpected argument %q", options.Arg(0))
	}
	if *backend == "" {
		return errors.New(usage)
	}
	if *backend != "vm" {
		return fmt.Errorf("run: unsupported backend %q, use --backend vm", *backend)
	}
	if *frames < 0 {
		return errors.New("run: --max-frames must be nonnegative")
	}
	limits := vm.Limits{Instructions: *instructions, Frames: *frames, AggregateSlots: aggregateSlots, OutputBytes: outputBytes}
	if isVMArtifact(args[0]) {
		return runVMArtifact(args[0], output, limits)
	}
	program, err := analyzeProgram(args[0])
	if err != nil {
		return fmt.Errorf("source analysis: %w", err)
	}
	verified, err := verifyProgram(program)
	if err != nil {
		return err
	}
	return verified.RunVM(output, limits)
}
