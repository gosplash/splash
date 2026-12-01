---
layout: default
title: Research
description: Splash research on compiler feedback, semantic verification, and the economics of autonomous software engineering. Includes reproducible results and methods.
permalink: /research/
---

# Splash research

Splash investigates whether an integrated programming language, semantic compiler, execution environment, and verification infrastructure can improve the quality of machine-authored software and the effectiveness of the system that produces it. Fast deterministic feedback is an enabling property: it makes continuous semantic understanding, verification, and execution practical.

We evaluate authorship, semantic understanding, authority, verification, integration, and execution. Outcomes include correctness, maintainability, preserved authority, reliability, effort, cost, rework, human oversight, and the time between recorded intent and trustworthy software in production. Component benchmarks establish technical feasibility; they do not establish these system-level benefits.

**Time to Correct Software (TTCS)** is a task-level experimental metric: elapsed authoring time to the first observed snapshot accepted by an independent grader. We track completion, context use, and regressions alongside it. [TTCS research protocol][protocol]

[Hypotheses](#hypotheses) · [Semantic verification](#high-performance-semantic-verification) · [Warehouse control](#warehouse-composition-control) · [Pilot 001](#ttcs-pilot-001) · [Pilot 004](#ttcs-pilot-004) · [Execution benchmarks](#rust-and-go-execution-benchmarks) · [Compiler scaling](#compiler-scaling) · [Cross-module study](#proposed-cross-module-experiment)

[SHA-256 checksums for site downloads]({{ '/assets/research/SHA256SUMS.txt' | relative_url }})

## Hypotheses

1. **Faster feedback can shorten repair loops.** Compare backend workflows using the same Splash source, model, and grading criteria. To isolate latency itself, hold visible checks constant and vary feedback delay.
2. **Compiler-derived context can reduce discovery and rework.** Test whether signatures, dependencies, effects, and diagnostic witnesses help agents make correct changes with less source context.
3. **Explicit authority contracts can improve review.** Test whether compiler evidence helps catch unintended authority changes that pass functional tests. Evaluate this separately from conventional authoring tasks.
4. **Semantic verification can improve integration and delivery.** Investigate whether compiler-derived authority comparisons, change impact, and provenance improve verification decisions and reduce integration costs and rework without weakening required evidence.
5. **Portable, deterministic execution can improve consistency.** Evaluate conformance across supported runtimes and embedding environments, including resource limits and explicit host authorization. Measure correctness and reliability separately from latency.

## High-performance semantic verification

As machines produce software faster, establishing the correctness and authority of those changes must become correspondingly inexpensive. Splash approaches this problem at the compiler level: it compares verified semantic representations of programs rather than asking a reviewer to reconstruct their consequences from textual diffs.

One example is required-approval analysis: determining which specific approval declarations occur on every resolved call path from an agent or tool root to a reachable privileged declaration. Splash uses the Lengauer–Tarjan dominator algorithm, canonical declaration identities, shared computation across equivalent roots, and independently bounded explanatory evidence. This establishes changes in modeled approval requirements without enumerating every possible execution path.

### Performance

**40,000 changed approval relationships across 40 agent roots in 296.04 ms.** The prepared comparison retained every known change.

<figure style="margin: 1.5rem 0;">
  <svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 600 300" width="100%" role="img" aria-labelledby="authority-chart-title authority-chart-description" style="display:block; font-family:var(--font-sans);">
    <title id="authority-chart-title">Prepared required-approval comparison latency</title>
    <desc id="authority-chart-description">Median latency rises from 6.21 milliseconds for 100 changed relationships to 211.09 milliseconds for 10,000. Exact values are in the table below.</desc>
    <g font-size="13" fill="var(--text-muted)">
      <line x1="64" y1="246" x2="576" y2="246" stroke="var(--border)" />
      <text x="54" y="250" text-anchor="end">0</text>
      <line x1="64" y1="204" x2="576" y2="204" stroke="var(--border)" />
      <text x="54" y="208" text-anchor="end">50</text>
      <line x1="64" y1="162" x2="576" y2="162" stroke="var(--border)" />
      <text x="54" y="166" text-anchor="end">100</text>
      <line x1="64" y1="120" x2="576" y2="120" stroke="var(--border)" />
      <text x="54" y="124" text-anchor="end">150</text>
      <line x1="64" y1="78" x2="576" y2="78" stroke="var(--border)" />
      <text x="54" y="82" text-anchor="end">200</text>
      <line x1="64" y1="36" x2="576" y2="36" stroke="var(--border)" />
      <text x="54" y="40" text-anchor="end">250</text>
      <text x="64" y="266" text-anchor="middle">0</text>
      <text x="192" y="266" text-anchor="middle">2,500</text>
      <text x="320" y="266" text-anchor="middle">5,000</text>
      <text x="448" y="266" text-anchor="middle">7,500</text>
      <text x="576" y="266" text-anchor="middle">10,000</text>
      <text x="64" y="20">Latency (ms)</text>
      <text x="320" y="288" text-anchor="middle">Changed approval relationships</text>
    </g>
    <polyline points="69.12,240.78 89.60,227.66 115.20,219.28 166.40,206.68 320.00,163.29 576.00,68.68" fill="none" stroke="var(--link)" stroke-width="2.5" stroke-linejoin="round" />
    <circle cx="69.12" cy="240.78" r="4" fill="var(--link)"><title>100 relationships: 6.21 ms</title></circle>
    <circle cx="89.60" cy="227.66" r="4" fill="var(--link)"><title>500 relationships: 21.83 ms</title></circle>
    <circle cx="115.20" cy="219.28" r="4" fill="var(--link)"><title>1,000 relationships: 31.81 ms</title></circle>
    <circle cx="166.40" cy="206.68" r="4" fill="var(--link)"><title>2,000 relationships: 46.81 ms</title></circle>
    <circle cx="320.00" cy="163.29" r="4" fill="var(--link)"><title>5,000 relationships: 98.47 ms</title></circle>
    <circle cx="576.00" cy="68.68" r="4" fill="var(--link)"><title>10,000 relationships: 211.09 ms</title></circle>
  </svg>
  <figcaption style="font-size:0.8rem; color:var(--text-muted); margin-top:0.5rem;">Prepared comparison medians on Apple M5. The separate 40-root workload is not part of this series.</figcaption>
</figure>

<div class="research-table" role="region" aria-label="Prepared semantic authority comparison timings" tabindex="0" markdown="1">

| Changed approval relationships | Median comparison time |
| ---: | ---: |
| 100 | 6.21 ms |
| 500 | 21.83 ms |
| 1,000 | 31.81 ms |
| 2,000 | 46.81 ms |
| 5,000 | 98.47 ms |
| 10,000 | 211.09 ms |

</div>

A separate 10,000-node fan-in fixture with a changed graph but no changed approval relationships completed in 129.44 ms. The 10,000-change comparison allocated 128.07 MB cumulatively. Complete CLI comparisons across five additional synthetic workloads, including source capture, verification, comparison, and JSON serialization, had medians between 48.28 and 83.98 ms.

### Semantic precision

Splash preserves individual declaration identities, known authority changes, comparison verdicts, and explicit analysis coverage. Explanatory evidence has a separate computation budget. When that budget is exhausted, the report identifies omitted witnesses without hiding established comparison rows. Independent conformance and compatibility tests accompany the performance measurements.

### Implications for software delivery

Semantic verification at these timescales could become a continuous part of autonomous software engineering, informing pull request review, concurrent change integration, regression verification, and release decisions. Instead of asking humans to reconstruct every security implication of a change, delivery systems could consume compiler-established evidence directly.

This is part of Splash's broader investigation into better software and better engineering workflows. Compiler-directed change verification and protected release integration remain research and engineering directions. Evaluate their effect on correct and authorized integration, review effort, rework, cost, and the path from intent to trustworthy production. No comparative system-level advantage has been established.

### Reproducibility and limitations

Prepared comparison measurements use five candidate samples per fixture on an Apple M5 with Darwin arm64, Go 1.26.3, and `GOMAXPROCS=10`. The measured candidate is `1bfbf355a6c5f6039d0f24f3c691b6fecb7a4ebb`, merged through [PR #57](https://github.com/gosplash/splash/pull/57) at `d4c347acb89c5ddbd2bf3aaef90aca3269882fa6`. Prepared timings exclude source capture, parsing, verification, and JSON encoding. CLI results use nine interleaved fresh-process samples per cell after priming. Allocation totals are cumulative bytes, not peak memory.

The fixtures are synthetic. Costs may grow when roots cannot share computation; the measurements do not establish general complexity bounds, runtime authorization, or production delivery performance. The technical case study includes the optimization history, baseline sampling limits, and detailed comparisons.

[Technical methodology and reproduction commands](https://github.com/gosplash/splash/blob/d4c347acb89c5ddbd2bf3aaef90aca3269882fa6/docs/design/authority-comparison-scaling.md) · [Raw measurements](https://github.com/gosplash/splash/blob/d4c347acb89c5ddbd2bf3aaef90aca3269882fa6/benchmarks/compiler/results/approval-path-scaling-apple-m5.json) · [Independent dominator conformance tests](https://github.com/gosplash/splash/blob/d4c347acb89c5ddbd2bf3aaef90aca3269882fa6/internal/callgraph/dominators_test.go)

## Warehouse composition control

In a staged Warehouse exercise, two changes received `preserved` when checked separately against a common baseline under distinct module contracts. The supplier change also changed declared authority outside its contract's property selection. Composing the changes made a newly privileged supplier declaration reachable from the inventory side and introduced a gated route. Both comparisons of the combined capture against the baseline returned `review_required`.

<div class="research-table" role="region" aria-label="Warehouse preservation results" tabindex="0" markdown="1">

| Module scope | Selected properties | Changes reported after composition |
| --- | --- | --- |
| Inventory | Declared authority, privileged reachability, required approval paths | Privileged reachability and required approval paths |
| Supplier | Public signatures, privileged reachability, required approval paths | Privileged reachability |

</div>

All four source captures verified. All nine original functional test methods passed on the baseline, each individual change, and the combined capture. The contracts pinned to the individual changes failed their identity checks when applied to the combined capture. [Module preservation contracts][preservation-contracts] · [Preservation implementation][preservation-implementation]

This controlled architectural demo informs a future concurrent TTCS experiment. Under matched conditions, the experiment could test whether compiler review evidence shortens the time to an independently accepted integrated change and record composition regressions and review interventions.

A separate synthetic GitHub fixture exercised the public preservation workflow with a digest-pinned verifier and signed review decisions. [Hosted preservation evidence][hosted-preservation-evidence]

The authority delivery paper connects this composition control to the hosted build and promotion checks. [Authority-preserving software delivery]({{ '/research/authority-preserving-delivery/' | relative_url }})

## TTCS Pilot 001

Six fresh Codex sessions repaired the same invoice-rounding bug in parallel. Each arm had three sessions using `gpt-6.2-sol` at medium reasoning effort, a short language reference, and the same restricted workspace tools. Splash used its Go-backed native build.

<div class="research-table" role="region" aria-label="Pilot 001 authoring results" tabindex="0" markdown="1">

| Language | Final solutions accepted | First accepted snapshots | Median |
| --- | ---: | --- | ---: |
| Go | 3/3 | 13.334 s, 15.007 s, 15.011 s | 15.007 s |
| Splash | 3/3 | 13.840 s, 13.952 s, 14.905 s | 13.952 s |

</div>

All six solutions passed 40 sealed cases and the nine checked-in cases. All used the same arithmetic repair with one write and one visible verification. The clock started before Codex launch, with snapshots scheduled at 15, 30, 60, 120, and 180 seconds where reached, plus submission. The observed ranges overlap. Each first accepted snapshot is an upper bound on when that patch became correct. A single public task with three samples per arm leaves comparative authoring efficiency unestablished.

Go used 241,367 input tokens, including 216,192 cached. Splash used 225,881, including 196,608 cached. If cached input is a subset of total input, that leaves 25,175 uncached for Go and 29,273 for Splash. The counters include repeated harness context. Actual monetary costs were unavailable. The initial tooling failure and its usage are retained separately.

[Download the Pilot 001 report, raw results, and reproduction kit]({{ '/assets/research/ttcs-pilot-001.tar.gz' | relative_url }}). The kit pins the source revision, session settings, toolchain image, and original case digest. Its public runner generates fresh grading inputs. Original sealed cases remain private.

### Reproduce Pilot 001 with fresh cases

Use Docker, Python 3.9 or later, and authenticated Codex CLI 0.170.0 access to the recorded model. This runs six fresh sessions in a separate directory.

```bash
scratch=$(mktemp -d)
mkdir "$scratch/kit" "$scratch/pilot"
curl -fsSL https://gosplash.dev/assets/research/ttcs-pilot-001.tar.gz \
  | tar -xz -C "$scratch/kit"
cp "$scratch/kit"/{pilot.py,Dockerfile,.dockerignore,prompt.txt,*-reference.md} "$scratch/pilot/"
git clone https://github.com/gosplash/splash.git "$scratch/repo"
revision=e15ec6de9706c5c084d577c43bace12361566800
git -C "$scratch/repo" archive "$revision" cmd internal go.mod benchmarks/ttcs/invoice \
  | tar -x -C "$scratch/pilot"
cd "$scratch/pilot"
mv benchmarks/ttcs/invoice fixture
docker build --platform linux/arm64 -t splash-ttcs-invoice:e15ec6d .
python3 -B pilot.py
```

## TTCS Pilot 004

This exploratory pilot compared four ways to deliver the same compiler-derived starter context. The source arm used conventional source access. Pull made the context available on request. Push included it in the initial prompt. Hybrid offered both. All four arms had the same source tools and public verification commands.

Sixteen hosted sessions used Codex CLI 0.170.0 and requested `gpt-6.2-sol` at medium reasoning effort. Each of four variants ran once in every arm. Two variants concerned caller changes in the VM and two concerned policy diagnosis with native execution. The backend stayed fixed within each variant. The run used a balanced launch order, a 120-second deadline, and [Splash revision `08f20c7`](https://github.com/gosplash/splash/tree/08f20c72e4687db9267759c91c8a037b7a7eef5c).

The protected grader checked functionality and applicable authority constraints after authoring. It replayed 64 immutable captures. All 16 submissions passed, and each arm produced four independently accepted snapshots. The elapsed time starts at process launch and ends at the first observed accepted snapshot. Grading took place afterward.

<div class="research-table" role="region" aria-label="Pilot 004 authoring results" tabindex="0" markdown="1">

| Context delivery | Accepted | Median time to first acceptance | Observed range | Input tokens | Uncached input tokens | File reads |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Source | 4/4 | 15.11 s | 13.37–16.80 s | 427,748 | 114,020 | 28 |
| Pull | 4/4 | 13.95 s | 13.34–14.55 s | 438,449 | 105,905 | 28 |
| Push | 4/4 | 14.04 s | 11.97–15.15 s | 433,648 | 92,272 | 25 |
| Hybrid | 4/4 | 14.38 s | 12.66–14.98 s | 437,038 | 107,054 | 22 |

</div>

Each context arm had higher total reported input and lower uncached input than the source arm. Input counts include repeated prompt context and tool metadata. The pull arm made four context requests. The hybrid arm received its starter packet in the prompt and made zero context requests. These observations describe one run per variant and arm. The sample is too small to establish a productivity advantage or infer the effect of retrieval when hybrid agents use it.

The [aggregate results]({{ '/assets/research/ttcs-pilot-004-summary.json' | relative_url }}) include paired timing summaries, cached input and output tokens, and the compiler executable digest. The task text, sealed cases, and session transcripts remain private. For a replication, pin the model and compiler, use fresh paired variants, verify byte-identical push and pull delivery, and grade immutable captures with an independently controlled oracle. A larger study can test whether the observed reduction in file reads persists when tasks require more cross-module discovery. [TTCS research protocol][protocol]

## Rust and Go execution benchmarks

The four paths run the same bounded invoice calculation. Every timed executable run passed the same independent nine-case oracle. The table reports median latency in milliseconds from 12 samples per applicable cell on an Apple M5 with macOS 27.0.1, Go 1.26.3, and Rust and Cargo 1.100.1. The report includes all 348 records, toolchain versions, per-phase timings where available, p95, and ranges. [Method and controls][rust-method] · [Raw JSON][rust-data]

<div class="research-table" role="region" aria-label="Execution benchmark results" tabindex="0" markdown="1">

| Workflow | Native Rust dev | Native Go | Splash through Go | Splash VM |
| --- | ---: | ---: | ---: | ---: |
| Static verification | 100.40 | 62.53 | 3.31 | 3.01 |
| Cold build to result | 347.29 | 1,689.94 | 1,698.62 | 3.94 |
| Warm build to result | 145.03 | 231.13 | 312.37 | 4.29 |
| Incremental edit to result | 277.69 | 307.33 | 315.40 | 4.39 |
| Unchanged source rerun | 105.39 | 139.45 | 296.82 | 3.33 |
| Prebuilt native binary launch | 4.16 | 5.51 | 5.60 | — |

</div>

Rust dev uses Cargo's incremental development profile. The separate optimized release arm recorded a 215.85 ms median for edit to result and 2.72 ms for prebuilt binary launch. Cold runs started with empty build caches or target directories and inherited OS caches. Rust used its preinstalled standard library. Static checks differ across the toolchains. Each end-to-end result includes the work of its developer command, including compilation where applicable. Prebuilt launch is a separate workflow, and these tests do not establish native runtime throughput or agent productivity. The [earlier Go and Splash run][vm-baseline] records its own warm-cache samples.

### Reproduce the execution comparison

Use Python 3.9 or later with the recorded Go, Rust, and Cargo versions on `PATH`. The two checkouts pin the benchmark harness and measured Splash compiler independently.

```bash
scratch=$(mktemp -d)
git clone https://github.com/gosplash/splash.git "$scratch/bench"
git -C "$scratch/bench" checkout --detach 61c6f087a97c4d1f21e2fe6d1922b07af95f4ffa
git -C "$scratch/bench" worktree add --detach "$scratch/compiler" \
  e15ec6de9706c5c084d577c43bace12361566800
(cd "$scratch/compiler" && go build -buildvcs=true -o "$scratch/splash" ./cmd/splash)
cd "$scratch/bench"
python3 -B benchmarks/ttcs/invoice/benchmark.py --splash "$scratch/splash" \
  --splash-revision e15ec6de9706c5c084d577c43bace12361566800 \
  --samples 12 --hardware "Apple M5" > "$scratch/execution-results.json"
```

### Invoice edit scaling

The same invoice operation was measured with 9, 90, and 900 checked inputs at the proposed v0.2 revision `643d0ef`. Each case adds one call and three printed values to the generated probe. The table reports median milliseconds from 12 oracle-graded samples per cell on a 10-core Apple M5 with 32 GiB of memory. [Reproduction and environment][invoice-scaling-method] · [All 180 timing records]({{ '/assets/research/invoice-edit-scaling-apple-m5-2026-11-30.json' | relative_url }})

<div class="research-table" role="region" aria-label="Invoice edit scaling results" tabindex="0" markdown="1">

| Invoice cases | Rust dev | Native Go | Splash through Go | Splash VM | Rust release |
| --- | ---: | ---: | ---: | ---: | ---: |
| 9 | 202.59 | 242.19 | 244.94 | 3.20 | 124.46 |
| 90 | 204.43 | 260.78 | 265.96 | 4.55 | 179.62 |
| 900 | 253.59 | 354.42 | 369.06 | 18.63 | 741.09 |

</div>

The 9,000-case run reached the 90-second Rust dev build limit during preparation. The harness emitted no comparative timings for that size. A separate untimed run accepted every case through the VM with both versions of the invoice function. These measurements cover the developer edit-to-result path for generated invoice probes.

### Larger invoice probes

The follow-up measured 900 and 1,800 cases on the same host and used the same compiler executable, benchmark revision and toolchain versions. The 900-case repeat used the same oracle digest. Each cell below reports the median of 12 oracle-graded samples in milliseconds. [Reproduction commands][invoice-extension-method] · [All 216 timing records]({{ '/assets/research/invoice-scaling-extension-apple-m5-2026-11-30.json' | relative_url }})

<div class="research-table" role="region" aria-label="Larger invoice edit to result timings" tabindex="0" markdown="1">

| Invoice cases | Rust dev | Native Go | Splash through Go | Splash VM | Rust release |
| --- | ---: | ---: | ---: | ---: | ---: |
| 900 | 259.00 | 354.63 | 370.74 | 17.72 | 741.17 |
| 1,800 | 310.34 | 544.79 | 577.55 | 30.61 | 1,678.69 |

</div>

The prebuilt-native launch and output measurements are available in the raw report and the reproduction notes. Each prebuilt measurement launches a native reference executable after one untimed verified launch. Edit measurements include the first launch after replacing the function with the equivalent edited implementation. Both workflows capture output. The VM figures in the edit table include source analysis, lowering, validation and execution. The generated probe grows the source and output with each added case. The original 3,600-case Rust dev build exited on `SIGBUS`. That run yielded zero matched timing records at that size.

### Invoice probe at 3600 cases

A separate 3,600-case run completed with a 32 MiB Rust compiler thread stack. The run used the same pinned Splash compiler and oracle generator. This comparison applies to the adjusted configuration at 3,600 cases. The table shows median edit-to-result latency in milliseconds from 12 graded samples per cell. [Reproduction and prebuilt launch timings][invoice-3600-method] · [All 108 timing records]({{ '/assets/research/invoice-scaling-3600-apple-m5-2026-11-30.json' | relative_url }})

<div class="research-table" role="region" aria-label="3600-case invoice edit to result timings" tabindex="0" markdown="1">

| Invoice cases | Rust dev | Native Go | Splash through Go | Splash VM | Rust release |
| --- | ---: | ---: | ---: | ---: | ---: |
| 3,600 | 424.91 | 1,103.58 | 1,130.37 | 55.81 | 4,449.76 |

</div>

## Compiler scaling

These in-process benchmarks measure synthetic programs on an Apple M5 running Darwin ARM64. Analysis includes file reads, parsing, typing, and call graph assembly. Each value below is a median of five samples, in milliseconds per operation. The [raw log]({{ '/assets/research/compiler-scaling-apple-m5-2026-11-27.txt' | relative_url }}) includes all 91 benchmark cells and allocation data.

<div class="research-table" role="region" aria-label="Compiler scaling results" tabindex="0" markdown="1">

| Workload | Analysis | Typed modules to VM IR | VM load with validation | VM execution |
| --- | ---: | ---: | ---: | ---: |
| 100 functions | 0.156 | 0.035 | 0.041 | 0.014 |
| 500 functions | 0.897 | 0.186 | 0.219 | 0.078 |
| 2,000 functions | 3.237 | 0.730 | 0.778 | 0.278 |
| 10,000 functions | 17.140 | 4.250 | 4.238 | 1.508 |
| 100 modules | 1.416 | 0.038 | 0.045 | 0.016 |
| 64 records × 32 fields | 2.134 | 0.838 | 0.646 | 0.196 |

</div>

A separate synthetic workload with 1,000 recursive policy groups measured 22.753 ms for analysis and 4.935 ms for safety checking. It exercised declared contracts at the EFF-001 candidate revision. The timing excludes inferred-effect analysis, CLI startup, native compilation, and external operations. VM execution reuses a validated VM. The 10,000-function chain uses an elevated frame budget. Treat these results as a baseline for synthetic scaling.

### Reproduce compiler scaling

Use Go 1.26.3 for reproduction. The raw log omits the original Go version. Measured source revision `f3c9890bac510e607b8e0469342a20901f5cc1e1` is the pinned EFF-001 checkout plus the [benchmark patch]({{ '/assets/research/compiler-scaling-f3c9890.patch' | relative_url }}).

```bash
scratch=$(mktemp -d)
git clone https://github.com/gosplash/splash.git "$scratch/scaling"
git -C "$scratch/scaling" checkout --detach 06e504f0adf545de56cdc282d119b78e75ddbf05
curl -fsSL https://gosplash.dev/assets/research/compiler-scaling-f3c9890.patch \
  -o "$scratch/scaling.patch"
git -C "$scratch/scaling" apply "$scratch/scaling.patch"
cd "$scratch/scaling"
GOMAXPROCS=10 go test ./cmd/splash -run '^$' -bench '^BenchmarkScaling' \
  -benchmem -benchtime=100ms -count=5 > "$scratch/scaling-results.txt"
```

## Proposed cross-module experiment

Study unfamiliar order-management software with roughly 20–30 modules and several hundred functions. Use matched Go and Splash starters, a common bug report, and public regression checks. Limit the first fixture to supported imports and in-process business logic. Agents must trace dependencies, change behavior across module boundaries, and preserve existing contracts. Compare native Go, Splash through Go, and Splash through its VM. The two Splash arms share a starter, model, tools, and acceptance rules. The Go comparison covers the combined language and toolchain workflow. A later condition can add structured diagnostics and semantic inspection.

Dry-run all three arms against shared behavior and regression gates. Use common checkpoints and submission for the primary completion curve. Capture additional snapshots at successful writes and link each visible verification to the checked revision by digest. After the session, grade the snapshots independently and report first correct write, first visibly verified correct revision, and submission separately. Track completion, regressions, source context delivered, files inspected, verification attempts, and cached and uncached usage.

Define infrastructure failures and reruns before dispatch. Treat an initial small run as a feasibility study. Comparative claims require multiple matched tasks, randomized arm order within task blocks, repeated trials, and a common deadline. Holdout tasks, starters, and sealed cases stay private until the experiments conclude. [Harness design][harness]

### Open methodological questions

- How much latency is spent on discovery and reasoning, tool and process startup, compilation, and candidate execution?
- How should a study measure source context delivered to the model separately from repeated harness context and cached tokens?
- Do structured compiler interfaces improve correctness against a Go arm with comparable semantic tooling?
- How many distinct tasks and repeated trials are needed to compare completion curves, regressions, and total cost per accepted solution?
- How should policy conformance be graded independently when the compared toolchains verify different properties?

[protocol]: https://github.com/gosplash/splash/blob/e15ec6de9706c5c084d577c43bace12361566800/docs/design/time-to-correct-software.md
[harness]: https://github.com/gosplash/splash/blob/e15ec6de9706c5c084d577c43bace12361566800/docs/design/ttcs-harness.md
[rust-method]: https://github.com/gosplash/splash/blob/0694a9b4ea833d4b6c96ee9a7063ecc2de1da826/benchmarks/ttcs/invoice/README.md
[rust-data]: https://raw.githubusercontent.com/gosplash/splash/0694a9b4ea833d4b6c96ee9a7063ecc2de1da826/benchmarks/ttcs/invoice/results/rust-comparison-apple-m5.json
[invoice-scaling-method]: https://github.com/gosplash/splash/blob/master/benchmarks/ttcs/invoice/README.md#apple-m5-invoice-edit-scaling
[invoice-extension-method]: https://github.com/gosplash/splash/blob/master/benchmarks/ttcs/invoice/README.md#extended-apple-m5-scaling
[invoice-3600-method]: https://github.com/gosplash/splash/blob/master/benchmarks/ttcs/invoice/README.md#invoice-probe-at-3600-cases
[vm-baseline]: https://raw.githubusercontent.com/gosplash/splash/e15ec6de9706c5c084d577c43bace12361566800/benchmarks/ttcs/invoice/results/vm-004-apple-m5.json
[preservation-contracts]: https://github.com/gosplash/splash/blob/42f1b9ae388d160083ee47b0f0583b6cd8e871ac/docs/design/semantic-compiler-interface.md#module-preservation-contracts
[preservation-implementation]: https://github.com/gosplash/splash/blob/42f1b9ae388d160083ee47b0f0583b6cd8e871ac/internal/compiler/authority_preservation.go
[hosted-preservation-evidence]: https://github.com/gosplash/splash-authority-review-fixture/blob/bf720338d95d7b16399d343e06d89b30ad693d40/hosted-auth003-evidence.json
