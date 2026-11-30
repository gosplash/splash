package embedding

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"gosplash.dev/splash/examples/warehouse-governed/internal/warehouse"
	"gosplash.dev/splash/internal/hostops"
	runtimevm "gosplash.dev/splash/internal/vm"
	"gosplash.dev/splash/internal/vmembed"
	"gosplash.dev/splash/vm"
)

// WarehouseCommitterRole is the exact role required to commit a Warehouse order.
const WarehouseCommitterRole = "commit"

const maxWarehouseCommitIdentityBytes = 1024

var (
	// ErrInvalidWarehouseCommitter indicates a nil or zero-value committer.
	ErrInvalidWarehouseCommitter = errors.New("invalid Warehouse committer")
	// ErrNilWarehouseCommitStore indicates a missing trusted store adapter.
	ErrNilWarehouseCommitStore = errors.New("nil Warehouse commit store")
	// ErrWarehouseCommitResultMismatch indicates disagreement between the
	// application's returned receipt and the known durable store outcome.
	ErrWarehouseCommitResultMismatch = errors.New("Warehouse tool result disagrees with durable store outcome")
)

// WarehouseOrderLine is one positive SKU and quantity in a Warehouse order.
type WarehouseOrderLine struct {
	SKU      int64
	Quantity int64
}

// WarehouseOrder carries the two lines in application and approval order.
type WarehouseOrder [2]WarehouseOrderLine

// WarehouseCommitTarget identifies the exact promoted receipt, role and artifact.
type WarehouseCommitTarget struct {
	ReceiptDigest  [sha256.Size]byte
	Role           string
	ArtifactDigest [sha256.Size]byte
}

// WarehouseCommitGrant is the trusted host's independent authorization for
// this invocation. The host authenticates the principal and invocation, assigns
// WarehouseCommitterRole, and grants each permitted SKU before calling Commit.
// Scope contains 1 to 32 distinct positive SKUs, in any order. Identity strings
// are nonempty UTF-8 and at most 1024 bytes.
type WarehouseCommitGrant struct {
	Role       string
	Principal  string
	Invocation string
	Scope      []int64
}

// WarehouseCommitIssuance describes a durable store's independently issued
// approval. Keep its scope and identity separate from the invocation grant.
// The store owns the issuance, checks its expiry and binding, and records any
// consumption together with the write decision. Scope and identity bounds
// match WarehouseCommitGrant and apply to Issuer and IssuanceID as well.
type WarehouseCommitIssuance struct {
	Issuer     string
	IssuanceID string
	Target     WarehouseCommitTarget
	Order      WarehouseOrder
	Principal  string
	Invocation string
	Scope      []int64
	ExpiresAt  time.Time
}

// WarehouseCommitRequest is one checked handoff to the bound store for
// inventory.reserve_batch version 1. The scope is canonical and detached.
// RequestDigest correlates the reply with the exact issued request.
type WarehouseCommitRequest struct {
	Issuance      WarehouseCommitIssuance
	RequestDigest [sha256.Size]byte
}

// WarehouseCommitState reports the write outcome independently of VM success.
type WarehouseCommitState uint8

const (
	// WarehouseCommitNoDispatch means the reservation did not run. The host
	// store can report it after receiving and declining an invocation.
	WarehouseCommitNoDispatch WarehouseCommitState = WarehouseCommitState(runtimevm.BatchNoDispatch)
	WarehouseCommitCommitted  WarehouseCommitState = WarehouseCommitState(runtimevm.BatchCommitted)
	WarehouseCommitRejected   WarehouseCommitState = WarehouseCommitState(runtimevm.BatchRejected)
	WarehouseCommitUnknown    WarehouseCommitState = WarehouseCommitState(runtimevm.BatchUnknown)
)

// WarehouseApprovalConsumption describes consumption by this attempt. An
// unconsumed attempt can coexist with consumption by another worker.
type WarehouseApprovalConsumption uint8

