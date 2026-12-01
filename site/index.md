---
layout: default
title: v0.2 Whitepaper
description: Splash's v0.2 whitepaper covers autonomous software authorship, semantic verification, protected delivery, and independent execution.
whitepaper_version: v0.2
---

# Splash

**A language and verification environment for autonomous software engineering**

*Zach Graves · Whitepaper v0.2 · December 2026*

**Designed for machines to write and humans to trust.**

Splash is a statically typed language for backend and control-plane software. Its compiler exposes checked program facts to authors, its verifier evaluates explicit authority contracts, and its VM executes supported programs with defined semantics and resource limits.

This edition describes the staged experimental v0.2 release candidate at `343d509` and draws on separately pinned research. The April 2026 v0.1 paper records the original design for governing AI agents. This edition follows the same authority question through authorship, integration, deployment, and execution. [v0.2 source snapshot][release-capture] · [Original April 2026 whitepaper][original]

[Get started][quickstart] · [Specification][specification] · [Research][research] · [Capability status][roadmap]

## Abstract

Faster authorship can move a bottleneck downstream. A change written in minutes still has to be understood, tested, integrated, approved where required, and released. Splash explores how language semantics can make that work cheaper and more precise. A single checked analysis supports diagnostics, function and dependency queries, authority comparisons, and the compiler's artifact gates. Independent tests establish behavior. Protected workflows link review and build evidence to executable bytes. A bounded VM provides fast feedback and a separate runtime authorization boundary for supported host operations. Published experiments demonstrate specific gains in execution feedback and cases where semantic review catches authority changes that functional tests miss. The effect on total engineering effort and delivery time remains open.

## 1. The production bottleneck

Sprints, issue trackers, pull requests, and CI help people coordinate work and establish confidence in a release. Increasing the rate at which agents write code also increases the rate at which changes arrive at review and integration. A faster edit loop helps the author. If most elapsed time is spent waiting for validation, review, or deployment, the same improvement may barely change when the software is available.

Splash treats two roles separately. A coding agent can maintain an invoice service that runs without an embedded model. An application can also expose tools to an agent and limit the operations it may reach or request. The first role needs precise discovery, feedback, and independent grading. The second needs explicit authority at source, deployment, and execution. A single compiler can supply semantic evidence for both roles, and the same checks apply regardless of who wrote the code.

**Time to Correct Software (TTCS)** measures how long it takes to reach an independently accepted revision. **Time to Production (TTProd)** extends the interval from intent through integration, verification, review, and deployment. The two measures can move independently. An improvement in either leaves questions about correctness, cost, maintainability, and oversight that need their own evidence. [TTCS protocol][ttcs] · [Concurrent integration study design][concurrent]

## 2. A compiler authors can query

The compiler captures the source closure and builds a checked representation with declaration identities, types, resolved calls, declared authority, inferred effects, and gaps in the evidence. Verification and semantic queries consume that representation. Compact reports return a bounded prefix, with separate fields for omitted rows and incomplete semantic coverage. A digest identifies the captured source, and the analysis identity additionally accounts for the entry point and rules version. Separate CLI invocations take separate captures, so a client comparing reports can check their identities. [Semantic compiler interface][semantic]

Save this pure program as `main.splash`.

```splash
module invoice

fn total(quantity: Int, unit_cents: Int) -> Int {
    return quantity * unit_cents
}

fn main() {
    println(total(4, 2500))
}
```

```bash
splash check main.splash --json
splash inspect main.splash invoice.total --json
splash callers main.splash invoice.total --json --compact --limit 10
splash run main.splash --backend vm
```

The inspection returns the checked signature. The caller query identifies `invoice.main`. The VM prints `10000`. A coding agent can use the caller evidence to assess a proposed signature change and read the implementation when it needs to understand the business rule. On a measured 80-relationship fixture, the compact report containing all rows used 5,786 bytes, down from 53,764 for the full report. The full report carries call-site witnesses. Delivered bytes and total model input are separate measurements. [Compact query measurements][compact]

## 3. Authority has several enforcement points

A `needs` clause declares capabilities. For resolved calls, the verifier checks that the caller covers the callee's declared grants, including unused grants. Inference separately reports effects reached through modeled operations. Agent and tool declarations identify policy roots. Redlines, sandbox rules, and module containment constrain modeled reachability, and classification checks apply to supported sinks and type shapes. Tool schemas are derived from the checked signature for supported input shapes. [Language specification][specification] · [Source policy and effect coverage][effects]

