package vm

import (
	"errors"
	"math"
	"sync"
	"time"

	"gosplash.dev/splash/internal/hostops"
)

// HostAccess holds trusted bindings and grants for one invocation.
type HostAccess struct {
	SourceApproval     SourceApprovalAccess
	Inventory          InventoryAccess
	Reservation        InventoryReservationAccess
	ReservationBatch   InventoryReservationBatchAccess
	durableReservation *durableReservationInvocation
}

// InvocationIdentity is the principal and invocation authenticated by the host.
type InvocationIdentity struct {
	Principal  string
	Invocation string
}

// ReservationRequest contains the canonical typed operands of inventory.reserve@1.
type ReservationRequest struct {
	SKU      int64
	Quantity int64
}

// ReservationAuthorization is the exact request approved by the trusted host.
type ReservationAuthorization struct {
	Operation hostops.Contract
	Request   ReservationRequest
	ScopeSKU  int64
	Identity  InvocationIdentity
	ExpiresAt time.Time
}

// ReservationApproval holds one issuance. Copies share the same consumption state.
type ReservationApproval struct {
	state *reservationApprovalState
}

type reservationApprovalState struct {
	authorization ReservationAuthorization
	use           approvalUse
}

// NewReservationApproval issues approval using a snapshot of the host's decision.
func NewReservationApproval(authorization ReservationAuthorization) *ReservationApproval {
	return &ReservationApproval{state: &reservationApprovalState{authorization: authorization}}
}

type ReservationReceipt struct {
	ID      int64
	Request ReservationRequest
}

// InventoryReserve executes the stock check and mutation as one transaction.
// A commit returns its positive receipt and true. Insufficient stock returns a
// zero receipt and false. An error provides no usable commitment evidence.
type InventoryReserve func(ReservationRequest) (ReservationReceipt, bool, error)

// InventoryReservationAccess supplies trusted reservation context for one run.
// The clock, adapter and audit callback must support concurrent use if shared.
type InventoryReservationAccess struct {
	Identity   InvocationIdentity
	GrantedSKU int64
	Approval   *ReservationApproval
	Clock      func() time.Time
	Reserve    InventoryReserve
	Audit      func(ReservationAudit)
}

type ReservationOutcome string

const (
	ReservationDenied            ReservationOutcome = "denied"
	ReservationApproved          ReservationOutcome = "approved"
	ReservationCommitted         ReservationOutcome = "committed"
	ReservationInsufficientStock ReservationOutcome = "insufficient_stock"
	ReservationQuantityOverflow  ReservationOutcome = "quantity_overflow"
	ReservationReceiptExhausted  ReservationOutcome = "receipt_exhausted"
	ReservationBudgetExhausted   ReservationOutcome = "budget_exhausted"
	ReservationInvalidRequest    ReservationOutcome = "invalid_request"
	ReservationUnavailable       ReservationOutcome = "unavailable"
	ReservationInvalidResponse   ReservationOutcome = "invalid_response"
	ReservationAdapterError      ReservationOutcome = "adapter_error"
)

const ReservationCanceledBeforeDispatch ReservationOutcome = "canceled_before_dispatch"

// ReservationAudit reports a versioned operation and redacted outcome.
type ReservationAudit struct {
	Operation      hostops.Contract
	Outcome        ReservationOutcome
	OutcomeUnknown bool
}

func auditReservation(emit func(ReservationAudit), operation hostops.Contract, outcome ReservationOutcome, unknown bool) {
	if emit != nil {
		emit(ReservationAudit{Operation: operation, Outcome: outcome, OutcomeUnknown: unknown})
	}
}

func (access *HostAccess) auditReservationBudget(operation hostops.Contract) {
	switch operation {
	case hostops.InventoryReserve().Contract:
		auditReservation(access.Reservation.Audit, operation, ReservationBudgetExhausted, false)
	case hostops.InventoryReserveBatch().Contract:
		auditReservation(access.ReservationBatch.Audit, operation, ReservationBudgetExhausted, false)
	}
}

