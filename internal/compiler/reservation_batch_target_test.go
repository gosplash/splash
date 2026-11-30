package compiler_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"testing"
	"time"

	"gosplash.dev/splash/internal/vm"
)

func TestPromotedReservationApprovalTarget(t *testing.T) {
	program := batchContextCode(t, reservationBatchSource)
	release := sha256.Sum256([]byte("synthetic approved receipt"))
	artifact := sha256.Sum256([]byte("synthetic approved bytecode identity"))
	for _, test := range []struct {
		name          string
		otherRelease  [sha256.Size]byte
		otherRole     string
		otherArtifact [sha256.Size]byte
	}{
		{"release", sha256.Sum256([]byte("second synthetic receipt")), "commit", artifact},
		{"role", release, "shortage", artifact},
		{"artifact", release, "commit", sha256.Sum256([]byte("second synthetic bytecode identity"))},
		{"legacy runtime", [sha256.Size]byte{}, "", [sha256.Size]byte{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			prepared, err := vm.NewPromotedReservationBatchRuntime(program, io.Discard, batchLimits, release, "commit", artifact)
			if err != nil {
				t.Fatal(err)
			}
			var other *vm.Runtime
			if test.otherRole == "" {
				other, err = vm.New(program, io.Discard, batchLimits)
			} else {
				other, err = vm.NewPromotedReservationBatchRuntime(program, io.Discard, batchLimits, test.otherRelease, test.otherRole, test.otherArtifact)
			}
			if err != nil {
				t.Fatal(err)
			}
			stock := map[int64]int64{17: 10, 23: 9}
			fixture, legacy, authorization := newBatchFixture(t, stock, standardBatchLines())
			access := batchContextAccess(legacy)
			clockCalls := 0
			access.Clock = func() time.Time { clockCalls++; return legacy.Clock() }
			disposition, err := prepared.RunMainWithReservationBatchContext(t.Context(), access)
			requireReservationTargetDenial(t, err)
			if disposition != (vm.ReservationBatchDisposition{}) {
				t.Fatalf("legacy approval disposition = %+v", disposition)
			}
			access.Approval = prepared.NewReservationBatchApproval(authorization)
			disposition, err = other.RunMainWithReservationBatchContext(t.Context(), access)
			requireReservationTargetDenial(t, err)
			if disposition != (vm.ReservationBatchDisposition{}) || clockCalls != 0 {
				t.Fatalf("target mismatch disposition = %+v, clock calls = %d", disposition, clockCalls)
			}
			requireBatchState(t, fixture, stock, vm.ReservationBatchReceipt{}, 0)
			requireReservationAudit(t, fixture.events, batchAudit(vm.ReservationDenied), batchAudit(vm.ReservationDenied))

			reloaded, err := vm.NewPromotedReservationBatchRuntime(program, io.Discard, batchLimits, release, "commit", artifact)
			if err != nil {
				t.Fatal(err)
			}
			receipt := vm.ReservationBatchReceipt{ID: 1, Request: authorization.Request}
			disposition, err = reloaded.RunMainWithReservationBatchContext(t.Context(), access)
			if err != nil || disposition != (vm.ReservationBatchDisposition{
				State: vm.BatchCommitted, ApprovalConsumed: true,
				Result: vm.ReservationBatchResult{Outcome: vm.ReservationCommitted, Receipt: receipt},
			}) || clockCalls != 1 {
				t.Fatalf("matching target disposition = %+v, clock calls = %d, error = %v", disposition, clockCalls, err)
			}
			requireBatchState(t, fixture, map[int64]int64{17: 7, 23: 5}, receipt, 1)
			requireReservationAudit(t, fixture.events, batchAudit(vm.ReservationDenied), batchAudit(vm.ReservationDenied),
				batchAudit(vm.ReservationApproved), batchAudit(vm.ReservationCommitted))
		})
	}
}

func requireReservationTargetDenial(t *testing.T, err error) {
	t.Helper()
	fault := requireReservationError(t, err, vm.HostOperationDenied, false)
	if fault.Detail != "inventory.reserve_batch approval does not match the artifact target" {
		t.Fatalf("target denial detail = %q", fault.Detail)
	}
}

func TestPromotedReservationRetainsCanceledDisposition(t *testing.T) {
	program := batchContextCode(t, reservationBatchSource)
	for _, known := range []bool{true, false} {
		name := "lost receipt"
		if known {
			name = "known commit"
		}
		t.Run(name, func(t *testing.T) {
			fixture, legacy, authorization := newBatchFixture(t, map[int64]int64{17: 10, 23: 9}, standardBatchLines())
			prepared, err := vm.NewPromotedReservationBatchRuntime(program, io.Discard, batchLimits,
				sha256.Sum256([]byte("receipt")), "commit", sha256.Sum256([]byte("artifact")))
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			access := batchContextAccess(legacy)
			access.Approval = prepared.NewReservationBatchApproval(authorization)
			access.Reserve = func(received context.Context, request vm.ReservationBatchRequest) (vm.ReservationBatchResult, error) {
				if received != ctx || request != authorization.Request {
					t.Fatal("adapter received a different context or request")
				}
				result, err := legacy.Reserve(request)
				cancel()
				if !known {
					return vm.ReservationBatchResult{}, errors.New("synthetic reply unavailable")
				}
				return result, err
			}
			disposition, err := prepared.RunMainWithReservationBatchContext(ctx, access)
			receipt := vm.ReservationBatchReceipt{ID: 1, Request: authorization.Request}
			expected := vm.ReservationBatchDisposition{State: vm.BatchUnknown, ApprovalConsumed: true}
			terminal := batchAudit(vm.ReservationAdapterError)
			terminal.OutcomeUnknown = true
			if known {
				expected.State = vm.BatchCommitted
				expected.Result = vm.ReservationBatchResult{Outcome: vm.ReservationCommitted, Receipt: receipt}
				terminal = batchAudit(vm.ReservationCommitted)
			} else {
				requireBatchContextFault(t, err, vm.HostUnavailable, true)
			}
			if disposition != expected || !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled result = %+v, error = %v, want %+v", disposition, err, expected)
			}
			requireBatchState(t, fixture, map[int64]int64{17: 7, 23: 5}, receipt, 1)
			requireReservationAudit(t, fixture.events, batchAudit(vm.ReservationApproved), terminal)
		})
	}
}
