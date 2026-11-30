package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gosplash.dev/splash/internal/vm"
)

const testConfig = `{
  "python":"/trusted/python3",
  "adapter":"/trusted/reservation_store.py",
  "database":"/trusted/reservations.db",
  "issuer":"issuer", "issuanceId":"issued-1",
  "authorization":{
    "operation":{"name":"inventory.reserve_batch","version":1},
    "lines":[{"sku":2307,"quantity":3},{"sku":1412,"quantity":4}],
    "scope":[2307,1412],
    "principal":"authorized", "invocation":"reservation-1",
    "expiresUnixSeconds":2030000000, "expiresNanoseconds":123
  },
  "grant":{"principal":"actual","invocation":"reservation-1","scope":[1412,2307]}
}`

func TestAdapterRequestBindsAdmittedTargetAndOrderedIssuance(t *testing.T) {
	config, err := decodeConfig(strings.NewReader(testConfig))
	if err != nil {
		t.Fatal(err)
	}
	target := vm.DurableReservationTarget{ReceiptDigest: [32]byte{1}, Role: "commit", ArtifactDigest: [32]byte{2}}
	access, err := config.access(target)
	if err != nil {
		t.Fatal(err)
	}
	if access.Identity.Principal != "actual" || access.Issuance.Target != target {
		t.Fatalf("expected a separate grant and admitted target, got %+v", access)
	}
	request, err := json.Marshal(adapterRequest(access.Issuance))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"issuer":"issuer","issuanceId":"issued-1","target":{"receiptSha256":"0100000000000000000000000000000000000000000000000000000000000000","role":"commit","artifactSha256":"0200000000000000000000000000000000000000000000000000000000000000"},"authorization":{"operation":{"name":"inventory.reserve_batch","version":1},"lines":[{"sku":2307,"quantity":3},{"sku":1412,"quantity":4}],"scope":[1412,2307],"principal":"authorized","invocation":"reservation-1","expiresUnixSeconds":2030000000,"expiresNanoseconds":123}}`
	if string(request) != want {
		t.Fatalf("request = %s, want %s", request, want)
	}
	if access.Issuance.Authorization.Identity.Principal != "authorized" {
		t.Fatal("issuance identity must be independent from the grant")
	}
}

func TestConfigRejectsNonAbsolutePathsAndUnboundedInput(t *testing.T) {
	for _, test := range []struct {
		name  string
		input string
	}{
		{"ambient Python", strings.Replace(testConfig, "/trusted/python3", "python3", 1)},
		{"relative adapter", strings.Replace(testConfig, "/trusted/reservation_store.py", "reservation_store.py", 1)},
		{"relative database", strings.Replace(testConfig, "/trusted/reservations.db", "reservations.db", 1)},
		{"extra document", testConfig + "{}"},
		{"too many bytes", testConfig + strings.Repeat(" ", 128*1024)},
		{"duplicate issuer", strings.Replace(testConfig, `"issuer":"issuer"`, `"issuer":"other","issuer":"issuer"`, 1)},
		{"missing expiry nanoseconds", strings.Replace(testConfig, `, "expiresNanoseconds":123`, "", 1)},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := decodeConfig(strings.NewReader(test.input)); err == nil {
				t.Fatal("accepted invalid trusted configuration")
			}
		})
	}
}

func TestAdapterReplyPreservesExactReceiptAndRejectsAmbiguity(t *testing.T) {
	digest := strings.Repeat("21", 32)
	commit := `{"requestDigest":"` + digest + `","state":"committed","consumption":"consumed","result":{"outcome":"committed","receipt":{"id":17,"lines":[{"sku":2307,"quantity":3},{"sku":1412,"quantity":4}]}}}`
	reply, err := decodeAdapterReply([]byte(commit))
	if err != nil {
		t.Fatal(err)
	}
	if hex.EncodeToString(reply.RequestDigest[:]) != digest || reply.State != vm.BatchCommitted ||
		reply.Consumption != vm.DurableConsumed || reply.Result.Receipt.ID != 17 ||
		!reflect.DeepEqual(reply.Result.Receipt.Request.Lines(), []vm.ReservationRequest{{SKU: 2307, Quantity: 3}, {SKU: 1412, Quantity: 4}}) {
		t.Fatalf("incorrect typed reply: %+v", reply)
	}
	for _, test := range []struct {
		name  string
		input string
	}{
		{"duplicate state", strings.Replace(commit, `"state":"committed"`, `"state":"rejected","state":"committed"`, 1)},
		{"noncanonical field", strings.Replace(commit, `"state":`, `"State":`, 1)},
		{"duplicate receipt field", strings.Replace(commit, `"id":17`, `"id":19,"id":17`, 1)},
		{"extra document", commit + "{}"},
		{"missing null result", `{"requestDigest":"` + digest + `","state":"no_dispatch","consumption":"unconsumed"}`},
		{"consumed without dispatch", `{"requestDigest":"` + digest + `","state":"no_dispatch","consumption":"consumed","result":null}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := decodeAdapterReply([]byte(test.input)); err == nil {
				t.Fatal("accepted ambiguous adapter reply")
			}
		})
	}
}

