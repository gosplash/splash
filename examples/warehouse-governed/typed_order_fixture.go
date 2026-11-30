package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"maps"
	"time"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/vm"
)

const (
	typedOrderEnvelopePrefix = `{"commit":"`
	typedOrderEnvelopeSuffix = `"}`
	maxTypedOrderInput       = 4*((bytecode.MaxClosedApplicationBytes+2)/3) + len(typedOrderEnvelopePrefix) + len(typedOrderEnvelopeSuffix) + 1
	reversedQuote            = "warehouse-governed-v1\neast\n1412\n2\n875\nwest\n2307\n1\n230\nquote\n1980\n0\n1200\n144\n3324\n"
)

func readTypedOrderArtifact(input io.Reader) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(input, int64(maxTypedOrderInput)+1))
	if err != nil {
		return nil, fmt.Errorf("read typed order fixture: %w", err)
	}
	if len(raw) > maxTypedOrderInput {
		return nil, errors.New("typed order fixture input exceeds the byte limit")
	}
	invalid := errors.New("expected a canonical typed order fixture containing one commit artifact")
	encoded, ok := bytes.CutPrefix(bytes.TrimSuffix(raw, []byte("\n")), []byte(typedOrderEnvelopePrefix))
	if !ok {
		return nil, invalid
	}
	encoded, ok = bytes.CutSuffix(encoded, []byte(typedOrderEnvelopeSuffix))
	if !ok || len(encoded) == 0 {
		return nil, invalid
	}
	artifact, err := base64.StdEncoding.Strict().DecodeString(string(encoded))
	if err != nil || len(artifact) == 0 || len(artifact) > bytecode.MaxClosedApplicationBytes ||
		base64.StdEncoding.EncodeToString(artifact) != string(encoded) {
		return nil, invalid
	}
	return artifact, nil
}

// The synthetic store owns its issued bindings, decisions and stock. Its
// single-process transaction adapter is used only for fixture grading.
type typedOrderIssue struct {
	digest   [sha256.Size]byte
	expires  time.Time
	decision vm.DurableReservationBatchDisposition
}

type typedOrderStore struct {
	now    time.Time
	stock  *vm.ReservationBatchStock
	issued map[[2]string]*typedOrderIssue
}

func (store *typedOrderStore) reserve(request vm.DurableReservationBatchRequest) (vm.DurableReservationBatchReply, error) {
	reply := vm.DurableReservationBatchReply{RequestDigest: request.BindingDigest()}
	record := store.issued[[2]string{request.Issuer, request.IssuanceID}]
	if record == nil || reply.RequestDigest != record.digest || record.decision.Consumption == vm.DurableConsumed ||
		!store.now.Before(record.expires) {
		return reply, nil
	}
	result, err := store.stock.Reserve(request.Authorization.Request)
	if err != nil {
		return vm.DurableReservationBatchReply{}, err
	}
	state := vm.BatchRejected
	if result.Outcome == vm.ReservationCommitted {
		state = vm.BatchCommitted
	}
	record.decision = vm.DurableReservationBatchDisposition{State: state, Consumption: vm.DurableConsumed, Result: result}
	reply.DurableReservationBatchDisposition = record.decision
	return reply, nil
}

// Compare incremental VM output to the trusted quote and result for the case.
// This keeps artifact output out of the evidence stream and bounds its size.
type typedOrderOutput struct {
	remaining string
}

func (out *typedOrderOutput) Write(data []byte) (int, error) {
	if len(data) > len(out.remaining) || string(data) != out.remaining[:len(data)] {
		return 0, errors.New("typed order VM output differs from the expected transcript")
	}
	out.remaining = out.remaining[len(data):]
	return len(data), nil
}