const (
	WarehouseApprovalUnconsumed         WarehouseApprovalConsumption = WarehouseApprovalConsumption(runtimevm.DurableUnconsumed)
	WarehouseApprovalConsumed           WarehouseApprovalConsumption = WarehouseApprovalConsumption(runtimevm.DurableConsumed)
	WarehouseApprovalConsumptionUnknown WarehouseApprovalConsumption = WarehouseApprovalConsumption(runtimevm.DurableConsumptionUnknown)
)

// WarehouseCommitRejection describes a known business rejection.
type WarehouseCommitRejection string

const (
	WarehouseInsufficientStock WarehouseCommitRejection = WarehouseCommitRejection(runtimevm.ReservationInsufficientStock)
	WarehouseQuantityOverflow  WarehouseCommitRejection = WarehouseCommitRejection(runtimevm.ReservationQuantityOverflow)
	WarehouseReceiptExhausted  WarehouseCommitRejection = WarehouseCommitRejection(runtimevm.ReservationReceiptExhausted)
)

// WarehouseCommitReceipt is a positive receipt ID and its exact ordered lines.
type WarehouseCommitReceipt struct {
	ID    int64
	Order WarehouseOrder
}

// WarehouseCommitResult is the detached, validated store outcome. Only a
// committed result carries a receipt. Only a rejected result carries a reason.
type WarehouseCommitResult struct {
	State       WarehouseCommitState
	Consumption WarehouseApprovalConsumption
	Rejection   WarehouseCommitRejection
	Receipt     WarehouseCommitReceipt
}

// WarehouseCommitReply reports the store's outcome and echoes the request digest.
// A declined reservation pairs NoDispatch with Unconsumed. A commit or known
// rejection pairs its terminal state with Consumed. An unknown write pairs
// Unknown with Consumed or ConsumptionUnknown, according to the store's evidence.
type WarehouseCommitReply struct {
	RequestDigest [sha256.Size]byte
	WarehouseCommitResult
}

// WarehouseCommitStore authenticates the issuance, checks expiry, and records
// consumption, the business decision, and any stock change atomically. It
// runs synchronously, with the original invocation context. Report a known
// terminal outcome even if cancellation arrives after it. An error supplies
// no durable facts and requires reconciliation by the host before further action.
type WarehouseCommitStore func(context.Context, WarehouseCommitRequest) (WarehouseCommitReply, error)

// WarehouseCommitter runs the sole checked order tool from one admitted
// promotion. Its zero value is invalid. Copies share one runtime, invocation
// guard and bound store.
type WarehouseCommitter struct {
	state *vmembed.InstanceState
	store WarehouseCommitStore
}

// LoadPromotedWarehouseCommitter validates the typed promotion and instantiates
// its order tool with a copy of limits. The trusted supervisor authenticates the
// origin and freshness and supplies the lowercase SHA-256 of the exact raw
// hosted receipt separately. Keep the envelope unchanged during loading.
func LoadPromotedWarehouseCommitter(envelope []byte, trustedReceiptSHA256 string, limits vm.Limits, store WarehouseCommitStore) (*WarehouseCommitter, error) {
	if limits.Frames < 0 || limits.OutputBytes < 0 {
		return nil, vm.ErrInvalidLimits
	}
	if store == nil {
		return nil, ErrNilWarehouseCommitStore
	}
	state := vmembed.NewInstanceState(limits.OutputBytes)
	machine, err := warehouse.LoadPromotedTypedOrderRuntime(bytes.NewReader(envelope), trustedReceiptSHA256,
		&state.Output, runtimeLimits(limits))
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalidPromotedWarehouseArtifact, err)
	}
	state.Machine = machine
	return &WarehouseCommitter{state: state, store: store}, nil
}

// Target returns the immutable promoted identity for the trusted provisioner.
func (committer *WarehouseCommitter) Target() (WarehouseCommitTarget, error) {
	if committer == nil || committer.state == nil {
		return WarehouseCommitTarget{}, ErrInvalidWarehouseCommitter
	}
	target, ok := committer.state.Machine.DurableReservationTarget()
	if !ok {
		return WarehouseCommitTarget{}, ErrInvalidWarehouseCommitter
	}
	return WarehouseCommitTarget(target), nil
}