func TestOutcomePreservesKnownReceiptAndCanceledUnknown(t *testing.T) {
	line := vm.ReservationRequest{SKU: 2307, Quantity: 3}
	request, err := vm.NewReservationBatchRequest([]vm.ReservationRequest{line})
	if err != nil {
		t.Fatal(err)
	}
	commit := vm.DurableReservationBatchDisposition{
		State: vm.BatchCommitted, Consumption: vm.DurableConsumed,
		Result: vm.ReservationBatchResult{
			Outcome: vm.ReservationCommitted,
			Receipt: vm.ReservationBatchReceipt{ID: 17, Request: request},
		},
	}
	unknown := vm.DurableReservationBatchDisposition{
		State: vm.BatchUnknown, Consumption: vm.DurableConsumptionUnknown,
	}
	for _, test := range []struct {
		disposition vm.DurableReservationBatchDisposition
		err         error
		want        string
	}{
		{commit, context.Canceled,
			`{"state":"committed","consumption":"consumed","result":{"outcome":"committed","receipt":{"id":17,"lines":[{"sku":2307,"quantity":3}]}},"error":{"code":"","canceled":true,"deadlineExceeded":false,"outcomeUnknown":false}}`},
		{unknown, errors.Join(&vm.Error{Code: vm.HostUnavailable, Detail: "discard this", HostOutcomeUnknown: true}, context.DeadlineExceeded),
			`{"state":"unknown","consumption":"unknown","result":null,"error":{"code":"SPLASH_VM_HOST_UNAVAILABLE","canceled":false,"deadlineExceeded":true,"outcomeUnknown":true}}`},
		{vm.DurableReservationBatchDisposition{}, &vm.Error{Code: vm.HostOperationDenied},
			`{"state":"no_dispatch","consumption":"unconsumed","result":null,"error":{"code":"SPLASH_VM_HOST_OPERATION_DENIED","canceled":false,"deadlineExceeded":false,"outcomeUnknown":false}}`},
	} {
		report, err := json.Marshal(workerOutcome(test.disposition, test.err))
		if err != nil {
			t.Fatal(err)
		}
		if string(report) != test.want {
			t.Errorf("report = %s, want %s", report, test.want)
		}
	}
}

func TestSetupFailureDoesNotWriteAProtocolOutcome(t *testing.T) {
	var output, diagnostic bytes.Buffer
	args := []string{
		"--envelope", filepath.Join(t.TempDir(), "missing"),
		"--receipt-sha256", strings.Repeat("1", 64),
		"--config", filepath.Join(t.TempDir(), "unused"),
	}
	if exit := run(context.Background(), args, &output, &diagnostic); exit != 2 || output.Len() != 0 || diagnostic.Len() == 0 {
		t.Fatalf("exit/output/diagnostic = %d/%q/%q", exit, output.String(), diagnostic.String())
	}
}

func TestAdapterOutputBound(t *testing.T) {
	var output adapterOutput
	if _, err := io.WriteString(&output, strings.Repeat(" ", maxAdapterBytes+1)); err == nil ||
		output.buffer.Len() > maxAdapterBytes {
		t.Fatalf("expected ordinary oversized output to be rejected, length = %d", output.buffer.Len())
	}
}

func TestAdapterReplyRepresentsKnownNoncommitOutcomes(t *testing.T) {
	digest := strings.Repeat("21", 32)
	for _, test := range []struct {
		body        string
		state       vm.ReservationBatchDispositionState
		consumption vm.DurableApprovalConsumption
		outcome     vm.ReservationOutcome
	}{
		{`"state":"no_dispatch","consumption":"unconsumed","result":null`, vm.BatchNoDispatch, vm.DurableUnconsumed, ""},
		{`"state":"rejected","consumption":"consumed","result":{"outcome":"insufficient_stock","receipt":null}`, vm.BatchRejected, vm.DurableConsumed, vm.ReservationInsufficientStock},
	} {
		reply, err := decodeAdapterReply([]byte(`{"requestDigest":"` + digest + `",` + test.body + `}`))
		if err != nil || reply.State != test.state || reply.Consumption != test.consumption ||
			reply.Result.Outcome != test.outcome || reply.Result.Receipt.ID != 0 {
			t.Fatalf("reply = %+v, err = %v", reply, err)
		}
	}
}
