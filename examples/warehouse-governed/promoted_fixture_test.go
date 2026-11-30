package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gosplash.dev/splash/examples/warehouse-governed/internal/warehouse"
	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/compiler"
	"gosplash.dev/splash/internal/vm"
)

func TestPromotedFixtureCLI(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "warehouse-oracle")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	if output, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build oracle: %v\n%s", err, output)
	}
	var expected bytes.Buffer
	if err := grade(".", &expected); err != nil {
		t.Fatal(err)
	}
	artifacts := compilePromotedArtifacts(t)
	undecodableRead := []byte("invalid portable Warehouse test frame")
	for _, test := range []struct {
		name         string
		editReceipts func(map[string]any, map[string]any)
		editEnvelope func(map[string][]byte)
		editInput    func([]byte) []byte
		pin          string
		want         string
	}{
		{name: "matches exact source transcript without source files"},
		{name: "additive promotion evidence", editReceipts: func(hosted, local map[string]any) {
			hosted["observations"] = map[string]any{"fixture": "Warehouse"}
			local["oracle"].(map[string]any)["fixtureVersion"] = 1
		}},
		{name: "wrong receipt pin", pin: strings.Repeat("0", 64), want: "hosted promotion receipt digest mismatch"},
		{name: "malformed receipt pin", pin: "not-hex", want: "invalid hosted promotion receipt SHA-256"},
		{name: "pin cannot come from the envelope", editEnvelope: func(data map[string][]byte) {
			data["receiptSha256"] = fmt.Appendf(nil, "%x", sha256.Sum256(data["hostedReceipt"]))
		}, want: "invalid promoted fixture envelope"},
		{name: "missing local receipt", editEnvelope: func(data map[string][]byte) {
			delete(data, "localReceipt")
		}, want: "invalid promoted fixture envelope"},
		{name: "different local receipt bytes", editEnvelope: func(data map[string][]byte) {
			data["localReceipt"] = append(data["localReceipt"], '\n')
		}, want: "local promotion receipt digest mismatch"},
		{name: "different candidate", editReceipts: func(_, local map[string]any) {
			local["candidateCommit"] = strings.Repeat("9", 40)
		}, want: "promotion candidate mismatch"},
		{name: "different integration identity", editReceipts: func(hosted, _ map[string]any) {
			hosted["origins"].(map[string]any)["shortage"].(map[string]any)["integrationId"] =
				"splash-governed-vm-integration-v1:sha256:" + strings.Repeat("9", 64)
		}, want: "promoted shortage integration mismatch"},
		{name: "unsupported format", editReceipts: func(_, local map[string]any) {
			local["artifacts"].(map[string]any)["commit"].(map[string]any)["artifact"].(map[string]any)["formatVersion"] = 2
		}, want: "invalid promoted commit artifact record"},
		{name: "wrong role", editReceipts: func(_, local map[string]any) {
			local["artifacts"].(map[string]any)["commit"].(map[string]any)["artifact"].(map[string]any)["selection"] = map[string]any{"entry": "shortage.splash"}
		}, want: "invalid promoted commit artifact record"},
		{name: "changed staged bytes", editEnvelope: func(data map[string][]byte) {
			data["shortage"][len(data["shortage"])-1] ^= 1
		}, want: "promoted shortage artifact digest mismatch"},
		{name: "every digest is checked before decoding", editReceipts: func(_, local map[string]any) {
			artifact := local["artifacts"].(map[string]any)["read"].(map[string]any)["artifact"].(map[string]any)
			artifact["size"] = len(undecodableRead)
			artifact["digest"] = fmt.Sprintf("sha256:%x", sha256.Sum256(undecodableRead))
		}, editEnvelope: func(data map[string][]byte) {
			data["read"] = undecodableRead
			data["shortage"][len(data["shortage"])-1] ^= 1
		}, want: "promoted shortage artifact digest mismatch"},
		{name: "different graded transcript", editReceipts: func(_, local map[string]any) {
			local["oracle"].(map[string]any)["transcriptDigest"] = "sha256:" + strings.Repeat("8", 64)
		}, want: "promoted Warehouse transcript digest mismatch"},
		{name: "trailing envelope", editInput: func(data []byte) []byte {
			return append(data, []byte(" {}")...)
		}, want: "invalid promoted fixture envelope"},
		{name: "input limit", editInput: func(_ []byte) []byte {
			return bytes.Repeat([]byte(" "), 2<<20)
		}, want: "promoted fixture input exceeds"},
	} {
		t.Run(test.name, func(t *testing.T) {
			data, pin := promotedTestEnvelope(t, artifacts, expected.Bytes(), test.editReceipts)
			if test.editEnvelope != nil {
				test.editEnvelope(data)
			}
			if test.pin != "" {
				pin = test.pin
			}
			input, err := json.Marshal(data)
			if err != nil {
				t.Fatal(err)
			}
			if test.editInput != nil {
				input = test.editInput(input)
			}
			cmd := exec.Command(binary, "--promoted-fixture", "--receipt-sha256", pin)
			cmd.Dir = t.TempDir()
			cmd.Env = append(os.Environ(), "PATH=")
			cmd.Stdin = bytes.NewReader(input)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			output, err := cmd.Output()
			if test.want == "" {
				if err != nil || stderr.Len() != 0 || !bytes.Equal(output, expected.Bytes()) {
					t.Fatalf("unexpected promoted oracle result: %v stderr=%q stdout=%q", err, &stderr, output)
				}
			} else if err == nil || len(output) != 0 || !strings.Contains(stderr.String(), test.want) {
				t.Fatalf("unexpected promotion rejection: %v stderr=%q stdout=%q", err, &stderr, output)
			}
		})
	}
}

