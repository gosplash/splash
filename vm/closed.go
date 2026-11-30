// Package vm runs Splash artifacts in Go. It supports closed main execution
// and separately authorized stock lookup and order commitment from promoted
// Warehouse artifacts.
package vm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"

	"gosplash.dev/splash/internal/bytecode"
	runtimevm "gosplash.dev/splash/internal/vm"
)

// Limits specifies resources for each invocation. Zero grants no units of that
// resource. Frames and OutputBytes must be nonnegative.
type Limits struct {
	Instructions   uint64 // Dispatched VM instructions.
	Frames         int    // Active frames, including the entry.
	AggregateSlots uint64 // Logical allocation slots for Splash aggregate values.
	OutputBytes    int    // Captured output, including newlines.
}

// DefaultLimits returns one million instructions, 256 frames, one million
// aggregate slots, and 128 KiB of output per invocation.
func DefaultLimits() Limits {
	return Limits{
		Instructions:   1_000_000,
		Frames:         256,
		AggregateSlots: runtimevm.DefaultAggregateSlots,
		OutputBytes:    128 * 1024,
	}
}

func (limits Limits) valid() bool {
	return limits.Frames >= 0 && limits.OutputBytes >= 0
}

func (limits Limits) runtimeLimits() runtimevm.Limits {
	return runtimevm.Limits{
		Instructions: limits.Instructions, Frames: limits.Frames, AggregateSlots: &limits.AggregateSlots,
	}
}

var (
	// ErrInvalidArtifact indicates that the closed decoder rejected the input.
	ErrInvalidArtifact = errors.New("invalid closed Splash artifact")
	// ErrInvalidLimits indicates a negative frame or output limit.
	ErrInvalidLimits = errors.New("invalid Splash invocation limits")
	// ErrInvalidApplication indicates a nil or zero-value application.
	ErrInvalidApplication = errors.New("invalid closed Splash application")
	// ErrInvalidInstance indicates a nil or zero-value instance.
	ErrInvalidInstance = errors.New("invalid Splash VM instance")
	// ErrNilContext indicates a nil invocation context.
	ErrNilContext = errors.New("nil Splash invocation context")
	// ErrInstanceBusy indicates another invocation is active on the same
	// Instance, WarehouseReader or WarehouseCommitter.
	ErrInstanceBusy = errors.New("Splash VM instance is busy")
)

// ClosedApplication owns a validated closed bytecode program. The zero value
// is invalid. A loaded application can be used concurrently to instantiate
// independent runtimes.
type ClosedApplication struct {
	program *bytecode.Program
}

// LoadClosed decodes one complete closed v1 application artifact. It reports
// ErrInvalidArtifact for invalid or unsupported input. Keep data unchanged
// during the call. The application owns the decoded program after return, so
// callers can reuse data. Independently establish the artifact's provenance if
// your application requires it.
func LoadClosed(data []byte) (*ClosedApplication, error) {
	program, err := bytecode.DecodeClosedApplication(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalidArtifact, err)
	}
	return &ClosedApplication{program: &program}, nil
}

// Instantiate creates a reusable instance with a private runtime snapshot and
// a copy of the given limits. Its lifetime is managed by the Go garbage collector.
func (app *ClosedApplication) Instantiate(limits Limits) (*Instance, error) {
	if app == nil || app.program == nil {
		return nil, ErrInvalidApplication
	}
	if !limits.valid() {
		return nil, ErrInvalidLimits
	}
	state := &instanceState{output: boundedOutput{limit: limits.OutputBytes}}
	machine, err := runtimevm.New(*app.program, &state.output, limits.runtimeLimits())
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalidArtifact, err)
	}
	state.machine = machine
	return &Instance{state: state}, nil
}

// Instance is a reusable runtime for one closed application. The zero value is
// invalid. Copies refer to the same runtime.
type Instance struct {
	state *instanceState
}

type instanceState struct {
	mu      sync.Mutex
	machine *runtimevm.Runtime
	output  boundedOutput
}

func (state *instanceState) endInvocation() {
	state.output.data = nil
	state.mu.Unlock()
}

// Run starts a new main invocation with fresh limits and output. The returned
// bytes belong to the caller and include completed writes preceding a fault
// or cancellation. A write that would exceed the byte limit contributes no
// output. Run returns ctx.Err() when it observes cancellation between
// instructions. Concurrent calls on the same instance, including copies, return
// ErrInstanceBusy while another Run is active.
func (i *Instance) Run(ctx context.Context) ([]byte, error) {
	if i == nil || i.state == nil {
		return nil, ErrInvalidInstance
	}
	if ctx == nil {
		return nil, ErrNilContext
	}
	state := i.state
	if !state.mu.TryLock() {
		return nil, ErrInstanceBusy
	}
	defer state.endInvocation()

	err := state.machine.RunMainContext(ctx)
	output := state.output.data
	return output[:len(output):len(output)], executionError(err)
}

type boundedOutput struct {
	limit int
	data  []byte
}

func (out *boundedOutput) Write(data []byte) (int, error) {
	if !out.reserve(len(data)) {
		return 0, errOutputLimit
	}
	out.data = append(out.data, data...)
	return len(data), nil
}

func (out *boundedOutput) WriteString(data string) (int, error) {
	if !out.reserve(len(data)) {
		return 0, errOutputLimit
	}
	out.data = append(out.data, data...)
	return len(data), nil
}

func (out *boundedOutput) reserve(size int) bool {
	if size > out.limit-len(out.data) {
		return false
	}
	if needed := len(out.data) + size; needed > cap(out.data) {
		capacity := cap(out.data)
		capacity += min(capacity, out.limit-capacity)
		next := make([]byte, len(out.data), max(needed, capacity))
		copy(next, out.data)
		out.data = next
	}
	return true
}
