package compiler_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"gosplash.dev/splash/internal/vm"
)

func durableFixture(t *testing.T, role string, limits vm.Limits, output io.Writer) (*vm.Runtime, vm.DurableReservationBatchAccess) {
	t.Helper()
	program := batchContextCode(t, reservationBatchSource)
	runtime, err := vm.NewPromotedReservationBatchRuntime(program, output, limits,
		sha256.Sum256([]byte("fixture hosted receipt")), role, sha256.Sum256([]byte("fixture artifact")))
	if err != nil {
		t.Fatal(err)
	}
	_, _, authorization := newBatchFixture(t, map[int64]int64{17: 10, 23: 9}, standardBatchLines())
	target, _ := runtime.DurableReservationTarget()
	return runtime, vm.DurableReservationBatchAccess{
		Issuance: vm.DurableReservationBatchRequest{
			Issuer: "fixture-issuer", IssuanceID: "fixture-001", Target: target, Authorization: authorization,
		},
		Identity: authorization.Identity, Scope: authorization.Scope,
	}
}

func TestDurableReservationDoesNotDispatchWithoutExactAuthority(t *testing.T) {
	for _, example := range []struct {
		name, role string
		limits     vm.Limits
		edit       func(*vm.DurableReservationBatchAccess)
		want       vm.ErrorCode
	}{
		{"shortage target", "shortage", batchLimits, nil, vm.InvalidInvocation},
		{"wrong release", "commit", batchLimits, func(a *vm.DurableReservationBatchAccess) { a.Issuance.Target.ReceiptDigest[0] ^= 1 }, vm.HostOperationDenied},
		{"wrong identity", "commit", batchLimits, func(a *vm.DurableReservationBatchAccess) { a.Identity.Invocation = "other" }, vm.HostOperationDenied},
		{"missing issuer", "commit", batchLimits, func(a *vm.DurableReservationBatchAccess) { a.Issuance.Issuer = "" }, vm.HostOperationDenied},
		{"missing issuance ID", "commit", batchLimits, func(a *vm.DurableReservationBatchAccess) { a.Issuance.IssuanceID = "" }, vm.HostOperationDenied},
		{"different request order", "commit", batchLimits, func(a *vm.DurableReservationBatchAccess) {
			lines := standardBatchLines()
			slices.Reverse(lines)
			a.Issuance.Authorization.Request = batchRequest(t, lines...)
		}, vm.HostOperationDenied},
		{"wrong scope", "commit", batchLimits, func(a *vm.DurableReservationBatchAccess) { a.Scope = vm.ReservationBatchScope{} }, vm.HostOperationDenied},
		{"missing adapter", "commit", batchLimits, func(a *vm.DurableReservationBatchAccess) { a.Reserve = nil }, vm.HostUnavailable},
		{"instruction limit", "commit", vm.Limits{Frames: 2}, nil, vm.InstructionLimit},
		{"host-call limit", "commit", vm.Limits{Instructions: 1000, Frames: 2, HostCalls: new(uint64)}, nil, vm.HostCallLimit},
	} {
		t.Run(example.name, func(t *testing.T) {
			var output bytes.Buffer
			runtime, access := durableFixture(t, example.role, example.limits, &output)
			access.Reserve = func(context.Context, vm.DurableReservationBatchRequest) (vm.DurableReservationBatchReply, error) {
				t.Fatal("unexpected reservation dispatch")
				return vm.DurableReservationBatchReply{}, nil
			}
			if example.edit != nil {
				example.edit(&access)
			}
			var audits []vm.ReservationAudit
			access.Audit = func(event vm.ReservationAudit) { audits = append(audits, event) }
			result, err := runtime.RunMainWithDurableReservationBatchContext(t.Context(), access)
			requireBatchContextFault(t, err, example.want, false)
			if example.want == vm.HostCallLimit {
				requireReservationAudit(t, audits, batchAudit(vm.ReservationBudgetExhausted))
			}
			if result != (vm.DurableReservationBatchDisposition{}) || output.Len() != 0 {
				t.Fatalf("denied result = %+v, output = %q", result, &output)
			}
		})
	}
}

func TestDurableReservationBindingDigest(t *testing.T) {
	_, access := durableFixture(t, "commit", batchLimits, io.Discard)
	digest := access.Issuance.BindingDigest()
	const want = "4b1d759ccd29b3b6be7059e9f994a2714fe4036380c7bd827e8601cc34a72a01"
	if hex.EncodeToString(digest[:]) != want {
		t.Fatalf("binding digest = %x, want %s", digest, want)
	}
}

