package compiler_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/vm"
)

func newBatchContextRuntime(t *testing.T, source string, output io.Writer, limits vm.Limits) *vm.Runtime {
	t.Helper()
	runtime, err := vm.New(batchContextCode(t, source), output, limits)
	if err != nil {
		t.Fatal(err)
	}
	return runtime
}

func batchContextCode(t *testing.T, source string) bytecode.Program {
	t.Helper()
	program, err := verifiedReservation(t, source).LowerVM()
	if err != nil {
		t.Fatal(err)
	}
	code, err := bytecode.Lower(program)
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func batchContextAccess(access vm.InventoryReservationBatchAccess) vm.InventoryReservationBatchAccessContext {
	return vm.InventoryReservationBatchAccessContext{
		Identity: access.Identity, Scope: access.Scope, Approval: access.Approval,
		Clock: access.Clock, Audit: access.Audit,
		Reserve: func(_ context.Context, request vm.ReservationBatchRequest) (vm.ReservationBatchResult, error) {
			return access.Reserve(request)
		},
	}
}

func cancelDuringBatchCallback(
	t *testing.T,
	runtime *vm.Runtime,
	access func(context.Context, func()) vm.InventoryReservationBatchAccessContext,
) (vm.ReservationBatchDisposition, error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered, released := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	defer release()
	gate := func() {
		close(entered)
		<-released
	}
	type completed struct {
		disposition vm.ReservationBatchDisposition
		err         error
	}
	finished := make(chan completed, 1)
	binding := access(ctx, gate)
	go func() {
		disposition, err := runtime.RunMainWithReservationBatchContext(ctx, binding)
		finished <- completed{disposition, err}
	}()
	select {
	case <-entered:
		cancel()
		release()
	case early := <-finished:
		t.Fatalf("run ended before callback: %+v", early)
	case <-time.After(5 * time.Second):
		t.Fatal("run did not reach callback")
	}
	select {
	case result := <-finished:
		return result.disposition, result.err
	case <-time.After(5 * time.Second):
		t.Fatal("run did not finish after releasing callback")
		return vm.ReservationBatchDisposition{}, nil
	}
}

func TestBatchContextBeforeApprovalKeepsApprovalUsable(t *testing.T) {
	for _, test := range []struct {
		name  string
		start func(*testing.T, *vm.Runtime, vm.InventoryReservationBatchAccessContext) (vm.ReservationBatchDisposition, error)
		code  vm.ErrorCode
		err   error
		audit []vm.ReservationAudit
	}{
		{
			name: "already canceled", err: context.Canceled,
			start: func(_ *testing.T, runtime *vm.Runtime, access vm.InventoryReservationBatchAccessContext) (vm.ReservationBatchDisposition, error) {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				return runtime.RunMainWithReservationBatchContext(ctx, access)
			},
		},
		{
			name: "deadline passed", err: context.DeadlineExceeded,
			start: func(_ *testing.T, runtime *vm.Runtime, access vm.InventoryReservationBatchAccessContext) (vm.ReservationBatchDisposition, error) {
				ctx, cancel := context.WithDeadline(context.Background(), time.Unix(10, 0))
				defer cancel()
				return runtime.RunMainWithReservationBatchContext(ctx, access)
			},
		},
		{
			name: "nil context", code: vm.InvalidInvocation,
			start: func(_ *testing.T, runtime *vm.Runtime, access vm.InventoryReservationBatchAccessContext) (vm.ReservationBatchDisposition, error) {
				return runtime.RunMainWithReservationBatchContext(nil, access)
			},
		},
		{
			name: "clock at exact expiry", code: vm.HostOperationDenied, audit: []vm.ReservationAudit{batchAudit(vm.ReservationDenied)},
			start: func(_ *testing.T, runtime *vm.Runtime, access vm.InventoryReservationBatchAccessContext) (vm.ReservationBatchDisposition, error) {
				access.Clock = func() time.Time { return time.Unix(11, 0) }
				return runtime.RunMainWithReservationBatchContext(context.Background(), access)
			},
		},
		{
			name: "canceled inside clock", err: context.Canceled, audit: []vm.ReservationAudit{batchAudit(vm.ReservationCanceledBeforeDispatch)},
			start: func(t *testing.T, runtime *vm.Runtime, access vm.InventoryReservationBatchAccessContext) (vm.ReservationBatchDisposition, error) {
				return cancelDuringBatchCallback(t, runtime, func(_ context.Context, gate func()) vm.InventoryReservationBatchAccessContext {
					clock := access.Clock
					access.Clock = func() time.Time {
						gate()
						return clock()
					}
					return access
				})
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			opening := map[int64]int64{17: 10, 23: 9}
			fixture, access, auth := newBatchFixture(t, opening, standardBatchLines())
			var output bytes.Buffer
			runtime := newBatchContextRuntime(t, reservationBatchSource, &output, batchLimits)
			disposition, err := test.start(t, runtime, batchContextAccess(access))
			if disposition != (vm.ReservationBatchDisposition{}) || output.Len() != 0 {
				t.Fatalf("before approval: disposition=%+v output=%q", disposition, &output)
			}
			if test.code != "" {
				requireBatchContextFault(t, err, test.code, false)
			} else if err != test.err {
				t.Fatalf("error = %v, want %v", err, test.err)
			}
			requireBatchState(t, fixture, opening, vm.ReservationBatchReceipt{}, 0)
			requireReservationAudit(t, fixture.events, test.audit...)
			receipt := vm.ReservationBatchReceipt{ID: 1, Request: auth.Request}
			want := vm.ReservationBatchDisposition{
				State: vm.BatchCommitted, ApprovalConsumed: true,
				Result: vm.ReservationBatchResult{Outcome: vm.ReservationCommitted, Receipt: receipt},
			}
			disposition, err = runtime.RunMainWithReservationBatchContext(context.Background(), batchContextAccess(access))
			if err != nil || disposition != want || output.String() != "1\n" {
				t.Fatalf("subsequent approved execution: disposition=%+v output=%q error=%v", disposition, &output, err)
			}
			requireBatchState(t, fixture, map[int64]int64{17: 7, 23: 5}, receipt, 1)
		})
	}
}

func TestBatchContextCancellationAfterApprovalKeepsItConsumedWithoutDispatch(t *testing.T) {
	opening := map[int64]int64{17: 10, 23: 9}
	fixture, access, _ := newBatchFixture(t, opening, standardBatchLines())
	var output bytes.Buffer
	runtime := newBatchContextRuntime(t, reservationBatchSource, &output, batchLimits)
	disposition, err := cancelDuringBatchCallback(t, runtime, func(_ context.Context, gate func()) vm.InventoryReservationBatchAccessContext {
		binding := batchContextAccess(access)
		binding.Audit = func(event vm.ReservationAudit) {
			access.Audit(event)
			if event.Outcome == vm.ReservationApproved {
				gate()
			}
		}
		return binding
	})
	if disposition != (vm.ReservationBatchDisposition{ApprovalConsumed: true}) || err != context.Canceled || output.Len() != 0 {
		t.Fatalf("post-approval cancellation: disposition=%+v output=%q error=%v", disposition, &output, err)
	}
	disposition, err = runtime.RunMainWithReservationBatchContext(context.Background(), batchContextAccess(access))
	requireBatchContextFault(t, err, vm.HostOperationDenied, false)
	if disposition != (vm.ReservationBatchDisposition{}) || output.Len() != 0 {
		t.Fatalf("second use: disposition=%+v output=%q", disposition, &output)
	}
	requireBatchState(t, fixture, opening, vm.ReservationBatchReceipt{}, 0)
	requireReservationAudit(t, fixture.events, batchAudit(vm.ReservationApproved),
		batchAudit(vm.ReservationCanceledBeforeDispatch), batchAudit(vm.ReservationDenied))
}

func TestBatchContextDispositionSurvivesCancellationAfterDispatch(t *testing.T) {
	for _, test := range []struct {
		name   string
		stock  int64
		state  vm.ReservationBatchDispositionState
		audit  vm.ReservationOutcome
		code   vm.ErrorCode
		change func(vm.ReservationBatchResult) (vm.ReservationBatchResult, error)
	}{
		{name: "commit", stock: 9, state: vm.BatchCommitted, audit: vm.ReservationCommitted},
		{name: "known business rejection", stock: 3, state: vm.BatchRejected, audit: vm.ReservationInsufficientStock},
		{
			name: "commit with lost reply", stock: 9, state: vm.BatchUnknown, audit: vm.ReservationAdapterError, code: vm.HostUnavailable,
			change: func(result vm.ReservationBatchResult) (vm.ReservationBatchResult, error) {
				return result, errors.New("private adapter error")
			},
		},
		{
			name: "commit with invalid reply", stock: 9, state: vm.BatchUnknown, audit: vm.ReservationInvalidResponse, code: vm.HostInvalidResponse,
			change: func(result vm.ReservationBatchResult) (vm.ReservationBatchResult, error) {
				result.Receipt.ID = 0
				return result, nil
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			opening := map[int64]int64{17: 10, 23: test.stock}
			fixture, access, auth := newBatchFixture(t, opening, standardBatchLines())
			var output bytes.Buffer
			runtime := newBatchContextRuntime(t, reservationBatchSource, &output, batchLimits)
			disposition, err := cancelDuringBatchCallback(t, runtime, func(ctx context.Context, gate func()) vm.InventoryReservationBatchAccessContext {
				binding := batchContextAccess(access)
				binding.Reserve = func(passed context.Context, request vm.ReservationBatchRequest) (vm.ReservationBatchResult, error) {
					if passed != ctx || request != auth.Request {
						t.Error("adapter did not receive the exact context and ordered request")
					}
					result, err := access.Reserve(request)
					gate() // The synthetic transaction decided before its reply was delivered.
					if passed.Err() != context.Canceled {
						t.Error("adapter did not observe invocation cancellation")
					}
					if err == nil && test.change != nil {
						return test.change(result)
					}
					return result, err
				}
				return binding
			})
			var receipt vm.ReservationBatchReceipt
			stock := opening
			if test.stock >= 4 {
				stock = map[int64]int64{17: 7, 23: test.stock - 4}
				receipt = vm.ReservationBatchReceipt{ID: 1, Request: auth.Request}
			}
			want := vm.ReservationBatchDisposition{State: test.state, ApprovalConsumed: true}
			if test.state == vm.BatchCommitted || test.state == vm.BatchRejected {
				want.Result = vm.ReservationBatchResult{Outcome: test.audit, Receipt: receipt}
			}
			if disposition != want || output.Len() != 0 || !errors.Is(err, context.Canceled) {
				t.Fatalf("after dispatch: disposition=%+v want=%+v output=%q error=%v", disposition, want, &output, err)
			}
			if test.code != "" {
				fault := requireReservationError(t, err, test.code, true)
				if fault.InstructionCount == 0 || fault.FrameDepth != 1 || strings.Contains(err.Error(), "private adapter error") {
					t.Fatalf("invalid or unsanitized fault: %+v", err)
				}
			} else if err != context.Canceled {
				t.Fatalf("known outcome invocation error = %v", err)
			}
			disposition, err = runtime.RunMainWithReservationBatchContext(context.Background(), batchContextAccess(access))
			requireBatchContextFault(t, err, vm.HostOperationDenied, false)
			if disposition != (vm.ReservationBatchDisposition{}) || output.Len() != 0 {
				t.Fatalf("second use: disposition=%+v output=%q", disposition, &output)
			}
			requireBatchState(t, fixture, stock, receipt, 1)
			terminal := batchAudit(test.audit)
			terminal.OutcomeUnknown = test.state == vm.BatchUnknown
			requireReservationAudit(t, fixture.events, batchAudit(vm.ReservationApproved), terminal, batchAudit(vm.ReservationDenied))
		})
	}
}

func TestBatchContextInstructionBoundary(t *testing.T) {
	code := batchContextCode(t, reservationBatchSource)
	pc := slices.IndexFunc(code.Functions[code.Entry].Code, func(op bytecode.Instruction) bool { return op.Op == bytecode.HostCall })
	if pc <= 0 {
		t.Fatal("fixture must prepare operands before the host call")
	}
	for _, test := range []struct {
		name      string
		budget    uint64
		committed bool
	}{
		{"before dispatch", uint64(pc), false},
		{"after dispatch", uint64(pc) + 1, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			opening := map[int64]int64{17: 10, 23: 9}
			fixture, access, auth := newBatchFixture(t, opening, standardBatchLines())
			var output bytes.Buffer
			runtime, err := vm.New(code, &output, vm.Limits{Instructions: test.budget, Frames: 1})
			if err != nil {
				t.Fatal(err)
			}
			disposition, err := runtime.RunMainWithReservationBatchContext(context.Background(), batchContextAccess(access))
			var fault *vm.Error
			if !errors.As(err, &fault) || fault.Code != vm.InstructionLimit ||
				fault.InstructionCount != test.budget || fault.HostOutcomeUnknown || output.Len() != 0 {
				t.Fatalf("output=%q error=%+v, want instruction limit after %d opcodes", &output, err, test.budget)
			}
			if !test.committed {
				if disposition != (vm.ReservationBatchDisposition{}) {
					t.Fatalf("pre-dispatch disposition = %+v", disposition)
				}
				requireBatchState(t, fixture, opening, vm.ReservationBatchReceipt{}, 0)
				requireReservationAudit(t, fixture.events, batchAudit(vm.ReservationBudgetExhausted))
				return
			}
			receipt := vm.ReservationBatchReceipt{ID: 1, Request: auth.Request}
			want := vm.ReservationBatchDisposition{State: vm.BatchCommitted, ApprovalConsumed: true,
				Result: vm.ReservationBatchResult{Outcome: vm.ReservationCommitted, Receipt: receipt}}
			if disposition != want {
				t.Fatalf("after-dispatch disposition = %+v, want %+v", disposition, want)
			}
			requireBatchState(t, fixture, map[int64]int64{17: 7, 23: 5}, receipt, 1)
			requireReservationAudit(t, fixture.events, batchAudit(vm.ReservationApproved), batchAudit(vm.ReservationCommitted))
		})
	}
}

