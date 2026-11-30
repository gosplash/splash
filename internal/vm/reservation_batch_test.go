package vm

import (
	"maps"
	"math"
	"slices"
	"testing"

	"gosplash.dev/splash/internal/ir"
)

func TestReservationBatchTrustedConstructorsRejectInvalidInputs(t *testing.T) {
	for _, lines := range [][]ReservationRequest{
		nil, {{SKU: 0, Quantity: 1}}, {{SKU: 31, Quantity: 0}},
		slices.Repeat([]ReservationRequest{{SKU: 31, Quantity: 1}}, MaxReservationBatchLines+1),
	} {
		if request, err := NewReservationBatchRequest(lines); err == nil || request != (ReservationBatchRequest{}) {
			t.Fatalf("invalid request with %d lines produced %+v, %v", len(lines), request, err)
		}
	}
	for _, skus := range [][]int64{nil, {0}, {-1}, {31, 37, 31}} {
		if scope, err := NewReservationBatchScope(skus); err == nil || len(scope.skus) != 0 {
			t.Fatalf("invalid scope %v produced %+v, %v", skus, scope, err)
		}
	}
	for _, quantities := range []map[int64]int64{{0: 5}, {31: -1}} {
		if stock, err := NewReservationBatchStock(quantities); stock != nil || err == nil {
			t.Fatalf("invalid opening stock %v produced %v, %v", quantities, stock, err)
		}
	}
}

func TestReservationBatchReceiptExhaustionKeepsPriorStockAndReceipt(t *testing.T) {
	stock, err := NewReservationBatchStock(map[int64]int64{17: 10, 23: 10})
	if err != nil {
		t.Fatal(err)
	}
	prior, err := NewReservationBatchRequest([]ReservationRequest{{SKU: 17, Quantity: 1}})
	if err != nil {
		t.Fatal(err)
	}
	stock.lastReceipt = ReservationBatchReceipt{ID: math.MaxInt64 - 1, Request: prior}
	committed, err := stock.Reserve(prior)
	if err != nil || committed.Outcome != ReservationCommitted || committed.Receipt != (ReservationBatchReceipt{ID: math.MaxInt64, Request: prior}) {
		t.Fatalf("final available receipt = %+v, %v", committed, err)
	}
	batch, err := NewReservationBatchRequest([]ReservationRequest{{SKU: 17, Quantity: 3}, {SKU: 23, Quantity: 4}})
	if err != nil {
		t.Fatal(err)
	}
	rejected, err := stock.Reserve(batch)
	if err != nil || rejected.Outcome != ReservationReceiptExhausted || rejected.Receipt != (ReservationBatchReceipt{}) {
		t.Fatalf("exhausted result = %+v, %v", rejected, err)
	}
	quantities, receipt := stock.Snapshot()
	if !maps.Equal(quantities, map[int64]int64{17: 9, 23: 10}) || receipt != committed.Receipt {
		t.Fatalf("stock=%v receipt=%+v after exhausted batch", quantities, receipt)
	}
}

func TestReservationBatchZeroRequestLeavesStockAndReceiptUnchanged(t *testing.T) {
	opening := map[int64]int64{17: 10, 23: 5}
	stock, err := NewReservationBatchStock(opening)
	if err != nil {
		t.Fatal(err)
	}
	result, err := stock.Reserve(ReservationBatchRequest{})
	if err == nil || result != (ReservationBatchResult{}) {
		t.Fatalf("zero request produced %+v, %v", result, err)
	}
	if quantities, receipt := stock.Snapshot(); !maps.Equal(quantities, opening) || receipt != (ReservationBatchReceipt{}) {
		t.Fatalf("zero request left stock %v and receipt %+v", quantities, receipt)
	}
}

func TestReservationBatchRuntimeChecksListOwnershipAndShape(t *testing.T) {
	runtime, other := &Runtime{}, &Runtime{}
	listKind := ir.ListKind(ir.Int)
	skus := Value{Kind: listKind, aggregate: &aggregateValue{kind: listKind, owner: runtime, values: []Value{{Kind: ir.Int, Int: 17}}}}
	for _, test := range []struct {
		name  string
		value Value
	}{
		{"missing handle", Value{Kind: listKind}},
		{"optional list metadata", Value{Kind: listKind, optionalKind: ir.CompositeKind(0), aggregate: skus.aggregate}},
		{"foreign handle", Value{Kind: listKind, aggregate: &aggregateValue{kind: listKind, owner: other, values: []Value{{Kind: ir.Int, Int: 1}}}}},
		{"mismatched handle", Value{Kind: listKind, aggregate: &aggregateValue{kind: ir.ListKind(ir.Bool), owner: runtime, values: []Value{{Kind: ir.Int, Int: 1}}}}},
		{"mismatched element", Value{Kind: listKind, aggregate: &aggregateValue{kind: listKind, owner: runtime, values: []Value{{Kind: ir.Bool, Int: 1}}}}},
		{"element metadata", Value{Kind: listKind, aggregate: &aggregateValue{kind: listKind, owner: runtime, values: []Value{{Kind: ir.Int, Int: 1, optionalKind: ir.IntOptional}}}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, ok := runtime.reservationBatchRequest(skus, test.value); ok {
				t.Fatal("formed batch request from an invalid VM list")
			}
		})
	}
}
