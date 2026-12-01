package compiler_test

import (
	"bytes"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/compiler"
	"gosplash.dev/splash/internal/hostops"
	"gosplash.dev/splash/internal/vm"
)

var reservationLimits = vm.Limits{Instructions: 100, Frames: 2}

type reservationFixture struct {
	stock  *vm.ReservationStock
	calls  atomic.Int32
	mu     sync.Mutex
	events []vm.ReservationAudit
}

func newReservationFixture(t *testing.T, quantity int64) (*reservationFixture, vm.InventoryReservationAccess, vm.ReservationAuthorization) {
	t.Helper()
	stock, err := vm.NewReservationStock(17, quantity)
	if err != nil {
		t.Fatal(err)
	}
	fixture := &reservationFixture{stock: stock}
	now := time.Unix(10, 0)
	authorization := vm.ReservationAuthorization{
		Operation: hostops.Contract{Name: "inventory.reserve", Version: 1},
		Request:   vm.ReservationRequest{SKU: 17, Quantity: 3},
		ScopeSKU:  17,
		Identity:  vm.InvocationIdentity{Principal: "authenticated-person", Invocation: "invocation-42"},
		ExpiresAt: now.Add(time.Second),
	}
	return fixture, vm.InventoryReservationAccess{
		Identity:   authorization.Identity,
		GrantedSKU: 17,
		Approval:   vm.NewReservationApproval(authorization),
		Clock:      func() time.Time { return now },
		Reserve: func(request vm.ReservationRequest) (vm.ReservationReceipt, bool, error) {
			fixture.calls.Add(1)
			return stock.Reserve(request)
		},
		Audit: func(event vm.ReservationAudit) {
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			fixture.events = append(fixture.events, event)
		},
	}, authorization
}

func verifiedReservation(t *testing.T, source string) *compiler.VerifiedProgram {
	t.Helper()
	return verify(t, analyze(t, writeSource(t, t.TempDir(), "main.splash", source)))
}

func requireReservationState(t *testing.T, fixture *reservationFixture, stock int64, receipt vm.ReservationReceipt, dispatches int32) {
	t.Helper()
	actualStock, actualReceipt := fixture.stock.Snapshot()
	if actualStock != stock || actualReceipt != receipt || fixture.calls.Load() != dispatches {
		t.Fatalf("stock=%d receipt=%+v dispatches=%d; want stock=%d receipt=%+v dispatches=%d",
			actualStock, actualReceipt, fixture.calls.Load(), stock, receipt, dispatches)
	}
}

func requireReservationAudit(t *testing.T, actual []vm.ReservationAudit, want ...vm.ReservationAudit) {
	t.Helper()
	if !slices.Equal(actual, want) {
		t.Fatalf("audit events = %+v, want %+v", actual, want)
	}
}

func requireReservationError(t *testing.T, err error, code vm.ErrorCode, unknown bool) *vm.Error {
	t.Helper()
	var fault *vm.Error
	if !errors.As(err, &fault) || fault.Code != code || fault.Source.Line != 4 || fault.HostOutcomeUnknown != unknown {
		t.Fatalf("fault = %+v, want code %s at line 4 with unknown outcome %v", fault, code, unknown)
	}
	return fault
}

