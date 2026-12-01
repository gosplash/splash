package compiler_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/compiler"
	"gosplash.dev/splash/internal/hostops"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/vm"
)

var commitOrderDeclaration = compiler.AuthorityFunctionID{Path: "commit_order.splash", Module: "governed_order", Name: "commit_order"}

var commitOrderLimits = vm.Limits{Instructions: 4096, Frames: 12}

func TestGovernedBatchToolPreservesRequestLineOrder(t *testing.T) {
	verified := verify(t, analyze(t, filepath.Join("..", "..", "testdata", "governed", commitOrderDeclaration.Path)))
	artifact, err := verified.EmitGovernedVMBatchTool(commitOrderDeclaration)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := bytecode.DecodeGovernedBatchTool(bytes.NewReader(artifact))
	if err != nil {
		t.Fatal(err)
	}
	reencoded, err := bytecode.EncodeGovernedBatchTool(decoded)
	if err != nil || !bytes.Equal(artifact, reencoded) {
		t.Fatalf("deterministic governed batch tool round trip: %v", err)
	}
	if _, err := bytecode.DecodeGovernedApplication(bytes.NewReader(artifact)); err == nil {
		t.Fatal("legacy governed decoder accepted the batch tool profile")
	}
	if _, err := bytecode.DecodeClosedApplication(bytes.NewReader(artifact)); err == nil {
		t.Fatal("closed decoder accepted the batch tool profile")
	}
	receipt := sha256.Sum256([]byte("synthetic checked promotion"))
	digest := sha256.Sum256(artifact)
	declaration := ir.ToolDeclaration(commitOrderDeclaration)
	runtime, err := vm.NewPromotedReservationBatchToolRuntime(artifact, declaration, io.Discard, commitOrderLimits, receipt, digest)
	if err != nil {
		t.Fatal(err)
	}
	zeroBudget := commitOrderLimits
	zeroBudget.HostCalls = new(uint64)
	limited, err := vm.NewPromotedReservationBatchToolRuntime(artifact, declaration, io.Discard, zeroBudget, receipt, digest)
	if err != nil {
		t.Fatal(err)
	}
	clear(artifact)
	target, ok := runtime.DurableReservationTarget()
	if !ok || target != (vm.DurableReservationTarget{ReceiptDigest: receipt, Role: "commit", ArtifactDigest: digest}) {
		t.Fatalf("wrong admitted target: %+v, %t", target, ok)
	}
	scope, err := vm.NewReservationBatchScope([]int64{2307, 1412})
	if err != nil {
		t.Fatal(err)
	}
	for index, lines := range [][2]vm.ReservationRequest{
		{{SKU: 2307, Quantity: 3}, {SKU: 1412, Quantity: 4}},
		{{SKU: 1412, Quantity: 2}, {SKU: 2307, Quantity: 1}},
	} {
		identity := vm.InvocationIdentity{Principal: "approver", Invocation: fmt.Sprint(index + 1)}
		issued, err := vm.NewReservationBatchRequest(lines[:])
		if err != nil {
			t.Fatal(err)
		}
		approval := vm.DurableReservationBatchRequest{
			Target: target, Issuer: "issuer", IssuanceID: identity.Invocation,
			Authorization: vm.ReservationBatchAuthorization{
				Operation: hostops.InventoryReserveBatch().Contract, Request: issued, Scope: scope,
				Identity: identity, ExpiresAt: time.Unix(2_000_000_000, 0),
			},
		}
		ctx := t.Context()
		dispatched := 0
		want := vm.DurableReservationBatchDisposition{
			State: vm.BatchCommitted, Consumption: vm.DurableConsumed,
			Result: vm.ReservationBatchResult{
				Outcome: vm.ReservationCommitted, Receipt: vm.ReservationBatchReceipt{ID: int64(24 + index), Request: issued},
			},
		}
		access := vm.DurableReservationBatchAccess{
			Issuance: approval, Identity: identity, Scope: scope,
			Reserve: func(gotContext context.Context, got vm.DurableReservationBatchRequest) (vm.DurableReservationBatchReply, error) {
				dispatched++
				if gotContext != ctx || got.BindingDigest() != approval.BindingDigest() ||
					!slices.Equal(got.Authorization.Request.Lines(), lines[:]) {
					t.Fatalf("incidental authority, context or order in handoff: %+v", got)
				}
				return vm.DurableReservationBatchReply{RequestDigest: got.BindingDigest(), DurableReservationBatchDisposition: want}, nil
			},
		}
		otherOrder := lines
		otherOrder[0].Quantity++
		app, result, err := runtime.InvokeReservationBatchToolContext(ctx, otherOrder, access)
		requireBatchContextFault(t, err, vm.HostOperationDenied, false)
		if app.Present || result != (vm.DurableReservationBatchDisposition{}) || dispatched != 0 {
			t.Fatalf("unapproved order produced a result: %+v %+v (%d dispatches)", app, result, dispatched)
		}
		var audits []vm.ReservationAudit
		access.Audit = func(event vm.ReservationAudit) { audits = append(audits, event) }
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		_, _, err = limited.InvokeReservationBatchToolContext(canceled, lines, access)
		if !errors.Is(err, context.Canceled) || len(audits) != 0 || dispatched != 0 {
			t.Fatalf("pre-canceled limited invocation produced %v, %v, %d dispatches", err, audits, dispatched)
		}

		app, result, err = limited.InvokeReservationBatchToolContext(ctx, lines, access)
		requireBatchContextFault(t, err, vm.HostCallLimit, false)
		if app != (vm.ReservationBatchToolResult{}) || result != (vm.DurableReservationBatchDisposition{}) || dispatched != 0 {
			t.Fatalf("limited tool produced %+v, %+v (%d dispatches)", app, result, dispatched)
		}
		requireReservationAudit(t, audits, batchAudit(vm.ReservationBudgetExhausted))
		access.Audit = nil

		app, result, err = runtime.InvokeReservationBatchToolContext(ctx, lines, access)
		if err != nil || result != want || !app.Present || app.ReceiptID != want.Result.Receipt.ID || dispatched != 1 {
			t.Fatalf("order %d: application result %+v, disposition %+v, dispatches %d, error %v", index, app, result, dispatched, err)
		}
	}
	_, err = runtime.Invoke(decoded.ToolExports[0].Function, []vm.Value{
		{Kind: ir.Int, Int: 2307}, {Kind: ir.Int, Int: 3}, {Kind: ir.Int, Int: 1412}, {Kind: ir.Int, Int: 4},
	})
	requireBatchContextFault(t, err, vm.InvalidInvocation, false)
	_, err = runtime.InvokeInventoryToolContext(t.Context(), declaration, nil, vm.InventoryAccessContext{})
	requireBatchContextFault(t, err, vm.ToolInvocationDenied, false)
	_, err = runtime.RunMainWithDurableReservationBatchContext(t.Context(), vm.DurableReservationBatchAccess{})
	requireBatchContextFault(t, err, vm.InvalidInvocation, false)

	unbound, err := vm.New(decoded, io.Discard, commitOrderLimits)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = unbound.InvokeReservationBatchToolContext(t.Context(), [2]vm.ReservationRequest{}, vm.DurableReservationBatchAccess{})
	requireBatchContextFault(t, err, vm.ToolInvocationDenied, false)
}

