package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"gosplash.dev/splash/internal/compiler"
)

const (
	fanOutModules = 40
	fanOutLimit   = 20
	fanOutRoot    = "wide.root"
	fanOutLeaf    = "m00.leaf000000"
)

func BenchmarkDependencyFanOut(b *testing.B) {
	for _, width := range []int{10_000, 100_000} {
		b.Run(fmt.Sprintf("Edges%d", width), func(b *testing.B) {
			entry, sourceBytes := writeFanOutFixture(b, width)
			b.Run("CaptureAnalyze", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					analyzeDependencyBenchmark(b, entry)
				}
				b.ReportMetric(float64(sourceBytes), "source-B")
			})
			b.Run("FirstIdentity", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					b.StopTimer()
					program := analyzeDependencyBenchmark(b, entry)
					b.StartTimer()
					identity := program.Identity()
					if identity.SourceID == "" || identity.AnalysisID == "" {
						b.Fatal("missing source identity")
					}
				}
			})
			b.Run("FirstAdjacency", func(b *testing.B) {
				b.ReportAllocs()
				var retained int64
				for b.Loop() {
					b.StopTimer()
					program := analyzeDependencyBenchmark(b, entry)
					// Resolve the selector before timing the first adjacency lookup.
					if _, err := program.InspectFunction(fanOutRoot); err != nil {
						b.Fatal(err)
					}
					before := liveFanOutHeap()
					b.StartTimer()
					result, err := program.CompactDependencies(fanOutLeaf, compiler.Callees, 1, fanOutLimit)
					if err != nil || result.Root.Symbol != fanOutLeaf || result.Total != 0 || result.Gap != nil {
						b.Fatalf("unexpected leaf lookup: %v", err)
					}
					b.StopTimer()
					after := liveFanOutHeap()
					runtime.KeepAlive(program)
					retained += int64(after) - int64(before)
					b.StartTimer()
				}
				b.ReportMetric(float64(retained)/float64(b.N), "retained-live-B/op")
			})
			b.Run("WarmCompact", func(b *testing.B) {
				program := analyzeDependencyBenchmark(b, entry)
				checkFanOutQuery(b, program, width)
				b.ReportAllocs()
				for b.Loop() {
					result, err := program.CompactDependencies(fanOutRoot, compiler.Callees, 1, fanOutLimit)
					if err != nil || result.Total != width || len(result.Matches) != fanOutLimit || result.Gap != nil {
						b.Fatalf("unexpected wide query: got %d of %d matches (%v)", len(result.Matches), result.Total, err)
					}
				}
			})
			b.Run("EncodeCompact", func(b *testing.B) {
				program := analyzeDependencyBenchmark(b, entry)
				result := checkFanOutQuery(b, program, width)
				identity := program.Identity()
				benchmarkDependencyJSON(b, dependencyReport[compactDependencyProjection]{
					SchemaVersion: 1, EntryPath: entry, Query: fanOutRoot, Direction: compiler.Callees, View: "compact",
					Identity: &identity, Result: projectCompactDependencies(result, compiler.Callees, 1, fanOutLimit),
					Diagnostics: []checkDiagnostic{},
				})
			})
			b.Run("FreshCLI", func(b *testing.B) {
				benchmarkFanOutCLI(b, entry, width)
			})
		})
	}
}

// Each direct callee is distinct. Equal-sized modules fix the import shape
// across widths so the main change is the number of declarations and edges.
func writeFanOutFixture(b *testing.B, width int) (string, int) {
	b.Helper()
	dir := b.TempDir()
	var entry strings.Builder
	entry.WriteString("module wide\n")
	for module := range fanOutModules {
		fmt.Fprintf(&entry, "use m%02d as m%02d\n", module, module)
	}
	entry.WriteString("fn main() {}\nfn root() {\n")

	sourceBytes, leavesPerModule := 0, width/fanOutModules
	for module := range fanOutModules {
		var leaves strings.Builder
		fmt.Fprintf(&leaves, "module m%02d\n", module)
		for leaf := range leavesPerModule {
			ordinal := module*leavesPerModule + leaf
			fmt.Fprintf(&leaves, "fn leaf%06d() {}\n", ordinal)
			fmt.Fprintf(&entry, "m%02d.leaf%06d()\n", module, ordinal)
		}
		path := filepath.Join(dir, fmt.Sprintf("m%02d.splash", module))
		if err := os.WriteFile(path, []byte(leaves.String()), 0600); err != nil {
			b.Fatal(err)
		}
		sourceBytes += leaves.Len()
	}
	entry.WriteString("}\n")
	path := filepath.Join(dir, "main.splash")
	if err := os.WriteFile(path, []byte(entry.String()), 0600); err != nil {
		b.Fatal(err)
	}
	return path, sourceBytes + entry.Len()
}

func checkFanOutQuery(b *testing.B, program *compiler.AnalyzedProgram, width int) compiler.CompactDependencyResult {
	b.Helper()
	result, err := program.CompactDependencies(fanOutRoot, compiler.Callees, 1, fanOutLimit)
	if err != nil {
		b.Fatal(err)
	}
	checkFanOutMatches(b, result.Root.Symbol, result.Matches, result.Total, width)
	if result.Gap != nil {
		b.Fatal("wide fixture has incomplete dependency coverage")
	}
	return result
}

func checkFanOutMatches(b *testing.B, root string, matches []compiler.CompactDependencyMatch, total, width int) {
	b.Helper()
	if root != fanOutRoot || total != width || len(matches) != fanOutLimit {
		b.Fatalf("unexpected %q fan-out: got %d of %d matches", root, len(matches), total)
	}
	for i, row := range matches {
		if row.Symbol != fmt.Sprintf("m00.leaf%06d", i) || row.Distance != 1 {
			b.Fatalf("unexpected match at %d: %+v", i, row)
		}
	}
}

func liveFanOutHeap() uint64 {
	runtime.GC()
	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	return memory.HeapAlloc
}

func benchmarkFanOutCLI(b *testing.B, entry string, width int) {
	b.Helper()
	binary := buildSplashCLI(b)
	args := []string{"callees", entry, fanOutRoot, "--json", "--compact", "--limit", "20", "--depth", "1"}
	expected, err := exec.Command(binary, args...).Output()
	if err != nil {
		b.Fatal(err)
	}
	var report dependencyReport[compactDependencyProjection]
	if err := json.Unmarshal(expected, &report); err != nil {
		b.Fatal(err)
	}
	if report.View != "compact" || report.Identity == nil || report.Identity.AnalysisID == "" ||
		report.Result == nil || report.Result.Omitted != width-fanOutLimit || report.Result.Coverage.Status != "complete" {
		b.Fatal("incomplete compact CLI report")
	}
	checkFanOutMatches(b, report.Result.Root.Symbol, report.Result.Matches, report.Result.Total, width)
	var elapsed []time.Duration
	for b.Loop() {
		start := time.Now()
		actual, err := exec.Command(binary, args...).Output()
		elapsed = append(elapsed, time.Since(start))
		if err != nil || !bytes.Equal(actual, expected) {
			b.Fatalf("CLI output differs from the reference: %v", err)
		}
	}
	slices.Sort(elapsed)
	b.ReportMetric(float64(elapsed[(len(elapsed)+1)/2-1]), "p50-ns")
	b.ReportMetric(float64(elapsed[(len(elapsed)*95+99)/100-1]), "p95-ns")
	b.ReportMetric(float64(len(expected)), "output-B")
}