func TestInventoryReservationCommitsOnceWithoutAmbientAuthority(t *testing.T) {
	verified := verifiedReservation(t, reservationSource)
	fixture, access, authorization := newReservationFixture(t, 10)
	copiedAccess := access
	copiedApproval := *access.Approval
	copiedAccess.Approval = &copiedApproval
	var output bytes.Buffer
	if err := verified.RunVMWithHost(&output, reservationLimits, vm.HostAccess{Reservation: access}); err != nil || output.String() != "1\n" {
		t.Fatalf("approved reservation = %q, %v", output.String(), err)
	}
	output.Reset()
	requireReservationError(t, verified.RunVM(&output, reservationLimits), vm.HostOperationDenied, false)
	requireReservationError(t, verified.RunVMWithInventory(&output, reservationLimits, vm.InventoryAccess{
		GrantedSKU: 17, Lookup: vm.NewInventoryLookup(17, map[int64]int64{17: 10}),
	}), vm.HostOperationDenied, false)
	requireReservationError(t, verified.RunVMWithHost(&output, reservationLimits, vm.HostAccess{Reservation: access}), vm.HostOperationDenied, false)
	requireReservationError(t, verified.RunVMWithHost(&output, reservationLimits, vm.HostAccess{Reservation: copiedAccess}), vm.HostOperationDenied, false)
	if output.Len() != 0 {
		t.Fatalf("denied execution produced %q", output.String())
	}
	requireReservationState(t, fixture, 7, vm.ReservationReceipt{ID: 1, Request: authorization.Request}, 1)
	requireReservationAudit(t, fixture.events,
		vm.ReservationAudit{Operation: authorization.Operation, Outcome: vm.ReservationApproved},
		vm.ReservationAudit{Operation: authorization.Operation, Outcome: vm.ReservationCommitted},
		vm.ReservationAudit{Operation: authorization.Operation, Outcome: vm.ReservationDenied},
		vm.ReservationAudit{Operation: authorization.Operation, Outcome: vm.ReservationDenied},
	)
}

func TestInventoryReservationDenialsLeaveStockAndApprovalUntouched(t *testing.T) {
	verified := verifiedReservation(t, reservationSource)
	for _, test := range []struct {
		name         string
		editAccess   func(*vm.InventoryReservationAccess)
		editApproval func(*vm.ReservationAuthorization)
	}{
		{name: "no scope", editAccess: func(access *vm.InventoryReservationAccess) { access.GrantedSKU = 0 }},
		{name: "wrong grant", editAccess: func(access *vm.InventoryReservationAccess) { access.GrantedSKU = 18 }},
		{name: "wrong approval scope", editApproval: func(authorization *vm.ReservationAuthorization) { authorization.ScopeSKU = 18 }},
		{name: "different principal", editAccess: func(access *vm.InventoryReservationAccess) { access.Identity.Principal = "different-person" }},
		{name: "different invocation", editAccess: func(access *vm.InventoryReservationAccess) { access.Identity.Invocation = "invocation-43" }},
		{name: "missing principal", editAccess: func(access *vm.InventoryReservationAccess) { access.Identity.Principal = "" }, editApproval: func(authorization *vm.ReservationAuthorization) { authorization.Identity.Principal = "" }},
		{name: "missing invocation", editAccess: func(access *vm.InventoryReservationAccess) { access.Identity.Invocation = "" }, editApproval: func(authorization *vm.ReservationAuthorization) { authorization.Identity.Invocation = "" }},
		{name: "different SKU", editApproval: func(authorization *vm.ReservationAuthorization) { authorization.Request.SKU = 18 }},
		{name: "different quantity", editApproval: func(authorization *vm.ReservationAuthorization) { authorization.Request.Quantity = 4 }},
		{name: "different operation", editApproval: func(authorization *vm.ReservationAuthorization) { authorization.Operation.Name = "inventory.lookup" }},
		{name: "different version", editApproval: func(authorization *vm.ReservationAuthorization) { authorization.Operation.Version++ }},
		{name: "missing approval", editAccess: func(access *vm.InventoryReservationAccess) { access.Approval = nil }},
		{name: "zero approval", editAccess: func(access *vm.InventoryReservationAccess) { access.Approval = &vm.ReservationApproval{} }},
		{name: "missing clock", editAccess: func(access *vm.InventoryReservationAccess) { access.Clock = nil }},
		{name: "zero clock", editAccess: func(access *vm.InventoryReservationAccess) {
			access.Clock = func() time.Time { return time.Time{} }
		}},
		{name: "missing expiry", editApproval: func(authorization *vm.ReservationAuthorization) { authorization.ExpiresAt = time.Time{} }},
		{name: "expiration boundary", editAccess: func(access *vm.InventoryReservationAccess) {
			access.Clock = func() time.Time { return time.Unix(11, 0) }
		}},
		{name: "expired", editAccess: func(access *vm.InventoryReservationAccess) {
			access.Clock = func() time.Time { return time.Unix(12, 0) }
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture, access, authorization := newReservationFixture(t, 10)
			badAccess := access
			if test.editApproval != nil {
				modified := authorization
				test.editApproval(&modified)
				badAccess.Approval = vm.NewReservationApproval(modified)
			}
			if test.editAccess != nil {
				test.editAccess(&badAccess)
			}
			err := verified.RunVMWithHost(io.Discard, reservationLimits, vm.HostAccess{Reservation: badAccess})
			fault := requireReservationError(t, err, vm.HostOperationDenied, false)
			if strings.Contains(fault.Detail, authorization.Identity.Principal) || strings.Contains(fault.Detail, authorization.Identity.Invocation) {
				t.Fatalf("denial exposed identity: %s", fault.Detail)
			}
			requireReservationState(t, fixture, 10, vm.ReservationReceipt{}, 0)
			requireReservationAudit(t, fixture.events, vm.ReservationAudit{Operation: authorization.Operation, Outcome: vm.ReservationDenied})
			if test.editApproval == nil {
				if err := verified.RunVMWithHost(io.Discard, reservationLimits, vm.HostAccess{Reservation: access}); err != nil {
					t.Fatalf("preflight denial consumed approval: %v", err)
				}
				requireReservationState(t, fixture, 7, vm.ReservationReceipt{ID: 1, Request: authorization.Request}, 1)
			}
		})
	}
}