func TestGovernedBatchToolRequiresExactArtifactAndSelection(t *testing.T) {
	verified := verify(t, analyze(t, filepath.Join("..", "..", "testdata", "governed", commitOrderDeclaration.Path)))
	if _, err := verified.EmitGovernedVMTool(commitOrderDeclaration); err == nil {
		t.Fatal("legacy governed tool producer admitted a write")
	}
	wrong := commitOrderDeclaration
	wrong.Path = "another.splash"
	if _, err := verified.EmitGovernedVMBatchTool(wrong); err == nil {
		t.Fatal("batch tool producer admitted a different declaration")
	}
	artifact, err := verified.EmitGovernedVMBatchTool(commitOrderDeclaration)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(artifact)
	if instance, err := vm.NewPromotedReservationBatchToolRuntime(artifact, ir.ToolDeclaration(wrong), io.Discard, commitOrderLimits, digest, digest); instance != nil || err == nil {
		t.Fatal("runtime admitted a different declaration")
	}
	badDigest := sha256.Sum256([]byte("another artifact"))
	if instance, err := vm.NewPromotedReservationBatchToolRuntime(artifact, ir.ToolDeclaration(commitOrderDeclaration), io.Discard, commitOrderLimits, digest, badDigest); instance != nil || err == nil {
		t.Fatal("runtime admitted bytes outside the trusted artifact digest")
	}

	var unverified compiler.VerifiedProgram
	if _, err := unverified.EmitGovernedVMBatchTool(commitOrderDeclaration); !errors.Is(err, compiler.ErrUnverifiedProgram) {
		t.Fatalf("unverified batch emission: %v", err)
	}
}