Source verification can return `verified`, `rejected`, or `indeterminate`. A known violation yields rejection. A required fact the compiler cannot establish yields an indeterminate result when no known violation takes precedence. A verified verdict establishes that required source checks passed. Effect evidence elsewhere in the closure can still be incomplete. The compiler's artifact APIs require a `VerifiedProgram` bound to the analysis that passed those checks. Inspection remains available when a checked representation exists. [Verification and artifact production][verified]

The resulting evidence has distinct uses.

| Layer | Evidence it provides |
| --- | --- |
| Source verification | Required modeled policies held for the captured program. |
| Backend admission and validation | The selected backend supports the program and its executable representation meets the backend's checks. |
| Functional grading | An independent oracle observed the expected behavior on the tested inputs. |
| Protected promotion | The artifact matches the reviewed integration revision, trusted build evidence, and the bytes that passed grading. |
| Runtime authorization | An admitted operation has an applicable grant, scope, and approval for the concrete request where required. |

## 4. Review the combined change and bind it to the artifact

A textual diff can leave every grant declaration untouched while adding a call path to a privileged function. Splash compares declared authority and public signatures, and its semantic report also covers modeled effects, reachable operations, approval paths, and other policy facts. A preservation contract selects the properties that must remain unchanged. Module-scoped contracts evaluate relevant relationships across the captured closure, including paths that originate outside the protected module. [Semantic authority comparison][comparison] · [Module preservation contracts][preservation]

In a staged Warehouse control, an inventory edit and a supplier edit each preserved its own module contract against a common baseline. The combined candidate passed all nine original functional test methods and required fresh authority review. The edits together changed privileged reachability and required approval paths. This control used a small, independently graded example and demonstrates why integration needs evidence for the actual combined revision. [Warehouse composition control][composition]

The protected delivery reference provisions the baseline, preservation contract, verifier identity, and reviewer policy outside the candidate's write access. A reviewer can authorize specific changes through an authenticated decision tied to the exact candidate and comparison. The protected native build consumes the verified generated Go source. Promotion checks current policy and build evidence, independently grades the executable, and stages the exact bytes that passed. Four successful hosted promotions staged executables byte-identical to the protected builds. The fixture used Linux amd64 and a single administrator, with separate evidence for denials and mismatched inputs. [Authority-preserving delivery study][delivery]

## 5. Execute with a bounded runtime

The compiler lowers verified source through typed IR to validated bytecode for the independent Splash VM. Supported programs include checked signed 64-bit arithmetic, immutable records and lists, and typed results. A prebuilt Splash CLI runs supported source and closed portable artifacts without an installed Go toolchain. Go is the implementation language, and native builds still default to the Go backend.

```bash
splash build main.splash --target vm -o invoice.spb
splash run invoice.spb --backend vm
```

The closed artifact has a bounded format and runs without host grants. The VM meters instructions, frame depth, and aggregate allocation. The portable CLI caps output at 128 KiB per run. Closed artifacts also have documented Go, C, Swift, and Kotlin/JVM embedding paths within their tested platform scope. [VM and execution limits][vm] · [Closed artifact format][artifact] · [Embedding conformance][bindings]

Governed profiles add typed host imports and explicit invocation grants for supported operations. A trusted host supplies resource scope and an independently issued, request-bound approval where required. The VM checks admission before dispatching the operation. Trusted adapters remain responsible for the actual resource boundary and side effects. Closed embedding, governed invocation, and OS process isolation each have their own contracts. [Governed artifact profiles][governed]

## 6. What the experiments establish

**Execution feedback.** In the matched Apple M5 invoice benchmark, median incremental edit-to-result time was 4.39 ms through the Splash VM, 307.33 ms through native Go, 277.69 ms through Rust's development profile, and 315.40 ms through Splash's Go backend. Each timed result passed the same independent oracle. The timings include the work of each development command, including native compilation where applicable. Native launch and runtime throughput are separate questions. [Matched benchmark, raw data, and reproduction][invoice]

**Autonomous authoring.** In Pilot 001, agents repaired the same invoice defect in three Go trials and three Splash trials. All six submissions passed. In Pilot 004, all 16 submissions passed across four task variants and four context delivery conditions. The semantic-context conditions used more total reported input and less uncached input than conventional source access. The experiments establish feasibility and leave comparative authoring productivity unresolved. [Pilot 001][pilot-001] · [Pilot 004][pilot-004]

**Verification and integration.** In a synthetic prepared comparison, Splash reported 40,000 changed approval relationships across 40 roots in a median of 296.04 ms on an Apple M5. That measure excludes capture, parsing, source verification, and JSON encoding. The compiler's impact report walks dependencies in both the base and candidate captures, so removed declarations and edges can still inform the result. The change-verification work tests proposed selection and evidence reuse in shadow mode. Incomplete attribution or unmodeled inputs can require fresh replay. Full CI and release checks remain in force. The broader question is whether these tools lower the cost of accepting an integrated change while preserving functional and authority evidence. [Authority comparison measurements][verification-bench] · [Impact report][impact]

