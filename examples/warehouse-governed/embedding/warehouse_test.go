package embedding_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gosplash.dev/splash/examples/warehouse-governed/embedding"
	"gosplash.dev/splash/internal/compiler"
	"gosplash.dev/splash/vm"
)

// stockEnvelope builds bounded synthetic admission evidence around real
// compiler-produced bytecode. Signed supervisor evidence is graded separately.
func stockEnvelope(t *testing.T, readPath string) ([]byte, string) {
	t.Helper()
	root := ".."
	if readPath == "" {
		readPath = filepath.Join(root, "read.splash")
	}
	read, err := verifiedFixture(t, readPath).EmitGovernedVMTool(compiler.AuthorityFunctionID{
		Path: "read.splash", Module: "governed_read", Name: "stock",
	})
	if err != nil {
		t.Fatal(err)
	}
	envelope := map[string][]byte{"read": read}
	origins, artifacts := map[string]any{}, map[string]any{}
	marshal := func(value any) []byte {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	for _, role := range []string{"read", "commit", "shortage"} {
		raw := read
		selection := map[string]any{"entry": role + ".splash"}
		if role == "read" {
			selection["tool"] = map[string]any{"path": "read.splash", "module": "governed_read", "name": "stock"}
		} else {
			raw, err = verifiedFixture(t, filepath.Join(root, role+".splash")).EmitGovernedVM()
			if err != nil {
				t.Fatal(err)
			}
			envelope[role] = raw
		}
		integration := fmt.Sprintf("splash-governed-vm-integration-v1:sha256:%x", sha256.Sum256([]byte(role)))
		origins[role] = map[string]any{"integrationId": integration}
		artifacts[role] = map[string]any{
			"integrationId": integration,
			"artifact": map[string]any{
				"name": role + ".spb", "kind": "splash-vm-governed-bytecode", "formatVersion": 1, "profile": 2,
				"selection": selection, "size": len(raw), "digest": fmt.Sprintf("sha256:%x", sha256.Sum256(raw)),
			},
		}
	}
	local := map[string]any{
		"schemaVersion": 1, "candidateRepository": "example/warehouse", "candidateRef": "refs/heads/main",
		"candidateCommit": strings.Repeat("a", 40), "artifacts": artifacts,
		"oracle": map[string]any{"transcriptDigest": fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("synthetic fixture transcript")))},
	}
	localID := fmt.Sprintf("splash-governed-warehouse-promotion-v1:sha256:%x", sha256.Sum256(marshal(local)))
	local["promotionId"] = localID
	envelope["localReceipt"] = marshal(local)
	envelope["hostedReceipt"] = marshal(map[string]any{
		"schemaVersion": 1, "candidateRepository": local["candidateRepository"], "candidateRef": local["candidateRef"],
		"candidateCommit": local["candidateCommit"], "localPromotionId": localID, "origins": origins,
		"localReceiptSha256": fmt.Sprintf("%x", sha256.Sum256(envelope["localReceipt"])),
	})
	return marshal(envelope), fmt.Sprintf("%x", sha256.Sum256(envelope["hostedReceipt"]))
}

func loadStockReader(t *testing.T, envelope []byte, pin string, limits vm.Limits) *embedding.WarehouseReader {
	t.Helper()
	reader, err := embedding.LoadPromotedWarehouseReader(envelope, pin, limits)
	if err != nil {
		t.Fatal(err)
	}
	return reader
}