func gradeTypedOrderFixture(input io.Reader, output io.Writer) error {
	artifact, err := readTypedOrderArtifact(input)
	if err != nil {
		return err
	}
	// The grading target is synthetic. A protected caller authenticates its
	// build evidence separately before sending the exact bytes to this grader.
	target := vm.DurableReservationTarget{
		ReceiptDigest: sha256.Sum256([]byte("warehouse-typed-order-v1 fixture target")),
		Role:          "commit", ArtifactDigest: sha256.Sum256(artifact),
	}
	declaration := ir.ToolDeclaration{Path: "commit_order.splash", Module: "governed_order", Name: "commit_order"}
	var applicationOutput typedOrderOutput
	runtime, err := vm.NewPromotedReservationBatchToolRuntime(
		artifact, declaration, &applicationOutput, limits, target.ReceiptDigest, target.ArtifactDigest,
	)
	if err != nil {
		return fmt.Errorf("typed order fixture runtime: %w", err)
	}
	if admitted, ok := runtime.DurableReservationTarget(); !ok || admitted != target {
		return errors.New("typed order fixture admitted the wrong target")
	}

	opening := map[int64]int64{2307: 9, 1412: 10, 8080: 11}
	stock, err := vm.NewReservationBatchStock(opening)
	if err != nil {
		return err
	}
	store := typedOrderStore{now: time.Unix(10, 0), stock: stock, issued: make(map[[2]string]*typedOrderIssue, 3)}
	orders := [...][2]vm.ReservationRequest{
		{{SKU: 2307, Quantity: 3}, {SKU: 1412, Quantity: 4}},
		{{SKU: 1412, Quantity: 2}, {SKU: 2307, Quantity: 1}},
		{{SKU: 2307, Quantity: 2}, {SKU: 1412, Quantity: 8}},
	}
	names := [...]string{"first order", "second order", "live shortage"}
	// Freeze the order, invocation identity and canonical scope of each issuance
	// before invoking the artifact. A failed attempt cannot issue authority.
	var grants [len(orders)]vm.DurableReservationBatchAccess
	var records [len(orders)]*typedOrderIssue
	for index, order := range orders {
		request, err := vm.NewReservationBatchRequest(order[:])
		if err != nil {
			return err
		}
		scope, err := vm.NewReservationBatchScope([]int64{2307, 1412})
		if err != nil {
			return err
		}
		identity := vm.InvocationIdentity{Principal: "fixture-warehouse-operator", Invocation: names[index]}
		issued := vm.DurableReservationBatchRequest{
			Issuer: "fixture-warehouse-issuer", IssuanceID: names[index], Target: target,
			Authorization: vm.ReservationBatchAuthorization{
				Operation: batchOperation, Request: request, Scope: scope, Identity: identity, ExpiresAt: time.Unix(11, 0),
			},
		}
		records[index] = &typedOrderIssue{digest: issued.BindingDigest(), expires: issued.Authorization.ExpiresAt}
		store.issued[[2]string{issued.Issuer, issued.IssuanceID}] = records[index]
		grants[index] = vm.DurableReservationBatchAccess{Issuance: issued, Identity: identity, Scope: scope}
	}

	firstReceipt := vm.ReservationBatchReceipt{ID: 1, Request: grants[0].Issuance.Authorization.Request}
	secondReceipt := vm.ReservationBatchReceipt{ID: 2, Request: grants[1].Issuance.Authorization.Request}
	var evidence bytes.Buffer
	initial, initialReceipt := stock.Snapshot()
	if !maps.Equal(initial, opening) || initialReceipt != (vm.ReservationBatchReceipt{}) {
		return errors.New("typed order fixture has unexpected opening stock")
	}
	fmt.Fprintf(&evidence, "warehouse-typed-order-v1\nopening stock [%d %d %d]; receipt %d\n",
		initial[2307], initial[1412], initial[8080], initialReceipt.ID)
	var decisions [len(orders)]vm.DurableReservationBatchDisposition
	for _, test := range []struct {
		name, output string
		order        [2]vm.ReservationRequest
		grant        int
		code         vm.ErrorCode
		state        vm.ReservationBatchDispositionState
		result       vm.ReservationBatchResult
		stock        map[int64]int64
		lastReceipt  vm.ReservationBatchReceipt
	}{
		{
			name: "wrong order", order: [2]vm.ReservationRequest{orders[0][1], orders[0][0]},
			code: vm.HostOperationDenied, stock: opening,
		},
		{
			name: names[0], order: orders[0], output: firstQuote + "committed\n1\n",
			state: vm.BatchCommitted, result: vm.ReservationBatchResult{Outcome: vm.ReservationCommitted, Receipt: firstReceipt},
			stock: map[int64]int64{2307: 6, 1412: 6, 8080: 11}, lastReceipt: firstReceipt,
		},
		{
			name: names[1], order: orders[1], grant: 1, output: reversedQuote + "committed\n2\n",
			state: vm.BatchCommitted, result: vm.ReservationBatchResult{Outcome: vm.ReservationCommitted, Receipt: secondReceipt},
			stock: map[int64]int64{2307: 5, 1412: 4, 8080: 11}, lastReceipt: secondReceipt,
		},
		{
			name: names[2], order: orders[2], grant: 2, output: secondQuote + "no_commit\n",
			state: vm.BatchRejected, result: vm.ReservationBatchResult{Outcome: vm.ReservationInsufficientStock},
			stock: map[int64]int64{2307: 5, 1412: 4, 8080: 11}, lastReceipt: secondReceipt,
		},
	} {
		access := grants[test.grant]
		want := vm.DurableReservationBatchDisposition{State: test.state, Result: test.result}
		var wantApplication vm.ReservationBatchToolResult
		wantHandoffs := 0
		if test.state != vm.BatchNoDispatch {
			want.Consumption = vm.DurableConsumed
			wantHandoffs = 1
			decisions[test.grant] = want
		}
		if test.state == vm.BatchCommitted {
			wantApplication = vm.ReservationBatchToolResult{ReceiptID: test.result.Receipt.ID, Present: true}
		}

		ctx := context.Background()
		handoffs := 0
		var dispatched vm.ReservationBatchRequest
		access.Reserve = func(invocation context.Context, request vm.DurableReservationBatchRequest) (vm.DurableReservationBatchReply, error) {
			handoffs++
			if invocation != ctx || request.BindingDigest() != access.Issuance.BindingDigest() {
				return vm.DurableReservationBatchReply{}, errors.New("unexpected typed order handoff")
			}
			dispatched = request.Authorization.Request
			return store.reserve(request)
		}
		applicationOutput.remaining = test.output
		app, decision, err := runtime.InvokeReservationBatchToolContext(ctx, test.order, access)
		if !matchesError(err, test.code) || app != wantApplication || decision != want || applicationOutput.remaining != "" {
			return fmt.Errorf("%s: unexpected application result, durable disposition or VM output: %v", test.name, err)
		}
		if handoffs != wantHandoffs || handoffs != 0 && dispatched != access.Issuance.Authorization.Request {
			return fmt.Errorf("%s: unexpected ordered store handoff (%d calls)", test.name, handoffs)
		}
		balances, lastReceipt := stock.Snapshot()
		if !maps.Equal(balances, test.stock) || lastReceipt != test.lastReceipt {
			return fmt.Errorf("%s: unexpected stock or last receipt", test.name)
		}
		for index, record := range records {
			if record.decision != decisions[index] {
				return fmt.Errorf("%s: unexpected decision for %s", test.name, names[index])
			}
		}

		status := "no_dispatch unconsumed"
		switch decision.State {
		case vm.BatchCommitted:
			status = "committed consumed"
		case vm.BatchRejected:
			status = "rejected consumed"
		}
		fmt.Fprintf(&evidence, "%s: %s; handoffs %d; stock [%d %d %d]; receipt %d",
			test.name, status, handoffs, balances[2307], balances[1412], balances[8080], lastReceipt.ID)
		if handoffs != 0 {
			fmt.Fprintf(&evidence, "; ordered %v", dispatched.Lines())
		}
		evidence.WriteByte('\n')
	}
	_, err = evidence.WriteTo(output)
	return err
}