func TestBatchContextAdapterErrorDoesNotImplyInvocationCancellation(t *testing.T) {
	opening := map[int64]int64{17: 10, 23: 9}
	fixture, access, _ := newBatchFixture(t, opening, standardBatchLines())
	binding := batchContextAccess(access)
	binding.Reserve = func(context.Context, vm.ReservationBatchRequest) (vm.ReservationBatchResult, error) {
		fixture.calls.Add(1)
		return vm.ReservationBatchResult{}, context.Canceled
	}
	runtime := newBatchContextRuntime(t, reservationBatchSource, io.Discard, batchLimits)
	disposition, err := runtime.RunMainWithReservationBatchContext(context.Background(), binding)
	requireReservationError(t, err, vm.HostUnavailable, true)
	if disposition != (vm.ReservationBatchDisposition{State: vm.BatchUnknown, ApprovalConsumed: true}) || errors.Is(err, context.Canceled) {
		t.Fatalf("disposition=%+v error=%v, want unknown with only the VM fault", disposition, err)
	}
	requireBatchState(t, fixture, opening, vm.ReservationBatchReceipt{}, 1)
	terminal := batchAudit(vm.ReservationAdapterError)
	terminal.OutcomeUnknown = true
	requireReservationAudit(t, fixture.events, batchAudit(vm.ReservationApproved), terminal)
}