func TestPromotedWarehouseReadOwnsArtifactAndRequiresIndependentPin(t *testing.T) {
	envelope, pin := stockEnvelope(t, "")
	for _, wrong := range []string{"", strings.Repeat("0", 64), strings.ToUpper(pin)} {
		reader, err := embedding.LoadPromotedWarehouseReader(envelope, wrong, vm.DefaultLimits())
		if reader != nil || !errors.Is(err, embedding.ErrInvalidPromotedWarehouseArtifact) {
			t.Fatalf("untrusted pin returned reader %v and error %v", reader, err)
		}
	}
	var incomplete map[string][]byte
	if err := json.Unmarshal(envelope, &incomplete); err != nil {
		t.Fatal(err)
	}
	delete(incomplete, "shortage")
	missing, err := json.Marshal(incomplete)
	if err != nil {
		t.Fatal(err)
	}
	if reader, err := embedding.LoadPromotedWarehouseReader(missing, pin, vm.DefaultLimits()); reader != nil ||
		!errors.Is(err, embedding.ErrInvalidPromotedWarehouseArtifact) {
		t.Fatalf("incomplete promotion returned reader %v and error %v", reader, err)
	}

	limits := vm.DefaultLimits()
	reader := loadStockReader(t, envelope, pin, limits)
	clear(envelope)
	limits.Instructions = 0
	ctx := context.Background()
	calls := 0
	for _, sku := range []int64{2307, 1412} {
		result, err := reader.LookupStock(ctx, sku, embedding.WarehouseStockAccess{
			Role: embedding.WarehouseStockReaderRole, GrantedSKU: sku,
			Lookup: func(passed context.Context, requested int64) (int64, bool, error) {
				calls++
				if passed != ctx || requested != sku {
					t.Fatalf("adapter received context %v and SKU %d", passed, requested)
				}
				return 12, true, nil
			},
		})
		if result != (embedding.WarehouseStockResult{Quantity: 12, Found: true}) || err != nil {
			t.Fatalf("read SKU %d returned %+v and %v", sku, result, err)
		}
	}
	if calls != 2 {
		t.Fatalf("adapter calls = %d, want 2", calls)
	}
}

func TestWarehouseStockRoleScopeAndCheckedResults(t *testing.T) {
	envelope, pin := stockEnvelope(t, "")
	reader := loadStockReader(t, envelope, pin, vm.DefaultLimits())
	const private = "private error from the adapter"
	for _, test := range []struct {
		name        string
		sku, grant  int64
		wrongRole   bool
		unavailable bool
		provided    embedding.WarehouseStockResult
		providerErr error
		result      embedding.WarehouseStockResult
		code        vm.ErrorCode
		calls       int
	}{
		{name: "wrong role", sku: 2307, grant: 2307, wrongRole: true, code: vm.ToolInvocationDenied},
		{name: "missing grant", sku: 2307, code: vm.HostOperationDenied},
		{name: "different grant", sku: 1412, grant: 2307, code: vm.HostOperationDenied},
		{name: "unknown SKU outside grant", sku: 8080, grant: 2307, code: vm.HostOperationDenied},
		{name: "zero SKU", code: vm.HostInvalidRequest},
		{name: "negative SKU", sku: -1, grant: -1, code: vm.HostInvalidRequest},
		{name: "unknown catalog SKU", sku: 8080, grant: 8080},
		{name: "known SKU without adapter", sku: 2307, grant: 2307, unavailable: true, code: vm.HostUnavailable},
		{name: "unknown SKU without adapter", sku: 8080, grant: 8080, unavailable: true},
		{
			name: "observed zero", sku: 2307, grant: 2307, calls: 1,
			provided: embedding.WarehouseStockResult{Found: true}, result: embedding.WarehouseStockResult{Found: true},
		},
		{name: "adapter miss", sku: 2307, grant: 2307, calls: 1},
		{
			name: "negative quantity", sku: 2307, grant: 2307, calls: 1, code: vm.HostInvalidResponse,
			provided: embedding.WarehouseStockResult{Quantity: -1, Found: true},
		},
		{
			name: "quantity without a hit", sku: 2307, grant: 2307, calls: 1, code: vm.HostInvalidResponse,
			provided: embedding.WarehouseStockResult{Quantity: 9},
		},
		{
			name: "sanitized adapter error", sku: 2307, grant: 2307, calls: 1, code: vm.HostUnavailable,
			providerErr: errors.New(private), provided: embedding.WarehouseStockResult{Quantity: 9, Found: true},
		},
		{
			name: "adapter cancellation while invocation is active", sku: 2307, grant: 2307, calls: 1,
			code: vm.HostUnavailable, providerErr: context.Canceled,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			access := embedding.WarehouseStockAccess{Role: embedding.WarehouseStockReaderRole, GrantedSKU: test.grant}
			if test.wrongRole {
				access.Role = "warehouse-guest"
			}
			if !test.unavailable {
				access.Lookup = func(_ context.Context, sku int64) (int64, bool, error) {
					calls++
					if sku != test.sku {
						t.Fatalf("adapter received SKU %d, want %d", sku, test.sku)
					}
					return test.provided.Quantity, test.provided.Found, test.providerErr
				}
			}
			result, err := reader.LookupStock(context.Background(), test.sku, access)
			if result != test.result || calls != test.calls {
				t.Fatalf("got result %+v, provider calls %d, error %v", result, calls, err)
			}
			if test.code == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			fault := requireVMError(t, err, test.code)
			if strings.Contains(fault.Detail, private) || errors.Is(err, context.Canceled) {
				t.Fatalf("adapter error leaked through %v", err)
			}
		})
	}
}