func TestDurableReservationChecksAuthorityAndReplySeparately(t *testing.T) {
	for _, example := range []struct {
		name   string
		state  vm.ReservationBatchDispositionState
		change func(*vm.DurableReservationBatchReply)
		fault  vm.ErrorCode
	}{
		{"commit", vm.BatchCommitted, nil, ""},
		{"known rejection", vm.BatchRejected, nil, ""},
		{"durable denial", vm.BatchNoDispatch, nil, vm.HostOperationDenied},
		{"consumed denial", vm.BatchNoDispatch, func(r *vm.DurableReservationBatchReply) { r.Consumption = vm.DurableConsumed }, vm.HostInvalidResponse},
		{"known consumption and unknown write", vm.BatchUnknown, nil, vm.HostUnavailable},
		{"different digest", vm.BatchCommitted, func(r *vm.DurableReservationBatchReply) { r.RequestDigest[0] ^= 1 }, vm.HostInvalidResponse},
		{"invalid receipt", vm.BatchCommitted, func(r *vm.DurableReservationBatchReply) { r.Result.Receipt.ID = 0 }, vm.HostInvalidResponse},
		{"unconsumed commit", vm.BatchCommitted, func(r *vm.DurableReservationBatchReply) { r.Consumption = vm.DurableUnconsumed }, vm.HostInvalidResponse},
	} {
		t.Run(example.name, func(t *testing.T) {
			runtime, access := durableFixture(t, "commit", batchLimits, io.Discard)
			want := vm.DurableReservationBatchDisposition{State: example.state, Consumption: vm.DurableConsumed}
			request := access.Issuance.Authorization.Request
			switch example.state {
			case vm.BatchCommitted:
				want.Result = vm.ReservationBatchResult{Outcome: vm.ReservationCommitted, Receipt: vm.ReservationBatchReceipt{ID: 5, Request: request}}
			case vm.BatchRejected:
				want.Result = vm.ReservationBatchResult{Outcome: vm.ReservationInsufficientStock}
			case vm.BatchNoDispatch:
				want.Consumption = vm.DurableUnconsumed
			}
			calls := 0
			ctx := t.Context()
			access.Reserve = func(received context.Context, handoff vm.DurableReservationBatchRequest) (vm.DurableReservationBatchReply, error) {
				calls++
				if received != ctx || handoff.BindingDigest() != access.Issuance.BindingDigest() ||
					!slices.Equal(handoff.Authorization.Request.Lines(), standardBatchLines()) ||
					!slices.Equal(handoff.Authorization.Scope.SKUs(), []int64{17, 23}) {
					t.Fatalf("unexpected trusted handoff: %+v", handoff)
				}
				reply := vm.DurableReservationBatchReply{RequestDigest: handoff.BindingDigest(), DurableReservationBatchDisposition: want}
				if example.change != nil {
					example.change(&reply)
				}
				return reply, nil
			}
			result, err := runtime.RunMainWithDurableReservationBatchContext(ctx, access)
			if example.change != nil {
				want = vm.DurableReservationBatchDisposition{State: vm.BatchUnknown, Consumption: vm.DurableConsumptionUnknown}
			}
			if example.fault != "" {
				requireBatchContextFault(t, err, example.fault, want.State == vm.BatchUnknown)
			} else if err != nil {
				t.Fatal(err)
			}
			if result != want || calls != 1 {
				t.Fatalf("result = %+v, want %+v, adapter calls = %d", result, want, calls)
			}
		})
	}
}

func TestDurableReservationCanceledStoreDenialRetainsAudit(t *testing.T) {
	runtime, access := durableFixture(t, "commit", batchLimits, io.Discard)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var audit []vm.ReservationAudit
	access.Audit = func(event vm.ReservationAudit) { audit = append(audit, event) }
	var calls int
	access.Reserve = func(_ context.Context, request vm.DurableReservationBatchRequest) (vm.DurableReservationBatchReply, error) {
		calls++
		cancel()
		return vm.DurableReservationBatchReply{RequestDigest: request.BindingDigest()}, nil
	}
	result, err := runtime.RunMainWithDurableReservationBatchContext(ctx, access)
	if !errors.Is(err, context.Canceled) || calls != 1 || result != (vm.DurableReservationBatchDisposition{}) {
		t.Fatalf("canceled store denial returned %+v, %v, after %d calls", result, err, calls)
	}
	requireReservationAudit(t, audit, batchAudit(vm.ReservationDenied))
}

