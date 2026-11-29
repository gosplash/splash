package compiler_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gosplash.dev/splash/internal/compiler"
)

func BenchmarkAuthorityApprovalPaths(b *testing.B) {
	for _, size := range []int{100, 500, 1000, 2000, 5000, 10000} {
		b.Run(fmt.Sprintf("unchanged-deep-fan-in/%d", size), func(b *testing.B) {
			benchmarkApprovalPaths(b, approvalFanInSource(size, false), approvalFanInSource(size, true), 0)
		})
		b.Run(fmt.Sprintf("distinct-gate-changes/%d", size), func(b *testing.B) {
			benchmarkApprovalPaths(b, distinctApprovalSource(size, 1, false), distinctApprovalSource(size, 1, true), size)
		})
	}
	b.Run("overlapping-roots/40-by-1000", func(b *testing.B) {
		benchmarkApprovalPaths(b, distinctApprovalSource(1000, 40, false), distinctApprovalSource(1000, 40, true), 40000)
	})
}

func benchmarkApprovalPaths(b *testing.B, before, after string, expectedChanges int) {
	b.Helper()
	base, head := approvalBenchmarkCapture(b, before), approvalBenchmarkCapture(b, after)
	probe := func() *compiler.RequiredApprovalPathComparison {
		result, err := compiler.CompareSemanticAuthority(base, head)
		if err != nil {
			b.Fatal(err)
		}
		return result.RequiredApprovalPaths
	}
	var paths *compiler.RequiredApprovalPathComparison
	b.ReportAllocs()
	for b.Loop() {
		paths = probe()
	}
	status := compiler.ComparisonUnchanged
	if expectedChanges > 0 {
		status = compiler.ComparisonChanged
	}
	if paths == nil || paths.Status != status || !paths.Complete || len(paths.Changes) != expectedChanges {
		b.Fatalf("expected %s and %d complete approval-path changes", status, expectedChanges)
	}
	sample, err := json.Marshal(paths)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportMetric(float64(len(sample)), "approval-json-B")
	b.ReportMetric(float64(len(paths.Changes)), "changes")
}

func approvalBenchmarkCapture(b *testing.B, source string) *compiler.VerifiedProgram {
	b.Helper()
	entry := filepath.Join(b.TempDir(), "main.splash")
	if err := os.WriteFile(entry, []byte(source), 0600); err != nil {
		b.Fatal(err)
	}
	analyzed, diagnostics, err := compiler.Analyze(entry)
	if err != nil {
		b.Fatalf("analyze: %v: %v", err, diagnostics)
	}
	verified, result, err := compiler.Verify(analyzed)
	if err != nil {
		b.Fatalf("verify: %v: %v", err, result)
	}
	return verified
}

// Each leaf is reached both directly and through the entire chain. The head
// adds an incoming edge without changing any of the root's required approvals.
func approvalFanInSource(size int, addEdge bool) string {
	var source strings.Builder
	source.WriteString("module scaling\napprove fn root() needs Agent, DB.write {\n  chain_0()\n")
	for i := range size {
		fmt.Fprintf(&source, "  leaf_%d()\n", i)
	}
	source.WriteString("}\n")
	for i := range size - 1 {
		fmt.Fprintf(&source, "fn chain_%d() needs DB.write { chain_%d()", i, i+1)
		if addEdge && i == size-2 {
			source.WriteString(" leaf_0()")
		}
		source.WriteString(" }\n")
	}
	fmt.Fprintf(&source, "fn chain_%d() needs DB.write {\n", size-1)
	for i := range size {
		fmt.Fprintf(&source, "  leaf_%d()\n", i)
	}
	source.WriteString("}\n")
	for i := range size {
		fmt.Fprintf(&source, "fn leaf_%d() needs DB.write {}\n", i)
	}
	return source.String()
}

// The shared gate starts reaching every target in the head, so each target
// loses its individual required approval for each agent root.
func distinctApprovalSource(size, roots int, addSharedPaths bool) string {
	var source strings.Builder
	source.WriteString("module scaling\napprove fn shared() needs DB.write {\n")
	if addSharedPaths {
		for i := range size {
			fmt.Fprintf(&source, "  target_%d()\n", i)
		}
	}
	source.WriteString("}\n")
	for i := range size {
		fmt.Fprintf(&source, "approve fn gate_%d() needs DB.write { target_%d() }\n", i, i)
		fmt.Fprintf(&source, "fn target_%d() needs DB.write {}\n", i)
	}
	for i := range roots {
		fmt.Fprintf(&source, "agent fn root_%d() needs DB.write {\n  shared()\n", i)
		for j := range size {
			fmt.Fprintf(&source, "  gate_%d()\n", j)
		}
		source.WriteString("}\n")
	}
	return source.String()
}