func TestGovernedBatchToolSourceAdmission(t *testing.T) {
	const source = `module governed_order
use std/inventory
@sandbox(allow: [DB.write])
tool fn commit_order(a: Int, b: Int, c: Int, d: Int) needs DB.write -> Int? {
    return inventory.reserve_batch([a, c], [b, d])
}
`
	for _, test := range []struct {
		name, input, detail string
	}{
		{"checked", source, ""},
		{"wrong arity", strings.Replace(strings.Replace(source, ", d: Int", "", 1), "[b, d]", "[b, b]", 1), "checked signature"},
		{"single reservation", strings.Replace(source, "reserve_batch([a, c], [b, d])", "reserve(a, b)", 1), "batch"},
		{"outside exposed set", strings.Replace(source, "use std/inventory", "expose other\nuse std/inventory", 1) + "\nfn other() {}\n", "requested tool"},
	} {
		t.Run(test.name, func(t *testing.T) {
			verified := verify(t, analyze(t, writeSource(t, t.TempDir(), commitOrderDeclaration.Path, test.input)))
			_, err := verified.EmitGovernedVMBatchTool(commitOrderDeclaration)
			if test.detail == "" && err != nil || test.detail != "" && (err == nil || !strings.Contains(err.Error(), test.detail)) {
				t.Fatalf("emission error = %v, want %q", err, test.detail)
			}
		})
	}
}

func TestLegacyGovernedArtifactBytes(t *testing.T) {
	for _, test := range []struct {
		entry, digest string
	}{
		{"read.splash", "1faa308c9fb250da3fef98a4296d2853f654da43381b7d0370b839a12d3c8133"},
		{"commit.splash", "354ea3c1f6376418e46a99426006390d300143c6ce7b78ba4655c8d824bc61fe"},
		{"shortage.splash", "04063566b1b90e4f335d21812c70ba2ca47cc1fcc62e1f9c2327698beef18e62"},
	} {
		t.Run(test.entry, func(t *testing.T) {
			verified := verify(t, analyze(t, filepath.Join("..", "..", "testdata", "governed", test.entry)))
			var raw []byte
			var err error
			if test.entry == "read.splash" {
				raw, err = verified.EmitGovernedVMTool(compiler.AuthorityFunctionID{Path: "read.splash", Module: "governed_read", Name: "stock"})
			} else {
				raw, err = verified.EmitGovernedVM()
			}
			if err != nil || fmt.Sprintf("%x", sha256.Sum256(raw)) != test.digest {
				t.Fatalf("artifact digest = %x, error = %v", sha256.Sum256(raw), err)
			}
			if _, err := bytecode.DecodeGovernedBatchTool(bytes.NewReader(raw)); err == nil {
				t.Fatal("batch tool decoder accepted a legacy profile artifact")
			}
		})
	}
}

