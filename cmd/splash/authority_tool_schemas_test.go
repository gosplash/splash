package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os/exec"
	"testing"
)

type testToolSchemas struct {
	Status        string
	Complete      bool
	Changes       []json.RawMessage
	Uncertainties []json.RawMessage
}

func readTestToolSchemas(t *testing.T, binary, base, head string) (testToolSchemas, testAuthorityPathsReport) {
	t.Helper()
	report, raw := runTestAuthorityPaths(t, binary, base, head)
	var wire struct {
		Comparison struct{ ToolInputSchemas *testToolSchemas }
	}
	if err := json.Unmarshal(raw, &wire); err != nil || wire.Comparison.ToolInputSchemas == nil {
		t.Fatalf("missing tool input schema comparison: %v, %s", err, raw)
	}
	return *wire.Comparison.ToolInputSchemas, report
}

func TestAuthorityDiffTracksToolInputConstraints(t *testing.T) {
	binary := buildSplashCLI(t)
	writeCapture := func(variants, params, extra string) string {
		return writeSplashFile(t, t.TempDir(), "main.splash", fmt.Sprintf(`module warehouse
enum State {
%s
}
tool fn quote(%s) -> Int { return 1 }
%s
`, variants, params, extra))
	}
	const oldVariants = "Available\nBackordered"
	const reordered = "Backordered\nAvailable"
	const newVariants = "Available\nAwaitingStock"
	const params = "states: List<List<State>>, quantity: Int"
	const extra = "enum Payload { Item(Int) }\ntool fn unsupported(value: Payload) -> Int { return 1 }"

	base := writeCapture(oldVariants, params, "")
	changed := writeCapture(newVariants, params, "")
	schemas, report := readTestToolSchemas(t, binary, base, changed)
	if report.Base.Verdict != "verified" || report.Head.Verdict != "verified" ||
		report.Comparison.ToolDeclarations.Status != "unchanged" || report.Comparison.PublicSignatures.Status != "unchanged" {
		t.Fatalf("unexpected declaration or signature change: %+v", report.Comparison)
	}
	const modified = `{"function":{"path":"main.splash","module":"warehouse","name":"quote"},"kind":"modified","before":{"type":"object","properties":{"quantity":{"type":"integer"},"states":{"type":"array","items":{"type":"array","items":{"type":"string","enum":["Available","Backordered"]}}}},"required":["quantity","states"]},"after":{"type":"object","properties":{"quantity":{"type":"integer"},"states":{"type":"array","items":{"type":"array","items":{"type":"string","enum":["Available","AwaitingStock"]}}}},"required":["quantity","states"]}}`
	if schemas.Status != "changed" || !schemas.Complete || len(schemas.Changes) != 1 || string(schemas.Changes[0]) != modified {
		t.Fatalf("incorrect nested schema delta: %+v", schemas)
	}
	reorderedHead := writeCapture(reordered, "\n /// Order quantity\n quantity: Int, states: List<List<State>>", "")
	schemas, _ = readTestToolSchemas(t, binary, base, reorderedHead)
	if schemas.Status != "unchanged" || !schemas.Complete || len(schemas.Changes) != 0 {
		t.Fatalf("set order changed the input constraints: %+v", schemas)
	}
	optional := writeCapture(oldVariants, params+" = 1", "")
	schemas, _ = readTestToolSchemas(t, binary, base, optional)
	if schemas.Status != "changed" || len(schemas.Changes) != 1 || !bytes.Contains(schemas.Changes[0], []byte(`"required":["states"]`)) {
		t.Fatalf("default did not change requiredness: %+v", schemas)
	}
	const gap = `{"function":{"path":"main.splash","module":"warehouse","name":"unsupported"},"baseUnavailable":true,"headUnavailable":true}`
	unavailableBase := writeCapture(oldVariants, params, extra)
	unavailableHead := writeCapture(newVariants, params, extra)
	schemas, _ = readTestToolSchemas(t, binary, unavailableBase, unavailableHead)
	if schemas.Status != "changed" || schemas.Complete || len(schemas.Changes) != 1 ||
		string(schemas.Changes[0]) != modified || len(schemas.Uncertainties) != 1 || string(schemas.Uncertainties[0]) != gap {
		t.Fatalf("unknown schema erased a known change: %+v", schemas)
	}
	schemas, _ = readTestToolSchemas(t, binary, unavailableBase, unavailableBase)
	if schemas.Status != "indeterminate" || schemas.Complete || len(schemas.Changes) != 0 ||
		len(schemas.Uncertainties) != 1 || string(schemas.Uncertainties[0]) != gap {
		t.Fatalf("unknown schema reported as unchanged: %+v", schemas)
	}
	_, legacy := runTestAuthorityDiff(t, binary, base, changed, 0)
	if bytes.Contains(legacy, []byte(`"toolInputSchemas"`)) {
		t.Fatalf("v1 gained tool input schemas: %s", legacy)
	}
}

func TestAuthorityDiffTracksSchemaForToolWithDuplicateProviderName(t *testing.T) {
	binary := buildSplashCLI(t)
	writeCapture := func(marker string) string {
		dir := t.TempDir()
		writeSplashFile(t, dir, "backup.splash", "module supplier\ntool fn quote(value: Int) -> Int { return 1 }\n")
		writeSplashFile(t, dir, "primary.splash", "module supplier\n"+marker+"fn quote(value: String) -> Int { return 1 }\n")
		return writeSplashFile(t, dir, "main.splash", "module warehouse\nuse backup as backup\nuse primary as primary\nfn order() -> Int { return 1 }")
	}
	base, head := writeCapture(""), writeCapture("tool ")
	const added = `{"function":{"path":"primary.splash","module":"supplier","name":"quote"},"kind":"added","after":{"type":"object","properties":{"value":{"type":"string"}},"required":["value"]}}`
	const removed = `{"function":{"path":"primary.splash","module":"supplier","name":"quote"},"kind":"removed","before":{"type":"object","properties":{"value":{"type":"string"}},"required":["value"]}}`
	for _, comparison := range []struct{ base, head, expected string }{{base, head, added}, {head, base, removed}} {
		schemas, report := readTestToolSchemas(t, binary, comparison.base, comparison.head)
		if report.Base.Verdict != "verified" || report.Head.Verdict != "verified" ||
			schemas.Status != "changed" || !schemas.Complete || len(schemas.Changes) != 1 || string(schemas.Changes[0]) != comparison.expected {
			t.Fatalf("owner-specific schema delta was lost: %+v", schemas)
		}
	}
	command := exec.Command(binary, "tools", head)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err == nil || stdout.Len() != 0 || !bytes.Contains(stderr.Bytes(), []byte(`duplicate exported tool name "quote"`)) {
		t.Fatalf("tool export did not reject the schema collision: %v, stdout %q, stderr %q", err, &stdout, &stderr)
	}
}
