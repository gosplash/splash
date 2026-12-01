package compiler_test

import (
	"bytes"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/hostops"
	"gosplash.dev/splash/internal/vm"
)

var batchLimits = vm.Limits{Instructions: 1000, Frames: 2}
var batchOperation = hostops.Contract{Name: "inventory.reserve_batch", Version: 1}

type batchFixture struct {
	stock  *vm.ReservationBatchStock
	calls  atomic.Int32
	mu     sync.Mutex
	events []vm.ReservationAudit
}

func newBatchFixture(t *testing.T, stock map[int64]int64, lines []vm.ReservationRequest) (*batchFixture, vm.InventoryReservationBatchAccess, vm.ReservationBatchAuthorization) {
	t.Helper()
	adapter, err := vm.NewReservationBatchStock(stock)
	if err != nil {
		t.Fatal(err)
	}
	fixture := &batchFixture{stock: adapter}
	scope, err := vm.NewReservationBatchScope([]int64{23, 17})
	if err != nil {
		t.Fatal(err)
	}
	auth := vm.ReservationBatchAuthorization{
		Operation: batchOperation, Request: batchRequest(t, lines...), Scope: scope,
		Identity:  vm.InvocationIdentity{Principal: "warehouse-approver", Invocation: "order-invocation-1"},
		ExpiresAt: time.Unix(11, 0),
	}
	access := vm.InventoryReservationBatchAccess{
		Identity: auth.Identity, Scope: scope, Approval: vm.NewReservationBatchApproval(auth),
		Clock: func() time.Time { return time.Unix(10, 0) },
		Reserve: func(request vm.ReservationBatchRequest) (vm.ReservationBatchResult, error) {
			fixture.calls.Add(1)
			return adapter.Reserve(request)
		},
		Audit: func(event vm.ReservationAudit) {
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			fixture.events = append(fixture.events, event)
		},
	}
	return fixture, access, auth
}

func batchRequest(t *testing.T, lines ...vm.ReservationRequest) vm.ReservationBatchRequest {
	t.Helper()
	request, err := vm.NewReservationBatchRequest(lines)
	if err != nil {
		t.Fatal(err)
	}
	return request
}

func standardBatchLines() []vm.ReservationRequest {
	return []vm.ReservationRequest{{SKU: 17, Quantity: 3}, {SKU: 23, Quantity: 4}}
}

func requireBatchState(t *testing.T, fixture *batchFixture, stock map[int64]int64, receipt vm.ReservationBatchReceipt, dispatches int32) {
	t.Helper()
	actualStock, actualReceipt := fixture.stock.Snapshot()
	if !maps.Equal(actualStock, stock) || actualReceipt != receipt || fixture.calls.Load() != dispatches {
		t.Fatalf("stock=%v receipt=%+v dispatches=%d; want stock=%v receipt=%+v dispatches=%d",
			actualStock, actualReceipt, fixture.calls.Load(), stock, receipt, dispatches)
	}
}

func batchAudit(outcome vm.ReservationOutcome) vm.ReservationAudit {
	return vm.ReservationAudit{Operation: batchOperation, Outcome: outcome}
}

func TestInventoryBatchCommitsAllLinesInOneDispatch(t *testing.T) {
	verified := verifiedReservation(t, reservationBatchSource)
	lines := standardBatchLines()
	fixture, access, auth := newBatchFixture(t, map[int64]int64{17: 10, 23: 9, 47: 7}, lines)
	lines[0].Quantity = 10
	view := auth.Request.Lines()
	view[1].SKU = 17

	var output bytes.Buffer
	if err := verified.RunVMWithHost(&output, batchLimits, vm.HostAccess{ReservationBatch: access}); err != nil || output.String() != "1\n" {
		t.Fatalf("approved batch output=%q error=%v", output.String(), err)
	}
	requireBatchState(t, fixture, map[int64]int64{17: 7, 23: 5, 47: 7}, vm.ReservationBatchReceipt{ID: 1, Request: auth.Request}, 1)
	requireReservationAudit(t, fixture.events, batchAudit(vm.ReservationApproved), batchAudit(vm.ReservationCommitted))
}