func TestPromotedFixtureOwnsPreparedPrograms(t *testing.T) {
	var source bytes.Buffer
	if err := grade(".", &source); err != nil {
		t.Fatal(err)
	}
	files, pin := promotedTestEnvelope(t, compilePromotedArtifacts(t), source.Bytes(), nil)
	envelope, err := json.Marshal(files)
	if err != nil {
		t.Fatal(err)
	}
	promoted, err := warehouse.LoadPromotedFixture(bytes.NewReader(envelope), pin)
	if err != nil {
		t.Fatal(err)
	}
	clear(envelope)
	if got, want := promoted.TranscriptDigest(), fmt.Sprintf("sha256:%x", sha256.Sum256(source.Bytes())); got != want {
		t.Fatalf("transcript digest = %q, want %q", got, want)
	}
	for range 2 {
		var output bytes.Buffer
		if err := gradeArtifactPrograms(promoted, &output); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(output.Bytes(), source.Bytes()) {
			t.Fatalf("prepared fixture output = %q, want %q", &output, &source)
		}
	}
}

func TestPromotedFixtureReservationTargets(t *testing.T) {
	artifacts := compilePromotedArtifacts(t)
	load := func(revision string) (*warehouse.PromotedFixture, [sha256.Size]byte) {
		t.Helper()
		files, pin := promotedTestEnvelope(t, artifacts, []byte("fixture transcript"), func(hosted, _ map[string]any) {
			hosted["promotionRevision"] = revision
		})
		envelope, err := json.Marshal(files)
		if err != nil {
			t.Fatal(err)
		}
		fixture, err := warehouse.LoadPromotedFixture(bytes.NewReader(envelope), pin)
		if err != nil {
			t.Fatal(err)
		}
		return fixture, sha256.Sum256(files["hostedReceipt"])
	}
	revision := strings.Repeat("c", 40)
	fixture, receiptDigest := load(revision)
	commit, err := fixture.NewCommitRuntime(io.Discard, limits)
	if err != nil {
		t.Fatal(err)
	}
	shortage, err := fixture.NewShortageRuntime(io.Discard, limits)
	if err != nil {
		t.Fatal(err)
	}
	otherFixture, _ := load(strings.Repeat("d", 40))
	other, err := otherFixture.NewCommitRuntime(io.Discard, limits)
	if err != nil {
		t.Fatal(err)
	}
	lines := []vm.ReservationRequest{{SKU: 2307, Quantity: 3}, {SKU: 1412, Quantity: 4}}
	access, err := authorize(commit, lines, []int64{2307, 1412}, "fixture-invocation")
	if err != nil {
		t.Fatal(err)
	}
	stock, err := vm.NewReservationBatchStock(map[int64]int64{2307: 9, 1412: 10})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	access.Reserve = func(request vm.ReservationBatchRequest) (vm.ReservationBatchResult, error) {
		calls++
		return stock.Reserve(request)
	}
	for _, runtime := range []*vm.Runtime{shortage, other} {
		var fault *vm.Error
		if err := runtime.RunMainWithHost(vm.HostAccess{ReservationBatch: access}); !errors.As(err, &fault) ||
			fault.Code != vm.HostOperationDenied || fault.Detail != "inventory.reserve_batch approval does not match the artifact target" || calls != 0 {
			t.Fatalf("different promoted target: calls = %d, error = %v", calls, err)
		}
	}
	reloadedFixture, _ := load(revision)
	reloaded, err := reloadedFixture.NewCommitRuntime(io.Discard, limits)
	if err != nil {
		t.Fatal(err)
	}
	if err := reloaded.RunMainWithHost(vm.HostAccess{ReservationBatch: access}); err != nil {
		t.Fatal(err)
	}
	quantities, receipt := stock.Snapshot()
	if calls != 1 || receipt.ID != 1 || quantities[2307] != 6 || quantities[1412] != 6 {
		t.Fatalf("matching promoted target: calls = %d, receipt = %+v, stock = %v", calls, receipt, quantities)
	}

	for _, test := range []struct {
		role    string
		runtime *vm.Runtime
		lines   []vm.ReservationRequest
	}{
		{"commit", commit, lines},
		{"shortage", shortage, []vm.ReservationRequest{{SKU: 2307, Quantity: 2}, {SKU: 1412, Quantity: 8}}},
	} {
		t.Run("exact measured "+test.role, func(t *testing.T) {
			raw := artifacts[test.role]
			program, err := bytecode.DecodeGovernedApplication(bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			measured, err := vm.NewPromotedReservationBatchRuntime(program, io.Discard, limits,
				receiptDigest, test.role, sha256.Sum256(raw))
			if err != nil {
				t.Fatal(err)
			}
			access, err := authorize(measured, test.lines, []int64{2307, 1412}, "measured-target")
			if err != nil {
				t.Fatal(err)
			}
			dispatches := 0
			access.Reserve = func(vm.ReservationBatchRequest) (vm.ReservationBatchResult, error) {
				dispatches++
				return vm.ReservationBatchResult{Outcome: vm.ReservationInsufficientStock}, nil
			}
			if err := test.runtime.RunMainWithHost(vm.HostAccess{ReservationBatch: access}); err != nil || dispatches != 1 {
				t.Fatalf("measured target: dispatches = %d, error = %v", dispatches, err)
			}
		})
	}
}

func compilePromotedArtifacts(t *testing.T) map[string][]byte {
	t.Helper()
	artifacts := make(map[string][]byte, 3)
	for _, role := range []string{"read", "commit", "shortage"} {
		verified, err := capture(".", role+".splash")
		if err != nil {
			t.Fatal(err)
		}
		if role == "read" {
			artifacts[role], err = verified.EmitGovernedVMTool(compiler.AuthorityFunctionID(readDeclaration))
		} else {
			artifacts[role], err = verified.EmitGovernedVM()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return artifacts
}

func TestPromotionReceiptProjection(t *testing.T) {
	data, _ := promotedTestEnvelope(t, compilePromotedArtifacts(t), []byte("fixture transcript"), nil)
	for _, test := range []struct {
		name, old, new, want string
		local                bool
	}{
		{"exact hosted name", `"schemaVersion":1`, `"SchemaVersion":1`, "invalid hosted promotion receipt", false},
		{"exact tool name", `"module":"governed_read"`, `"Module":"governed_read"`, "invalid promoted read artifact record", true},
		{"duplicate hosted field", `"schemaVersion":1`, `"schemaVersion":1,"schemaVersion":1`, "invalid hosted promotion receipt", false},
		{"duplicate artifact field", `"formatVersion":1`, `"formatVersion":1,"formatVersio\u006e":1`, "invalid local promotion receipt", true},
		{"duplicate additional field", `"promotionBranch":"main"`, `"notes":[{"label":true,"label":true}]`, "invalid hosted promotion receipt", false},
		{"invalid UTF-8", `"promotionBranch":"main"`, "\"notes\":\"\xff\"", "invalid hosted promotion receipt", false},
		{"unpaired Unicode escape", `"promotionBranch":"main"`, `"notes":"\ud800"`, "invalid hosted promotion receipt", false},
		{"valid additional fields", `"promotionBranch":"main"`, `"notes":[{"label":"工場 \ud83d\udee0 �","literal":"\\ud800"},42,null]`, "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			hosted, local := data["hostedReceipt"], data["localReceipt"]
			if test.local {
				updated := bytes.Replace(local, []byte(test.old), []byte(test.new), 1)
				if bytes.Equal(updated, local) {
					t.Fatal("local fixture did not change")
				}
				oldDigest, newDigest := sha256.Sum256(local), sha256.Sum256(updated)
				hosted = bytes.Replace(hosted, fmt.Appendf(nil, "%x", oldDigest), fmt.Appendf(nil, "%x", newDigest), 1)
				local = updated
			} else {
				updated := bytes.Replace(hosted, []byte(test.old), []byte(test.new), 1)
				if bytes.Equal(updated, hosted) {
					t.Fatal("hosted fixture did not change")
				}
				hosted = updated
			}
			files := maps.Clone(data)
			files["hostedReceipt"], files["localReceipt"] = hosted, local
			envelope, err := json.Marshal(files)
			if err != nil {
				t.Fatal(err)
			}
			pin := fmt.Sprintf("%x", sha256.Sum256(hosted))
			fixture, err := warehouse.LoadPromotedFixture(bytes.NewReader(envelope), pin)
			if test.want == "" {
				if fixture == nil || err != nil {
					t.Fatalf("fixture = %v, admission error = %v", fixture, err)
				}
			} else if fixture != nil || err == nil || err.Error() != test.want {
				t.Fatalf("fixture = %v, admission error = %v, want %q", fixture, err, test.want)
			}
		})
	}
}

func promotedTestEnvelope(t *testing.T, artifacts map[string][]byte, transcript []byte, edit func(map[string]any, map[string]any)) (map[string][]byte, string) {
	t.Helper()
	bareDigest := strings.Repeat("a", 64)
	commit := strings.Repeat("b", 40)
	local := map[string]any{
		"schemaVersion": 1, "candidateRepository": "https://github.com/example/warehouse", "candidateRef": "refs/heads/integration", "candidateCommit": commit,
		"oracle": map[string]any{"kind": "warehouse-governed-artifact-fixture", "transcriptDigest": fmt.Sprintf("sha256:%x", sha256.Sum256(transcript)),
			"graderDigest": "sha256:" + bareDigest, "image": "alpine@sha256:" + bareDigest},
	}
	hosted := map[string]any{
		"schemaVersion": 1, "candidateRepository": local["candidateRepository"], "candidateRef": local["candidateRef"], "candidateCommit": commit,
		"candidateRepositoryId": 29, "promotionRepository": "example/promotion", "promotionRepositoryId": 30,
		"promotionBranch": "main", "promotionRevision": strings.Repeat("c", 40), "promotionPolicySha256": bareDigest,
	}
	data, roles, origins := map[string][]byte{}, map[string]any{}, map[string]any{}
	for index, role := range []string{"read", "commit", "shortage"} {
		raw := artifacts[role]
		data[role] = bytes.Clone(raw)
		selection := map[string]any{"entry": role + ".splash"}
		if role == "read" {
			selection["tool"] = map[string]any{"path": "read.splash", "module": "governed_read", "name": "stock"}
		}
		roleDigest := strings.Repeat(string(rune('1'+index)), 64)
		integration := "splash-governed-vm-integration-v1:sha256:" + roleDigest
		reviewer := "example/review-" + role
		roles[role] = map[string]any{
			"integrationId": integration, "buildReceiptId": "splash-governed-vm-build-v1:sha256:" + roleDigest,
			"verificationId":      "splash-verification-v1:sha256:" + roleDigest,
			"contractId":          "splash-preservation-contract-v1:sha256:" + roleDigest,
			"candidateAnalysisId": "splash-analysis-v1:sha256:" + roleDigest,
			"candidateSourceId":   "splash-source-v1:sha256:" + roleDigest,
			"entry":               "fixture/" + role + ".splash", "baselineCommit": commit, "reviewRepository": reviewer, "reviewRevision": commit,
			"sourcePolicySha256": bareDigest, "signerPolicySha256": bareDigest, "verifierSha256": bareDigest, "buildProfileSha256": bareDigest,
			"reviewVerdict": "preserved", "artifact": map[string]any{"name": role + ".spb", "kind": "splash-vm-governed-bytecode",
				"formatVersion": 1, "profile": 2, "selection": selection, "size": len(raw),
				"digest": fmt.Sprintf("sha256:%x", sha256.Sum256(raw)), "artifactId": "splash-governed-vm-artifact-v1:sha256:" + roleDigest},
		}
		origins[role] = map[string]any{
			"integrationId": integration, "reviewRepository": reviewer, "reviewRevision": commit, "reviewBranch": "main",
			"reviewRepositoryId": 15 + index, "workflowId": 21 + index, "runId": 41 + index, "artifactId": 51 + index,
			"archiveDigest": "sha256:" + roleDigest, "archiveSize": 9000, "originPolicySha256": roleDigest,
		}
	}
	local["artifacts"], hosted["origins"] = roles, origins
	if edit != nil {
		edit(hosted, local)
	}
	marshal := func(fields map[string]any) []byte {
		raw, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		return append(raw, '\n')
	}
	local["promotionId"] = fmt.Sprintf("splash-governed-warehouse-promotion-v1:sha256:%x", sha256.Sum256(marshal(local)))
	data["localReceipt"] = marshal(local)
	hosted["localPromotionId"] = local["promotionId"]
	hosted["localReceiptSha256"] = fmt.Sprintf("%x", sha256.Sum256(data["localReceipt"]))
	hosted["hostedPromotionId"] = fmt.Sprintf("splash-hosted-warehouse-promotion-v1:sha256:%x", sha256.Sum256(marshal(hosted)))
	data["hostedReceipt"] = marshal(hosted)
	return data, fmt.Sprintf("%x", sha256.Sum256(data["hostedReceipt"]))
}
