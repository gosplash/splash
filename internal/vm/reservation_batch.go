package vm

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"maps"
	"math"
	"slices"
	"sync"
	"time"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/hostops"
	"gosplash.dev/splash/internal/ir"
)

const MaxReservationBatchLines = 32

// ReservationBatchRequest is the exact ordered request of inventory.reserve_batch@1.
type ReservationBatchRequest struct {
	lines [MaxReservationBatchLines]ReservationRequest
	count int
}

func NewReservationBatchRequest(lines []ReservationRequest) (ReservationBatchRequest, error) {
	if len(lines) == 0 || len(lines) > MaxReservationBatchLines {
		return ReservationBatchRequest{}, errors.New("reservation batch requires 1 to 32 lines")
	}
	for _, line := range lines {
		if line.SKU <= 0 || line.Quantity <= 0 {
			return ReservationBatchRequest{}, errors.New("reservation batch requires positive SKUs and quantities")
		}
	}
	request := ReservationBatchRequest{count: len(lines)}
	copy(request.lines[:], lines)
	return request, nil
}

// Lines returns a detached copy in the approved order, including repetitions.
func (request ReservationBatchRequest) Lines() []ReservationRequest {
	return slices.Clone(request.lines[:request.count])
}

// ReservationBatchScope holds a detached, canonical set of granted SKUs.
type ReservationBatchScope struct {
	skus []int64
}

// SKUs returns a detached copy of the canonical grant scope.
func (scope ReservationBatchScope) SKUs() []int64 {
	return slices.Clone(scope.skus)
}

func NewReservationBatchScope(skus []int64) (ReservationBatchScope, error) {
	if len(skus) == 0 {
		return ReservationBatchScope{}, errors.New("reservation batch scope requires at least one SKU")
	}
	canonical := slices.Clone(skus)
	slices.Sort(canonical)
	for i, sku := range canonical {
		if sku <= 0 || i > 0 && canonical[i-1] == sku {
			return ReservationBatchScope{}, errors.New("reservation batch scope requires positive, unique SKUs")
		}
	}
	return ReservationBatchScope{skus: canonical}, nil
}

type ReservationBatchAuthorization struct {
	Operation hostops.Contract
	Request   ReservationBatchRequest
	Scope     ReservationBatchScope
	Identity  InvocationIdentity
	ExpiresAt time.Time
}

// ReservationBatchApproval is one issuance. Copies share its consumption state.
type ReservationBatchApproval struct {
	state *reservationBatchApprovalState
}

type reservationBatchApprovalState struct {
	authorization ReservationBatchAuthorization
	target        *reservationBatchTarget
	use           approvalUse
}

type reservationBatchTarget struct {
	receiptDigest  [sha256.Size]byte
	role           string
	artifactDigest [sha256.Size]byte
}

func NewReservationBatchApproval(authorization ReservationBatchAuthorization) *ReservationBatchApproval {
	return &ReservationBatchApproval{state: &reservationBatchApprovalState{authorization: authorization}}
}

// NewPromotedReservationBatchRuntime prepares a promoted reservation batch main.
// The trusted caller supplies identities measured by protected admission.
func NewPromotedReservationBatchRuntime(program bytecode.Program, output io.Writer, limits Limits,
	receiptDigest [sha256.Size]byte, role string, artifactDigest [sha256.Size]byte) (*Runtime, error) {
	if role != "commit" && role != "shortage" {
		return nil, &Error{Code: InvalidInvocation, Detail: "invalid promoted reservation batch role"}
	}
	if program.Entry < 0 || len(program.ToolExports) != 0 || program.SourceApprovalCapture != "" ||
		len(program.SourceApprovalGates) != 0 || len(program.HostImports) != 1 ||
		program.HostImports[0] != ir.HostImportFor(hostops.InventoryReserveBatch()) {
		return nil, &Error{Code: InvalidBytecode, Detail: "promoted reservation batch requires a batch main"}
	}
	runtime, err := New(program, output, limits)
	if err != nil {
		return nil, err
	}
	runtime.batchTarget = &reservationBatchTarget{receiptDigest: receiptDigest, role: role, artifactDigest: artifactDigest}
	return runtime, nil
}

// NewReservationBatchApproval issues an independently authorized request for
// this runtime's admitted target. Copies share consumption within this process.
func (runtime *Runtime) NewReservationBatchApproval(authorization ReservationBatchAuthorization) *ReservationBatchApproval {
	return &ReservationBatchApproval{state: &reservationBatchApprovalState{
		authorization: authorization, target: runtime.batchTarget,
	}}
}

type ReservationBatchReceipt struct {
	ID      int64
	Request ReservationBatchRequest
}

// ReservationBatchResult reports a commit or a known business rejection.
// Only a commit carries a receipt. Adapter errors leave the outcome unknown.
type ReservationBatchResult struct {
	Outcome ReservationOutcome
	Receipt ReservationBatchReceipt
}