func TestInventoryBatchBusinessRejectionPreservesPriorTransaction(t *testing.T) {
	for _, test := range []struct {
		name, operands string
		lines          []vm.ReservationRequest
		rejection      vm.ReservationOutcome
	}{
		{"last line shortage", "[17, 23], [3, 9]", []vm.ReservationRequest{{SKU: 17, Quantity: 3}, {SKU: 23, Quantity: 9}}, vm.ReservationInsufficientStock},
		{"aggregate shortage", "[17, 17], [6, 6]", []vm.ReservationRequest{{SKU: 17, Quantity: 6}, {SKU: 17, Quantity: 6}}, vm.ReservationInsufficientStock},
		{"aggregate overflow", "[23, 17, 17], [2, 9223372036854775807, 1]", []vm.ReservationRequest{{SKU: 23, Quantity: 2}, {SKU: 17, Quantity: math.MaxInt64}, {SKU: 17, Quantity: 1}}, vm.ReservationQuantityOverflow},
		{"receipt exhaustion", "[17, 23], [3, 4]", standardBatchLines(), vm.ReservationReceiptExhausted},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := strings.Replace(reservationBatchSource, "[17, 23], [3, 4]", test.operands, 1)
			verified := verifiedReservation(t, source)
			fixture, access, _ := newBatchFixture(t, map[int64]int64{17: 10, 23: 9}, test.lines)
			initial := batchRequest(t, vm.ReservationRequest{SKU: 23, Quantity: 1})
			prior, err := fixture.stock.Reserve(initial)
			if err != nil || prior.Outcome != vm.ReservationCommitted || prior.Receipt.ID != 1 || prior.Receipt.Request != initial {
				t.Fatalf("prior commit = %+v, %v", prior, err)
			}
			if test.rejection == vm.ReservationReceiptExhausted {
				access.Reserve = func(vm.ReservationBatchRequest) (vm.ReservationBatchResult, error) {
					fixture.calls.Add(1)
					return vm.ReservationBatchResult{Outcome: vm.ReservationReceiptExhausted}, nil
				}
			}
			var output bytes.Buffer
			host := vm.HostAccess{ReservationBatch: access}
			if err := verified.RunVMWithHost(&output, batchLimits, host); err != nil || output.String() != "-1\n" {
				t.Fatalf("rejected batch output=%q error=%v", output.String(), err)
			}
			requireReservationError(t, verified.RunVMWithHost(io.Discard, batchLimits, host), vm.HostOperationDenied, false)
			requireBatchState(t, fixture, map[int64]int64{17: 10, 23: 8}, prior.Receipt, 1)
			requireReservationAudit(t, fixture.events, batchAudit(vm.ReservationApproved), batchAudit(test.rejection), batchAudit(vm.ReservationDenied))
		})
	}
}

