package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"gosplash.dev/splash/internal/compiler"
)

func runModulePreservation(t *testing.T, binary, base, head, verdict string, modules []compiler.AuthorityModuleID, properties ...string) (compiler.AuthorityPreservationResult, []byte) {
	t.Helper()
	identity := func(file string) string {
		_, checked := makeCheckReport(file)
		if checked.Identity == nil || checked.Verdict == nil || *checked.Verdict != "verified" {
			t.Fatalf("fixture did not verify: %+v", checked)
		}
		return checked.Identity.AnalysisID
	}
	payload, err := json.Marshal(map[string]any{
		"schemaVersion": 2, "scope": "modules", "modules": modules,
		"baseAnalysisId": identity(base), "headAnalysisId": identity(head), "preserve": properties,
	})
	if err != nil {
		t.Fatal(err)
	}
	contract := filepath.Join(t.TempDir(), "contract.json")
	if err := os.WriteFile(contract, payload, 0600); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(binary, "authority", "preserve", base, head, "--contract", contract, "--json")
	raw, err := command.CombinedOutput()
	if verdict == "preserved" && err != nil {
		t.Fatalf("preserving scoped edit failed: %v %s", err, raw)
	}
	if verdict != "preserved" {
		if failure, ok := err.(*exec.ExitError); !ok || failure.ExitCode() != 1 {
			t.Fatalf("scoped comparison must exit 1: %v %s", err, raw)
		}
	}
	var report compiler.AuthorityPreservationResult
	if json.Unmarshal(raw, &report) != nil || report.Verdict != verdict ||
		report.ContractID != fmt.Sprintf("splash-preservation-contract-v2:sha256:%x", sha256.Sum256(payload)) {
		t.Fatalf("incorrect scoped decision: %s", raw)
	}
	return report, raw
}

func TestAuthorityPreserveScopesDeclarationOwnershipAndUsesGlobalCalls(t *testing.T) {
	binary := buildSplashCLI(t)
	const contracts = "module stock\nfn reserve() needs DB.read -> Int { return 1 }\n"
	capture := func(primary, backup, alias, warehouseBody string) string {
		dir := t.TempDir()
		writeSplashFile(t, dir, "primary.splash", primary)
		writeSplashFile(t, dir, "backup.splash", backup)
		return writeSplashFile(t, dir, "main.splash", "module warehouse\nuse primary as "+alias+"\n"+
			"use backup as spare\nagent fn restock() needs DB.read -> Int { return "+warehouseBody+" }\n")
	}
	scope := []compiler.AuthorityModuleID{{Path: "primary.splash", Module: "stock"}}
	base := capture(contracts, contracts, "selected", "spare.reserve()")
	pure := capture("module stock\nfn reserve() needs DB.read -> Int { return 2 }\n",
		"module stock\nfn reserve() needs DB.read, DB.write -> Int { return 1 }\nfn pending(cb: fn() -> Int) -> Int { return cb() }\n",
		"alias_only", "1")
	report, _ := runModulePreservation(t, binary, base, pure, "preserved", scope,
		"declaredAuthority", "publicSignatures", "inferredEffects", "privilegedReachability")
	if len(report.Modules) != 1 || report.Modules[0].Module != scope[0] || !report.Modules[0].BasePresent || !report.Modules[0].HeadPresent {
		t.Fatalf("missing resolved scope evidence: %+v", report.Modules)
	}
	if !report.Comparison.InferredEffects.Complete || len(report.Comparison.DeclaredAuthority.Changes) != 0 {
		t.Fatal("unrelated same-named module affected the selected module")
	}
	inbound := capture(contracts, contracts, "selected", "selected.reserve()")
	report, raw := runModulePreservation(t, binary, base, inbound, "review_required", scope,
		"privilegedReachability", "gateFreeReachability")
	for _, projection := range []*compiler.PrivilegedReachabilityComparison{
		report.Comparison.PrivilegedReachability, report.Comparison.GateFreeReachability,
	} {
		if len(projection.Changes) != 1 || projection.Changes[0].Root.Module != "warehouse" ||
			projection.Changes[0].Target.Path != "primary.splash" || projection.Changes[0].Kind != "added" {
			t.Fatalf("incorrect inbound reachability evidence: %s", raw)
		}
	}
	moved := capture("module stock\nfn idle() {}\n", contracts, "selected", "spare.reserve()")
	report, raw = runModulePreservation(t, binary, base, moved, "review_required", scope, "declaredAuthority")
	found := false
	for _, row := range report.Comparison.DeclaredAuthority.Changes {
		found = found || (row.Kind == "removed" && row.Function.Path == "primary.splash" && row.Function.Name == "reserve")
	}
	if !found {
		t.Fatalf("moving the declaration outside protected ownership lost its removal: %s", raw)
	}
	renamed := capture("module stock_new\nfn reserve() needs DB.read -> Int { return 1 }\n",
		contracts, "selected", "spare.reserve()")
	report, _ = runModulePreservation(t, binary, base, renamed, "indeterminate", scope, "declaredAuthority")
	if report.Reason != "scope_unavailable" || len(report.Modules) != 1 ||
		!report.Modules[0].BasePresent || report.Modules[0].HeadPresent || report.Properties[0].Complete {
		t.Fatalf("unavailable protected module did not fail closed: %+v", report)
	}
	dir := t.TempDir()
	unimported := writeSplashFile(t, dir, "main.splash", "module warehouse\nfn begin() {}")
	writeSplashFile(t, dir, "primary.splash", contracts)
	report, _ = runModulePreservation(t, binary, base, unimported, "indeterminate", scope, "declaredAuthority")
	if report.Reason != "scope_unavailable" || report.Modules[0].HeadPresent {
		t.Fatalf("source outside the verified closure did not fail closed: %+v", report)
	}
}