func TestWarehouseReaderRejectsInvalidHandlesAndEnforcesEachLimit(t *testing.T) {
	for _, reader := range []*embedding.WarehouseReader{nil, {}} {
		result, err := reader.LookupStock(context.Background(), 2307, embedding.WarehouseStockAccess{})
		if result != (embedding.WarehouseStockResult{}) || !errors.Is(err, embedding.ErrInvalidWarehouseReader) {
			t.Fatalf("invalid reader returned %+v and %v", result, err)
		}
	}
	envelope, pin := stockEnvelope(t, "")
	for _, limits := range []vm.Limits{{Frames: -1}, {OutputBytes: -1}} {
		reader, err := embedding.LoadPromotedWarehouseReader(envelope, pin, limits)
		if reader != nil || !errors.Is(err, vm.ErrInvalidLimits) {
			t.Fatalf("invalid limits returned %v and %v", reader, err)
		}
	}
	for _, test := range []struct {
		name string
		code vm.ErrorCode
		omit func(*vm.Limits)
	}{
		{"instructions", vm.InstructionLimit, func(l *vm.Limits) { l.Instructions = 0 }},
		{"frames", vm.FrameLimit, func(l *vm.Limits) { l.Frames = 0 }},
		{"aggregate", vm.AggregateSlotLimit, func(l *vm.Limits) { l.AggregateSlots = 0 }},
	} {
		t.Run(test.name, func(t *testing.T) {
			limits := vm.DefaultLimits()
			test.omit(&limits)
			reader := loadStockReader(t, envelope, pin, limits)
			result, err := reader.LookupStock(context.Background(), 2307, embedding.WarehouseStockAccess{
				Role: embedding.WarehouseStockReaderRole, GrantedSKU: 2307,
				Lookup: func(context.Context, int64) (int64, bool, error) {
					t.Fatal("limit failure reached provider")
					return 0, false, nil
				},
			})
			if result != (embedding.WarehouseStockResult{}) {
				t.Fatalf("limit failure returned result %+v", result)
			}
			requireVMError(t, err, test.code)
		})
	}
}

