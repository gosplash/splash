package embedding_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gosplash.dev/splash/examples/warehouse-governed/embedding"
	"gosplash.dev/splash/internal/compiler"
	"gosplash.dev/splash/vm"
)

func promotedWarehouseOrder(t *testing.T) ([]byte, string) {
	t.Helper()
	return warehouseOrderEnvelope(t, filepath.Join("..", "commit_order.splash"))
}

func warehouseOrderEnvelope(t *testing.T, source string) ([]byte, string) {
	t.Helper()
	const entry = "commit_order.splash"
	artifact, err := verifiedFixture(t, source).EmitGovernedVMBatchTool(
		compiler.AuthorityFunctionID{Path: entry, Module: "governed_order", Name: "commit_order"},
	)
	if err != nil {
		t.Fatal(err)
	}
	marshal := func(value any) []byte {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	integration := "splash-governed-vm-integration-v1:sha256:" + strings.Repeat("a", 64)
	candidate := strings.Repeat("b", 40)
	local := map[string]any{
		"schemaVersion": 1, "candidateRepository": "https://github.com/example/warehouse",
		"candidateRef": "refs/heads/main", "candidateCommit": candidate,
		"oracle": map[string]any{
			"kind": "warehouse-governed-typed-order-fixture", "transcriptDigest": "sha256:" + strings.Repeat("c", 64),
		},
		"artifacts": map[string]any{"commit": map[string]any{
			"integrationId": integration,
			"artifact": map[string]any{
				"name": "commit.spb", "kind": "splash-vm-governed-bytecode", "formatVersion": 1, "profile": 3,
				"size": len(artifact), "digest": fmt.Sprintf("sha256:%x", sha256.Sum256(artifact)),
				"selection": map[string]any{"entry": entry, "tool": map[string]any{
					"path": entry, "module": "governed_order", "name": "commit_order",
				}},
			},
		}},
	}
	localID := fmt.Sprintf("splash-governed-warehouse-typed-order-promotion-v1:sha256:%x", sha256.Sum256(marshal(local)))
	local["promotionId"] = localID
	localRaw := marshal(local)
	hosted := map[string]any{
		"schemaVersion": 2, "candidateRepository": local["candidateRepository"], "candidateRef": local["candidateRef"],
		"candidateCommit": candidate, "localPromotionId": localID,
		"localReceiptSha256": fmt.Sprintf("%x", sha256.Sum256(localRaw)),
		"origins":            map[string]any{"commit": map[string]any{"integrationId": integration}},
	}
	hosted["hostedPromotionId"] = fmt.Sprintf("splash-hosted-warehouse-typed-order-promotion-v1:sha256:%x", sha256.Sum256(marshal(hosted)))
	hostedRaw := marshal(hosted)
	return marshal(map[string][]byte{"commit": artifact, "localReceipt": localRaw, "hostedReceipt": hostedRaw}),
		fmt.Sprintf("%x", sha256.Sum256(hostedRaw))
}

var sampleWarehouseCommits = [...]embedding.WarehouseOrder{
	{{SKU: 2307, Quantity: 3}, {SKU: 1412, Quantity: 4}},
	{{SKU: 1412, Quantity: 2}, {SKU: 2307, Quantity: 1}},
}

func warehouseCommitAuthority(target embedding.WarehouseCommitTarget, order embedding.WarehouseOrder, id string) (
	embedding.WarehouseCommitGrant, embedding.WarehouseCommitIssuance,
) {
	grant := embedding.WarehouseCommitGrant{
		Role: embedding.WarehouseCommitterRole, Principal: "warehouse-operator", Invocation: id, Scope: []int64{2307, 1412},
	}
	issued := embedding.WarehouseCommitIssuance{
		Issuer: "warehouse-issuer", IssuanceID: id, Target: target, Order: order,
		Principal: grant.Principal, Invocation: grant.Invocation, Scope: []int64{1412, 2307},
		ExpiresAt: time.Unix(2_000_000_000, 0),
	}
	return grant, issued
}

func committedWarehouseOrder(order embedding.WarehouseOrder, id int64) embedding.WarehouseCommitResult {
	return embedding.WarehouseCommitResult{
		State: embedding.WarehouseCommitCommitted, Consumption: embedding.WarehouseApprovalConsumed,
		Receipt: embedding.WarehouseCommitReceipt{ID: id, Order: order},
	}
}

func TestPromotedWarehouseCommitterUsesTwoIndependentOrders(t *testing.T) {
	envelope, pin := promotedWarehouseOrder(t)
	ctx := t.Context()
	calls := 0
	var expected embedding.WarehouseCommitIssuance
	store := func(gotCtx context.Context, got embedding.WarehouseCommitRequest) (embedding.WarehouseCommitReply, error) {
		calls++
		if gotCtx != ctx || !reflect.DeepEqual(got.Issuance, expected) || got.RequestDigest == ([sha256.Size]byte{}) {
			t.Fatalf("store received context %v and request %+v, want %+v", gotCtx, got, expected)
		}
		got.Issuance.Scope[0] = 1
		got.Issuance.Scope = nil
		return embedding.WarehouseCommitReply{RequestDigest: got.RequestDigest,
			WarehouseCommitResult: committedWarehouseOrder(got.Issuance.Order, int64(calls))}, nil
	}
	committer, err := embedding.LoadPromotedWarehouseCommitter(envelope, pin, vm.DefaultLimits(), store)
	if err != nil {
		t.Fatal(err)
	}
	target, err := committer.Target()
	if err != nil || target.Role != embedding.WarehouseCommitterRole || fmt.Sprintf("%x", target.ReceiptDigest) != pin {
		t.Fatalf("target = %+v, %v", target, err)
	}
	clear(envelope)
	var first embedding.WarehouseCommitResult
	for index, order := range sampleWarehouseCommits {
		grant, issued := warehouseCommitAuthority(target, order, fmt.Sprint(index+1))
		expected = issued
		result, err := committer.Commit(ctx, order, grant, issued)
		if err != nil || result != committedWarehouseOrder(order, int64(index+1)) || calls != index+1 {
			t.Fatalf("result = %+v, %v, calls %d", result, err, calls)
		}
		if grant.Scope[0] != 2307 || issued.Scope[0] != 1412 {
			t.Fatal("store modified host grant or issuance slices")
		}
		if index == 0 {
			first = result
		}
	}
	if first != committedWarehouseOrder(sampleWarehouseCommits[0], 1) {
		t.Fatal("subsequent invocation changed detached receipt")
	}
}

func TestPromotedWarehouseCommitterRefusesUnauthorizedCalls(t *testing.T) {
	envelope, pin := promotedWarehouseOrder(t)
	calls := 0
	store := func(context.Context, embedding.WarehouseCommitRequest) (embedding.WarehouseCommitReply, error) {
		calls++
		return embedding.WarehouseCommitReply{}, nil
	}
	committer, err := embedding.LoadPromotedWarehouseCommitter(envelope, pin, vm.DefaultLimits(), store)
	if err != nil {
		t.Fatal(err)
	}
	target, err := committer.Target()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		change func(*embedding.WarehouseOrder, *embedding.WarehouseCommitGrant, *embedding.WarehouseCommitIssuance)
		code   vm.ErrorCode
	}{
		{"no role", func(_ *embedding.WarehouseOrder, grant *embedding.WarehouseCommitGrant, _ *embedding.WarehouseCommitIssuance) {
			grant.Role = ""
		}, vm.ToolInvocationDenied},
		{"wrong scope", func(_ *embedding.WarehouseOrder, grant *embedding.WarehouseCommitGrant, _ *embedding.WarehouseCommitIssuance) {
			grant.Scope = []int64{2307}
		}, vm.HostOperationDenied},
		{"wrong principal", func(_ *embedding.WarehouseOrder, grant *embedding.WarehouseCommitGrant, _ *embedding.WarehouseCommitIssuance) {
			grant.Principal = "different-principal"
		}, vm.HostOperationDenied},
		{"wrong artifact", func(_ *embedding.WarehouseOrder, _ *embedding.WarehouseCommitGrant, issued *embedding.WarehouseCommitIssuance) {
			issued.Target.ArtifactDigest[0] ^= 1
		}, vm.HostOperationDenied},
		{"wrong order", func(order *embedding.WarehouseOrder, _ *embedding.WarehouseCommitGrant, _ *embedding.WarehouseCommitIssuance) {
			order[0], order[1] = order[1], order[0]
		}, vm.HostOperationDenied},
		{"no approval", func(_ *embedding.WarehouseOrder, _ *embedding.WarehouseCommitGrant, issued *embedding.WarehouseCommitIssuance) {
			*issued = embedding.WarehouseCommitIssuance{}
		}, vm.HostOperationDenied},
		{"oversized scope", func(_ *embedding.WarehouseOrder, grant *embedding.WarehouseCommitGrant, _ *embedding.WarehouseCommitIssuance) {
			grant.Scope = make([]int64, 33)
		}, vm.HostOperationDenied},
		{"oversized identity", func(_ *embedding.WarehouseOrder, _ *embedding.WarehouseCommitGrant, issued *embedding.WarehouseCommitIssuance) {
			issued.IssuanceID = strings.Repeat("a", 1025)
		}, vm.HostOperationDenied},
		{"invalid line", func(order *embedding.WarehouseOrder, _ *embedding.WarehouseCommitGrant, _ *embedding.WarehouseCommitIssuance) {
			order[0].Quantity = 0
		}, vm.HostInvalidRequest},
	} {
		t.Run(test.name, func(t *testing.T) {
			order := sampleWarehouseCommits[0]
			grant, issued := warehouseCommitAuthority(target, order, test.name)
			test.change(&order, &grant, &issued)
			result, err := committer.Commit(t.Context(), order, grant, issued)
			requireVMError(t, err, test.code)
			if result != (embedding.WarehouseCommitResult{}) || calls != 0 {
				t.Fatalf("denied invocation produced %+v, calls %d", result, calls)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	result, err := committer.Commit(ctx, embedding.WarehouseOrder{}, embedding.WarehouseCommitGrant{}, embedding.WarehouseCommitIssuance{})
	if !errors.Is(err, context.Canceled) || result != (embedding.WarehouseCommitResult{}) || calls != 0 {
		t.Fatalf("pre-canceled invocation = %+v, %v, calls %d", result, err, calls)
	}
}

func TestPromotedWarehouseCommitterAdmissionRejectsWrongEvidence(t *testing.T) {
	envelope, pin := promotedWarehouseOrder(t)
	legacy, legacyPin := stockEnvelope(t, "")
	unchanged := append([]byte(nil), envelope...)
	envelope[len(envelope)-1] = ' '
	store := func(context.Context, embedding.WarehouseCommitRequest) (embedding.WarehouseCommitReply, error) {
		t.Fatal("admission called the store")
		return embedding.WarehouseCommitReply{}, nil
	}
	for _, test := range []struct {
		data []byte
		pin  string
	}{
		{legacy, legacyPin},
		{unchanged, strings.Repeat("1", 64)},
		{envelope, pin},
	} {
		committer, err := embedding.LoadPromotedWarehouseCommitter(test.data, test.pin, vm.DefaultLimits(), store)
		if committer != nil || !errors.Is(err, embedding.ErrInvalidPromotedWarehouseArtifact) {
			t.Fatalf("invalid promotion = %v, %v", committer, err)
		}
	}
	if committer, err := embedding.LoadPromotedWarehouseCommitter(unchanged, pin, vm.DefaultLimits(), nil); committer != nil || !errors.Is(err, embedding.ErrNilWarehouseCommitStore) {
		t.Fatalf("missing store = %v, %v", committer, err)
	}
	for _, invalid := range []*embedding.WarehouseCommitter{nil, {}} {
		if _, err := invalid.Target(); !errors.Is(err, embedding.ErrInvalidWarehouseCommitter) {
			t.Fatalf("invalid target = %v", err)
		}
		if _, err := invalid.Commit(t.Context(), embedding.WarehouseOrder{}, embedding.WarehouseCommitGrant{}, embedding.WarehouseCommitIssuance{}); !errors.Is(err, embedding.ErrInvalidWarehouseCommitter) {
			t.Fatalf("invalid commit = %v", err)
		}
	}
}

func TestPromotedWarehouseCommitterReconstructedHandlesShareTrustedDecisions(t *testing.T) {
	envelope, pin := promotedWarehouseOrder(t)
	order := sampleWarehouseCommits[0]
	commits := 0
	var independentlyProvisioned embedding.WarehouseCommitIssuance
	store := func(_ context.Context, request embedding.WarehouseCommitRequest) (embedding.WarehouseCommitReply, error) {
		reply := embedding.WarehouseCommitReply{RequestDigest: request.RequestDigest}
		if !reflect.DeepEqual(request.Issuance, independentlyProvisioned) {
			t.Fatal("store got an unexpected issuance")
		}
		if commits == 0 {
			commits++
			reply.WarehouseCommitResult = committedWarehouseOrder(order, 1)
		}
		return reply, nil
	}
	first, err := embedding.LoadPromotedWarehouseCommitter(envelope, pin, vm.DefaultLimits(), store)
	if err != nil {
		t.Fatal(err)
	}
	target, err := first.Target()
	if err != nil {
		t.Fatal(err)
	}
	grant, issued := warehouseCommitAuthority(target, order, "once")
	independentlyProvisioned = issued
	result, err := first.Commit(t.Context(), order, grant, issued)
	if err != nil || result != committedWarehouseOrder(order, 1) || commits != 1 {
		t.Fatalf("first handle = %+v, %v, commits %d", result, err, commits)
	}
	reconstructed, err := embedding.LoadPromotedWarehouseCommitter(envelope, pin, vm.DefaultLimits(), store)
	if err != nil {
		t.Fatal(err)
	}
	result, err = reconstructed.Commit(t.Context(), order, grant, issued)
	requireVMError(t, err, vm.HostOperationDenied)
	if result != (embedding.WarehouseCommitResult{}) || commits != 1 {
		t.Fatalf("second handle = %+v, commits %d", result, commits)
	}
}

func TestPromotedWarehouseCommitterKeepsStoreReceiptWhenToolResultDisagrees(t *testing.T) {
	root := t.TempDir()
	const entry = "commit_order.splash"
	for _, name := range []string{entry, "fulfillment.splash", "planning.splash", "catalog.splash"} {
		data, err := os.ReadFile(filepath.Join("..", name))
		if err != nil {
			t.Fatal(err)
		}
		if name == entry {
			source := string(data)
			if strings.Count(source, "return receipt") != 1 {
				t.Fatal("expected one checked receipt return in fixture")
			}
			data = []byte(strings.Replace(source, "return receipt", "return receipt + 1", 1))
		}
		if err := os.WriteFile(filepath.Join(root, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	envelope, pin := warehouseOrderEnvelope(t, filepath.Join(root, entry))
	order := sampleWarehouseCommits[0]
	want := committedWarehouseOrder(order, 1)
	calls := 0
	committer, err := embedding.LoadPromotedWarehouseCommitter(envelope, pin, vm.DefaultLimits(),
		func(_ context.Context, request embedding.WarehouseCommitRequest) (embedding.WarehouseCommitReply, error) {
			calls++
			return embedding.WarehouseCommitReply{RequestDigest: request.RequestDigest, WarehouseCommitResult: want}, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	target, err := committer.Target()
	if err != nil {
		t.Fatal(err)
	}
	grant, issued := warehouseCommitAuthority(target, order, "disagreement")
	result, err := committer.Commit(t.Context(), order, grant, issued)
	if result != want || !errors.Is(err, embedding.ErrWarehouseCommitResultMismatch) || calls != 1 {
		t.Fatalf("commit = %+v, %v with %d store calls", result, err, calls)
	}
}

func TestPromotedWarehouseCommitterKeepsStoreFactsAndSanitizesFaults(t *testing.T) {
	envelope, pin := promotedWarehouseOrder(t)
	const secret = "trusted store diagnostic"
	unknown := embedding.WarehouseCommitResult{
		State: embedding.WarehouseCommitUnknown, Consumption: embedding.WarehouseApprovalConsumptionUnknown,
	}
	for _, test := range []struct {
		name    string
		outcome embedding.WarehouseCommitResult
		code    vm.ErrorCode
		reply   func(embedding.WarehouseCommitRequest, context.CancelFunc) (embedding.WarehouseCommitReply, error)
	}{
		{
			name: "known live shortage", outcome: embedding.WarehouseCommitResult{
				State: embedding.WarehouseCommitRejected, Consumption: embedding.WarehouseApprovalConsumed, Rejection: embedding.WarehouseInsufficientStock,
			},
			reply: func(got embedding.WarehouseCommitRequest, _ context.CancelFunc) (embedding.WarehouseCommitReply, error) {
				return embedding.WarehouseCommitReply{RequestDigest: got.RequestDigest,
					WarehouseCommitResult: embedding.WarehouseCommitResult{
						State: embedding.WarehouseCommitRejected, Consumption: embedding.WarehouseApprovalConsumed, Rejection: embedding.WarehouseInsufficientStock,
					}}, nil
			},
		},
		{
			name: "missing reply", outcome: unknown, code: vm.HostUnavailable,
			reply: func(embedding.WarehouseCommitRequest, context.CancelFunc) (embedding.WarehouseCommitReply, error) {
				return embedding.WarehouseCommitReply{}, errors.Join(errors.New(secret), context.Canceled)
			},
		},
		{
			name: "missing reply with invocation cancellation", outcome: unknown, code: vm.HostUnavailable,
			reply: func(_ embedding.WarehouseCommitRequest, cancel context.CancelFunc) (embedding.WarehouseCommitReply, error) {
				cancel()
				return embedding.WarehouseCommitReply{}, errors.New(secret)
			},
		},
		{
			name: "invalid receipt accompanying no dispatch", outcome: unknown, code: vm.HostInvalidResponse,
			reply: func(got embedding.WarehouseCommitRequest, _ context.CancelFunc) (embedding.WarehouseCommitReply, error) {
				return embedding.WarehouseCommitReply{RequestDigest: got.RequestDigest, WarehouseCommitResult: embedding.WarehouseCommitResult{
					Receipt: embedding.WarehouseCommitReceipt{Order: embedding.WarehouseOrder{{SKU: 9, Quantity: 0}}},
				}}, nil
			},
		},
		{
			name: "known consumption with unknown write", code: vm.HostUnavailable,
			outcome: embedding.WarehouseCommitResult{State: embedding.WarehouseCommitUnknown, Consumption: embedding.WarehouseApprovalConsumed},
			reply: func(got embedding.WarehouseCommitRequest, _ context.CancelFunc) (embedding.WarehouseCommitReply, error) {
				return embedding.WarehouseCommitReply{RequestDigest: got.RequestDigest, WarehouseCommitResult: embedding.WarehouseCommitResult{
					State: embedding.WarehouseCommitUnknown, Consumption: embedding.WarehouseApprovalConsumed,
				}}, nil
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			committer, err := embedding.LoadPromotedWarehouseCommitter(envelope, pin, vm.DefaultLimits(),
				func(gotCtx context.Context, request embedding.WarehouseCommitRequest) (embedding.WarehouseCommitReply, error) {
					calls++
					if gotCtx != ctx {
						t.Fatal("store got a different invocation context")
					}
					return test.reply(request, cancel)
				})
			if err != nil {
				t.Fatal(err)
			}
			target, err := committer.Target()
			if err != nil {
				t.Fatal(err)
			}
			order := sampleWarehouseCommits[0]
			grant, issued := warehouseCommitAuthority(target, order, test.name)
			result, err := committer.Commit(ctx, order, grant, issued)
			if result != test.outcome || calls != 1 {
				t.Fatalf("commit = %+v, %v with %d store calls", result, err, calls)
			}
			if test.code == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			requireVMError(t, err, test.code)
			if strings.Contains(err.Error(), secret) || errors.Is(err, context.Canceled) != (ctx.Err() != nil) {
				t.Fatalf("incorrect public error %v with context error %v", err, ctx.Err())
			}
		})
	}
}

func TestPromotedWarehouseCommitterResourceBoundaries(t *testing.T) {
	envelope, pin := promotedWarehouseOrder(t)
	order := sampleWarehouseCommits[0]
	committed := committedWarehouseOrder(order, 1)
	for _, resource := range []struct {
		name          string
		code          vm.ErrorCode
		exact         uint64
		oneUnderCalls int
		setLimit      func(*vm.Limits, uint64)
	}{
		{"instructions", vm.InstructionLimit, 918, 1, func(limits *vm.Limits, n uint64) { limits.Instructions = n }},
		{"frames", vm.FrameLimit, 5, 0, func(limits *vm.Limits, n uint64) { limits.Frames = int(n) }},
		{"aggregate slots", vm.AggregateSlotLimit, 48, 1, func(limits *vm.Limits, n uint64) { limits.AggregateSlots = n }},
	} {
		t.Run(resource.name, func(t *testing.T) {
			for _, budget := range []struct {
				limit uint64
				calls int
				code  vm.ErrorCode
			}{
				{resource.exact, 1, ""},
				{resource.exact - 1, resource.oneUnderCalls, resource.code},
				{0, 0, resource.code},
			} {
				limits := vm.DefaultLimits()
				resource.setLimit(&limits, budget.limit)
				calls := 0
				committer, err := embedding.LoadPromotedWarehouseCommitter(envelope, pin, limits,
					func(_ context.Context, request embedding.WarehouseCommitRequest) (embedding.WarehouseCommitReply, error) {
						calls++
						return embedding.WarehouseCommitReply{RequestDigest: request.RequestDigest, WarehouseCommitResult: committed}, nil
					})
				if err != nil {
					t.Fatal(err)
				}
				target, err := committer.Target()
				if err != nil {
					t.Fatal(err)
				}
				grant, issued := warehouseCommitAuthority(target, order, "resource-boundary")
				result, err := committer.Commit(t.Context(), order, grant, issued)
				var want embedding.WarehouseCommitResult
				if budget.calls == 1 {
					want = committed
				}
				if calls != budget.calls || result != want {
					t.Fatalf("limit %d produced result %+v and %d calls, want %+v and %d calls", budget.limit, result, calls, want, budget.calls)
				}
				if budget.code != "" {
					requireVMError(t, err, budget.code)
				} else if err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestPromotedWarehouseCommitterRetainsReceiptAtOutputLimit(t *testing.T) {
	envelope, pin := promotedWarehouseOrder(t)
	order := sampleWarehouseCommits[0]
	const report = "warehouse-governed-v1\nwest\n2307\n3\n230\neast\n1412\n4\n875\nquote\n4190\n0\n1200\n304\n5694\ncommitted\n1\n"
	for _, test := range []struct {
		name   string
		budget int
		cancel bool
		code   vm.ErrorCode
	}{
		{name: "exact output budget", budget: len(report)},
		{name: "limit after a committed write", budget: len(report) - 1, code: vm.OutputLimit},
		{name: "actual cancellation after a committed write", budget: len(report), cancel: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			limits := vm.DefaultLimits()
			limits.OutputBytes = test.budget
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			want := committedWarehouseOrder(order, 1)
			committer, err := embedding.LoadPromotedWarehouseCommitter(envelope, pin, limits,
				func(_ context.Context, request embedding.WarehouseCommitRequest) (embedding.WarehouseCommitReply, error) {
					calls++
					if test.cancel {
						cancel()
					}
					return embedding.WarehouseCommitReply{RequestDigest: request.RequestDigest, WarehouseCommitResult: want}, nil
				})
			if err != nil {
				t.Fatal(err)
			}
			target, err := committer.Target()
			if err != nil {
				t.Fatal(err)
			}
			for invocation := 1; invocation <= 2; invocation++ {
				grant, issued := warehouseCommitAuthority(target, order, fmt.Sprintf("%s-%d", test.name, invocation))
				result, err := committer.Commit(ctx, order, grant, issued)
				if result != want || calls != invocation {
					t.Fatalf("commit = %+v, %v with %d calls, want %+v", result, err, calls, want)
				}
				switch {
				case test.cancel:
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("commit cancellation = %v", err)
					}
					return
				case test.code != "":
					requireVMError(t, err, test.code)
				case err != nil:
					t.Fatal(err)
				}
			}
		})
	}
}

func TestPromotedWarehouseCommitterCopiesShareTheGuard(t *testing.T) {
	envelope, pin := promotedWarehouseOrder(t)
	started := make(chan struct{})
	resume := make(chan struct{}, 1)
	defer close(resume)
	var calls atomic.Int32
	committer, err := embedding.LoadPromotedWarehouseCommitter(envelope, pin, vm.DefaultLimits(),
		func(ctx context.Context, request embedding.WarehouseCommitRequest) (embedding.WarehouseCommitReply, error) {
			if calls.Add(1) != 1 {
				return embedding.WarehouseCommitReply{}, errors.New("unexpected second dispatch")
			}
			close(started)
			select {
			case <-resume:
				return embedding.WarehouseCommitReply{RequestDigest: request.RequestDigest,
					WarehouseCommitResult: committedWarehouseOrder(request.Issuance.Order, 1)}, nil
			case <-ctx.Done():
				return embedding.WarehouseCommitReply{}, ctx.Err()
			}
		})
	if err != nil {
		t.Fatal(err)
	}
	target, err := committer.Target()
	if err != nil {
		t.Fatal(err)
	}
	order := sampleWarehouseCommits[0]
	grant, issued := warehouseCommitAuthority(target, order, "active")
	finished := make(chan error, 1)
	go func() {
		result, err := committer.Commit(t.Context(), order, grant, issued)
		if result != committedWarehouseOrder(order, 1) && err == nil {
			err = fmt.Errorf("unexpected committed result %+v", result)
		}
		finished <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("adapter did not start")
	}
	shared := *committer
	busyGrant, busyIssued := warehouseCommitAuthority(target, order, "overlap")
	if result, err := shared.Commit(t.Context(), order, busyGrant, busyIssued); !errors.Is(err, vm.ErrInstanceBusy) || result != (embedding.WarehouseCommitResult{}) || calls.Load() != 1 {
		t.Fatalf("busy copy = %+v, %v with %d calls", result, err, calls.Load())
	}
	resume <- struct{}{}
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("active invocation did not finish")
	}
}