func (access InventoryReservationAccess) dispatch(operation hostops.Contract, request ReservationRequest) (int64, *Error) {
	fail := func(code ErrorCode, detail string, outcome ReservationOutcome, unknown bool) (int64, *Error) {
		auditReservation(access.Audit, operation, outcome, unknown)
		return 0, &Error{Code: code, Detail: detail, HostOutcomeUnknown: unknown}
	}
	if request.SKU <= 0 || request.Quantity <= 0 {
		return fail(HostInvalidRequest, "inventory.reserve requires positive SKU and quantity", ReservationInvalidRequest, false)
	}
	const denied = "inventory.reserve requires an active approval for the exact request and invocation"
	if access.GrantedSKU != request.SKU || access.Identity.Principal == "" || access.Identity.Invocation == "" ||
		access.Approval == nil || access.Approval.state == nil || access.Clock == nil {
		return fail(HostOperationDenied, denied, ReservationDenied, false)
	}
	state := access.Approval.state
	authorization := state.authorization
	if authorization.Operation != operation || authorization.Request != request ||
		authorization.ScopeSKU != access.GrantedSKU || authorization.Identity != access.Identity || authorization.ExpiresAt.IsZero() {
		return fail(HostOperationDenied, denied, ReservationDenied, false)
	}
	if access.Reserve == nil {
		return fail(HostUnavailable, "inventory.reserve adapter is unavailable", ReservationUnavailable, false)
	}
	if !state.use.consume(access.Clock, authorization.ExpiresAt) {
		return fail(HostOperationDenied, denied, ReservationDenied, false)
	}

	auditReservation(access.Audit, operation, ReservationApproved, false)
	receipt, committed, err := access.Reserve(request)
	if err != nil {
		return fail(HostUnavailable, "inventory.reserve adapter failed and the reservation outcome is unknown", ReservationAdapterError, true)
	}
	if committed {
		if receipt.ID <= 0 || receipt.Request != request {
			return fail(HostInvalidResponse, "inventory.reserve returned an invalid receipt and the reservation outcome is unknown", ReservationInvalidResponse, true)
		}
		auditReservation(access.Audit, operation, ReservationCommitted, false)
		return receipt.ID, nil
	}
	if receipt != (ReservationReceipt{}) {
		return fail(HostInvalidResponse, "inventory.reserve returned a receipt with a rejection and the reservation outcome is unknown", ReservationInvalidResponse, true)
	}
	auditReservation(access.Audit, operation, ReservationInsufficientStock, false)
	return 0, nil
}

// ReservationStock is a simulated, single-SKU transaction adapter.
type ReservationStock struct {
	mu          sync.Mutex
	sku         int64
	quantity    int64
	lastReceipt ReservationReceipt
}

func NewReservationStock(sku, quantity int64) (*ReservationStock, error) {
	if sku <= 0 || quantity < 0 {
		return nil, errors.New("reservation stock requires a positive SKU and nonnegative quantity")
	}
	return &ReservationStock{sku: sku, quantity: quantity}, nil
}

func (stock *ReservationStock) Reserve(request ReservationRequest) (ReservationReceipt, bool, error) {
	if request.SKU <= 0 || request.SKU != stock.sku || request.Quantity <= 0 {
		return ReservationReceipt{}, false, errors.New("invalid request for the reservation stock scope")
	}
	stock.mu.Lock()
	defer stock.mu.Unlock()
	if request.Quantity > stock.quantity {
		return ReservationReceipt{}, false, nil
	}
	if stock.lastReceipt.ID == math.MaxInt64 {
		return ReservationReceipt{}, false, errors.New("reservation receipt IDs exhausted")
	}
	stock.quantity -= request.Quantity
	stock.lastReceipt = ReservationReceipt{ID: stock.lastReceipt.ID + 1, Request: request}
	return stock.lastReceipt, true, nil
}

// Snapshot reports stock and the last committed receipt from the same transaction state.
func (stock *ReservationStock) Snapshot() (int64, ReservationReceipt) {
	stock.mu.Lock()
	defer stock.mu.Unlock()
	return stock.quantity, stock.lastReceipt
}