func TestInventoryReservationRejectsNonpositiveOperandsBeforeDispatch(t *testing.T) {
	for _, args := range []string{"0, 3", "-2, 3", "17, 0", "17, -3"} {
		t.Run(args, func(t *testing.T) {
			verified := verifiedReservation(t, strings.Replace(reservationSource, "17, 3", args, 1))
			fixture, access, authorization := newReservationFixture(t, 10)
			err := verified.RunVMWithHost(io.Discard, reservationLimits, vm.HostAccess{Reservation: access})
			requireReservationError(t, err, vm.HostInvalidRequest, false)
			requireReservationState(t, fixture, 10, vm.ReservationReceipt{}, 0)
			requireReservationAudit(t, fixture.events, vm.ReservationAudit{Operation: authorization.Operation, Outcome: vm.ReservationInvalidRequest})
		})
	}
}

func TestInventoryReservationBudgetDoesNotConsumeApproval(t *testing.T) {
	verified := verifiedReservation(t, reservationSource)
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
		t.Fatal("fixture must execute argument preparation before the host call")
	}
	fixture, access, authorization := newReservationFixture(t, 10)
	host := vm.HostAccess{Reservation: access}
	limits := vm.Limits{Instructions: uint64(pc), Frames: 1}
	fault := requireReservationError(t, verified.RunVMWithHost(io.Discard, limits, host), vm.InstructionLimit, false)
	if fault.InstructionCount != limits.Instructions || fault.Source != instructions[pc].Source {
		t.Fatalf("budget stopped at %+v, want the undispatched host call", fault)
	}
	requireReservationState(t, fixture, 10, vm.ReservationReceipt{}, 0)
	requireReservationAudit(t, fixture.events, vm.ReservationAudit{Operation: authorization.Operation, Outcome: vm.ReservationBudgetExhausted})
	if err := verified.RunVMWithHost(io.Discard, reservationLimits, host); err != nil {
		t.Fatalf("budget exhaustion consumed approval: %v", err)
	}
	requireReservationState(t, fixture, 7, vm.ReservationReceipt{ID: 1, Request: authorization.Request}, 1)
}