func TestBatchContextKeepsInvocationLimitsAndExactRequest(t *testing.T) {
	maxAggregateSlots := uint64(0)
	for _, test := range []struct {
		name   string
		source string
		limits vm.Limits
		code   vm.ErrorCode
		audit  []vm.ReservationAudit
	}{
		{"frame", reservationBatchSource, vm.Limits{Instructions: 1000}, vm.FrameLimit, nil},
		{"instructions", reservationBatchSource, vm.Limits{Frames: 2}, vm.InstructionLimit, nil},
		{"aggregate", reservationBatchSource, vm.Limits{Instructions: 1000, Frames: 2, AggregateSlots: &maxAggregateSlots}, vm.AggregateSlotLimit, nil},
		{"exact order", strings.Replace(reservationBatchSource, "[17, 23], [3, 4]", "[23, 17], [4, 3]", 1), batchLimits, vm.HostOperationDenied,
			[]vm.ReservationAudit{batchAudit(vm.ReservationDenied)}},
		{"invalid shape", strings.Replace(reservationBatchSource, "[17, 23], [3, 4]", "[17, 23], [3]", 1), batchLimits, vm.HostInvalidRequest,
			[]vm.ReservationAudit{batchAudit(vm.ReservationInvalidRequest)}},
	} {
		t.Run(test.name, func(t *testing.T) {
			stock := map[int64]int64{17: 10, 23: 9}
			fixture, access, _ := newBatchFixture(t, stock, standardBatchLines())
			runtime := newBatchContextRuntime(t, test.source, io.Discard, test.limits)
			disposition, err := runtime.RunMainWithReservationBatchContext(context.Background(), batchContextAccess(access))
			requireBatchContextFault(t, err, test.code, false)
			if disposition != (vm.ReservationBatchDisposition{}) {
				t.Fatalf("refused call disposition=%+v", disposition)
			}
			requireBatchState(t, fixture, stock, vm.ReservationBatchReceipt{}, 0)
			requireReservationAudit(t, fixture.events, test.audit...)
		})
	}
}

func requireBatchContextFault(t *testing.T, err error, code vm.ErrorCode, unknown bool) {
	t.Helper()
	var fault *vm.Error
	if !errors.As(err, &fault) || fault.Code != code || fault.HostOutcomeUnknown != unknown {
		t.Fatalf("error=%v, want VM fault %s (unknown=%v)", err, code, unknown)
	}
}