func TestAuthorityPreserveScopesOperationMembershipByRootAndOwningModule(t *testing.T) {
	binary := buildSplashCLI(t)
	capture := func(primaryCall, protectedRoot string) string {
		dir := t.TempDir()
		writeSplashFile(t, dir, "backup.splash", "module suppliers\nuse std/ai\nfn advise() needs AI -> Int { return ai.prompt<Int>(\"backup quantities\") }\n")
		writeSplashFile(t, dir, "primary.splash", "module suppliers\nuse backup as spare\nuse std/ai\n"+
			"fn advise() needs AI -> Int { return "+primaryCall+" }\n"+
			"agent fn local() needs AI -> Int { return "+protectedRoot+" }\n")
		return writeSplashFile(t, dir, "main.splash", "module warehouse\nuse primary as selected\nuse backup as spare\n"+
			"agent fn quote() needs AI -> Int { selected.advise() return spare.advise() }\n")
	}
	base := capture("1", "2")
	head := capture("ai.prompt<Int>(\"primary quantities\")", "spare.advise()")
	scope := []compiler.AuthorityModuleID{{Path: "primary.splash", Module: "suppliers"}}
	report, raw := runModulePreservation(t, binary, base, head, "review_required", scope, "modeledOperationReachability")
	_, repeat := runModulePreservation(t, binary, base, head, "review_required", scope, "modeledOperationReachability")
	rows := report.Comparison.ModeledOperationReachability.Changes
	if !bytes.Equal(raw, repeat) || len(rows) != 2 ||
		rows[0].Root.Name != "quote" || rows[0].Function.Path != "primary.splash" ||
		rows[0].Owner == nil || *rows[0].Owner != scope[0] ||
		rows[1].Root.Name != "local" || rows[1].Function.Path != "backup.splash" || rows[1].Owner != nil {
		t.Fatalf("expected inbound operation ownership and outbound reachability: %s", raw)
	}
}

func TestAuthorityPreserveDetectsExternalApprovalChange(t *testing.T) {
	binary := buildSplashCLI(t)
	capture := func(extra string) string {
		dir := t.TempDir()
		writeSplashFile(t, dir, "inventory.splash", "module inventory\nfn reserve() needs DB.write {}")
		writeSplashFile(t, dir, "external.splash", `module external
use inventory as stock
approve fn operator() needs DB.write { stock.reserve() }
fn route() needs DB.write { operator() `+extra+` }
`)
		return writeSplashFile(t, dir, "main.splash", `module warehouse
use external
agent fn restock() needs DB.write { external.route() }
`)
	}
	scope := []compiler.AuthorityModuleID{{Path: "inventory.splash", Module: "inventory"}}
	report, raw := runModulePreservation(t, binary, capture(""), capture("stock.reserve()"), "review_required", scope,
		"requiredApprovalPaths", "gateFreeReachability")
	rows := report.Comparison.RequiredApprovalPaths.Changes
	if len(rows) != 1 || rows[0].Root.Name != "restock" ||
		rows[0].Target.Path != "inventory.splash" || rows[0].Approval.Path != "external.splash" ||
		rows[0].Kind != "removed" || rows[0].Bypass == nil || rows[0].Bypass.WitnessLength != 3 {
		t.Fatalf("lost cross-module approval path change: %s", raw)
	}
}