func TestHostCallBudgetAppliesAcrossReadsAndReservations(t *testing.T) {
	const source = `module meter
use std/inventory
fn main() needs DB.read, DB.write {
    println(inventory.lookup(17) ?? -1)
    println(inventory.reserve(17, 3) ?? -1)
}
`
	verified := verifiedReservation(t, source)
	fixture, access, approval := newReservationFixture(t, 10)
	host := vm.HostAccess{
		Inventory:   vm.InventoryAccess{GrantedSKU: 17, Lookup: vm.NewInventoryLookup(17, map[int64]int64{17: 10})},
		Reservation: access,
	}
	var output bytes.Buffer
	limits := reservationLimits
	limits.HostCalls = new(uint64(1))
	err := verified.RunVMWithHost(&output, limits, host)
	var fault *vm.Error
	if !errors.As(err, &fault) || fault.Code != vm.HostCallLimit ||
		fault.Source.Line != 5 || fault.HostOutcomeUnknown || output.String() != "10\n" {
		t.Fatalf("limited invocation = %q, %v", output.String(), err)
	}
	requireReservationState(t, fixture, 10, vm.ReservationReceipt{}, 0)
	requireReservationAudit(t, fixture.events, vm.ReservationAudit{
		Operation: approval.Operation, Outcome: vm.ReservationBudgetExhausted,
	})
	limits.HostCalls = new(uint64(2))
	if err := verified.RunVMWithHost(io.Discard, limits, host); err != nil {
		t.Fatalf("host-call budget consumed approval: %v", err)
	}
	requireReservationState(t, fixture, 7, vm.ReservationReceipt{ID: 1, Request: approval.Request}, 1)
}

func TestInventoryReservationReportsInsufficientStockAndConsumesApproval(t *testing.T) {
	verified := verifiedReservation(t, reservationSource)
	fixture, access, authorization := newReservationFixture(t, 2)
	host := vm.HostAccess{Reservation: access}
	var output bytes.Buffer
	if err := verified.RunVMWithHost(&output, reservationLimits, host); err != nil || output.String() != "-1\n" {
		t.Fatalf("insufficient stock = %q, %v", output.String(), err)
	}
	requireReservationError(t, verified.RunVMWithHost(io.Discard, reservationLimits, host), vm.HostOperationDenied, false)
	requireReservationState(t, fixture, 2, vm.ReservationReceipt{}, 1)
	requireReservationAudit(t, fixture.events,
		vm.ReservationAudit{Operation: authorization.Operation, Outcome: vm.ReservationApproved},
		vm.ReservationAudit{Operation: authorization.Operation, Outcome: vm.ReservationInsufficientStock},
		vm.ReservationAudit{Operation: authorization.Operation, Outcome: vm.ReservationDenied},
	)
}

func TestInventoryReservationUnknownOutcomeAfterMalformedResponse(t *testing.T) {
	verified := verifiedReservation(t, reservationSource)
	for _, test := range []struct {
		name    string
		edit    func(vm.ReservationReceipt) (vm.ReservationReceipt, bool, error)
		code    vm.ErrorCode
		outcome vm.ReservationOutcome
	}{
		{"invalid receipt ID", func(r vm.ReservationReceipt) (vm.ReservationReceipt, bool, error) {
			r.ID = 0
			return r, true, nil
		}, vm.HostInvalidResponse, vm.ReservationInvalidResponse},
		{"different request", func(r vm.ReservationReceipt) (vm.ReservationReceipt, bool, error) {
			r.Request.Quantity++
			return r, true, nil
		}, vm.HostInvalidResponse, vm.ReservationInvalidResponse},
		{"rejection with receipt", func(r vm.ReservationReceipt) (vm.ReservationReceipt, bool, error) {
			return r, false, nil
		}, vm.HostInvalidResponse, vm.ReservationInvalidResponse},
		{"adapter error", func(r vm.ReservationReceipt) (vm.ReservationReceipt, bool, error) {
			return r, false, errors.New("adapter private detail")
		}, vm.HostUnavailable, vm.ReservationAdapterError},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture, access, authorization := newReservationFixture(t, 10)
			reserve := access.Reserve
			access.Reserve = func(request vm.ReservationRequest) (vm.ReservationReceipt, bool, error) {
				receipt, committed, err := reserve(request)
				if err != nil || !committed {
					return receipt, committed, err
				}
				return test.edit(receipt)
			}
			host := vm.HostAccess{Reservation: access}
			var output bytes.Buffer
			fault := requireReservationError(t, verified.RunVMWithHost(&output, reservationLimits, host), test.code, true)
			if !strings.Contains(fault.Detail, "outcome is unknown") || strings.Contains(fault.Detail, "adapter private detail") || output.Len() != 0 {
				t.Fatalf("unknown outcome returned %q, %+v", output.String(), fault)
			}
			requireReservationError(t, verified.RunVMWithHost(io.Discard, reservationLimits, host), vm.HostOperationDenied, false)
			requireReservationState(t, fixture, 7, vm.ReservationReceipt{ID: 1, Request: authorization.Request}, 1)
			requireReservationAudit(t, fixture.events,
				vm.ReservationAudit{Operation: authorization.Operation, Outcome: vm.ReservationApproved},
				vm.ReservationAudit{Operation: authorization.Operation, Outcome: test.outcome, OutcomeUnknown: true},
				vm.ReservationAudit{Operation: authorization.Operation, Outcome: vm.ReservationDenied},
			)
		})
	}
}