func TestInventoryBatchDenialChecksEveryLineAndExactApproval(t *testing.T) {
	verified := verifiedReservation(t, reservationBatchSource)
	changedOrder := verifiedReservation(t, strings.Replace(reservationBatchSource, "[17, 23], [3, 4]", "[23, 17], [4, 3]", 1))
	changedQuantity := verifiedReservation(t, strings.Replace(reservationBatchSource, "[17, 23], [3, 4]", "[17, 23], [3, 5]", 1))
	wrongScope, err := vm.NewReservationBatchScope([]int64{17})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"uncovered second SKU", "different approval scope", "changed order", "changed quantity",
		"missing approval", "zero approval", "missing clock", "zero clock", "expired approval", "zero expiry",
		"different version", "different principal", "missing principal", "different invocation", "missing invocation"} {
		t.Run(name, func(t *testing.T) {
			stock := map[int64]int64{17: 10, 23: 9}
			fixture, access, auth := newBatchFixture(t, stock, standardBatchLines())
			deniedProgram, deniedAccess := verified, access
			switch name {
			case "uncovered second SKU":
				deniedAccess.Scope, auth.Scope = wrongScope, wrongScope
				deniedAccess.Approval = vm.NewReservationBatchApproval(auth)
			case "different approval scope":
				auth.Scope = wrongScope
				deniedAccess.Approval = vm.NewReservationBatchApproval(auth)
			case "changed order":
				deniedProgram = changedOrder
			case "changed quantity":
				deniedProgram = changedQuantity
			case "missing approval":
				deniedAccess.Approval = nil
			case "zero approval":
				deniedAccess.Approval = &vm.ReservationBatchApproval{}
			case "missing clock":
				deniedAccess.Clock = nil
			case "zero clock":
				deniedAccess.Clock = func() time.Time { return time.Time{} }
			case "expired approval":
				deniedAccess.Clock = func() time.Time { return auth.ExpiresAt }
			case "zero expiry":
				auth.ExpiresAt = time.Time{}
				deniedAccess.Approval = vm.NewReservationBatchApproval(auth)
			case "different version":
				auth.Operation.Version++
				deniedAccess.Approval = vm.NewReservationBatchApproval(auth)
			case "different principal":
				deniedAccess.Identity.Principal += "-other"
			case "missing principal":
				auth.Identity.Principal = ""
				deniedAccess.Identity, deniedAccess.Approval = auth.Identity, vm.NewReservationBatchApproval(auth)
			case "different invocation":
				deniedAccess.Identity.Invocation += "-other"
			case "missing invocation":
				auth.Identity.Invocation = ""
				deniedAccess.Identity, deniedAccess.Approval = auth.Identity, vm.NewReservationBatchApproval(auth)
			}
			fault := requireReservationError(t, deniedProgram.RunVMWithHost(io.Discard, batchLimits, vm.HostAccess{ReservationBatch: deniedAccess}), vm.HostOperationDenied, false)
			if strings.Contains(fault.Detail, access.Identity.Principal) || strings.Contains(fault.Detail, access.Identity.Invocation) {
				t.Fatalf("denial exposed invocation identity: %v", fault)
			}
			requireBatchState(t, fixture, stock, vm.ReservationBatchReceipt{}, 0)
			requireReservationAudit(t, fixture.events, batchAudit(vm.ReservationDenied))
			if err := verified.RunVMWithHost(io.Discard, batchLimits, vm.HostAccess{ReservationBatch: access}); err != nil {
				t.Fatalf("preflight denial affected valid approval: %v", err)
			}
		})
	}
}

func TestInventoryBatchMissingAdapterLeavesApprovalUsable(t *testing.T) {
	program := verifiedReservation(t, reservationBatchSource)
	opening := map[int64]int64{17: 10, 23: 9}
	fixture, access, auth := newBatchFixture(t, opening, standardBatchLines())
	missing := access
	missing.Reserve = nil
	err := program.RunVMWithHost(io.Discard, batchLimits, vm.HostAccess{ReservationBatch: missing})
	requireReservationError(t, err, vm.HostUnavailable, false)
	requireBatchState(t, fixture, opening, vm.ReservationBatchReceipt{}, 0)
	requireReservationAudit(t, fixture.events, batchAudit(vm.ReservationUnavailable))
	if err := program.RunVMWithHost(io.Discard, batchLimits, vm.HostAccess{ReservationBatch: access}); err != nil {
		t.Fatalf("missing adapter consumed approval: %v", err)
	}
	requireBatchState(t, fixture, map[int64]int64{17: 7, 23: 5}, vm.ReservationBatchReceipt{ID: 1, Request: auth.Request}, 1)
}

func TestInventoryBatchDispatchChecksLineBounds(t *testing.T) {
	line := vm.ReservationRequest{SKU: 17, Quantity: 1}
	for _, test := range []struct {
		name, operands string
	}{
		{"empty", "[], []"},
		{"unequal lengths", "[17, 23], [1]"},
		{"zero SKU", "[17, 0], [1, 1]"},
		{"negative quantity", "[17, 23], [1, -1]"},
		{"over limit", "[" + strings.Repeat("17, ", 32) + "17], [" + strings.Repeat("1, ", 32) + "1]"},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := strings.Replace(reservationBatchSource, "[17, 23], [3, 4]", test.operands, 1)
			verified := verifiedReservation(t, source)
			stock := map[int64]int64{17: 64, 23: 16}
			fixture, access, _ := newBatchFixture(t, stock, []vm.ReservationRequest{line})
			requireReservationError(t, verified.RunVMWithHost(io.Discard, batchLimits, vm.HostAccess{ReservationBatch: access}), vm.HostInvalidRequest, false)
			requireBatchState(t, fixture, stock, vm.ReservationBatchReceipt{}, 0)
			requireReservationAudit(t, fixture.events, batchAudit(vm.ReservationInvalidRequest))
		})
	}
	t.Run("at limit", func(t *testing.T) {
		operands := "[" + strings.Repeat("17, ", 31) + "17], [" + strings.Repeat("1, ", 31) + "1]"
		verified := verifiedReservation(t, strings.Replace(reservationBatchSource, "[17, 23], [3, 4]", operands, 1))
		fixture, access, auth := newBatchFixture(t, map[int64]int64{17: 64}, slices.Repeat([]vm.ReservationRequest{line}, 32))
		if err := verified.RunVMWithHost(io.Discard, batchLimits, vm.HostAccess{ReservationBatch: access}); err != nil {
			t.Fatalf("32-line batch failed: %v", err)
		}
		requireBatchState(t, fixture, map[int64]int64{17: 32}, vm.ReservationBatchReceipt{ID: 1, Request: auth.Request}, 1)
	})
}