// InventoryReservationBatchAccess supplies a grant, approval and adapter for
// one invocation. Shared clocks, adapters and audit callbacks support concurrent use.
type InventoryReservationBatchAccess struct {
	Identity InvocationIdentity
	Scope    ReservationBatchScope
	Approval *ReservationBatchApproval
	Clock    func() time.Time
	Reserve  func(ReservationBatchRequest) (ReservationBatchResult, error)
	Audit    func(ReservationAudit)
}

// InventoryReservationBatchAccessContext is the trusted batch binding for one
// cooperative invocation. Once called, Reserve should report its terminal
// outcome even if the context is canceled. A result accompanied by an error
// cannot establish an outcome.
type InventoryReservationBatchAccessContext struct {
	Identity InvocationIdentity
	Scope    ReservationBatchScope
	Approval *ReservationBatchApproval
	Clock    func() time.Time
	Reserve  func(context.Context, ReservationBatchRequest) (ReservationBatchResult, error)
	Audit    func(ReservationAudit)
}

type ReservationBatchDispositionState uint8

const (
	BatchNoDispatch ReservationBatchDispositionState = iota
	BatchCommitted
	BatchRejected
	BatchUnknown
)

// ReservationBatchDisposition is the host outcome, independent of VM success.
// ApprovalConsumed reports consumption by this invocation. Result is populated
// only for a validated commit or known business rejection.
type ReservationBatchDisposition struct {
	State            ReservationBatchDispositionState
	ApprovalConsumed bool
	Result           ReservationBatchResult
}

// RunMainWithReservationBatchContext grants only one approved batch write.
// The disposition survives subsequent cancellation and other VM failures.
func (runtime *Runtime) RunMainWithReservationBatchContext(ctx context.Context, batch InventoryReservationBatchAccessContext) (ReservationBatchDisposition, error) {
	var disposition ReservationBatchDisposition
	if ctx == nil {
		return disposition, &Error{Code: InvalidInvocation, Detail: "nil invocation context"}
	}
	if err := ctx.Err(); err != nil {
		return disposition, err
	}
	access := InventoryReservationBatchAccess{
		Identity: batch.Identity, Scope: batch.Scope, Approval: batch.Approval,
		Clock: batch.Clock, Audit: batch.Audit,
	}
	if batch.Reserve != nil {
		reserve := batch.Reserve
		access.Reserve = func(request ReservationBatchRequest) (ReservationBatchResult, error) {
			return reserve(ctx, request)
		}
	}
	err := runtime.runMain(ctx, HostAccess{ReservationBatch: access}, &disposition)
	if err == nil {
		err = ctx.Err()
	} else if disposition.State == BatchUnknown {
		if cancelErr := ctx.Err(); cancelErr != nil {
			err = errors.Join(err, cancelErr)
		}
	}
	return disposition, err
}

func (runtime *Runtime) reservationBatchRequest(skus, quantities Value) (ReservationBatchRequest, bool) {
	kind := ir.ListKind(ir.Int)
	validList := func(value Value) bool {
		return value.Kind == kind && value.optionalKind == 0 && value.aggregate != nil &&
			value.aggregate.owner == runtime && value.aggregate.kind == kind
	}
	if !validList(skus) || !validList(quantities) {
		return ReservationBatchRequest{}, false
	}
	skuValues, quantityValues := skus.aggregate.values, quantities.aggregate.values
	count := len(skuValues)
	if count == 0 || count > MaxReservationBatchLines || len(quantityValues) != count {
		return ReservationBatchRequest{}, false
	}
	request := ReservationBatchRequest{count: count}
	for i, sku := range skuValues {
		quantity := quantityValues[i]
		if sku.Kind != ir.Int || sku.optionalKind != 0 || sku.aggregate != nil || sku.Int <= 0 ||
			quantity.Kind != ir.Int || quantity.optionalKind != 0 || quantity.aggregate != nil || quantity.Int <= 0 {
			return ReservationBatchRequest{}, false
		}
		request.lines[i] = ReservationRequest{SKU: sku.Int, Quantity: quantity.Int}
	}
	return request, true
}