func TestInventoryReservationConcurrentReuseAdmitsOneDispatch(t *testing.T) {
	verified := verifiedReservation(t, reservationSource)
	program, err := verified.LowerVM()
	if err != nil {
		t.Fatal(err)
	}
	code, err := bytecode.Lower(program)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := vm.New(code, io.Discard, reservationLimits)
	if err != nil {
		t.Fatal(err)
	}

	fixture, access, authorization := newReservationFixture(t, 10)
	const attempts = 16
	errorsByAttempt := make(chan error, attempts)
	start := make(chan struct{})
	for index := 0; index < attempts; index++ {
		approval := *access.Approval
		localAccess := access
		localAccess.Approval = &approval
		go func() {
			<-start
			errorsByAttempt <- runtime.RunMainWithHost(vm.HostAccess{Reservation: localAccess})
		}()
	}
	close(start)
	successes := 0
	for range attempts {
		if err := <-errorsByAttempt; err == nil {
			successes++
		} else {
			requireReservationError(t, err, vm.HostOperationDenied, false)
		}
	}
	requireReservationState(t, fixture, 7, vm.ReservationReceipt{ID: 1, Request: authorization.Request}, 1)
	if successes != 1 {
		t.Fatalf("successful executions = %d, want 1", successes)
	}
	counts := make(map[vm.ReservationOutcome]int)
	for _, event := range fixture.events {
		if event.Operation != authorization.Operation || event.OutcomeUnknown {
			t.Fatalf("unexpected audit event %+v", event)
		}
		counts[event.Outcome]++
	}
	if len(counts) != 3 || counts[vm.ReservationApproved] != 1 || counts[vm.ReservationCommitted] != 1 || counts[vm.ReservationDenied] != attempts-1 {
		t.Fatalf("incorrect audit counts %v", counts)
	}
}

func TestInventoryReservationMissingBindingLeavesApprovalUsable(t *testing.T) {
	verified := verifiedReservation(t, reservationSource)
	fixture, access, authorization := newReservationFixture(t, 10)
	withoutBinding := access
	withoutBinding.Reserve = nil
	err := verified.RunVMWithHost(io.Discard, reservationLimits, vm.HostAccess{Reservation: withoutBinding})
	requireReservationError(t, err, vm.HostUnavailable, false)
	requireReservationState(t, fixture, 10, vm.ReservationReceipt{}, 0)
	requireReservationAudit(t, fixture.events, vm.ReservationAudit{Operation: authorization.Operation, Outcome: vm.ReservationUnavailable})
	if err := verified.RunVMWithHost(io.Discard, reservationLimits, vm.HostAccess{Reservation: access}); err != nil {
		t.Fatalf("unavailable binding consumed approval: %v", err)
	}
	requireReservationState(t, fixture, 7, vm.ReservationReceipt{ID: 1, Request: authorization.Request}, 1)
}
