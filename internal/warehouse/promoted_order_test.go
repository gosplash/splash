package warehouse

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/compiler"
	"gosplash.dev/splash/internal/vm"
)

type typedOrderEvidence struct {
	hosted, local, origin, record, artifact, selection, tool map[string]any
}

func promotedOrderArtifact(t *testing.T, name string, typed bool) []byte {
	t.Helper()
	program, diagnostics, err := compiler.Analyze(filepath.Join("..", "..", "examples", "warehouse-governed", name))
	if err != nil || len(diagnostics) != 0 {
		t.Fatalf("analyze %s: %v, %v", name, diagnostics, err)
	}
	verified, _, err := compiler.Verify(program)
	if err != nil {
		t.Fatal(err)
	}
	var artifact []byte
	if typed {
		artifact, err = verified.EmitGovernedVMBatchTool(compiler.AuthorityFunctionID{
			Path: name, Module: "governed_order", Name: "commit_order",
		})
	} else {
		artifact, err = verified.EmitGovernedVM()
	}
	if err != nil {
		t.Fatal(err)
	}
	return artifact
}

func typedOrderEnvelope(t *testing.T, artifact []byte, change func(*typedOrderEvidence)) ([]byte, [sha256.Size]byte) {
	t.Helper()
	hosted := map[string]any{
		"schemaVersion": 2, "candidateRepository": "https://github.com/example/warehouse",
		"candidateRef": "refs/heads/integration", "candidateCommit": strings.Repeat("a", 40),
	}
	local := map[string]any{
		"schemaVersion": 1, "candidateRepository": hosted["candidateRepository"],
		"candidateRef": hosted["candidateRef"], "candidateCommit": hosted["candidateCommit"],
		"oracle": map[string]any{
			"kind": "warehouse-governed-typed-order-fixture", "transcriptDigest": "sha256:" + strings.Repeat("b", 64),
		},
	}
	origin := map[string]any{"integrationId": "splash-governed-vm-integration-v1:sha256:" + strings.Repeat("c", 64)}
	tool := map[string]any{"path": "commit_order.splash", "module": "governed_order", "name": "commit_order"}
	selection := map[string]any{"entry": "commit_order.splash", "tool": tool}
	metadata := map[string]any{
		"name": "commit.spb", "kind": "splash-vm-governed-bytecode", "formatVersion": 1, "profile": 3,
		"selection": selection, "size": len(artifact), "digest": fmt.Sprintf("sha256:%x", sha256.Sum256(artifact)),
	}
	record := map[string]any{"integrationId": origin["integrationId"], "artifact": metadata}
	hosted["origins"] = map[string]any{"commit": origin}
	local["artifacts"] = map[string]any{"commit": record}
	evidence := typedOrderEvidence{hosted: hosted, local: local, origin: origin, record: record,
		artifact: metadata, selection: selection, tool: tool}
	if change != nil {
		change(&evidence)
	}

	canonical := func(value any) []byte {
		t.Helper()
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return append(encoded, '\n')
	}
	if _, exists := local["promotionId"]; !exists {
		local["promotionId"] = fmt.Sprintf("splash-governed-warehouse-typed-order-promotion-v1:sha256:%x",
			sha256.Sum256(canonical(local)))
	}
	localRaw := canonical(local)
	if _, exists := hosted["localPromotionId"]; !exists {
		hosted["localPromotionId"] = local["promotionId"]
	}
	if _, exists := hosted["localReceiptSha256"]; !exists {
		hosted["localReceiptSha256"] = fmt.Sprintf("%x", sha256.Sum256(localRaw))
	}
	if _, exists := hosted["hostedPromotionId"]; !exists {
		hosted["hostedPromotionId"] = fmt.Sprintf("splash-hosted-warehouse-typed-order-promotion-v1:sha256:%x",
			sha256.Sum256(canonical(hosted)))
	}
	hostedRaw := canonical(hosted)
	envelope := canonical(map[string][]byte{"hostedReceipt": hostedRaw, "localReceipt": localRaw, "commit": artifact})
	return envelope, sha256.Sum256(hostedRaw)
}

func TestLoadPromotedTypedOrderRuntimeBindsExactEvidence(t *testing.T) {
	artifact := promotedOrderArtifact(t, "commit_order.splash", true)
	envelope, hostedDigest := typedOrderEnvelope(t, artifact, nil)
	runtime, err := LoadPromotedTypedOrderRuntime(bytes.NewReader(envelope), fmt.Sprintf("%x", hostedDigest),
		io.Discard, vm.Limits{Instructions: 4096, Frames: 12})
	if err != nil {
		t.Fatal(err)
	}
	clear(envelope)
	target, ok := runtime.DurableReservationTarget()
	want := vm.DurableReservationTarget{
		ReceiptDigest: hostedDigest, Role: "commit", ArtifactDigest: sha256.Sum256(artifact),
	}
	if !ok || target != want {
		t.Fatalf("admitted target = %+v, %t, want %+v", target, ok, want)
	}
	app, disposition, err := runtime.InvokeReservationBatchToolContext(t.Context(), [2]vm.ReservationRequest{
		{SKU: 2307, Quantity: 3}, {SKU: 1412, Quantity: 4},
	}, vm.DurableReservationBatchAccess{})
	if err == nil || app.Present || disposition != (vm.DurableReservationBatchDisposition{}) {
		t.Fatalf("unapproved invocation returned %+v, %+v, %v", app, disposition, err)
	}
}

