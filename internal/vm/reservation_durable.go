package vm

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"slices"

	"gosplash.dev/splash/internal/hostops"
)

// DurableReservationTarget identifies a role and exact bytecode in an admitted promotion.
type DurableReservationTarget struct {
	ReceiptDigest  [sha256.Size]byte
	Role           string
	ArtifactDigest [sha256.Size]byte
}

// DurableReservationTarget returns the checked promoted commit identity for a trusted issuer.
func (runtime *Runtime) DurableReservationTarget() (DurableReservationTarget, bool) {
	if runtime == nil || runtime.batchTarget == nil || runtime.batchTarget.role != "commit" {
		return DurableReservationTarget{}, false
	}
	target := runtime.batchTarget
	return DurableReservationTarget{ReceiptDigest: target.receiptDigest, Role: target.role, ArtifactDigest: target.artifactDigest}, true
}

// DurableReservationBatchRequest identifies an independently issued authorization.
// The trusted store checks these fields against its immutable issuance before mutation.
type DurableReservationBatchRequest struct {
	Issuer        string
	IssuanceID    string
	Target        DurableReservationTarget
	Authorization ReservationBatchAuthorization
}

// BindingDigest binds a reply to the exact trusted handoff. V1 uses the domain
// prefix below, raw digests, and length-prefixed strings. Lengths, counts and
// numbers are big-endian 64-bit words. Signed values use two's complement.
func (request DurableReservationBatchRequest) BindingDigest() [sha256.Size]byte {
	data := []byte("splash-durable-reservation-batch-v1\x00")
	text := func(value string) {
		data = binary.BigEndian.AppendUint64(data, uint64(len(value)))
		data = append(data, value...)
	}
	authorization := request.Authorization
	text(request.Issuer)
	text(request.IssuanceID)
	data = append(data, request.Target.ReceiptDigest[:]...)
	text(request.Target.Role)
	data = append(data, request.Target.ArtifactDigest[:]...)
	text(authorization.Operation.Name)
	data = binary.BigEndian.AppendUint64(data, uint64(authorization.Operation.Version))
	data = binary.BigEndian.AppendUint64(data, uint64(authorization.Request.count))
	for _, line := range authorization.Request.lines[:authorization.Request.count] {
		data = binary.BigEndian.AppendUint64(data, uint64(line.SKU))
		data = binary.BigEndian.AppendUint64(data, uint64(line.Quantity))
	}
	data = binary.BigEndian.AppendUint64(data, uint64(len(authorization.Scope.skus)))
	for _, sku := range authorization.Scope.skus {
		data = binary.BigEndian.AppendUint64(data, uint64(sku))
	}
	text(authorization.Identity.Principal)
	text(authorization.Identity.Invocation)
	data = binary.BigEndian.AppendUint64(data, uint64(authorization.ExpiresAt.Unix()))
	data = binary.BigEndian.AppendUint64(data, uint64(authorization.ExpiresAt.Nanosecond()))
	return sha256.Sum256(data)
}

// DurableApprovalConsumption describes consumption by this attempt. An
// unconsumed attempt does not establish whether another worker used the issuance.
type DurableApprovalConsumption uint8

const (
	DurableUnconsumed DurableApprovalConsumption = iota
	DurableConsumed
	DurableConsumptionUnknown
)

// DurableReservationBatchDisposition reports the write and consumption facts
// separately from the invocation error. Only a commit or known rejection has a Result.
type DurableReservationBatchDisposition struct {
	State       ReservationBatchDispositionState
	Consumption DurableApprovalConsumption
	Result      ReservationBatchResult
}

// DurableReservationBatchReply carries the trusted store's facts for one handoff.
// RequestDigest correlates the reply with the request and does not authenticate its origin.
type DurableReservationBatchReply struct {
	RequestDigest [sha256.Size]byte
	DurableReservationBatchDisposition
}

// DurableReservationBatchAccess supplies one issued approval and a separate
// authenticated invocation and grant. Reserve verifies the issuance and expiry
// in the trusted store and records consumption and business outcome atomically.
// Reserve and Audit are synchronous. An adapter error supplies no durable facts.
type DurableReservationBatchAccess struct {
	Issuance DurableReservationBatchRequest
	Identity InvocationIdentity
	Scope    ReservationBatchScope
	Reserve  func(context.Context, DurableReservationBatchRequest) (DurableReservationBatchReply, error)
	Audit    func(ReservationAudit)
}

type durableReservationInvocation struct {
	access      DurableReservationBatchAccess
	target      DurableReservationTarget
	called      bool
	disposition DurableReservationBatchDisposition
}

// RunMainWithDurableReservationBatchContext permits at most one adapter call
// from a promoted commit. Reconcile an unknown result through the trusted store.
func (runtime *Runtime) RunMainWithDurableReservationBatchContext(ctx context.Context, access DurableReservationBatchAccess) (DurableReservationBatchDisposition, error) {
	if ctx == nil {
		return DurableReservationBatchDisposition{}, &Error{Code: InvalidInvocation, Detail: "nil invocation context"}
	}
	if err := ctx.Err(); err != nil {
		return DurableReservationBatchDisposition{}, err
	}
	target, ok := runtime.DurableReservationTarget()
	if !ok {
		return DurableReservationBatchDisposition{}, &Error{Code: InvalidInvocation, Detail: "durable reservation requires a promoted reservation batch main"}
	}
	run := durableReservationInvocation{access: access, target: target}
	err := runtime.runMain(ctx, run.host(), nil)
	return run.disposition, run.finish(ctx, err)
}