func (access InventoryReservationBatchAccess) dispatch(ctx context.Context, operation hostops.Contract, request ReservationBatchRequest,
	target *reservationBatchTarget, disposition *ReservationBatchDisposition) (int64, *Error, error) {
	fail := func(code ErrorCode, detail string, outcome ReservationOutcome, unknown bool) (int64, *Error, error) {
		if unknown && disposition != nil {
			disposition.State = BatchUnknown
		}
		auditReservation(access.Audit, operation, outcome, unknown)
		return 0, &Error{Code: code, Detail: detail, HostOutcomeUnknown: unknown}, nil
	}
	const denied = "inventory.reserve_batch requires an active approval for the exact request, scope and invocation"
	if access.Identity.Principal == "" || access.Identity.Invocation == "" ||
		access.Approval == nil || access.Approval.state == nil || access.Clock == nil {
		return fail(HostOperationDenied, denied, ReservationDenied, false)
	}
	state := access.Approval.state
	if approved := state.target; approved != target && (approved == nil || target == nil || *approved != *target) {
		return fail(HostOperationDenied, "inventory.reserve_batch approval does not match the artifact target", ReservationDenied, false)
	}
	authorization := state.authorization
	if authorization.Operation != operation || authorization.Request != request ||
		authorization.Identity != access.Identity || authorization.ExpiresAt.IsZero() ||
		!slices.Equal(authorization.Scope.skus, access.Scope.skus) {
		return fail(HostOperationDenied, denied, ReservationDenied, false)
	}
	for _, line := range request.lines[:request.count] {
		if _, granted := slices.BinarySearch(access.Scope.skus, line.SKU); !granted {
			return fail(HostOperationDenied, denied, ReservationDenied, false)
		}
	}
	if access.Reserve == nil {
		return fail(HostUnavailable, "inventory.reserve_batch adapter is unavailable", ReservationUnavailable, false)
	}
	consumed, err := state.use.consumeContext(ctx, access.Clock, authorization.ExpiresAt)
	if err != nil {
		auditReservation(access.Audit, operation, ReservationCanceledBeforeDispatch, false)
		return 0, nil, err
	}
	if !consumed {
		return fail(HostOperationDenied, denied, ReservationDenied, false)
	}

	if disposition != nil {
		disposition.ApprovalConsumed = true
	}
	auditReservation(access.Audit, operation, ReservationApproved, false)
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			auditReservation(access.Audit, operation, ReservationCanceledBeforeDispatch, false)
			return 0, nil, err
		}
	}
	result, err := access.Reserve(request)
	if err != nil {
		return fail(HostUnavailable, "inventory.reserve_batch adapter failed and the reservation outcome is unknown", ReservationAdapterError, true)
	}
	switch result.Outcome {
	case ReservationCommitted:
		if result.Receipt.ID > 0 && result.Receipt.Request == request {
			if disposition != nil {
				disposition.State, disposition.Result = BatchCommitted, result
			}
			auditReservation(access.Audit, operation, result.Outcome, false)
			return result.Receipt.ID, nil, nil
		}
	case ReservationInsufficientStock, ReservationQuantityOverflow, ReservationReceiptExhausted:
		if result.Receipt == (ReservationBatchReceipt{}) {
			if disposition != nil {
				disposition.State, disposition.Result = BatchRejected, result
			}
			auditReservation(access.Audit, operation, result.Outcome, false)
			return 0, nil, nil
		}
	}
	return fail(HostInvalidResponse, "inventory.reserve_batch returned an invalid result and the reservation outcome is unknown", ReservationInvalidResponse, true)
}

// ReservationBatchStock is a simulated atomic transaction adapter.
type ReservationBatchStock struct {
	mu          sync.Mutex
	quantities  map[int64]int64
	lastReceipt ReservationBatchReceipt
}

func NewReservationBatchStock(quantities map[int64]int64) (*ReservationBatchStock, error) {
	for sku, quantity := range quantities {
		if sku <= 0 || quantity < 0 {
			return nil, errors.New("reservation batch stock requires positive SKUs and nonnegative quantities")
		}
	}
	return &ReservationBatchStock{quantities: maps.Clone(quantities)}, nil
}

func (stock *ReservationBatchStock) Reserve(request ReservationBatchRequest) (ReservationBatchResult, error) {
	if request.count == 0 {
		return ReservationBatchResult{}, errors.New("reservation batch request is empty")
	}
	stock.mu.Lock()
	defer stock.mu.Unlock()
	totals := make(map[int64]int64, request.count)
	for _, line := range request.lines[:request.count] {
		total := totals[line.SKU]
		if line.Quantity > math.MaxInt64-total {
			return ReservationBatchResult{Outcome: ReservationQuantityOverflow}, nil
		}
		totals[line.SKU] = total + line.Quantity
	}
	for sku, quantity := range totals {
		if quantity > stock.quantities[sku] {
			return ReservationBatchResult{Outcome: ReservationInsufficientStock}, nil
		}
	}
	if stock.lastReceipt.ID == math.MaxInt64 {
		return ReservationBatchResult{Outcome: ReservationReceiptExhausted}, nil
	}
	for sku, quantity := range totals {
		stock.quantities[sku] -= quantity
	}
	stock.lastReceipt = ReservationBatchReceipt{ID: stock.lastReceipt.ID + 1, Request: request}
	return ReservationBatchResult{Outcome: ReservationCommitted, Receipt: stock.lastReceipt}, nil
}

// Snapshot returns detached stock and the last receipt from one transaction state.
func (stock *ReservationBatchStock) Snapshot() (map[int64]int64, ReservationBatchReceipt) {
	stock.mu.Lock()
	defer stock.mu.Unlock()
	return maps.Clone(stock.quantities), stock.lastReceipt
}