## 7. Where evidence is still needed

- **Semantic context.** Determine when compiler facts replace source discovery and how proactive delivery affects total context, errors, and time to an accepted change.
- **Authority coverage.** Extend evidence where source analysis and runtime admission leave gaps. Test production adapter behavior and independent operating controls under the intended trust model.
- **Portable execution.** Establish supported application parity, debugging and packaging readiness before changing default execution behavior.
- **Integration.** Measure missed failures, fallback rates, review and coordination effort, and total delivery time on exact combined candidates. Keep functional and authority grading separately auditable.

Splash's thesis is that the language and compiler can take on more of the work of establishing what a change does and what it is allowed to do. Human reviewers can then spend more of their attention on intent, tradeoffs, and consequential decisions. The v0.2 work makes that thesis testable from a local edit through a protected release. [Capability status and roadmap][roadmap] · [Open research questions][questions]

[release-capture]: https://github.com/gosplash/splash/tree/343d509f74a35a106c3fda1554addff13f4abb6d
[original]: https://github.com/gosplash/splash/blob/45b7644f27a850d830ea0e6687e7c2bcaa96d9b7/WHITEPAPER.md
[research]: https://gosplash.dev/research/
[ttcs]: https://github.com/gosplash/splash/blob/343d509f74a35a106c3fda1554addff13f4abb6d/docs/design/time-to-correct-software.md
[concurrent]: https://github.com/gosplash/splash/blob/343d509f74a35a106c3fda1554addff13f4abb6d/docs/design/concurrent-integration-study.md
[semantic]: https://github.com/gosplash/splash/blob/343d509f74a35a106c3fda1554addff13f4abb6d/docs/design/semantic-compiler-interface.md
[compact]: https://github.com/gosplash/splash/blob/343d509f74a35a106c3fda1554addff13f4abb6d/docs/design/semantic-compiler-interface.md#compact-context-measurements
[specification]: https://github.com/gosplash/splash/blob/343d509f74a35a106c3fda1554addff13f4abb6d/SPEC.md
[effects]: https://github.com/gosplash/splash/blob/343d509f74a35a106c3fda1554addff13f4abb6d/docs/design/semantic-compiler-interface.md#declared-authority-and-inferred-effects
[verified]: https://github.com/gosplash/splash/blob/343d509f74a35a106c3fda1554addff13f4abb6d/docs/design/semantic-compiler-interface.md#verified-artifact-production
[comparison]: https://github.com/gosplash/splash/blob/343d509f74a35a106c3fda1554addff13f4abb6d/docs/design/semantic-compiler-interface.md#semantic-authority-comparison-v2
[preservation]: https://github.com/gosplash/splash/blob/343d509f74a35a106c3fda1554addff13f4abb6d/docs/design/semantic-compiler-interface.md#module-preservation-contracts
[composition]: https://gosplash.dev/research/#warehouse-composition-control
[delivery]: https://gosplash.dev/research/authority-preserving-delivery/
[vm]: https://github.com/gosplash/splash/blob/343d509f74a35a106c3fda1554addff13f4abb6d/docs/design/splash-ir-and-vm.md
[artifact]: https://github.com/gosplash/splash/blob/343d509f74a35a106c3fda1554addff13f4abb6d/internal/bytecode/closed-artifact.md
[bindings]: https://github.com/gosplash/splash/blob/343d509f74a35a106c3fda1554addff13f4abb6d/bindings/README.md
[governed]: https://github.com/gosplash/splash/blob/343d509f74a35a106c3fda1554addff13f4abb6d/internal/bytecode/governed-artifact.md
[invoice]: https://gosplash.dev/research/#rust-and-go-execution-benchmarks
[pilot-001]: https://gosplash.dev/research/#ttcs-pilot-001
[pilot-004]: https://gosplash.dev/research/#ttcs-pilot-004
[verification-bench]: https://gosplash.dev/research/#high-performance-semantic-verification
[impact]: https://github.com/gosplash/splash/blob/343d509f74a35a106c3fda1554addff13f4abb6d/docs/design/semantic-compiler-interface.md#change-impact-json-v1
[roadmap]: https://github.com/gosplash/splash/blob/master/ROADMAP.md
[questions]: https://gosplash.dev/research/#open-methodological-questions
[quickstart]: https://github.com/gosplash/splash#quick-start
