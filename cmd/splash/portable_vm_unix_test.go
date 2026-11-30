//go:build darwin || linux

package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"gosplash.dev/splash/internal/vm"
)

func TestOpenedPortableVMFileRejectsFIFO(t *testing.T) {
	const inputEnv = "SPLASH_TEST_PORTABLE_FIFO"
	if path := os.Getenv(inputEnv); path != "" {
		// Exercise the actual open and handle check without the pathname check.
		file, err := openPortableVMFile(path)
		if file != nil {
			file.Close()
		}
		var rejected *vm.Error
		if file != nil || !errors.As(err, &rejected) || rejected.Code != vm.InvalidBytecode ||
			rejected.Detail != "portable artifact must be a regular file" {
			t.Fatalf("expected FIFO rejection from the opened handle, got %v", err)
		}
		return
	}

	path := filepath.Join(t.TempDir(), "fifo.spb")
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	// A test child keeps a blocking-open regression from stalling the Go suite.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+t.Name()+"$")
	cmd.Env = append(os.Environ(), inputEnv+"="+path)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("expected prompt FIFO rejection, got %v (%v)\n%s", err, ctx.Err(), output)
	}
}
