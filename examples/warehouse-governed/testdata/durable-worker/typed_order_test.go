package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"gosplash.dev/splash/examples/warehouse-governed/embedding"
	"gosplash.dev/splash/vm"
)

func TestTypedConfigKeepsOrderTargetAndGrantIndependent(t *testing.T) {
	data := strings.Replace(testConfig, `"grant":{`, `"grant":{"role":"commit",`, 1)
	data = strings.Replace(data, `"authorization":{`,
		`"order":[{"sku":1412,"quantity":4},{"sku":2307,"quantity":3}],
  "target":{"receiptSha256":"`+strings.Repeat("ab", 32)+`","role":"commit","artifactSha256":"`+strings.Repeat("cd", 32)+`"},
  "authorization":{`, 1)
	config, err := decodeTypedWorkerConfig(strings.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if config.order[0].SKU != 1412 || config.issued.Order[0].SKU != 2307 ||
		config.grant.Principal != "actual" || config.issued.Principal != "authorized" ||
		config.issued.Target.ReceiptDigest[0] != 0xab || config.issued.Target.ArtifactDigest[0] != 0xcd {
		t.Fatalf("wrong independent supervisor inputs: %+v", config)
	}
	if _, err := decodeConfig(strings.NewReader(data)); err == nil {
		t.Fatal("default worker accepted typed-only config")
	}
	if _, err := decodeTypedWorkerConfig(strings.NewReader(testConfig)); err == nil {
		t.Fatal("typed worker accepted implicit target and invocation order")
	}
	if _, err := decodeTypedWorkerConfig(strings.NewReader(strings.Replace(data, "inventory.reserve_batch", "other", 1))); err == nil {
		t.Fatal("typed worker accepted a different operation")
	}
}

func TestTypedAdapterPreservesPythonDigestAndExactReceipt(t *testing.T) {
	digest := strings.Repeat("31", 32)
	wire := `{"requestDigest":"` + digest + `","state":"committed","consumption":"consumed","result":{"outcome":"committed","receipt":{"id":17,"lines":[{"sku":1412,"quantity":2},{"sku":2307,"quantity":1}]}}}`
	reply, err := decodeTypedAdapterReply([]byte(wire))
	if err != nil {
		t.Fatal(err)
	}
	want := embedding.WarehouseCommitResult{
		State: embedding.WarehouseCommitCommitted, Consumption: embedding.WarehouseApprovalConsumed,
		Receipt: embedding.WarehouseCommitReceipt{ID: 17, Order: embedding.WarehouseOrder{{SKU: 1412, Quantity: 2}, {SKU: 2307, Quantity: 1}}},
	}
	if hex.EncodeToString(reply.RequestDigest[:]) != digest || reply.WarehouseCommitResult != want {
		t.Fatalf("wrong public projection: %+v", reply)
	}
	for _, data := range []string{
		strings.Replace(wire, `"outcome":"committed"`, `"outcome":"insufficient_stock"`, 1),
		strings.Replace(wire, `,{"sku":2307,"quantity":1}`, "", 1),
	} {
		if _, err := decodeTypedAdapterReply([]byte(data)); err == nil {
			t.Fatal("typed worker discarded a contradictory reply field")
		}
	}
}

func TestTypedWorkerReportsUncertainOutcomeThroughPublicAPI(t *testing.T) {
	report := typedWorkerOutcome(
		embedding.WarehouseCommitResult{State: embedding.WarehouseCommitUnknown, Consumption: embedding.WarehouseApprovalConsumptionUnknown},
		errors.Join(&vm.Error{Code: vm.HostUnavailable, Detail: "private"}, context.Canceled),
	)
	encoded, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	const expected = `{"state":"unknown","consumption":"unknown","result":null,"error":{"code":"SPLASH_VM_HOST_UNAVAILABLE","canceled":true,"deadlineExceeded":false,"outcomeUnknown":true}}`
	if string(encoded) != expected {
		t.Fatalf("report = %s, want %s", encoded, expected)
	}
}