// Commit runs one ordered invocation with separate grant and issuance. Keep
// grant and issuance scopes unchanged during the call. Each invocation gets
// fresh limits. Tool output is bounded and discarded. An overlapping call with
// a live context and the commit role returns vm.ErrInstanceBusy when the same
// committer or a copy is active. A validated durable
// result can accompany cancellation or a VM fault after dispatch.
func (committer *WarehouseCommitter) Commit(ctx context.Context, order WarehouseOrder, grant WarehouseCommitGrant,
	issued WarehouseCommitIssuance) (WarehouseCommitResult, error) {
	if committer == nil || committer.state == nil {
		return WarehouseCommitResult{}, ErrInvalidWarehouseCommitter
	}
	if ctx == nil {
		return WarehouseCommitResult{}, vm.ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return WarehouseCommitResult{}, err
	}
	if grant.Role != WarehouseCommitterRole {
		return WarehouseCommitResult{}, &vm.Error{Code: vm.ToolInvocationDenied, Detail: "Warehouse commit role is required"}
	}
	state := committer.state
	if !state.BeginInvocation() {
		return WarehouseCommitResult{}, vm.ErrInstanceBusy
	}
	defer state.EndInvocation()

	access, err := warehouseCommitAccess(grant, issued)
	if err != nil {
		return WarehouseCommitResult{}, err
	}
	access.Reserve = committer.reserve
	app, disposition, err := state.Machine.InvokeReservationBatchToolContext(ctx, warehouseOrderLines(order), access)
	result := warehouseCommitResult(disposition)
	if err != nil {
		return result, warehouseCommitError(ctx, err)
	}
	if app.Present != (result.State == WarehouseCommitCommitted) || app.ReceiptID != result.Receipt.ID {
		return result, ErrWarehouseCommitResultMismatch
	}
	return result, nil
}

func warehouseOrderLines(order WarehouseOrder) [2]runtimevm.ReservationRequest {
	return [2]runtimevm.ReservationRequest{runtimevm.ReservationRequest(order[0]), runtimevm.ReservationRequest(order[1])}
}

func warehouseOrderValue(request runtimevm.ReservationBatchRequest) WarehouseOrder {
	lines := request.Lines()
	return WarehouseOrder{WarehouseOrderLine(lines[0]), WarehouseOrderLine(lines[1])}
}

func warehouseCommitAccess(grant WarehouseCommitGrant, issued WarehouseCommitIssuance) (runtimevm.DurableReservationBatchAccess, error) {
	const denied = "Warehouse commit requires a valid, independently granted and issued authorization"
	for _, field := range []string{grant.Principal, grant.Invocation, issued.Issuer, issued.IssuanceID, issued.Principal, issued.Invocation} {
		if field == "" || len(field) > maxWarehouseCommitIdentityBytes || !utf8.ValidString(field) {
			return runtimevm.DurableReservationBatchAccess{}, &vm.Error{Code: vm.HostOperationDenied, Detail: denied}
		}
	}
	if len(grant.Scope) > runtimevm.MaxReservationBatchLines || len(issued.Scope) > runtimevm.MaxReservationBatchLines {
		return runtimevm.DurableReservationBatchAccess{}, &vm.Error{Code: vm.HostOperationDenied, Detail: denied}
	}
	grantScope, err := runtimevm.NewReservationBatchScope(grant.Scope)
	if err != nil {
		return runtimevm.DurableReservationBatchAccess{}, &vm.Error{Code: vm.HostOperationDenied, Detail: denied}
	}
	issuedScope, err := runtimevm.NewReservationBatchScope(issued.Scope)
	if err != nil {
		return runtimevm.DurableReservationBatchAccess{}, &vm.Error{Code: vm.HostOperationDenied, Detail: denied}
	}
	lines := warehouseOrderLines(issued.Order)
	request, err := runtimevm.NewReservationBatchRequest(lines[:])
	if err != nil {
		return runtimevm.DurableReservationBatchAccess{}, &vm.Error{Code: vm.HostOperationDenied, Detail: denied}
	}
	return runtimevm.DurableReservationBatchAccess{
		Identity: runtimevm.InvocationIdentity{Principal: grant.Principal, Invocation: grant.Invocation},
		Scope:    grantScope,
		Issuance: runtimevm.DurableReservationBatchRequest{
			Issuer: issued.Issuer, IssuanceID: issued.IssuanceID, Target: runtimevm.DurableReservationTarget(issued.Target),
			Authorization: runtimevm.ReservationBatchAuthorization{
				Operation: hostops.InventoryReserveBatch().Contract, Request: request, Scope: issuedScope,
				Identity:  runtimevm.InvocationIdentity{Principal: issued.Principal, Invocation: issued.Invocation},
				ExpiresAt: issued.ExpiresAt,
			},
		},
	}, nil
}

