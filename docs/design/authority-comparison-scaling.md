# Scaling the required-approval comparison

Splash compares two verified source captures to find which individual approvals occur on every resolved call path from each agent or tool root to a reachable privileged declaration. The comparison records every changed root, target, and approval relationship. A separate projection supplies explanatory paths where available. [Authority comparison contract](semantic-compiler-interface.md#authority-snapshots-and-diffs)

## What the review found

Two synthetic graphs revealed distinct sources of quadratic work. Adding a redundant edge in a deep acyclic graph left every approval relationship unchanged, yet caused repeated intersections of long dominator chains. In a second graph, a shared gate gained a direct call to each target, removing 5,000 approval relationships. The implementation ran a full graph search for each removed gate, even though each alternate path contained only three nodes.

The comparison now uses the simple Lengauer–Tarjan algorithm for immediate dominators. Alternate-path searches stop at their requested targets and share a report-wide budget of 100,000 node and outgoing-edge visits. Each row distinguishes an available witness, a proven absence, and an exhausted evidence budget. An evidence limit leaves the exact rows, comparison verdict, and source coverage intact. Independent unapproved roots with the same single successor and no incoming calls in both captures share the analysis and witness searches. The report still includes each root with its own identity. Reused evidence consumes the same budget as a fresh search. When the budget cannot cover an entire reused batch, the tool runs the ordinary search to preserve the exact truncation boundary. [Lengauer and Tarjan, 1979](https://doi.org/10.1145/357062.357071)

## Prepared comparison measurements

The first correction took the 5,000-change fixture from a 9.09-second observation to a 54.71 ms median, with cumulative allocations falling from 15.1 GB to 68.4 MB. The pinned replay below measured different absolute times and confirmed the improvement at all six sizes.

The benchmark assembles and verifies both captures before timing the comparison. It records allocated bytes and allocation count per operation. The approval comparison is serialized outside the timed loop to measure its size. Runs used an Apple M5, Darwin arm64, Go 1.26.3, and `GOMAXPROCS=10`. Each row uses one pre-fix observation and the median of five candidate samples. Arrows show before and after values. MB denotes one million cumulative allocated bytes.

| Size | Empty diff ms | Empty diff MB | Changed diff ms | Changed diff MB | Changed diff allocations | Changed approval JSON bytes |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 100 | 1.49 → 1.21 | 0.63 → 0.65 | 7.09 → 6.21 | 5.53 → 5.57 | 16,216 → 15,865 | 49,118 → 51,818 |
| 500 | 6.42 → 4.76 | 4.18 → 4.21 | 166.40 → 21.83 | 166.12 → 21.39 | 287,657 → 43,846 | 246,718 → 139,902 |
| 1,000 | 14.63 → 10.47 | 8.48 → 8.72 | 668.20 → 31.81 | 685.04 → 28.05 | 1,088,151 → 61,741 | 493,718 → 260,230 |
| 2,000 | 45.08 → 20.87 | 17.33 → 17.73 | 2,794.75 → 46.81 | 2,795.76 → 40.55 | 4,216,329 → 100,762 | 990,718 → 513,035 |
| 5,000 | 167.49 → 56.36 | 38.41 → 39.95 | 17,589.33 → 98.47 | 15,091.93 → 68.34 | 25,735,810 → 225,176 | 2,481,718 → 1,278,891 |
| 10,000 | 611.83 → 129.44 | 78.84 → 82.76 | 75,034.14 → 211.09 | 62,620.76 → 128.07 | 102,174,010 → 447,319 | 4,966,718 → 2,558,358 |

The 40-root fixture retained all 40,000 changes. It measured **26,924.55 → 296.04 ms** and **27,194.32 → 239.00 MB** of cumulative allocations. The approval JSON measured 19,806,848 → 10,187,650 bytes.

Allocation totals describe cumulative allocator traffic per comparison. The empty-diff cases run with a changed graph on both revisions. Their report remains 51 bytes and their candidate allocated bytes increase slightly. The large changed cases retain all known rows. Their smaller JSON reflects explicit witness omissions after the search budget is exhausted.

On the separate 10,000-deep dominator fixture, parent-link traversals fell from 100,010,000 to 10,000. The permanent regression checks exact immediate dominators and counts graph work without relying on a latency threshold. The node-deletion oracle checks dominance independently of the production algorithm. [Dominator fixtures](../../internal/callgraph/dominators_test.go)

## Earlier end-to-end workloads

The earlier fixtures use 1,000 shared functions and 40 agent roots. The late-bypass change adds an alternate path after the shared chain. The reordering fixture swaps the first two of 400 approval gates. The other fixtures compare equivalent graphs with no approvals, a parallel gate-free route, or 12 shared gates.

| Fixture | Previously published | Pre-fix local | Corrected | Corrected JSON bytes |
| --- | ---: | ---: | ---: | ---: |
| No approvals | 48.00 ms | 48.01 ms | 48.28 ms | 1,866 |
| Parallel bypass | 79.86 ms | 80.48 ms | 80.02 ms | 21,672 |
| Shared gates | 49.74 ms | 50.61 ms | 50.40 ms | 26,970 |
| Late bypass | 82.17 ms | 135.14 ms | 83.98 ms | 539,573 |
| Reordered gates | 66.07 ms | 162.85 ms | 68.84 ms | 251,757 |

Profiling the first corrected version found 80 dominator passes for 40 roots in each changed fixture. Sharing semantic results reduced the gate-reordering cost to near the published baseline. Late bypass still took 92.48 ms against 82.14 ms on the published baseline in that run. Reusing completed witness batches with the original budget charge brought that fixture to within 2.2% of the published median in the final replay. The final five medians were within 4.2% of the published medians. Nine samples per cell leave uncertainty about smaller regressions and tail latency.

Each CLI cell is the median of nine interleaved fresh processes after a priming run for each binary and fixture. The timings include source capture, verification, comparison, and encoding. Each timed output verified both captures and retained the existing v2 comparison properties. The changed fixtures retained their exact approval rows, and the candidate emitted the same available witnesses. The independent Warehouse control also checked byte equality for v1 and equality for the earlier v2 properties in both comparison directions.

## Reproduce

The pre-fix benchmark revision is `a01ee46e06342671f1561bced8133105e07ea64e`. The measured candidate is `1bfbf355a6c5f6039d0f24f3c691b6fecb7a4ebb`. The previously published CLI is `d7ac324946ec0a06325dfbec73aaa032cdaeb21f`, which excluded the specific-approval property. Use a checkout that contains the three commits and run these commands with Go 1.26.3 and Python 3.9 or later.

```bash
scratch=$(mktemp -d)
git worktree add --detach "$scratch/published" d7ac324946ec0a06325dfbec73aaa032cdaeb21f
git worktree add --detach "$scratch/before" a01ee46e06342671f1561bced8133105e07ea64e
git worktree add --detach "$scratch/after" 1bfbf355a6c5f6039d0f24f3c691b6fecb7a4ebb
(cd "$scratch/before" && GOMAXPROCS=10 go test ./internal/compiler -run '^$' \
  -bench '^BenchmarkAuthorityApprovalPaths$' -benchmem -benchtime=1x -count=1)
(cd "$scratch/after" && GOMAXPROCS=10 go test ./internal/compiler -run '^$' \
  -bench '^BenchmarkAuthorityApprovalPaths$' -benchmem -benchtime=1x -count=5)
(cd "$scratch/after" && GOMAXPROCS=10 go test ./internal/callgraph -run '^$' \
  -bench '^BenchmarkDominatorsDeepChainWideJoin$' -benchmem -benchtime=150ms -count=3)
for stage in published before after; do
  (cd "$scratch/$stage" && go build -buildvcs=true -o "$scratch/splash-$stage" ./cmd/splash)
done
python3 -B "$scratch/after/benchmarks/compiler/approval_path_replay.py" \
  "$scratch/splash-published" "$scratch/splash-before" "$scratch/splash-after" \
  --output "$scratch/cli.json"
```

The largest pre-fix comparison takes significant time and allocator work. [Benchmark harness](../../internal/compiler/authority_approval_bench_test.go) · [Raw samples](../../benchmarks/compiler/results/approval-path-scaling-apple-m5.json)

The results are preliminary. The fixtures are synthetic, the pre-fix allocation totals come from a single observation per cell, and the prepared loop excludes source analysis and JSON encoding. Per-root analysis can still contribute substantially when roots cannot share work. The timings do not measure Time to Production or runtime authorization.
