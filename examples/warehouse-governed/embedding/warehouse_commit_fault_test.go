package embedding

import (
	"context"
	"crypto/sha256"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"gosplash.dev/splash/internal/compiler"
	"gosplash.dev/splash/internal/ir"
	runtimevm "gosplash.dev/splash/internal/vm"
	"gosplash.dev/splash/internal/vmembed"
	"gosplash.dev/splash/vm"
)

type cancelOnCommitOutputFault struct {
	output *vmembed.BoundedOutput
	cancel context.CancelFunc
}

func (writer cancelOnCommitOutputFault) Write(output []byte) (int, error) {
	count, err := writer.output.Write(output)
	if err != nil {
		writer.cancel()
	}
	return count, err
}

func TestWarehouseCommitProjectsOutputFaultAndConcurrentCancellation(t *testing.T) {
	declaration := compiler.AuthorityFunctionID{Path: "commit_order.splash", Module: "governed_order", Name: "commit_order"}
	path := filepath.Join("..", declaration.Path)
	analyzed, diagnostics, err := compiler.Analyze(path)
	if err != nil || len(diagnostics) != 0 {
		t.Fatalf("analyze fixture: %v, %v", diagnostics, err)
	}
	verified, _, err := compiler.Verify(analyzed)
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := verified.EmitGovernedVMBatchTool(declaration)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	limits := vm.DefaultLimits()
	const report = "warehouse-governed-v1\nwest\n2307\n3\n230\neast\n1412\n4\n875\nquote\n4190\n0\n1200\n304\n5694\ncommitted\n1\n"
	state := vmembed.NewInstanceState(len(report) - 1)
	// Cancel when the bounded writer actually produces its post-dispatch
	// fault. Cancelling inside the store could preempt the write instead.
	state.Machine, err = runtimevm.NewPromotedReservationBatchToolRuntime(artifact, ir.ToolDeclaration(declaration),
		cancelOnCommitOutputFault{output: &state.Output, cancel: cancel}, runtimeLimits(limits),
		sha256.Sum256([]byte("synthetic trusted promotion")), sha256.Sum256(artifact))
	if err != nil {
		t.Fatal(err)
	}
	order := WarehouseOrder{{SKU: 2307, Quantity: 3}, {SKU: 1412, Quantity: 4}}
	want := WarehouseCommitResult{
		State: WarehouseCommitCommitted, Consumption: WarehouseApprovalConsumed,
		Receipt: WarehouseCommitReceipt{ID: 1, Order: order},
	}
	calls := 0
	committer := WarehouseCommitter{state: state, store: func(gotCtx context.Context, request WarehouseCommitRequest) (WarehouseCommitReply, error) {
		calls++
		if gotCtx != ctx {
			t.Fatal("wrong store context")
		}
		return WarehouseCommitReply{RequestDigest: request.RequestDigest, WarehouseCommitResult: want}, nil
	}}
	target, err := committer.Target()
	if err != nil {
		t.Fatal(err)
	}
	grant := WarehouseCommitGrant{
		Role: WarehouseCommitterRole, Principal: "operator", Invocation: "invocation", Scope: []int64{1412, 2307},
	}
	issued := WarehouseCommitIssuance{
		Issuer: "issuer", IssuanceID: "issued", Target: target, Order: order, Principal: grant.Principal,
		Invocation: grant.Invocation, Scope: []int64{1412, 2307}, ExpiresAt: time.Unix(2_000_000_000, 0),
	}
	result, err := committer.Commit(ctx, order, grant, issued)
	var public *vm.Error
	var internal *runtimevm.Error
	if result != want || calls != 1 || !errors.Is(err, context.Canceled) ||
		!errors.As(err, &public) || public.Code != vm.OutputLimit || errors.As(err, &internal) {
		t.Fatalf("commit = %+v, %v with %d calls", result, err, calls)
	}
}