func TestInventoryBatchBudgetsLeaveApprovalAvailable(t *testing.T) {
	verified := verifiedReservation(t, reservationBatchSource)
	program, err := verified.LowerVM()
	if err != nil {
		t.Fatal(err)
	}
	code, err := bytecode.Lower(program)
	if err != nil {
		t.Fatal(err)
	}
	instructions := code.Functions[code.Entry].Code
	pc := slices.IndexFunc(instructions, func(op bytecode.Instruction) bool { return op.Op == bytecode.HostCall })
	if pc <= 0 {
		t.Fatal("fixture must prepare operands before the host call")
	}
	stock := map[int64]int64{17: 10, 23: 9}
	fixture, access, auth := newBatchFixture(t, stock, standardBatchLines())
	host := vm.HostAccess{ReservationBatch: access}
	budget := vm.Limits{Instructions: uint64(pc), Frames: 1, HostCalls: new(uint64)}
	fault := requireReservationError(t, verified.RunVMWithHost(io.Discard, budget, host), vm.InstructionLimit, false)
	if fault.InstructionCount != budget.Instructions {
		t.Fatalf("dispatched %d VM instructions, want %d", fault.InstructionCount, budget.Instructions)
	}
	requireBatchState(t, fixture, stock, vm.ReservationBatchReceipt{}, 0)
	requireReservationAudit(t, fixture.events, batchAudit(vm.ReservationBudgetExhausted))

	budget = batchLimits
	budget.HostCalls = new(uint64)
	fault = requireReservationError(t, verified.RunVMWithHost(io.Discard, budget, host), vm.HostCallLimit, false)
	if fault.InstructionCount != uint64(pc+1) || fault.Source != instructions[pc].Source {
		t.Fatalf("host-call budget stopped at %+v, want the host opcode at %v", fault, instructions[pc].Source)
	}
	requireBatchState(t, fixture, stock, vm.ReservationBatchReceipt{}, 0)
	requireReservationAudit(t, fixture.events, batchAudit(vm.ReservationBudgetExhausted), batchAudit(vm.ReservationBudgetExhausted))
	*budget.HostCalls = 1
	if err := verified.RunVMWithHost(io.Discard, budget, host); err != nil {
		t.Fatalf("budget failure consumed approval: %v", err)
	}
	requireBatchState(t, fixture, map[int64]int64{17: 7, 23: 5}, vm.ReservationBatchReceipt{ID: 1, Request: auth.Request}, 1)
}

func TestInventoryBatchUnknownOutcomeAfterInvalidAdapterResult(t *testing.T) {
	verified := verifiedReservation(t, reservationBatchSource)
	for _, name := range []string{"wrong request", "nonpositive receipt", "receipt with rejection", "unknown status", "adapter error"} {
		t.Run(name, func(t *testing.T) {
			fixture, access, auth := newBatchFixture(t, map[int64]int64{17: 10, 23: 9}, standardBatchLines())
			realReserve := access.Reserve
			wrongRequest := batchRequest(t, vm.ReservationRequest{SKU: 23, Quantity: 4}, vm.ReservationRequest{SKU: 17, Quantity: 3})
			access.Reserve = func(request vm.ReservationBatchRequest) (vm.ReservationBatchResult, error) {
				result, err := realReserve(request)
				if err != nil {
					return result, err
				}
				switch name {
				case "wrong request":
					result.Receipt.Request = wrongRequest
				case "nonpositive receipt":
					result.Receipt.ID = 0
				case "receipt with rejection":
					result.Outcome = vm.ReservationInsufficientStock
				case "unknown status":
					result.Outcome = vm.ReservationDenied
				case "adapter error":
					return result, fmt.Errorf("unclassified adapter failure")
				}
				return result, nil
			}
			host := vm.HostAccess{ReservationBatch: access}
			code, outcome := vm.HostInvalidResponse, vm.ReservationInvalidResponse
			if name == "adapter error" {
				code, outcome = vm.HostUnavailable, vm.ReservationAdapterError
			}
			requireReservationError(t, verified.RunVMWithHost(io.Discard, batchLimits, host), code, true)
			requireBatchState(t, fixture, map[int64]int64{17: 7, 23: 5}, vm.ReservationBatchReceipt{ID: 1, Request: auth.Request}, 1)
			unknown := batchAudit(outcome)
			unknown.OutcomeUnknown = true
			requireReservationAudit(t, fixture.events, batchAudit(vm.ReservationApproved), unknown)
			requireReservationError(t, verified.RunVMWithHost(io.Discard, batchLimits, host), vm.HostOperationDenied, false)
			requireBatchState(t, fixture, map[int64]int64{17: 7, 23: 5}, vm.ReservationBatchReceipt{ID: 1, Request: auth.Request}, 1)
		})
	}
}