func (committer *WarehouseCommitter) reserve(ctx context.Context, issued runtimevm.DurableReservationBatchRequest) (runtimevm.DurableReservationBatchReply, error) {
	authorization := issued.Authorization
	reply, err := committer.store(ctx, WarehouseCommitRequest{
		RequestDigest: issued.BindingDigest(),
		Issuance: WarehouseCommitIssuance{
			Issuer: issued.Issuer, IssuanceID: issued.IssuanceID, Target: WarehouseCommitTarget(issued.Target),
			Order: warehouseOrderValue(authorization.Request), Scope: authorization.Scope.SKUs(),
			Principal: authorization.Identity.Principal, Invocation: authorization.Identity.Invocation,
			ExpiresAt: authorization.ExpiresAt,
		},
	})
	if err != nil {
		return runtimevm.DurableReservationBatchReply{}, err
	}
	return warehouseCommitRuntimeReply(reply), nil
}

func warehouseCommitRuntimeReply(reply WarehouseCommitReply) runtimevm.DurableReservationBatchReply {
	state := runtimevm.ReservationBatchDispositionState(reply.State)
	invalid := reply.State != WarehouseCommitRejected && reply.Rejection != ""
	result := runtimevm.ReservationBatchResult{Outcome: runtimevm.ReservationOutcome(reply.Rejection)}
	if reply.State == WarehouseCommitCommitted {
		result.Outcome = runtimevm.ReservationCommitted
	}
	if reply.Receipt != (WarehouseCommitReceipt{}) {
		lines := warehouseOrderLines(reply.Receipt.Order)
		request, err := runtimevm.NewReservationBatchRequest(lines[:])
		invalid = invalid || err != nil
		result.Receipt = runtimevm.ReservationBatchReceipt{ID: reply.Receipt.ID, Request: request}
	}
	if invalid {
		// Keep malformed reply evidence distinct from an adapter error. The
		// runtime classifies the invalid reply as an unknown outcome.
		state = runtimevm.ReservationBatchDispositionState(255)
	}
	return runtimevm.DurableReservationBatchReply{
		RequestDigest: reply.RequestDigest,
		DurableReservationBatchDisposition: runtimevm.DurableReservationBatchDisposition{
			State: state, Consumption: runtimevm.DurableApprovalConsumption(reply.Consumption),
			Result: result,
		},
	}
}

func warehouseCommitResult(disposition runtimevm.DurableReservationBatchDisposition) WarehouseCommitResult {
	result := WarehouseCommitResult{
		State: WarehouseCommitState(disposition.State), Consumption: WarehouseApprovalConsumption(disposition.Consumption),
	}
	switch disposition.State {
	case runtimevm.BatchCommitted:
		receipt := disposition.Result.Receipt
		result.Receipt = WarehouseCommitReceipt{ID: receipt.ID, Order: warehouseOrderValue(receipt.Request)}
	case runtimevm.BatchRejected:
		result.Rejection = WarehouseCommitRejection(disposition.Result.Outcome)
	}
	return result
}

func warehouseCommitError(ctx context.Context, err error) error {
	var fault *runtimevm.Error
	if errors.As(err, &fault) {
		public := executionError(fault)
		if cancellation := ctx.Err(); cancellation != nil {
			return errors.Join(public, cancellation)
		}
		return public
	}
	return err
}
