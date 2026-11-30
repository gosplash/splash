package vm_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"gosplash.dev/splash/vm"
)

const invocationFixture = `module app
fn main() { println("ready") }
`

func TestClosedHandlesAndInvalidConfiguration(t *testing.T) {
	var zeroApplication vm.ClosedApplication
	for _, app := range []*vm.ClosedApplication{nil, &zeroApplication} {
		if instance, err := app.Instantiate(vm.DefaultLimits()); instance != nil || !errors.Is(err, vm.ErrInvalidApplication) {
			t.Fatalf("invalid application accepted: instance = %v, error = %v", instance, err)
		}
	}

	var zeroInstance vm.Instance
	for _, instance := range []*vm.Instance{nil, &zeroInstance} {
		if output, err := instance.Run(context.Background()); output != nil || !errors.Is(err, vm.ErrInvalidInstance) {
			t.Fatalf("invalid instance accepted: output = %q, error = %v", output, err)
		}
	}

	app := loadApplication(t, invocationFixture)
	for _, limits := range []vm.Limits{{Frames: -1}, {OutputBytes: -1}} {
		if instance, err := app.Instantiate(limits); instance != nil || !errors.Is(err, vm.ErrInvalidLimits) {
			t.Fatalf("limits %+v accepted: instance = %v, error = %v", limits, instance, err)
		}
	}

	// A caller can reuse or edit its copy of the limits after instantiation.
	limits := vm.DefaultLimits()
	instance := instantiate(t, app, limits)
	limits.OutputBytes = 0
	if output, err := instance.Run(context.Background()); err != nil || string(output) != "ready\n" {
		t.Fatalf("changing caller limits affected the instance: output = %q, error = %v", output, err)
	}
	if output, err := instance.Run(nil); output != nil || !errors.Is(err, vm.ErrNilContext) {
		t.Fatalf("nil context accepted: output = %q, error = %v", output, err)
	}
}

func TestClosedCancellationKeepsInstanceReusable(t *testing.T) {
	instance := instantiate(t, loadApplication(t, invocationFixture), vm.DefaultLimits())
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, stopTimer := context.WithDeadline(context.Background(), time.Unix(1, 0))
	defer stopTimer()
	for _, ctx := range []context.Context{canceled, expired} {
		if out, err := instance.Run(ctx); err != ctx.Err() || len(out) != 0 {
			t.Fatalf("canceled run output = %q, error = %v, want %v", out, err, ctx.Err())
		}
	}
	if output, err := instance.Run(context.Background()); err != nil || string(output) != "ready\n" {
		t.Fatalf("run after cancellation output = %q, error = %v", output, err)
	}
}

type gatedContext struct {
	context.Context
	entered     chan struct{}
	enteredOnce sync.Once
	released    <-chan struct{}
}

func (ctx *gatedContext) Done() <-chan struct{} {
	ctx.enteredOnce.Do(func() { close(ctx.entered) })
	<-ctx.released
	return ctx.Context.Done()
}

type invocationResult struct {
	output []byte
	err    error
}

func waitForInvocation(t *testing.T, complete <-chan invocationResult) invocationResult {
	t.Helper()
	select {
	case result := <-complete:
		return result
	case <-time.After(5 * time.Second):
		t.Fatal("run did not complete")
		return invocationResult{}
	}
}

func TestClosedCopiesShareBusyStateAndOtherInstancesRunIndependently(t *testing.T) {
	app := loadApplication(t, invocationFixture)
	instance := instantiate(t, app, vm.DefaultLimits())
	copied := *instance

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	released := make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	defer release()
	gate := &gatedContext{Context: ctx, entered: make(chan struct{}), released: released}
	first := make(chan invocationResult, 1)
	go func() {
		output, err := instance.Run(gate)
		first <- invocationResult{output, err}
	}()
	select {
	case <-gate.entered:
	case early := <-first:
		t.Fatalf("first invocation ended before it entered the VM: %+v", early)
	case <-time.After(5 * time.Second):
		t.Fatal("first invocation did not enter the VM")
	}

	second := make(chan invocationResult, 1)
	go func() {
		output, err := copied.Run(context.Background())
		second <- invocationResult{output, err}
	}()
	if result := waitForInvocation(t, second); result.output != nil || !errors.Is(result.err, vm.ErrInstanceBusy) {
		t.Fatalf("copy sharing active instance returned %+v", result)
	}
	independent := make(chan invocationResult, 1)
	go func() {
		copiedApplication := *app
		other, err := copiedApplication.Instantiate(vm.DefaultLimits())
		if err != nil {
			independent <- invocationResult{err: err}
			return
		}
		output, err := other.Run(context.Background())
		independent <- invocationResult{output, err}
	}()
	if result := waitForInvocation(t, independent); result.err != nil || string(result.output) != "ready\n" {
		t.Fatalf("independent instance returned %+v", result)
	}

	cancel()
	release()
	if result := waitForInvocation(t, first); result.output != nil || result.err != context.Canceled {
		t.Fatalf("canceled shared invocation returned %+v", result)
	}
	if output, err := copied.Run(context.Background()); err != nil || string(output) != "ready\n" {
		t.Fatalf("reusing a copy after cancellation returned output %q, error %v", output, err)
	}
}
