package vm

import (
	"math"
	"sync"
	"testing"
)

func TestReservationStockRejectsInvalidOpeningState(t *testing.T) {
	for _, test := range []struct{ sku, quantity int64 }{{0, 8}, {-1, 8}, {17, -1}} {
		if stock, err := NewReservationStock(test.sku, test.quantity); stock != nil || err == nil {
			t.Fatalf("opening stock with SKU %d and quantity %d produced %v, %v", test.sku, test.quantity, stock, err)
		}
	}
}

func TestReservationStockRejectsRequestsOutsideItsOwnScope(t *testing.T) {
	stock, err := NewReservationStock(17, 8)
	if err != nil {
		t.Fatal(err)
	}
	for _, request := range []ReservationRequest{{SKU: 18, Quantity: 3}, {SKU: 17, Quantity: 0}, {SKU: 17, Quantity: -1}} {
		receipt, committed, err := stock.Reserve(request)
		if receipt != (ReservationReceipt{}) || committed || err == nil {
			t.Fatalf("invalid request %+v produced %+v, %v, %v", request, receipt, committed, err)
		}
	}
	if quantity, receipt := stock.Snapshot(); quantity != 8 || receipt != (ReservationReceipt{}) {
		t.Fatalf("denied transaction left quantity %d and receipt %+v", quantity, receipt)
	}
}

func TestReservationStockSerializesStockChecksAndMutations(t *testing.T) {
	stock, err := NewReservationStock(17, 8)
	if err != nil {
		t.Fatal(err)
	}
	request := ReservationRequest{SKU: 17, Quantity: 3}
	var group sync.WaitGroup
	start := make(chan struct{})
	receipts := make(chan ReservationReceipt, 4)
	for range 4 {
		group.Go(func() {
			<-start
			receipt, committed, err := stock.Reserve(request)
			if err != nil || committed != (receipt.ID > 0) || committed && receipt.Request != request {
				t.Errorf("transaction produced %+v, %v, %v", receipt, committed, err)
			}
			receipts <- receipt
		})
	}
	close(start)
	group.Wait()
	close(receipts)
	receiptCounts := make(map[int64]int)
	for receipt := range receipts {
		receiptCounts[receipt.ID]++
	}
	if len(receiptCounts) != 3 || receiptCounts[0] != 2 || receiptCounts[1] != 1 || receiptCounts[2] != 1 {
		t.Fatalf("expected two receipts and two business rejections, got %v", receiptCounts)
	}
	if quantity, receipt := stock.Snapshot(); quantity != 2 || receipt != (ReservationReceipt{ID: 2, Request: request}) {
		t.Fatalf("committed transactions left quantity %d and receipt %+v", quantity, receipt)
	}
}

func TestReservationStockChecksReceiptExhaustionBeforeMutation(t *testing.T) {
	stock, err := NewReservationStock(17, 8)
	if err != nil {
		t.Fatal(err)
	}
	last := ReservationReceipt{ID: math.MaxInt64, Request: ReservationRequest{SKU: 17, Quantity: 1}}
	stock.lastReceipt = last
	receipt, committed, err := stock.Reserve(ReservationRequest{SKU: 17, Quantity: 3})
	if receipt != (ReservationReceipt{}) || committed || err == nil {
		t.Fatalf("exhausted receipt IDs produced %+v, %v, %v", receipt, committed, err)
	}
	if quantity, receipt := stock.Snapshot(); quantity != 8 || receipt != last {
		t.Fatalf("receipt exhaustion left quantity %d and receipt %+v", quantity, receipt)
	}
}
