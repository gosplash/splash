# TTCS invoice fixture

The same [task](task/TASK.md) and public inputs apply to the Rust, Go, and Splash starters. The independent grader stages a single candidate source file and a driver for its language. One table of expected results grades native Rust, native Go, and both Splash backends. Cases exercise exact cents, half-cent ties, aggregation before rounding, zero, and maximum inputs.

Run the reference and negative controls from the repository root with Python 3.9+ and Go on PATH:

```sh
python3 -B -m unittest discover -s benchmarks/ttcs/invoice -p test_grade.py
```

The tests build the current Splash compiler. With Rust and Cargo on PATH, they also exercise the Rust lane and the full comparison runner. Each truncating starter passes the published exact-cent cases and fails the full table at the half-cent case. Each reference implementation passes all nine cases.

Grade a known, trusted Go snapshot directly:

```sh
python3 benchmarks/ttcs/invoice/grade.py --lane go \
  --candidate benchmarks/ttcs/invoice/oracle/testdata/go/invoice.go \
  --cases benchmarks/ttcs/invoice/oracle/cases.json
```

For Rust, use `--lane rust --candidate benchmarks/ttcs/invoice/oracle/testdata/rust/invoice.rs` with the same cases. The runner stages a dependency-free Cargo package.

For Splash, supply `--splash /path/to/splash` and select the corresponding `.splash` source. Use `--lane splash` for Go transpilation or `--lane splash-vm` for `splash run probe.splash --backend vm`. The VM lane can use a prebuilt Splash binary on a host without Go.

Each case contains a name, input integers in quantity/unit-cents/discount-percent order, and expected integers in subtotal/discount/due order. Exit 0 means all cases passed. Exit 1 means observable output differed. Exit 2 reports input, compilation, execution, or grader failure.

## CLI execution benchmark

Run on one host with Python 3.9+, Go, Rust, and Cargo on PATH. Build the Splash frontend at the pinned baseline in a separate checkout. Run the comparator from this checkout.

```sh
scratch=$(mktemp -d)
baseline="$scratch/source"
git clone --quiet --no-checkout . "$baseline"
git -C "$baseline" checkout --quiet --detach e15ec6d
(cd "$baseline" && go build -buildvcs=true -o "$scratch/splash" ./cmd/splash)
python3 -B benchmarks/ttcs/invoice/benchmark.py --splash "$scratch/splash" \
  --splash-revision e15ec6de9706c5c084d577c43bace12361566800 --samples 12 --hardware 'Apple M5'
```

The [VM-004 baseline](results/vm-004-apple-m5.json) measured one startup-inclusive source-to-result path per toolchain at `5a5f075`. The comparison reuses its nine-case oracle, reference Go and Splash sources, and fresh-process timing convention. It runs the unchanged Splash driver against both Splash backends.

| Workflow | Setup and timed commands |
| --- | --- |
| Static verification | Fresh workspace. Rust runs `cargo check --offline --locked --quiet`, Go runs `go vet invoice.go probe.go` with a warm per-lane Go cache, and both Splash paths run `splash check probe.splash`. These commands provide different checks. Go vet loads and type-checks a fresh invoice package, runs analyzers, and can reuse warmed dependency results. Rust has a fresh Cargo target directory. Splash check performs frontend and safety analysis without running VM admission or native lowering. |
| Cold build-to-result | Fresh workspace and empty `GOCACHE` or Cargo target directory. Rust and Go build then launch a fresh artifact. Splash through Go runs `splash build` then launches its artifact. Splash VM runs `splash run probe.splash --backend vm` in one process. Rust uses the standard library shipped with its toolchain. The Go cold path may compile its standard library. OS caches remain inherited. |
| Warm build-to-result | Prepare and verify the reference in the same workspace. Remove the native output file before timing while retaining build intermediates and caches. Run the same build and launch commands as in the cold path. Cargo may restore an artifact from its existing target state. |
| Incremental edit-to-result | Prepare and verify the reference, then replace the candidate in the same workspace. The edit uses quotient-and-remainder rounding instead of an offset and division while preserving the nine expected results. Time build and launch immediately after the edit. The source file write is outside timing. The Rust dev profile reuses incremental compiler state. Go reuses its build cache, and the Splash frontend reanalyzes the program. |
| Unchanged-source execution | Prime each workspace with the same command sequence used for timing and verify the output. Preserve its source, compiler caches, and any output artifact. Use `cargo run` for Rust, `go run` for Go, `splash build` and launch for the Go-backed Splash path, and `splash run` for the VM. These are developer rerun commands, each with its own validation or build behavior. |
| Previously compiled native binary | Prepare, build, and launch once outside timing. Time another direct launch of the already-built executable. The VM has no prebuilt artifact in this comparison. |