func TestGovernedBatchToolKeepsDurableOutcomeAcrossCancellation(t *testing.T) {
	verified := verify(t, analyze(t, filepath.Join("..", "..", "testdata", "governed", commitOrderDeclaration.Path)))
	artifact, err := verified.EmitGovernedVMBatchTool(commitOrderDeclaration)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(artifact)
	receipt := sha256.Sum256([]byte("synthetic checked promotion"))
	runtime, err := vm.NewPromotedReservationBatchToolRuntime(artifact, ir.ToolDeclaration(commitOrderDeclaration), io.Discard, commitOrderLimits, receipt, digest)
	if err != nil {
		t.Fatal(err)
	}
	target, _ := runtime.DurableReservationTarget()

	for _, test := range []struct {
		name         string
		lines        [2]vm.ReservationRequest
		cancelEarly  bool
		loseReply    bool
		wantCalls    int
		wantState    vm.ReservationBatchDispositionState
		wantConsumed vm.DurableApprovalConsumption
		wantCanceled bool
	}{
		{"unsupported resource", [2]vm.ReservationRequest{{SKU: 1145, Quantity: 1}, {SKU: 1412, Quantity: 2}},
			false, false, 0, vm.BatchNoDispatch, vm.DurableUnconsumed, false},
		{"pre-canceled", [2]vm.ReservationRequest{{SKU: 2307, Quantity: 1}, {SKU: 1412, Quantity: 2}},
			true, false, 0, vm.BatchNoDispatch, vm.DurableUnconsumed, true},
		{"canceled with receipt", [2]vm.ReservationRequest{{SKU: 2307, Quantity: 1}, {SKU: 1412, Quantity: 2}},
			false, false, 1, vm.BatchCommitted, vm.DurableConsumed, true},
		{"canceled with reply lost", [2]vm.ReservationRequest{{SKU: 2307, Quantity: 1}, {SKU: 1412, Quantity: 2}},
			false, true, 1, vm.BatchUnknown, vm.DurableConsumptionUnknown, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			scope, err := vm.NewReservationBatchScope([]int64{test.lines[0].SKU, test.lines[1].SKU})
			if err != nil {
				t.Fatal(err)
			}
			request, err := vm.NewReservationBatchRequest(test.lines[:])
			if err != nil {
				t.Fatal(err)
			}
			identity := vm.InvocationIdentity{Principal: "approver", Invocation: test.name}
			issuance := vm.DurableReservationBatchRequest{
				Issuer: "issuer", IssuanceID: test.name, Target: target,
				Authorization: vm.ReservationBatchAuthorization{
					Operation: hostops.InventoryReserveBatch().Contract, Request: request,
					Scope: scope, Identity: identity, ExpiresAt: time.Unix(2_000_000_000, 0),
				},
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if test.cancelEarly {
				cancel()
			}

			calls := 0
			app, disposition, err := runtime.InvokeReservationBatchToolContext(ctx, test.lines, vm.DurableReservationBatchAccess{
				Issuance: issuance, Identity: identity, Scope: scope,
				Reserve: func(_ context.Context, issued vm.DurableReservationBatchRequest) (vm.DurableReservationBatchReply, error) {
					calls++
					cancel()
					if test.loseReply {
						return vm.DurableReservationBatchReply{}, errors.New("private store failure")
					}
					return vm.DurableReservationBatchReply{
						RequestDigest: issued.BindingDigest(),
						DurableReservationBatchDisposition: vm.DurableReservationBatchDisposition{
							State: vm.BatchCommitted, Consumption: vm.DurableConsumed,
							Result: vm.ReservationBatchResult{
								Outcome: vm.ReservationCommitted,
								Receipt: vm.ReservationBatchReceipt{ID: 37, Request: request},
							},
						},
					}, nil
				},
			})
			if calls != test.wantCalls || app.Present || disposition.State != test.wantState ||
				disposition.Consumption != test.wantConsumed || errors.Is(err, context.Canceled) != test.wantCanceled {
				t.Fatalf("application %+v, state %v, consumption %v, calls %d, error %v", app, disposition.State, disposition.Consumption, calls, err)
			}
			if test.loseReply {
				requireBatchContextFault(t, err, vm.HostUnavailable, true)
				if strings.Contains(err.Error(), "private store failure") {
					t.Fatal("store failure details escaped the durable adapter path")
				}
			} else if disposition.State == vm.BatchCommitted {
				if disposition.Result.Receipt.ID != 37 || disposition.Result.Receipt.Request != request {
					t.Fatal("cancellation discarded the validated receipt")
				}
			} else if !test.wantCanceled && err != nil {
				t.Fatalf("a resource rejection is an application result: %v", err)
			}
		})
	}
}

type committedOutputFault struct {
	failed bool
}

func (writer *committedOutputFault) Write(data []byte) (int, error) {
	if string(data) == "committed\n" {
		writer.failed = true
		return 0, errors.New("synthetic output sink failure")
	}
	return len(data), nil
}