func TestLoadPromotedTypedOrderRuntimeRejectsMismatchedEvidence(t *testing.T) {
	artifact := promotedOrderArtifact(t, "commit_order.splash", true)
	legacy := promotedOrderArtifact(t, "commit.splash", false)
	for _, test := range []struct {
		name     string
		change   func(*typedOrderEvidence)
		artifact []byte
		reason   string
	}{
		{name: "old hosted schema", change: func(e *typedOrderEvidence) { e.hosted["schemaVersion"] = 1 },
			reason: "invalid typed hosted promotion receipt"},
		{name: "old hosted identity", change: func(e *typedOrderEvidence) {
			e.hosted["hostedPromotionId"] = "splash-hosted-warehouse-promotion-v1:sha256:" + strings.Repeat("a", 64)
		},
			reason: "invalid typed hosted promotion receipt"},
		{name: "old local identity", change: func(e *typedOrderEvidence) {
			e.local["promotionId"] = "splash-governed-warehouse-promotion-v1:sha256:" + strings.Repeat("a", 64)
		},
			reason: "invalid typed hosted promotion receipt"},
		{name: "wrong local identity", change: func(e *typedOrderEvidence) {
			e.hosted["localPromotionId"] = "splash-governed-warehouse-typed-order-promotion-v1:sha256:" + strings.Repeat("a", 64)
		},
			reason: "invalid typed local promotion receipt"},
		{name: "wrong local bytes", change: func(e *typedOrderEvidence) { e.hosted["localReceiptSha256"] = strings.Repeat("a", 64) },
			reason: "local promotion receipt digest mismatch"},
		{name: "wrong candidate", change: func(e *typedOrderEvidence) { e.local["candidateCommit"] = strings.Repeat("d", 40) },
			reason: "promotion candidate mismatch"},
		{name: "extra origin", change: func(e *typedOrderEvidence) { e.hosted["origins"].(map[string]any)["read"] = e.origin },
			reason: "invalid typed hosted promotion receipt"},
		{name: "wrong integration", change: func(e *typedOrderEvidence) {
			e.record["integrationId"] = "splash-governed-vm-integration-v1:sha256:" + strings.Repeat("d", 64)
		},
			reason: "promoted commit integration mismatch"},
		{name: "wrong declared profile", change: func(e *typedOrderEvidence) { e.artifact["profile"] = bytecode.GovernedArtifactProfile },
			reason: "invalid promoted typed commit artifact record"},
		{name: "wrong declared tool", change: func(e *typedOrderEvidence) { e.tool["name"] = "stock" },
			reason: "invalid promoted typed commit artifact record"},
		{name: "wrong declared artifact digest", change: func(e *typedOrderEvidence) { e.artifact["digest"] = "sha256:" + strings.Repeat("c", 64) },
			reason: "promoted commit artifact digest mismatch"},
		{name: "legacy artifact behind typed record", artifact: legacy, reason: "SPLASH_VM_INVALID_BYTECODE"},
	} {
		t.Run(test.name, func(t *testing.T) {
			raw := test.artifact
			if raw == nil {
				raw = artifact
			}
			envelope, hostedDigest := typedOrderEnvelope(t, raw, test.change)
			runtime, err := LoadPromotedTypedOrderRuntime(bytes.NewReader(envelope), fmt.Sprintf("%x", hostedDigest),
				io.Discard, vm.Limits{Instructions: 4096, Frames: 12})
			if runtime != nil || err == nil || !strings.Contains(err.Error(), test.reason) {
				t.Fatalf("admission = %v, %v, want %q", runtime, err, test.reason)
			}
		})
	}
}

func TestLoadPromotedTypedOrderRuntimeRequiresBoundedExactEnvelope(t *testing.T) {
	artifact := promotedOrderArtifact(t, "commit_order.splash", true)
	envelope, hostedDigest := typedOrderEnvelope(t, artifact, nil)
	conventionalPin := fmt.Sprintf("%x", hostedDigest)
	for _, test := range []struct {
		name string
		data []byte
		pin  string
	}{
		{name: "wrong raw digest", data: envelope, pin: strings.Repeat("0", 64)},
		{name: "uppercase raw digest", data: envelope, pin: strings.ToUpper(conventionalPin)},
		{name: "extra artifact", data: bytes.Replace(envelope, []byte(`{"commit"`), []byte(`{"read":"eA==","commit"`), 1), pin: conventionalPin},
		{name: "duplicate artifact", data: bytes.Replace(envelope, []byte(`{"commit"`), []byte(`{"commit":"eA==","commit"`), 1), pin: conventionalPin},
		{name: "oversized payload", data: bytes.Repeat([]byte(" "), 600*1024), pin: conventionalPin},
	} {
		t.Run(test.name, func(t *testing.T) {
			runtime, err := LoadPromotedTypedOrderRuntime(bytes.NewReader(test.data), test.pin, io.Discard,
				vm.Limits{Instructions: 4096, Frames: 12})
			if runtime != nil || err == nil {
				t.Fatalf("unexpected admission %v, %v", runtime, err)
			}
		})
	}
}