func TestWarehouseReaderCancellationAndCopiedHandle(t *testing.T) {
	envelope, pin := stockEnvelope(t, "")
	reader := loadStockReader(t, envelope, pin, vm.DefaultLimits())
	independent := loadStockReader(t, envelope, pin, vm.DefaultLimits())
	copied := *reader
	access := embedding.WarehouseStockAccess{Role: embedding.WarehouseStockReaderRole, GrantedSKU: 2307}
	access.Lookup = func(context.Context, int64) (int64, bool, error) {
		t.Fatal("invalid or pre-canceled invocation reached provider")
		return 0, false, nil
	}
	preCanceled, stop := context.WithCancel(context.Background())
	stop()
	expired, stopTimer := context.WithDeadline(context.Background(), time.Unix(1, 0))
	defer stopTimer()
	for _, test := range []struct {
		ctx  context.Context
		want error
	}{{nil, vm.ErrNilContext}, {preCanceled, context.Canceled}, {expired, context.DeadlineExceeded}} {
		result, err := reader.LookupStock(test.ctx, 2307, access)
		if result != (embedding.WarehouseStockResult{}) || err != test.want {
			t.Fatalf("pre-dispatch error returned %+v and %v, want %v", result, err, test.want)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered := make(chan context.Context, 1)
	access.Lookup = func(passed context.Context, sku int64) (int64, bool, error) {
		entered <- passed
		if sku != 2307 || passed != ctx {
			return 0, false, errors.New("unexpected lookup input")
		}
		<-passed.Done()
		return 99, true, nil
	}
	type outcome struct {
		result embedding.WarehouseStockResult
		err    error
	}
	launch := func(reader *embedding.WarehouseReader, ctx context.Context, access embedding.WarehouseStockAccess) <-chan outcome {
		finished := make(chan outcome, 1)
		go func() {
			result, err := reader.LookupStock(ctx, 2307, access)
			finished <- outcome{result, err}
		}()
		return finished
	}
	await := func(finished <-chan outcome) outcome {
		t.Helper()
		select {
		case result := <-finished:
			return result
		case <-time.After(5 * time.Second):
			t.Fatal("lookup did not complete")
			return outcome{}
		}
	}
	first := launch(reader, ctx, access)
	select {
	case passed := <-entered:
		if passed != ctx {
			t.Fatalf("adapter received context %v, want invocation context", passed)
		}
	case result := <-first:
		t.Fatalf("lookup ended before adapter entered: %+v", result)
	case <-time.After(5 * time.Second):
		t.Fatal("lookup never reached the adapter")
	}
	access.Lookup = func(context.Context, int64) (int64, bool, error) { return 9, true, nil }
	if result := await(launch(&copied, context.Background(), access)); result != (outcome{err: vm.ErrInstanceBusy}) {
		t.Fatalf("busy reader copy returned %+v", result)
	}
	want := outcome{result: embedding.WarehouseStockResult{Quantity: 9, Found: true}}
	if result := await(launch(independent, context.Background(), access)); result != want {
		t.Fatalf("independent reader returned %+v", result)
	}
	cancel()
	if result := await(first); result != (outcome{err: context.Canceled}) {
		t.Fatalf("canceled lookup returned %+v", result)
	}
	if result := await(launch(&copied, context.Background(), access)); result != want {
		t.Fatalf("reused reader returned %+v", result)
	}
}

func TestWarehouseStockOutputBudgetAndCleanupAfterAdapterPanic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "read.splash")
	if err := os.WriteFile(path, []byte(`module governed_read
use std/inventory

@sandbox(allow: [DB.read])
tool fn stock(sku: Int) needs DB.read -> Int? {
    println("audit")
    return inventory.lookup(sku)
}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	envelope, pin := stockEnvelope(t, path)
	limits := vm.DefaultLimits()
	limits.OutputBytes = 5
	reader := loadStockReader(t, envelope, pin, limits)
	ctx := context.Background()
	access := embedding.WarehouseStockAccess{Role: embedding.WarehouseStockReaderRole, GrantedSKU: 2307}
	access.Lookup = func(context.Context, int64) (int64, bool, error) {
		t.Fatal("overflowing output reached provider")
		return 0, false, nil
	}
	result, err := reader.LookupStock(ctx, 2307, access)
	requireVMError(t, err, vm.OutputLimit)
	if result != (embedding.WarehouseStockResult{}) {
		t.Fatalf("output limit returned result %+v", result)
	}

	limits.OutputBytes = 6 // The write includes the newline.
	reader = loadStockReader(t, envelope, pin, limits)
	const panicMessage = "synthetic callback panic"
	access.Lookup = func(context.Context, int64) (int64, bool, error) { panic(panicMessage) }
	func() {
		defer func() {
			if caught := recover(); caught != panicMessage {
				t.Fatalf("recovered %v, want trusted callback panic", caught)
			}
		}()
		_, _ = reader.LookupStock(ctx, 2307, access)
	}()
	access.Lookup = func(context.Context, int64) (int64, bool, error) { return 9, true, nil }
	for range 2 {
		result, err = reader.LookupStock(ctx, 2307, access)
		if result != (embedding.WarehouseStockResult{Quantity: 9, Found: true}) || err != nil {
			t.Fatalf("reused reader after panic returned %+v and %v", result, err)
		}
	}
}