The primary Rust condition uses Cargo's normal dev profile with incremental compilation enabled. A separate Rust release condition uses Cargo's optimized release profile with incremental compilation disabled. See the [Cargo profiles reference](https://doc.rust-lang.org/cargo/reference/profiles.html) and [`cargo check` behavior](https://doc.rust-lang.org/cargo/commands/cargo-check.html).

Timing includes process launch, captured output, and exit. Staging, preparation, oracle comparison, and the Splash compiler build are outside timing. The runner rotates condition order within each workflow and primes warm build and static checks outside timing. It uses an isolated Cargo home and isolated compiler caches. It clears Cargo compiler and profile overrides and disables persisted Go settings and external Go cache delegation. Tool discovery via PATH, OS and SDK settings, workspace-ancestor Cargo configuration, and Go debugging settings are inherited. Use a clean toolchain configuration for comparisons and verify that the output reports the expected Splash VCS revision with `vcs.modified=false`. Each executable sample and preparation run must pass the unchanged oracle. A failure aborts the report. The runner preserves each timing, records versions and the oracle digest, and reports median, nearest-rank p95, minimum, maximum, and sample count. With 12 samples the p95 is the maximum.

The VM repeats analysis, lowering, validation, and execution for each timed run. Separate build and launch phase timings are available for workflows that explicitly split those commands. In-process native throughput is outside this comparison. It uses one small workload, inherited OS caches, and a prebuilt Splash compiler, with tool-specific cold and warm cache behavior. [The authoring protocol](../../../docs/design/time-to-correct-software.md) defines a future matched Rust agent arm with its own outcome measures.

### Larger matched inputs

Add `--case-count 90` or `--case-count 900` to extend the checked-in oracle with distinct inputs sampled from the same task bounds. The generated expected cents use decimal half-up rounding. The report includes the sampling seed and digests for the base and expanded oracle. Record the Python version alongside the toolchain revisions when reproducing the inputs. Use `--workflow edit` for a sweep of incremental edit-to-result latency. The generator accepts up to 10,000 cases.

Each additional case adds one call and three output fields to the generated probe in every lane. The sweep measures larger probes of the same invoice operation, including source analysis, execution and captured output.

### Apple M5 invoice edit scaling

The November 30 sweep uses the same public invoice operation with increasing numbers of inputs. Every input adds one call and three output values to each generated probe. The timed interval covers the edit-to-result command sequence, including captured output. The runner checks each preparation and timed result against the same expected output for that workload size. The full JSON includes phase timings, measured ranges, and oracle and compiler digests.

The measured Splash binary came from the Darwin arm64 job for `643d0efe4f9ccfe01bc803fc0bed1cc0d62db922`. The harness was clean at the same commit. The host had a 10-core Apple M5 and 32 GiB of memory and ran macOS 27.0.1 under ordinary load. The harness used Python 3.9.6, Go 1.26.3, and Rust and Cargo 1.100.1. CI built the measured Splash binary with Go 1.26.2. The local build below reproduces the pinned compiler source and workflow. [Exact build run](https://github.com/gosplash/splash/actions/runs/46469096549)

Median edit-to-result latency in milliseconds. Each cell has 12 samples, all graded by the independent oracle. The report includes all 180 timed results. The nine-case workflow table below comes from an earlier run. [Raw scaling report](../../../site/assets/research/invoice-edit-scaling-apple-m5-2026-11-30.json)

| Invoice cases | Rust dev | Native Go | Splash through Go | Splash VM | Rust release |
| --- | ---: | ---: | ---: | ---: | ---: |
| 9 | 202.59 | 242.19 | 244.94 | 3.20 | 124.46 |
| 90 | 204.43 | 260.78 | 265.96 | 4.55 | 179.62 |
| 900 | 253.59 | 354.42 | 369.06 | 18.63 | 741.09 |

A 9,000-case attempt hit the 90-second limit during initial Rust dev build preparation. The runner produced no matched timings for that size. Separate untimed Splash VM grading accepted all 9,000 cases with both the reference and edited functions. The timeout is specific to this generated probe and harness limit.

Run the sweep with the recorded toolchain versions on `PATH`. A fresh checkout keeps the benchmark revision and clean-state check meaningful.

```bash
scratch=$(mktemp -d)
revision=643d0efe4f9ccfe01bc803fc0bed1cc0d62db922
git clone https://github.com/gosplash/splash.git "$scratch/source"
git -C "$scratch/source" checkout --detach "$revision"
cd "$scratch/source"
GOTOOLCHAIN=go1.26.2 go build -buildvcs=true -o "$scratch/splash" ./cmd/splash
for cases in 9 90 900; do
  python3 -B benchmarks/ttcs/invoice/benchmark.py --splash "$scratch/splash" \
    --splash-revision "$revision" --workflow edit --samples 12 \
    --hardware "Apple M5 (10 cores, 32 GiB)" --case-count "$cases" \
    > "$scratch/invoice-edit-$cases.json"
done
```

Pass `--case-count 9000` with the same command to repeat the larger attempt. The outcome depends on the host and build time limit. To repeat the two untimed VM controls from the checkout root, generate the same oracle and grade each version directly.

```bash
PYTHONPATH=benchmarks/ttcs/invoice python3 -B - "$scratch/invoice-cases-9000.json" <<'PY'
import json
import sys
from pathlib import Path

from benchmark import ORACLE, read_cases, scaled_cases

cases = scaled_cases(read_cases(ORACLE / "cases.json"), 9000)
Path(sys.argv[1]).write_text(json.dumps(cases, sort_keys=True, separators=(",", ":")), encoding="utf-8")
PY
for source in splash/invoice.splash edited/splash/invoice.splash; do
  python3 -B benchmarks/ttcs/invoice/grade.py --lane splash-vm --splash "$scratch/splash" \
    --candidate "benchmarks/ttcs/invoice/oracle/testdata/$source" \
    --cases "$scratch/invoice-cases-9000.json"
done
```

### Extended Apple M5 scaling

The follow-up measured 900 and 1,800 cases on the same host and used the same compiler executable, benchmark revision and toolchain versions. The 900-case repeat used the same oracle digest. Each cell below reports the median of 12 oracle-graded samples in milliseconds. [Raw timing records](../../../site/assets/research/invoice-scaling-extension-apple-m5-2026-11-30.json)

**Incremental edit to result**

| Invoice cases | Rust dev | Native Go | Splash through Go | Splash VM | Rust release |
| --- | ---: | ---: | ---: | ---: | ---: |
| 900 | 259.00 | 354.63 | 370.74 | 17.72 | 741.17 |
| 1,800 | 310.34 | 544.79 | 577.55 | 30.61 | 1,678.69 |

**Prebuilt native launch and output**

| Invoice cases | Rust dev | Native Go | Splash through Go | Rust release |
| --- | ---: | ---: | ---: | ---: |
| 900 | 3.75 | 4.92 | 5.14 | 3.42 |
| 1,800 | 5.58 | 6.17 | 6.36 | 4.69 |

Each prebuilt measurement launches a native reference executable after one untimed verified launch. Edit measurements include the first launch after replacing the function with the equivalent edited implementation. Both workflows capture output. The VM figures in the edit table include source analysis, lowering, validation and execution. The generated probe grows the source and output with each added case. The original 3,600-case Rust dev build exited on `SIGBUS`. That run yielded zero matched timing records at that size.

Use the pinned checkout from the earlier sweep. The commands below download and verify the measured executable from its CI run. The source build above is a reproduction of the compiler revision. This extension keeps the 90-second build limit and 30-second launch limit.

```bash
gh run download 46469096549 --repo gosplash/splash --name splash-darwin-arm64 --dir "$scratch/bin" || exit 1
binary="$scratch/bin/splash-darwin-arm64"
printf '%s  %s\n' 2a5f4a5dc2e96124d923770d67ee0437d52304586d45f6f74a2938d27eb9659b "$binary" | shasum -a 256 --check || exit 1
chmod u+x "$binary"
for cases in 900 1800; do
  python3 -B benchmarks/ttcs/invoice/benchmark.py --splash "$binary" \
    --splash-revision "$revision" --workflow edit --workflow prebuilt --samples 12 \
    --hardware "Apple M5 (10 cores, 32 GiB)" --case-count "$cases" \
    > "$scratch/invoice-extension-$cases.json"
done
```

### Invoice probe at 3600 cases

A separate run completed the 3,600-case probe using `RUST_MIN_STACK=33554432` (32 MiB) for Rust compiler threads. It used the pinned Splash executable, workload generator, tool versions, and timing boundaries above. Each cell is the median of 12 graded timings in milliseconds. The setting differs from the earlier runs, so this is a matched comparison at one size under the stated configuration. [All 108 timing records](../../../site/assets/research/invoice-scaling-3600-apple-m5-2026-11-30.json)

**Incremental edit to result**

| Invoice cases | Rust dev | Native Go | Splash through Go | Splash VM | Rust release |
| --- | ---: | ---: | ---: | ---: | ---: |
| 3,600 | 424.91 | 1,103.58 | 1,130.37 | 55.81 | 4,449.76 |

**Prebuilt native launch and output**

| Invoice cases | Rust dev | Native Go | Splash through Go | Rust release |
| --- | ---: | ---: | ---: | ---: |
| 3,600 | 8.60 | 9.94 | 10.02 | 6.76 |

Run this in the pinned checkout after verifying the CI binary as above. The 90-second build limit, 30-second launch limit, and independent oracle still apply.

```bash
RUST_MIN_STACK=33554432 python3 -B benchmarks/ttcs/invoice/benchmark.py \
  --splash "$binary" --splash-revision "$revision" \
  --workflow edit --workflow prebuilt --samples 12 \
  --hardware "Apple M5 (10 cores, 32 GiB)" --case-count 3600 \
  > "$scratch/invoice-3600-adjusted-stack.json"
```

## Apple M5 results

The [raw comparison report](results/rust-comparison-apple-m5.json) contains all 348 timing records, method settings, compiler versions, source revisions, and the oracle SHA-256 digest. Every executable timing passed the nine-case oracle. The run used a 10-core Apple M5 with 32 GiB of memory under ordinary host load, without CPU isolation or OS cache flushing.

Median latency in milliseconds, 12 samples per applicable cell. Rust release is shown separately from the development comparisons. Per-phase samples, p95, and observed ranges are in the report.

| Workflow | Rust dev | Native Go | Splash through Go | Splash VM | Rust release |
| --- | ---: | ---: | ---: | ---: | ---: |
| Static verification | 100.40 | 62.53 | 3.31 | 3.01 | 99.12 |
| Cold build-to-result | 347.29 | 1,689.94 | 1,698.62 | 3.94 | 290.73 |
| Warm build-to-result | 145.03 | 231.13 | 312.37 | 4.29 | 128.87 |
| Incremental edit-to-result | 277.69 | 307.33 | 315.40 | 4.39 | 215.85 |
| Unchanged-source execution | 105.39 | 139.45 | 296.82 | 3.33 | 98.85 |
| Prebuilt native binary | 4.16 | 5.51 | 5.60 | — | 2.72 |

## Grader boundary

Only `task/` is intended for the candidate workspace. The runner, oracle data, and reference implementations belong in the protected grading environment. Checked-in cases and solutions are public infrastructure controls. Use fresh sealed grading cases for measured trials.

The local runner builds and executes trusted fixtures with subprocess timeouts. Temporary staging alone does not isolate arbitrary generated code from the host. Before running an authoring trial, provide the protected toolchain, hidden cases and sandbox described in the [pilot harness design](../../../docs/design/ttcs-harness.md). This fixture supplies no authoring measurements.
