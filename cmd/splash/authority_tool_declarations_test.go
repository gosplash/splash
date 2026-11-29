package main

import (
	"bytes"
	"encoding/json"
	"os/exec"
	"reflect"
	"slices"
	"testing"

	"gosplash.dev/splash/internal/compiler"
)

func TestAuthorityDiffTracksToolDeclarationMembership(t *testing.T) {
	binary := buildSplashCLI(t)
	writeCapture := func(prefix string) string {
		return writeSplashFile(t, t.TempDir(), "main.splash", `module warehouse
`+prefix+`fn quote(quantity: Int) -> Int { return quantity * 200 }
`)
	}
	base, head := writeCapture(""), writeCapture("tool ")
	id := compiler.AuthorityFunctionID{Path: "main.splash", Module: "warehouse", Name: "quote"}
	for _, test := range []struct {
		from, to      string
		before, after bool
	}{
		{base, head, false, true},
		{head, base, true, false},
	} {
		report, raw := runTestAuthorityPaths(t, binary, test.from, test.to)
		c := report.Comparison
		if report.Base.Verdict != "verified" || report.Head.Verdict != "verified" ||
			c.DeclaredAuthority.Status != "unchanged" || c.PublicSignatures.Status != "unchanged" ||
			c.InferredEffects.Status != "unchanged" || c.ApprovalDeclarations.Status != "unchanged" ||
			c.PrivilegedReachability.Status != "unchanged" || c.GateFreeReachability.Status != "unchanged" {
			t.Fatalf("tool marker modified other comparison properties: %s", raw)
		}
		tools := c.ToolDeclarations
		want := []testAuthorityMarker{{Function: id, Before: test.before, After: test.after}}
		if tools == nil || tools.Status != "changed" || !reflect.DeepEqual(tools.Changes, want) {
			t.Fatalf("missing tool declaration delta: %s", raw)
		}
		if test.after {
			var wire struct {
				Comparison map[string]json.RawMessage
			}
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatal(err)
			}
			const golden = `{"status":"changed","changes":[{"function":{"path":"main.splash","module":"warehouse","name":"quote"},"before":false,"after":true}]}`
			if string(wire.Comparison["toolDeclarations"]) != golden {
				t.Fatalf("tool marker wire format changed: %s", raw)
			}
		}
	}
	for _, test := range []struct {
		path string
		want string
	}{{base, "[]"}, {head, `"name": "quote"`}} {
		output, err := exec.Command(binary, "tools", test.path).CombinedOutput()
		if err != nil || !bytes.Contains(output, []byte(test.want)) {
			t.Fatalf("tool export returned %v: %s", err, output)
		}
	}
	_, legacy := runTestAuthorityDiff(t, binary, base, head, 0)
	if bytes.Contains(legacy, []byte(`"toolDeclarations"`)) {
		t.Fatalf("v1 gained tool declarations: %s", legacy)
	}
}

func TestAuthorityDiffTracksSameNamedToolDeclarationsByOwner(t *testing.T) {
	binary := buildSplashCLI(t)
	writeCapture := func(marked ...string) string {
		dir := t.TempDir()
		for _, owner := range []string{"supplier", "backup"} {
			prefix := ""
			if slices.Contains(marked, owner) {
				prefix = "tool "
			}
			writeSplashFile(t, dir, owner+".splash", "module shared\n"+prefix+"fn quote() -> Int { return 1 }\n")
		}
		return writeSplashFile(t, dir, "main.splash", `module warehouse
use backup as west
use supplier as east
fn total() -> Int { return west.quote() + east.quote() }
`)
	}
	base, head := writeCapture("backup"), writeCapture("supplier")
	report, raw := runTestAuthorityPaths(t, binary, base, head)
	want := []testAuthorityMarker{
		{Function: compiler.AuthorityFunctionID{Path: "backup.splash", Module: "shared", Name: "quote"}, Before: true},
		{Function: compiler.AuthorityFunctionID{Path: "supplier.splash", Module: "shared", Name: "quote"}, After: true},
	}
	tools := report.Comparison.ToolDeclarations
	if tools == nil || tools.Status != "changed" || !reflect.DeepEqual(tools.Changes, want) {
		t.Fatalf("tool owners were conflated: %s", raw)
	}

	both := writeCapture("backup", "supplier")
	report, raw = runTestAuthorityPaths(t, binary, head, both)
	want[0].Before, want[0].After = false, true
	tools = report.Comparison.ToolDeclarations
	if report.Head.Verdict != "verified" || tools == nil || tools.Status != "changed" || !reflect.DeepEqual(tools.Changes, want[:1]) {
		t.Fatalf("schema collision erased a source tool declaration: %s", raw)
	}
	command := exec.Command(binary, "tools", both)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err == nil || stdout.Len() != 0 || !bytes.Contains(stderr.Bytes(), []byte(`duplicate exported tool name "quote"`)) {
		t.Fatalf("tool export did not reject the schema collision: %v, stdout %q, stderr %q", err, &stdout, &stderr)
	}
}