func (run *durableReservationInvocation) host() HostAccess {
	return HostAccess{
		ReservationBatch:   InventoryReservationBatchAccess{Audit: run.access.Audit},
		durableReservation: run,
	}
}

func (run *durableReservationInvocation) finish(ctx context.Context, err error) error {
	if err == nil {
		err = ctx.Err()
	} else if run.disposition.State == BatchUnknown {
		if cancelErr := ctx.Err(); cancelErr != nil {
			err = errors.Join(err, cancelErr)
		}
	}
	return err
}

func (run *durableReservationInvocation) dispatch(ctx context.Context, operation hostops.Contract, request ReservationBatchRequest) (int64, *Error, error) {
	access := run.access
	fail := func(code ErrorCode, detail string, outcome ReservationOutcome, unknown bool) (int64, *Error, error) {
		auditReservation(access.Audit, operation, outcome, unknown)
		return 0, &Error{Code: code, Detail: detail, HostOutcomeUnknown: unknown}, nil
	}
	const denied = "inventory.reserve_batch requires a durable approval for the exact target and invocation"
	issued, grant := access.Issuance, access.Issuance.Authorization
	if run.called || issued.Issuer == "" || issued.IssuanceID == "" || issued.Target != run.target ||
		access.Identity.Principal == "" || access.Identity.Invocation == "" || grant.Identity != access.Identity ||
		grant.Operation != operation || grant.Request != request || grant.ExpiresAt.IsZero() ||
		!slices.Equal(grant.Scope.skus, access.Scope.skus) {
		return fail(HostOperationDenied, denied, ReservationDenied, false)
	}
	for _, line := range request.lines[:request.count] {
		if _, granted := slices.BinarySearch(access.Scope.skus, line.SKU); !granted {
			return fail(HostOperationDenied, denied, ReservationDenied, false)
		}
	}
	if access.Reserve == nil {
		return fail(HostUnavailable, "durable reservation adapter is unavailable", ReservationUnavailable, false)
	}
	requestDigest := issued.BindingDigest()
	if err := ctx.Err(); err != nil {
		auditReservation(access.Audit, operation, ReservationCanceledBeforeDispatch, false)
		return 0, nil, err
	}

	run.called = true
	reply, err := access.Reserve(ctx, issued)
	const unknown = "durable reservation outcome is unknown"
	if err != nil {
		run.disposition = DurableReservationBatchDisposition{State: BatchUnknown, Consumption: DurableConsumptionUnknown}
		return fail(HostUnavailable, unknown, ReservationAdapterError, true)
	}
	if reply.RequestDigest != requestDigest || !reply.valid(request) {
		run.disposition = DurableReservationBatchDisposition{State: BatchUnknown, Consumption: DurableConsumptionUnknown}
		return fail(HostInvalidResponse, "durable reservation returned an invalid reply and its outcome is unknown", ReservationInvalidResponse, true)
	}

	run.disposition = reply.DurableReservationBatchDisposition
	if reply.Consumption == DurableConsumed {
		auditReservation(access.Audit, operation, ReservationApproved, false)
	}
	switch reply.State {
	case BatchNoDispatch:
		if err := ctx.Err(); err != nil {
			auditReservation(access.Audit, operation, ReservationDenied, false)
			return 0, nil, err
		}
		return fail(HostOperationDenied, "durable reservation was not dispatched", ReservationDenied, false)
	case BatchCommitted, BatchRejected:
		auditReservation(access.Audit, operation, reply.Result.Outcome, false)
		return reply.Result.Receipt.ID, nil, nil
	default:
		return fail(HostUnavailable, unknown, ReservationAdapterError, true)
	}
}

func (reply DurableReservationBatchReply) valid(request ReservationBatchRequest) bool {
	switch reply.State {
	case BatchNoDispatch:
		return reply.Consumption == DurableUnconsumed && reply.Result == (ReservationBatchResult{})
	case BatchUnknown:
		return (reply.Consumption == DurableConsumptionUnknown || reply.Consumption == DurableConsumed) && reply.Result == (ReservationBatchResult{})
	case BatchCommitted:
		return reply.Consumption == DurableConsumed && reply.Result.Outcome == ReservationCommitted &&
			reply.Result.Receipt.ID > 0 && reply.Result.Receipt.Request == request
	case BatchRejected:
		if reply.Consumption != DurableConsumed || reply.Result.Receipt != (ReservationBatchReceipt{}) {
			return false
		}
		switch reply.Result.Outcome {
		case ReservationInsufficientStock, ReservationQuantityOverflow, ReservationReceiptExhausted:
			return true
		}
	}
	return false
}
