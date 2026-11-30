//go:build splash_c_abi && cgo

package main

import (
	"context"
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/vm"
)

func registryApplication(t *testing.T, r *registry) handle {
	t.Helper()
	raw, err := bytecode.EncodeClosedApplication(bytecode.Program{Functions: []bytecode.Function{{
		Result: ir.Void,
		Code: []bytecode.Instruction{
			{Op: bytecode.Const, Kind: ir.Int, Int: 7},
			{Op: bytecode.Print},
			{Op: bytecode.Return},
		},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	app, err := vm.LoadClosed(raw)
	if err != nil {
		t.Fatal(err)
	}
	id, err := r.addApplication(app)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func registryInvocation(t *testing.T, r *registry) handle {
	t.Helper()
	id, err := r.createInvocation()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (r *registry) run(instance, invocation handle) ([]byte, error) {
	var output []byte
	var err error
	r.runWithResult(instance, invocation, func(data []byte, fault error) {
		output, err = data, fault
	})
	return output, err
}

func TestRegistryRemainsBusyWhileReturningResult(t *testing.T) {
	var r registry
	instance, err := r.createInstance(registryApplication(t, &r), vm.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	active := registryInvocation(t, &r)
	fresh := registryInvocation(t, &r)
	projecting := make(chan struct{})
	releaseProjection := make(chan struct{})
	finished := make(chan struct{})
	unblock := sync.OnceFunc(func() {
		close(releaseProjection)
		<-finished
	})
	defer unblock()
	go func() {
		defer close(finished)
		r.runWithResult(instance, active, func([]byte, error) {
			close(projecting)
			<-releaseProjection
		})
	}()
	<-projecting
	if _, err := r.run(instance, fresh); err != errBusy {
		t.Fatalf("overlapping run during result projection returned %v", err)
	}
	for _, id := range []handle{instance, active} {
		if err := r.release(id); err != errBusy {
			t.Fatalf("release of %d during result projection returned %v", id, err)
		}
	}
	unblock()
	if out, err := r.run(instance, fresh); string(out) != "7\n" || err != nil {
		t.Fatalf("fresh invocation after result projection returned %q, %v", out, err)
	}
}

func TestRegistryHandlesAreTypedMonotonicAndReleasable(t *testing.T) {
	var r registry
	app := registryApplication(t, &r)
	token := registryInvocation(t, &r)
	inst, err := r.createInstance(app, vm.DefaultLimits())
	if err != nil || !(0 < app && app < token && token < inst) {
		t.Fatalf("handles = %d %d %d, error = %v", app, token, inst, err)
	}
	for _, wrongApp := range []handle{0, token, inst} {
		if id, err := r.createInstance(wrongApp, vm.DefaultLimits()); id != 0 || err != errInvalidHandle {
			t.Fatalf("invalid application returned %d, %v", id, err)
		}
	}
	for _, wrongToken := range []handle{0, app, inst} {
		if err := r.cancelInvocation(wrongToken); err != errInvalidHandle {
			t.Fatalf("invalid cancel returned %v", err)
		}
	}
	if _, err := r.run(app, token); err != errInvalidHandle {
		t.Fatalf("wrong instance run returned %v", err)
	}
	if _, err := r.run(inst, app); err != errInvalidHandle {
		t.Fatalf("wrong invocation run returned %v", err)
	}
	if err := r.release(app); err != nil {
		t.Fatal(err)
	}
	if err := r.release(app); err != errInvalidHandle {
		t.Fatalf("stale release returned %v", err)
	}
	if _, err := r.createInstance(app, vm.DefaultLimits()); err != errInvalidHandle {
		t.Fatalf("stale application returned %v", err)
	}

	out, err := r.run(inst, token)
	if string(out) != "7\n" || err != nil {
		t.Fatalf("independent instance returned %q, %v", out, err)
	}
	if _, err := r.run(inst, token); err != errInvocationUsed {
		t.Fatalf("reused invocation returned %v", err)
	}
	two := registryInvocation(t, &r)
	if two <= inst {
		t.Fatalf("released identity was reused: %d after %d", two, inst)
	}
	if err := r.release(inst); err != nil || string(out) != "7\n" {
		t.Fatalf("release changed output %q or returned error %v", out, err)
	}
	if _, err := r.run(inst, two); err != errInvalidHandle {
		t.Fatalf("stale instance returned %v", err)
	}
}

func TestRegistryHandleCounterNeverWraps(t *testing.T) {
	r := registry{last: math.MaxUint64 - 1}
	maximum := registryInvocation(t, &r)
	if maximum != math.MaxUint64 {
		t.Fatalf("last handle = %d", maximum)
	}
	if err := r.release(maximum); err != nil {
		t.Fatal(err)
	}
	if got, err := r.createInvocation(); got != 0 || err != errHandleExhausted {
		t.Fatalf("exhausted allocation returned %d, %v", got, err)
	}
}

func TestRegistryPreCanceledTokenAndPartialFaultOutput(t *testing.T) {
	var r registry
	app := registryApplication(t, &r)
	limits := vm.DefaultLimits()
	limits.Instructions = 2
	inst, err := r.createInstance(app, limits)
	if err != nil {
		t.Fatal(err)
	}
	canceled := registryInvocation(t, &r)
	for range 2 {
		if err := r.cancelInvocation(canceled); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := r.run(inst, canceled); len(out) != 0 || err != context.Canceled {
		t.Fatalf("pre-canceled invocation returned %q and %v", out, err)
	}
	if _, err := r.run(inst, canceled); err != errInvocationUsed {
		t.Fatalf("accepted pre-canceled token was reusable: %v", err)
	}
	out, err := r.run(inst, registryInvocation(t, &r))
	var fault *vm.Error
	if !errors.As(err, &fault) || fault.Code != vm.InstructionLimit || fault.InstructionCount != 2 || fault.FrameDepth != 1 ||
		string(out) != "7\n" {
		t.Fatalf("bounded invocation returned %q and %v", out, err)
	}
}

func TestRegistryBusyDoesNotConsumeAndCancellationIsLocal(t *testing.T) {
	var r registry
	entered, release := make(chan struct{}), make(chan struct{})
	firstCall := true
	defer close(release)
	inst, err := r.addInstance(func(ctx context.Context) ([]byte, error) {
		if firstCall {
			firstCall = false
			close(entered)
			<-release
		}
		return []byte("partial\n"), ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	other, err := r.addInstance(func(ctx context.Context) ([]byte, error) {
		return []byte("independent\n"), ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	active, fresh, otherToken := registryInvocation(t, &r), registryInvocation(t, &r), registryInvocation(t, &r)
	type outcome struct {
		output []byte
		err    error
	}
	finished := make(chan outcome, 1)
	go func() {
		out, err := r.run(inst, active)
		finished <- outcome{out, err}
	}()
	select {
	case <-entered:
	case premature := <-finished:
		t.Fatalf("active invocation ended before entry: %+v", premature)
	case <-time.After(5 * time.Second):
		t.Fatal("active invocation never entered")
	}
	if _, err := r.run(inst, fresh); err != errBusy {
		t.Fatalf("overlap returned %v", err)
	}
	if _, err := r.run(other, active); err != errBusy {
		t.Fatalf("active token on different instance returned %v", err)
	}
	for _, id := range []handle{inst, active} {
		if err := r.release(id); err != errBusy {
			t.Fatalf("release active handle %d returned %v", id, err)
		}
	}
	if out, err := r.run(other, otherToken); err != nil || string(out) != "independent\n" {
		t.Fatalf("independent run returned %q, %v", out, err)
	}
	for range 2 {
		if err := r.cancelInvocation(active); err != nil {
			t.Fatal(err)
		}
	}
	// Sending releases the first callback without closing the cleanup channel.
	release <- struct{}{}
	select {
	case canceled := <-finished:
		if string(canceled.output) != "partial\n" || canceled.err != context.Canceled {
			t.Fatalf("canceled run returned %+v", canceled)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled invocation did not complete")
	}
	if err := r.cancelInvocation(active); err != nil {
		t.Fatal(err)
	}
	if _, err := r.run(inst, active); err != errInvocationUsed {
		t.Fatalf("accepted token was reusable: %v", err)
	}
	if out, err := r.run(inst, fresh); err != nil || string(out) != "partial\n" {
		t.Fatalf("fresh invocation affected by old cancellation: %q, %v", out, err)
	}
	if err := r.release(active); err != nil {
		t.Fatal(err)
	}
	if err := r.cancelInvocation(active); err != errInvalidHandle {
		t.Fatalf("stale cancel returned %v", err)
	}
}
