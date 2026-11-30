package vm

import (
	"maps"
	"math"
	"testing"

	"gosplash.dev/splash/internal/ir"
)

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

func TestReservationBatchRuntimeChecksListOwnershipAndShape(t *testing.T) {
	runtime, other := &Runtime{}, &Runtime{}
	listKind := ir.ListKind(ir.Int)
	skus := Value{Kind: listKind, aggregate: &aggregateValue{kind: listKind, owner: runtime, values: []Value{{Kind: ir.Int, Int: 17}}}}
	for _, test := range []struct {
		name  string
		value Value
	}{
		{"missing handle", Value{Kind: listKind}},
		{"foreign handle", Value{Kind: listKind, aggregate: &aggregateValue{kind: listKind, owner: other, values: []Value{{Kind: ir.Int, Int: 1}}}}},
		{"mismatched handle", Value{Kind: listKind, aggregate: &aggregateValue{kind: ir.ListKind(ir.Bool), owner: runtime, values: []Value{{Kind: ir.Int, Int: 1}}}}},
		{"mismatched element", Value{Kind: listKind, aggregate: &aggregateValue{kind: listKind, owner: runtime, values: []Value{{Kind: ir.Bool, Int: 1}}}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, ok := runtime.reservationBatchRequest(skus, test.value); ok {
				t.Fatal("formed batch request from an invalid VM list")
			}
		})
	}
}
