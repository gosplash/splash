// This conformance consumer builds outside the Splash module.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"gosplash.dev/splash/vm"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	limits := vm.DefaultLimits()
	options := flag.NewFlagSet("warehouse-embed", flag.ContinueOnError)
	options.SetOutput(io.Discard)
	options.Uint64Var(&limits.Instructions, "max-instructions", limits.Instructions, "instruction limit")
	options.Uint64Var(&limits.AggregateSlots, "max-aggregate-slots", limits.AggregateSlots, "aggregate slot limit")
	options.IntVar(&limits.OutputBytes, "max-output-bytes", limits.OutputBytes, "output byte limit")
	canceled := options.Bool("pre-canceled", false, "cancel before starting main")
	if err := options.Parse(args); err != nil {
		return err
	}
	if options.NArg() != 1 {
		return errors.New("expected one artifact path after the options")
	}

	file, err := os.Open(options.Arg(0))
	if err != nil {
		return err
	}
	const maxArtifactBytes = 256 * 1024
	data, readErr := io.ReadAll(io.LimitReader(file, maxArtifactBytes+1))
	if err := errors.Join(readErr, file.Close()); err != nil {
		return err
	}
	if len(data) > maxArtifactBytes {
		return errors.New("fixture exceeds the closed artifact size limit")
	}
	app, err := vm.LoadClosed(data)
	if err != nil {
		return err
	}
	clear(data)
	instance, err := app.Instantiate(limits)
	if err != nil {
		return err
	}

	ctx := context.Background()
	if *canceled {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		cancel()
	}
	output, runErr := instance.Run(ctx)
	if runErr == nil {
		expected := bytes.Clone(output)
		clear(output)
		output, runErr = instance.Run(ctx)
		if runErr != nil || !bytes.Equal(output, expected) {
			return fmt.Errorf("repeat run did not reproduce the output (error %v)", runErr)
		}
	}
	_, writeErr := os.Stdout.Write(output)
	return errors.Join(runErr, writeErr)
}