func TestDurableReservationCancellationPreservesAuthoritativeCommit(t *testing.T) {
	for _, replyLost := range []bool{false, true} {
		runtime, access := durableFixture(t, "commit", batchLimits, io.Discard)
		ctx, cancel := context.WithCancel(t.Context())
		calls := 0
		access.Reserve = func(received context.Context, request vm.DurableReservationBatchRequest) (vm.DurableReservationBatchReply, error) {
			calls++
			if received != ctx {
				t.Fatal("adapter received another context")
			}
			cancel()
			if replyLost {
				return vm.DurableReservationBatchReply{}, errors.New("synthetic reply unavailable")
			}
			return vm.DurableReservationBatchReply{
				RequestDigest: request.BindingDigest(),
				DurableReservationBatchDisposition: vm.DurableReservationBatchDisposition{
					State: vm.BatchCommitted, Consumption: vm.DurableConsumed,
					Result: vm.ReservationBatchResult{Outcome: vm.ReservationCommitted,
						Receipt: vm.ReservationBatchReceipt{ID: 5, Request: request.Authorization.Request}},
				},
			}, nil
		}
		result, err := runtime.RunMainWithDurableReservationBatchContext(ctx, access)
		cancel()
		if !errors.Is(err, context.Canceled) || calls != 1 {
			t.Fatalf("cancellation = %v, calls = %d", err, calls)
		}
		if replyLost {
			requireBatchContextFault(t, err, vm.HostUnavailable, true)
			if result.State != vm.BatchUnknown || result.Consumption != vm.DurableConsumptionUnknown || strings.Contains(err.Error(), "synthetic reply unavailable") {
				t.Fatalf("lost reply = %+v, error = %v", result, err)
			}
		} else if result.State != vm.BatchCommitted || result.Consumption != vm.DurableConsumed || result.Result.Receipt.ID != 5 {
			t.Fatalf("known commitment = %+v", result)
		}
	}
}

func TestDurableReservationDoesNotRetryWithinInvocation(t *testing.T) {
	runtime, access := durableFixture(t, "commit", batchLimits, io.Discard)
	target, _ := runtime.DurableReservationTarget()
	source := strings.Replace(reservationBatchSource, "fn main() needs DB.write {", "fn main() needs DB.write {\nprintln(stock.reserve_batch([17, 23], [3, 4]) ?? -1)\n", 1)
	target.ArtifactDigest = sha256.Sum256([]byte(source))
	program := batchContextCode(t, source)
	access.Issuance.Target = target
	want := vm.DurableReservationBatchDisposition{
		State: vm.BatchCommitted, Consumption: vm.DurableConsumed,
		Result: vm.ReservationBatchResult{Outcome: vm.ReservationCommitted,
			Receipt: vm.ReservationBatchReceipt{ID: 5, Request: access.Issuance.Authorization.Request}},
	}
	for _, test := range []struct {
		name  string
		limit *uint64
		code  vm.ErrorCode
		audit vm.ReservationOutcome
	}{
		{"default", nil, vm.HostOperationDenied, vm.ReservationDenied},
		{"one host call", new(uint64(1)), vm.HostCallLimit, vm.ReservationBudgetExhausted},
	} {
		t.Run(test.name, func(t *testing.T) {
			limits := batchLimits
			limits.HostCalls = test.limit
			prepared, err := vm.NewPromotedReservationBatchRuntime(program, io.Discard,
				limits, target.ReceiptDigest, target.Role, target.ArtifactDigest)
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			var audits []vm.ReservationAudit
			access.Audit = func(event vm.ReservationAudit) { audits = append(audits, event) }
			access.Reserve = func(_ context.Context, request vm.DurableReservationBatchRequest) (vm.DurableReservationBatchReply, error) {
				calls++
				return vm.DurableReservationBatchReply{RequestDigest: request.BindingDigest(), DurableReservationBatchDisposition: want}, nil
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if result, err := prepared.RunMainWithDurableReservationBatchContext(ctx, access); err != context.Canceled ||
				result != (vm.DurableReservationBatchDisposition{}) || calls != 0 {
				t.Fatalf("pre-canceled result = %+v, calls = %d, error = %v", result, calls, err)
			}
			result, err := prepared.RunMainWithDurableReservationBatchContext(t.Context(), access)
			requireBatchContextFault(t, err, test.code, false)
			if result != want || calls != 1 {
				t.Fatalf("result on second opcode = %+v, calls = %d", result, calls)
			}
			requireReservationAudit(t, audits, batchAudit(vm.ReservationApproved), batchAudit(vm.ReservationCommitted), batchAudit(test.audit))
		})
	}
}