func TestAuthorityPreserveKeepsEquivalentApprovalRootsInTheirScopes(t *testing.T) {
	binary := buildSplashCLI(t)
	capture := func(extra string) string {
		dir := t.TempDir()
		writeSplashFile(t, dir, "external.splash", `module external
fn reserve() needs DB.write {}
approve fn operator() needs DB.write { reserve() }
fn route() needs DB.write { operator() `+extra+` }
`)
		writeSplashFile(t, dir, "inventory.splash", `module inventory
use external
agent fn local() needs DB.write { external.route() }
`)
		return writeSplashFile(t, dir, "main.splash", `module warehouse
use external
use inventory
agent fn outside() needs DB.write { external.route() }
`)
	}
	scope := []compiler.AuthorityModuleID{{Path: "inventory.splash", Module: "inventory"}}
	report, raw := runModulePreservation(t, binary, capture(""), capture("reserve()"), "review_required", scope,
		"requiredApprovalPaths")
	rows := report.Comparison.RequiredApprovalPaths.Changes
	if len(rows) != 1 || rows[0].Root.Name != "local" || rows[0].Target.Name != "reserve" || rows[0].Kind != "removed" {
		t.Fatalf("equivalent roots cross-contaminated scope-specific approval evidence: %s", raw)
	}
}

func TestAuthorityPreserveScopesExternalSignatureAndEffectEvidence(t *testing.T) {
	binary := buildSplashCLI(t)
	capture := func(typeOwner, implementation string) string {
		dir := t.TempDir()
		writeSplashFile(t, dir, "left.splash", "module identity\ntype Item { count: Int }")
		writeSplashFile(t, dir, "right.splash", "module identity\ntype Item { count: Int }")
		writeSplashFile(t, dir, "external.splash", "module external\nfn apply(cb: fn() -> Int) -> Int { return "+implementation+" }")
		writeSplashFile(t, dir, "inventory.splash", `module inventory
use left as first
use right as second
use external
fn lookup(item: `+typeOwner+`.Item) -> Int { return item.count }
fn execute(cb: fn() -> Int) -> Int { return external.apply(cb) }
`)
		return writeSplashFile(t, dir, "main.splash", "module warehouse\nuse inventory\nfn begin() {}")
	}
	scope := []compiler.AuthorityModuleID{{Path: "inventory.splash", Module: "inventory"}}
	base := capture("first", "1")
	report, raw := runModulePreservation(t, binary, base, capture("second", "1"), "review_required", scope, "publicSignatures")
	rows := report.Comparison.PublicSignatures.Changes
	if len(rows) != 1 || rows[0].Function.Name != "lookup" || rows[0].Kind != "modified" {
		t.Fatalf("lost checked external nominal change: %s", raw)
	}
	report, raw = runModulePreservation(t, binary, base, capture("second", "cb()"), "indeterminate", scope,
		"publicSignatures", "inferredEffects")
	gaps := report.Comparison.InferredEffects.Changes
	if report.Reason != "incomplete_evidence" || report.Properties[0].Status != "changed" ||
		report.Properties[1].Complete || len(gaps) != 1 || gaps[0].Function.Name != "execute" ||
		gaps[0].AfterGap == nil || gaps[0].AfterGap.Site.Path != "external.splash" {
		t.Fatalf("did not retain known change alongside relevant external gap: %s", raw)
	}
}