func TestGovernedBatchToolReportsStoreDecisionIndependently(t *testing.T) {
	verified := verify(t, analyze(t, filepath.Join("..", "..", "testdata", "governed", commitOrderDeclaration.Path)))
	artifact, err := verified.EmitGovernedVMBatchTool(commitOrderDeclaration)
	if err != nil {
		t.Fatal(err)
	}
	target := vm.DurableReservationTarget{
		ReceiptDigest: sha256.Sum256([]byte("review fixture")), Role: "commit", ArtifactDigest: sha256.Sum256(artifact),
	}
	order := [2]vm.ReservationRequest{{SKU: 2307, Quantity: 3}, {SKU: 1412, Quantity: 4}}
	request := batchRequest(t, order[:]...)
	scope, err := vm.NewReservationBatchScope([]int64{1412, 2307})
	if err != nil {
		t.Fatal(err)
	}
	invoke := func(t *testing.T, output io.Writer, decision vm.DurableReservationBatchDisposition) (vm.ReservationBatchToolResult, vm.DurableReservationBatchDisposition, error) {
		t.Helper()
		runtime, err := vm.NewPromotedReservationBatchToolRuntime(
			artifact, ir.ToolDeclaration(commitOrderDeclaration), output, commitOrderLimits, target.ReceiptDigest, target.ArtifactDigest,
		)
		if err != nil {
			t.Fatal(err)
		}
		identity := vm.InvocationIdentity{Principal: "supervisor", Invocation: t.Name()}
		issuance := vm.DurableReservationBatchRequest{
			Issuer: "review-issuer", IssuanceID: t.Name(), Target: target,
			Authorization: vm.ReservationBatchAuthorization{
				Operation: hostops.InventoryReserveBatch().Contract, Request: request, Scope: scope, Identity: identity,
				ExpiresAt: time.Unix(2_000_000_000, 0),
			},
		}
		ctx := t.Context()
		calls := 0
		app, disposition, err := runtime.InvokeReservationBatchToolContext(ctx, order, vm.DurableReservationBatchAccess{
			Issuance: issuance, Identity: identity, Scope: scope,
			Reserve: func(ctxIn context.Context, got vm.DurableReservationBatchRequest) (vm.DurableReservationBatchReply, error) {
				calls++
				if ctxIn != ctx || got.BindingDigest() != issuance.BindingDigest() {
					t.Fatal("store did not receive the independently issued request and invocation context")
				}
				return vm.DurableReservationBatchReply{RequestDigest: got.BindingDigest(), DurableReservationBatchDisposition: decision}, nil
			},
		})
		if calls != 1 {
			t.Fatalf("expected exactly one store handoff, got %d: %v", calls, err)
		}
		return app, disposition, err
	}

	t.Run("live stock rejection", func(t *testing.T) {
		var output bytes.Buffer
		want := vm.DurableReservationBatchDisposition{
			State: vm.BatchRejected, Consumption: vm.DurableConsumed,
			Result: vm.ReservationBatchResult{Outcome: vm.ReservationInsufficientStock},
		}
		app, got, err := invoke(t, &output, want)
		if err != nil || app != (vm.ReservationBatchToolResult{}) || got != want || !strings.HasSuffix(output.String(), "no_commit\n") {
			t.Fatalf("application %+v, durable disposition %+v, error %v, output %q", app, got, err, &output)
		}
	})

	t.Run("output fault after commit", func(t *testing.T) {
		output := new(committedOutputFault)
		want := vm.DurableReservationBatchDisposition{
			State: vm.BatchCommitted, Consumption: vm.DurableConsumed,
			Result: vm.ReservationBatchResult{
				Outcome: vm.ReservationCommitted, Receipt: vm.ReservationBatchReceipt{ID: 89, Request: request},
			},
		}
		app, got, err := invoke(t, output, want)
		requireBatchContextFault(t, err, vm.OutputError, false)
		if app != (vm.ReservationBatchToolResult{}) || got != want || !output.failed {
			t.Fatalf("application %+v, durable disposition %+v, output fault %t", app, got, output.failed)
		}
	})
}