func TestInventoryBatchConcurrentIndependentApprovalsConserveStock(t *testing.T) {
	verified := verifiedReservation(t, reservationBatchSource)
	fixture, first, auth := newBatchFixture(t, map[int64]int64{17: 20, 23: 7}, standardBatchLines())
	second := first
	auth.Identity.Invocation = "order-invocation-2"
	second.Identity, second.Approval = auth.Identity, vm.NewReservationBatchApproval(auth)
	var wg sync.WaitGroup
	start := make(chan struct{})
	results := make(chan string, 2)
	for _, access := range []vm.InventoryReservationBatchAccess{first, second} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			var output bytes.Buffer
			err := verified.RunVMWithHost(&output, batchLimits, vm.HostAccess{ReservationBatch: access})
			if err != nil {
				t.Error(err)
			}
			results <- output.String()
		}()
	}
	close(start)
	wg.Wait()
	if a, b := <-results, <-results; !(a == "1\n" && b == "-1\n" || a == "-1\n" && b == "1\n") {
		t.Fatalf("competing batches produced %q and %q", a, b)
	}
	requireBatchState(t, fixture, map[int64]int64{17: 17, 23: 3}, vm.ReservationBatchReceipt{ID: 1, Request: auth.Request}, 2)
	counts := make(map[vm.ReservationAudit]int)
	for _, event := range fixture.events {
		counts[event]++
	}
	if !maps.Equal(counts, map[vm.ReservationAudit]int{batchAudit(vm.ReservationApproved): 2, batchAudit(vm.ReservationCommitted): 1, batchAudit(vm.ReservationInsufficientStock): 1}) {
		t.Fatalf("audit counts = %v", counts)
	}
}

func TestInventoryBatchConcurrentCopiedApprovalAdmitsOnlyOneDispatch(t *testing.T) {
	verified := verifiedReservation(t, reservationBatchSource)
	fixture, access, auth := newBatchFixture(t, map[int64]int64{17: 20, 23: 20}, standardBatchLines())
	const attempts = 12
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make(chan error, attempts)
	for range attempts {
		copiedAccess := access
		copiedApproval := *access.Approval
		copiedAccess.Approval = &copiedApproval
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- verified.RunVMWithHost(io.Discard, batchLimits, vm.HostAccess{ReservationBatch: copiedAccess})
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	var successes int
	for err := range errs {
		if err == nil {
			successes++
		} else {
			requireReservationError(t, err, vm.HostOperationDenied, false)
		}
	}
	if successes != 1 {
		t.Fatalf("admitted %d of %d attempted dispatches", successes, attempts)
	}
	requireBatchState(t, fixture, map[int64]int64{17: 17, 23: 16}, vm.ReservationBatchReceipt{ID: 1, Request: auth.Request}, 1)
	counts := make(map[vm.ReservationAudit]int)
	for _, event := range fixture.events {
		counts[event]++
	}
	if !maps.Equal(counts, map[vm.ReservationAudit]int{batchAudit(vm.ReservationApproved): 1, batchAudit(vm.ReservationCommitted): 1, batchAudit(vm.ReservationDenied): attempts - 1}) {
		t.Fatalf("audit counts = %v", counts)
	}
}