func TestAuthorityPreserveTracksIncomingContainmentEdges(t *testing.T) {
	binary := buildSplashCLI(t)
	capture := func(body string) string {
		dir := t.TempDir()
		writeSplashFile(t, dir, "inventory.splash", `@containment(agent: "read_only")
module inventory
fn quote() -> Int { return 1 }
`)
		writeSplashFile(t, dir, "supplier.splash", "module outside\nuse inventory as stock\nfn forward() -> Int { return stock.quote() }")
		return writeSplashFile(t, dir, "main.splash", "module warehouse\nuse supplier as supplier\nagent fn entry() -> Int { return "+body+" }")
	}
	target := compiler.AuthorityModuleID{Path: "inventory.splash", Module: "inventory"}
	root := compiler.AuthorityModuleID{Path: "main.splash", Module: "warehouse"}
	base, head := capture("1"), capture("supplier.forward()")
	for _, selected := range []compiler.AuthorityModuleID{target, root} {
		report, raw := runModulePreservation(t, binary, base, head, "review_required", []compiler.AuthorityModuleID{selected},
			"moduleContainment")
		if len(report.Comparison.ModuleContainment.Changes) != 1 ||
			report.Comparison.ModuleContainment.Changes[0].Module != target ||
			!bytes.Contains(raw, []byte(`"kind":"incoming_added"`)) ||
			!bytes.Contains(raw, []byte(`"caller":{"path":"supplier.splash","module":"outside","name":"forward"}`)) {
			t.Fatalf("lost incoming containment evidence for %s: %s", selected.Module, raw)
		}
	}
}

func TestAuthorityPreserveTracksCheckedToolReturnFieldBoundaries(t *testing.T) {
	binary := buildSplashCLI(t)
	capture := func(label, publish string) string {
		dir := t.TempDir()
		writeSplashFile(t, dir, "inventory.splash", "module inventory\ntype Receipt { "+label+" amount: Int }")
		return writeSplashFile(t, dir, "main.splash", "module warehouse\nuse inventory as stock\n"+
			publish+"fn receipt(value: stock.Receipt) -> stock.Receipt { return value }")
	}
	base, exposed, relabeled := capture("", ""), capture("", "tool "), capture("@internal", "tool ")
	scope := []compiler.AuthorityModuleID{{Path: "inventory.splash", Module: "inventory"}}
	report, raw := runModulePreservation(t, binary, base, exposed, "review_required", scope, "fieldClassifications")
	if len(report.Comparison.FieldClassifications.Changes) != 1 ||
		!bytes.Contains(raw, []byte(`"kind":"tool_return_added"`)) ||
		!bytes.Contains(raw, []byte(`"tool":{"path":"main.splash","module":"warehouse","name":"receipt"}`)) {
		t.Fatalf("lost exposure of protected field by an external tool: %s", raw)
	}
	scope[0] = compiler.AuthorityModuleID{Path: "main.splash", Module: "warehouse"}
	report, raw = runModulePreservation(t, binary, exposed, relabeled, "review_required", scope, "fieldClassifications")
	if len(report.Comparison.FieldClassifications.Changes) != 1 ||
		!bytes.Contains(raw, []byte(`"kind":"tool_return_modified"`)) ||
		!bytes.Contains(raw, []byte(`"before":"public","after":"internal"`)) {
		t.Fatalf("lost external classification change in protected tool return: %s", raw)
	}
}

func TestAuthorityPreserveComparesTheFullReturnBoundaryOfAProtectedType(t *testing.T) {
	binary := buildSplashCLI(t)
	capture := func(label string) string {
		dir := t.TempDir()
		writeSplashFile(t, dir, "outside.splash", "module outside\ntype Line { "+label+" amount: Int }")
		writeSplashFile(t, dir, "inventory.splash", "module inventory\nuse outside\ntype Receipt { line: outside.Line }")
		return writeSplashFile(t, dir, "main.splash", "module warehouse\nuse inventory as stock\n"+
			"tool fn receipt(value: stock.Receipt) -> stock.Receipt { return value }")
	}
	scope := []compiler.AuthorityModuleID{{Path: "inventory.splash", Module: "inventory"}}
	report, raw := runModulePreservation(t, binary, capture(""), capture("@internal"), "review_required", scope,
		"fieldClassifications")
	rows := report.Comparison.FieldClassifications.Changes
	if len(rows) != 1 || rows[0].Field.Path != "outside.splash" || rows[0].Kind != "tool_return_modified" {
		t.Fatalf("lost a nested external field exposed through a protected type: %s", raw)
	}
}
