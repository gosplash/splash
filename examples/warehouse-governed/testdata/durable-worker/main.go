// Command durable-worker runs one local reference Warehouse invocation from a
// promoted envelope, a separately trusted hosted receipt pin, and trusted config.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"gosplash.dev/splash/examples/warehouse-governed/internal/warehouse"
	"gosplash.dev/splash/internal/vm"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	exit := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(exit)
}

func run(ctx context.Context, args []string, output, diagnostic io.Writer) int {
	flags := flag.NewFlagSet("durable-worker", flag.ContinueOnError)
	flags.SetOutput(diagnostic)
	envelope := flags.String("envelope", "", "absolute path to the promoted envelope")
	receipt := flags.String("receipt-sha256", "", "separately trusted hosted promotion receipt SHA-256")
	configPath := flags.String("config", "", "absolute path to the trusted worker configuration")
	typed := flags.Bool("typed-order", false, "exercise the public typed order API")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 || !filepath.IsAbs(*envelope) || !filepath.IsAbs(*configPath) || *receipt == "" {
		fmt.Fprintln(diagnostic, "durable-worker requires --envelope, --receipt-sha256 and --config")
		return 2
	}

	if *typed {
		return runTypedWorker(ctx, *envelope, *receipt, *configPath, output, diagnostic)
	}

	runtime, err := loadRuntime(*envelope, *receipt)
	if err != nil {
		fmt.Fprintf(diagnostic, "durable-worker admission: %v\n", err)
		return 2
	}
	target, admitted := runtime.DurableReservationTarget()
	if !admitted {
		fmt.Fprintln(diagnostic, "durable-worker admission: missing commit target")
		return 2
	}
	configFile, err := openRegular(*configPath)
	if err != nil {
		fmt.Fprintf(diagnostic, "durable-worker configuration: %v\n", err)
		return 2
	}
	config, err := decodeConfig(configFile)
	configFile.Close()
	if err != nil {
		fmt.Fprintf(diagnostic, "durable-worker configuration: %v\n", err)
		return 2
	}
	access, err := config.access(target)
	if err != nil {
		fmt.Fprintf(diagnostic, "durable-worker authorization: %v\n", err)
		return 2
	}

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	disposition, invocationErr := runtime.RunMainWithDurableReservationBatchContext(ctx, access)
	return writeWorkerOutcome(output, diagnostic, workerOutcome(disposition, invocationErr), invocationErr)
}

func writeWorkerOutcome(output, diagnostic io.Writer, report outcomeJSON, invocationErr error) int {
	if err := json.NewEncoder(output).Encode(report); err != nil {
		fmt.Fprintln(diagnostic, "durable-worker: cannot write invocation outcome")
		return 2
	}
	if invocationErr != nil {
		return 1
	}
	return 0
}

func loadRuntime(path, receipt string) (*vm.Runtime, error) {
	input, err := openRegular(path)
	if err != nil {
		return nil, err
	}
	defer input.Close()
	fixture, err := warehouse.LoadPromotedFixture(input, receipt)
	if err != nil {
		return nil, err
	}
	// Splash may print an incidental transcript. Only the detached invocation
	// outcome is written to the worker's stdout.
	return fixture.NewCommitRuntime(io.Discard, vm.Limits{Instructions: 4096, Frames: 12})
}

// Reject nonregular inputs before opening and verify the opened input as well.
// The supervisor owns the input paths and keeps them stable for this worker.
func openRegular(path string) (*os.File, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("expected a regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, err = file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		file.Close()
		return nil, errors.New("expected an opened regular file")
	}
	return file, nil
}
