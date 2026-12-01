package compiler_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"gosplash.dev/splash/internal/vm"
)

func TestSourceApprovalContextPreservesUnclaimedDecision(t *testing.T) {
	verified, issued := durableSourceFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dispatches := 0
	access := durableSourceAccess(t, issued, func(binding vm.DurableSourceApprovalBinding) (vm.DurableSourceApprovalReply, error) {
		dispatches++
		return vm.DurableSourceApprovalReply{Digest: binding.Digest, Consumed: true}, nil
	})
	var outcomes []vm.SourceApprovalOutcome
	access.SourceApproval.Audit = func(event vm.SourceApprovalAudit) {
		outcomes = append(outcomes, event.Outcome)
	}
	access.SourceApproval.Clock = func() time.Time {
		cancel()
		return sourceApprovalNow
	}
	var output bytes.Buffer
	err := verified.RunVMWithSourceApprovalContext(ctx, &output, sourceApprovalLimits, access.SourceApproval)
	if !errors.Is(err, context.Canceled) || output.Len() != 0 || dispatches != 0 ||
		!slices.Equal(outcomes, []vm.SourceApprovalOutcome{vm.SourceCanceled}) {
		t.Fatalf("canceled run = %q, %v, %d dispatches, outcomes %v", output.String(), err, dispatches, outcomes)
	}
	access.SourceApproval.Clock = func() time.Time {
		t.Fatal("a canceled invocation read the approval clock")
		return time.Time{}
	}
	err = verified.RunVMWithSourceApprovalContext(ctx, &output, sourceApprovalLimits, access.SourceApproval)
	if !errors.Is(err, context.Canceled) || output.Len() != 0 || dispatches != 0 || len(outcomes) != 1 {
		t.Fatalf("pre-canceled run = %q, %v, %d dispatches, outcomes %v", output.String(), err, dispatches, outcomes)
	}
	access.SourceApproval.Clock = func() time.Time { return sourceApprovalNow }
	requireSourceApprovalRun(t, verified, access, sourceApprovalLimits, "body\n-6\n", "")
	if dispatches != 1 {
		t.Fatalf("active run dispatched %d times, want 1", dispatches)
	}
}

func TestDurableSourceApprovalContextRetainsStoreOutcome(t *testing.T) {
	for _, confirmed := range []bool{false, true} {
		name := "unconfirmed claim"
		wantOutcomes := []vm.SourceApprovalOutcome{vm.SourceConsumptionUnknown}
		if confirmed {
			name = "confirmed claim"
			wantOutcomes = []vm.SourceApprovalOutcome{vm.SourceAdmitted, vm.SourceInterrupted}
		}
		t.Run(name, func(t *testing.T) {
			verified, issued := durableSourceFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			binding, err := issued.Binding()
			if err != nil {
				t.Fatal(err)
			}
			dispatches := 0
			approval, err := vm.NewDurableSourceApprovalWithContext(issued, func(storeCtx context.Context, got vm.DurableSourceApprovalBinding) (vm.DurableSourceApprovalReply, error) {
				dispatches++
				if storeCtx != ctx || got != binding || storeCtx.Err() != nil {
					t.Fatalf("store received context %v and binding %v", storeCtx, got)
				}
				cancel()
				if confirmed {
					return vm.DurableSourceApprovalReply{Digest: got.Digest, Consumed: true}, nil
				}
				return vm.DurableSourceApprovalReply{}, storeCtx.Err()
			})
			if err != nil {
				t.Fatal(err)
			}
			var outcomes []vm.SourceApprovalOutcome
			access := vm.HostAccess{SourceApproval: vm.SourceApprovalAccess{
				Identity: issued.Authorization.Identity,
				Approval: approval,
				Clock:    func() time.Time { return sourceApprovalNow },
				Audit:    func(event vm.SourceApprovalAudit) { outcomes = append(outcomes, event.Outcome) },
			}}
			var output bytes.Buffer
			err = verified.RunVMWithSourceApprovalContext(ctx, &output, sourceApprovalLimits, access.SourceApproval)
			if confirmed {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("confirmed claim returned %v, want canceled execution", err)
				}
			} else {
				var fault *vm.Error
				if !errors.As(err, &fault) || fault.Code != vm.SourceApprovalIndeterminate ||
					!fault.HostOutcomeUnknown || fault.Source.Line != 7 {
					t.Fatalf("unconfirmed claim returned %v, want indeterminate approval at the call site", err)
				}
			}
			if output.Len() != 0 || dispatches != 1 || !slices.Equal(outcomes, wantOutcomes) {
				t.Fatalf("run = %q, %d dispatches, outcomes %v", output.String(), dispatches, outcomes)
			}
			requireSourceApprovalRun(t, verified, access, sourceApprovalLimits, "", vm.SourceApprovalDenied)
			if dispatches != 1 {
				t.Fatalf("retry dispatched after the original store call")
			}
		})
	}
}
