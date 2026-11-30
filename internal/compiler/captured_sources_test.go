package compiler_test

import (
	"strings"
	"testing"

	"gosplash.dev/splash/internal/compiler"
)

func TestAnalyzeCapturedSourcesOwnsBytesAndPreservesIdentity(t *testing.T) {
	dir := t.TempDir()
	const root = "module captured\nuse helper as tools\nfn main() { println(tools.value()) }\n"
	const library = "module helper\nfn value() -> Int { return 42 }\n"
	entry := writeSource(t, dir, "main.splash", root)
	imported := writeSource(t, dir, "helper.splash", library)
	ordinary := analyze(t, entry)
	input := map[string][]byte{entry: []byte(root), imported: []byte(library), "unread.splash": []byte("unread")}
	captured, diagnostics, err := compiler.AnalyzeCapturedSources(entry, input)
	if err != nil || !captured.HasSourceImports() {
		t.Fatalf("capture failed: %v %v", err, diagnostics)
	}
	input[entry][0] = 'x'
	input[imported][0] = 'x'
	delete(input, imported)
	if captured.Identity() != ordinary.Identity() {
		t.Fatal("capture identity changed or included an unread file")
	}

	captured, diagnostics, err = compiler.AnalyzeCapturedSources(entry, map[string][]byte{entry: []byte(root)})
	if err == nil || captured != nil || len(diagnostics) == 0 || !strings.Contains(diagnostics[0].Message, "outside the explicit capture") {
		t.Fatalf("capture used the physically present unlisted import: %v %v", err, diagnostics)
	}
	if captured, _, err := compiler.AnalyzeCapturedSources(entry, nil); err == nil || captured != nil {
		t.Fatal("empty capture read the physically present source entry")
	}
}
