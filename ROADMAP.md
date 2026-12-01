# Splash Roadmap

**Designed for machines to write and humans to trust.**

Splash is an experimental programming language, semantic compiler, and execution environment for autonomous software engineering. The roadmap connects six complementary areas: authorship, semantic understanding, authority, verification, integration, and execution.

The objective is better software and more effective engineering workflows, not compilation speed in isolation. Fast tools enable frequent verification and informed decisions; the ultimate evaluation includes correctness, maintainability, authority preservation, reliability, effort, cost, rework, human oversight, and the time from intent to trustworthy production. Faster compilation alone is not evidence of better delivery, and passing functional tests alone is not evidence of preserved authority.

This is the canonical capability and evidence tracker, not a calendar or promise of production readiness. The [specification](SPEC.md) owns intended semantics, the [writing guide](GUIDE.md) explains usage, [release notes](https://github.com/gosplash/splash/releases) describe published artifacts, and the [research program](https://gosplash.dev/research/) owns empirical results. Historical plans record their original assumptions rather than competing with this roadmap.

## Current state · November 2026

The published prerelease is [v0.1.0-experimental.2](https://github.com/gosplash/splash/releases/tag/v0.1.0-experimental.2), built from [`5d7d92c`](https://github.com/gosplash/splash/commit/5d7d92cb847762618e0a6ee2536aee284545f701). The capability summary below describes mainline. The release notes define the capabilities in the pinned binaries.

| Area | Implemented on mainline, within supported scope |
| --- | --- |
| Canonical compiler | Captured typed source closure, resolved declaration identity and module ownership, declared and inferred effects, explicit coverage gaps, shared verification and an encapsulated `VerifiedProgram` for source artifact production. [#15](https://github.com/gosplash/splash/pull/15), [#17](https://github.com/gosplash/splash/pull/17), [#19](https://github.com/gosplash/splash/pull/19), [#20](https://github.com/gosplash/splash/pull/20), [#21](https://github.com/gosplash/splash/pull/21) |
| Agent Experience (AX-001–004) | Versioned diagnostics, checked function contracts, resolved caller/callee queries, indexed semantic facts, capture identities, bounded module summaries and compact dependency views. [#22](https://github.com/gosplash/splash/pull/22), [#23](https://github.com/gosplash/splash/pull/23), [#24](https://github.com/gosplash/splash/pull/24), [#27](https://github.com/gosplash/splash/pull/27), [#28](https://github.com/gosplash/splash/pull/28), [#31](https://github.com/gosplash/splash/pull/31) |
| Source authority | Modeled reachability, sandbox, containment, approval-context and selected classification checks; tool schemas derived from checked signatures. Missing required evidence blocks artifact production. |
| Authority comparison | AUTH-001 compares declared grants and supported public signatures. AUTH-002 also compares inferred effects, reachability, modeled operations, required approval paths, checked tool input constraints and selected source policies. [#33](https://github.com/gosplash/splash/pull/33), [#43](https://github.com/gosplash/splash/pull/43), [#45](https://github.com/gosplash/splash/pull/45), [#46](https://github.com/gosplash/splash/pull/46), [#47](https://github.com/gosplash/splash/pull/47), [#48](https://github.com/gosplash/splash/pull/48), [#49](https://github.com/gosplash/splash/pull/49) |
| Provenance | VER-002 binds emitted Go source to the verified capture, measured compiler executable and source-policy rules. The protected native reference workflow binds review evidence to the exact executable promoted in its hosted fixture. [#32](https://github.com/gosplash/splash/pull/32), [#70](https://github.com/gosplash/splash/pull/70) |
| Independent VM | Typed IR, validated bytecode, checked signed 64-bit arithmetic, named and qualified calls, recursion, immutable nested nominal records, scalar and nominal optionals, immutable lists and list fields, nested and optional lists, lazy coalescing, short-circuiting, ordered list iteration, unit and one-payload enums, exhaustive matching and checked Result propagation for admitted forms. A narrow static sandbox subset is admitted. [#14](https://github.com/gosplash/splash/pull/14), [#34](https://github.com/gosplash/splash/pull/34), [#35](https://github.com/gosplash/splash/pull/35), [#36](https://github.com/gosplash/splash/pull/36), [#37](https://github.com/gosplash/splash/pull/37), [#38](https://github.com/gosplash/splash/pull/38), [#39](https://github.com/gosplash/splash/pull/39), [#40](https://github.com/gosplash/splash/pull/40), [#41](https://github.com/gosplash/splash/pull/41), [#42](https://github.com/gosplash/splash/pull/42), [#44](https://github.com/gosplash/splash/pull/44), [#71](https://github.com/gosplash/splash/pull/71), [#73](https://github.com/gosplash/splash/pull/73), [#74](https://github.com/gosplash/splash/pull/74) |
| Runtime limits | Instruction and frame limits, a 4,096-element limit per list, and configurable cumulative logical aggregate-slot accounting across an invocation, preserving immutable structural sharing. These do not bound all traversal, serialization or physical memory costs. [#40](https://github.com/gosplash/splash/pull/40) |
| Distribution and research | Five-platform experimental compiler distribution; reproducible invoice comparisons against Go and Rust; completed exploratory TTCS pilots. No comparative autonomous authoring advantage has yet been established. [#16](https://github.com/gosplash/splash/pull/16), [research](https://gosplash.dev/research/) |

A prebuilt Splash binary executes the admitted VM subset, including closed portable applications, without an installed Go toolchain. The compiler and runtime are implemented in Go, and generated Go remains a transitional backend. The governed VM profiles demonstrate protected artifact admission and typed, role-bound invocation with an independent workload oracle. General effectful execution and production approval integrations remain future work. [Governed VM profiles](internal/bytecode/governed-artifact.md)

Source verification, backend admission, bytecode validation, runtime authorization and functional correctness establish different properties. None is a substitute for the others.

## Runtime milestones

The runtime roadmap tracks independently verifiable Splash capabilities. Invoice and Warehouse provide measured workloads with independent oracles. Keep the exact sources, fixtures and reproduction instructions for published evidence. Keep Warehouse application code in the standalone benchmark. Run Warehouse separately from compiler, runtime, binding, and release conformance, which use their own fixtures. Reproduce the governed application, deployment and packaging experiments from pinned revisions. [Experiment instructions](examples/README.md#warehouse-governed-application-experiments)

### 1. Independent application execution

The VM supports aggregate composition and allocation accounting, unit and one-payload enums, exhaustive matching, and checked Result construction and propagation. The independently graded [standalone Warehouse example](examples/warehouse-vm2/README.md) uses immutable stock records, unit-enum fulfillment states, checked Results and propagation.

- Keep recoverable Result propagation, arithmetic faults, authorization failures and exhausted budgets independently tested.
- Specify supported aggregate shapes precisely. Lists of optionals, nested optional wrappers, optional member access and maps should be introduced only where needed and with independent conformance. Define map key equality and iteration order before adding maps.
- The VM CLI accepts an explicit stdout byte budget for source and portable execution. The existing portable ceiling and embedding limits also apply. Bound aggregate traversal, serialization and input decoding separately from allocation accounting. Preserve nominal identity, immutable ownership and structural sharing; avoid recursively copying shared values.

**Exit evidence:** Run the closed aggregate probe and the [runtime conformance matrix](benchmarks/compiler/runtime-conformance.md), including clean-environment execution with Go absent from `PATH`. Verify propagated failures across source and portable execution and check exact and one-below budgets in the embedding tests. Use the standalone Warehouse oracle for measurements of multi-line orders, pricing, conservation, and source-to-result latency.

### 2. Governed stateful execution

**Status:** Splash's supported governed VM profiles exercise scoped reads and atomic commitment. The pinned Warehouse experiments demonstrate checked planning, separate approval issuance and a trusted SQLite adapter. The Go backend delegates source approval to its demonstration host adapter. [Governed experiment reproduction](examples/README.md#warehouse-governed-application-experiments)

- The verified read-only and typed commit tools use checked exports bound to exact declarations and roles (VM-007). Extend callable entry points while preserving checked scope and visibility.
- The typed operation registry carries scoped `inventory.lookup` (`DB.read`), `inventory.reserve` and `inventory.reserve_batch` (`DB.write`) through IR and bytecode (VM-008). Require the default-deny invocation model and checked request and result types for admitted operations.
- Request-bound approvals cover scoped inventory operations and source declarations with checked scalar parameters and a scalar return (VM-009 / AUTH-005). Trusted hosts can supply a durable source approval store that atomically consumes an independently provisioned issuance before the VM enters the body. The typed SQLite reference binds issuance to the promoted artifact and verifies replay protection across worker processes and restarts. Its typed promotion metadata is synthetic. Hosted validation under separate administration and cross-host durability require separate evidence. [VM source approval](docs/design/splash-ir-and-vm.md#source-level-approval) · [Cross-process conformance #131](https://github.com/gosplash/splash/pull/131)
- Test atomic host operations and preserve explicit business failures when a reservation cannot be fulfilled.
- Ordinary source execution can pass cooperative cancellation to trusted approval stores. It preserves an unclaimed issuance and distinguishes a confirmed claim from an unknown outcome. Extend runtime resource accounting and auditable host decisions (VM-010). A trusted adapter must honor its declared resource, failure and side-effect contract; validating a returned value does not undo a completed mutation.

**Exit evidence:** Execute the governed workflow entirely through the Splash VM without generating Go. Independently grade dispatched operations, resulting inventory state and audit events. Demonstrate no dispatch or governed mutation on missing grants, wrong scopes, invalid requests, exhausted pre-dispatch budgets and denied, mismatched or replayed approvals. Test business failure, atomicity, cancellation and adapter failure under a documented trust model.

### 3. Portable artifacts and embedding

**Status:** Closed VM artifacts are experimental. The VM validates and runs governed artifacts for the supported inventory profiles. The pinned Warehouse experiment demonstrates protected loading and typed Go invocation. Broader governed distribution depends on repeatable protected promotion and packaging evidence at the artifact boundary. [Governed artifact profile](internal/bytecode/governed-artifact.md) · [Typed protected admission #129](https://github.com/gosplash/splash/pull/129)

- The closed v1 format validates structure, types and operands within format and validation-work bounds. The governed profiles validate admitted typed imports and role-bound exports. The runtime applies execution limits at invocation (VM-011). [Closed application artifact format](internal/bytecode/closed-artifact.md) · [Governed artifact profiles](internal/bytecode/governed-artifact.md)
- Link the approved source closure, exact verifier, policy rules, build inputs and executable bytes. Require protected reanalysis or authenticated evidence for governed loading; an artifact cannot establish its own trust merely by carrying a manifest.
- The Go embedding API runs closed applications (VM-012). Closed conformance covers macOS arm64, Linux arm64, iOS Simulator and a physical iPhone 17 through the documented Swift, Kotlin/JVM and C entry points. Android arm64 native shell, signed APK/JNI and separate Gradle consumers cover API 24 and 36 emulators. Hosted publisher provenance and authenticated package replay cover the documented closed packages. [Closed Go embedding](docs/design/splash-ir-and-vm.md#closed-go-embedding) · [Authenticated runtime packages](bindings/README.md)
- Evaluate the VM as the preferred execution path for supported programs (VM-013). Retain Go for transitional compatibility and differential testing until the supported replacement is established.

**Exit evidence:** Run the same independent application oracle through source execution, validated artifact loading and the embedding API. Reject corrupt, mismatched, stale and untrusted artifacts and invalid invocation values. Demonstrate equivalent supported behavior, bounded resource use and reproducible packaging across supported platforms.

## Parallel workstream: authority and release verification

Authority comparisons are currently source-review evidence. Both captures must verify, but individual comparison properties may still have incomplete evidence. The default v1 report remains available; semantic comparisons use the opt-in v2 report.

```sh
splash authority diff base.splash head.splash --json
splash authority diff base.splash head.splash --json --semantic
```

| Milestone | Status and next result |
| --- | --- |
| AUTH-001 | **Landed.** Declared grants and supported public signature comparison. |
| AUTH-002 | **Landed for modeled properties.** Compare inferred effects, privileged reachability, modeled operations, required approval paths, tool declarations and checked input constraints, redlines, sandbox and containment rules, and classification. Runtime invocation eligibility remains a separate boundary. |
| AUTH-003 | **Hosted reference validated.** Protected provisioning keeps baselines, required properties, verifier identity and review decisions outside candidate write access. The verifier supports module-scoped preservation and authenticated decisions. [#64](https://github.com/gosplash/splash/pull/64) |
| AUTH-004 | **Hosted reference validated.** The reference build binds reviewed source and policy evidence to a Linux amd64 executable. Protected promotion checks the evidence and stages the exact graded binary. [#70](https://github.com/gosplash/splash/pull/70), [authority delivery paper](https://gosplash.dev/research/authority-preserving-delivery/) |
| AUTH-005 | **Scoped runtime implemented.** Exact requests, independent grants, and issued approvals govern the supported inventory operations. The pinned Warehouse reference demonstrates local SQLite conformance for cross-process replay, rollback, and reconciliation. A separately administered hosted typed deployment and production authorization integrations remain open. [Durable reservation #122](https://github.com/gosplash/splash/pull/122) · [Typed conformance #131](https://github.com/gosplash/splash/pull/131) |

Every compared property should distinguish known changes from missing evidence. Never interpret an unchanged declared-grant report as proof of unchanged reachable authority. Preserve deterministic witnesses and scope information; do not implement a second semantic resolver for comparisons.

## Parallel workstream: agent experience and research

AX-001 through AX-004 establish the compiler interface for machine-readable feedback and semantic discovery. They are not proof that agents become more effective when given that information.

The initial Time to Correct Software (TTCS) pilots established authoring and harness feasibility. Pilot 003 compared text, JSON and semantic tooling. Its clock-corrected rerun remained inconclusive. Pilot 004 tested how the delivery of compiler context affects repository discovery.

**Pilot 004 completed.** All 16 measured sessions passed independent grading across four task variants. The exploratory comparison leaves the productivity effect unresolved. The aggregate results include elapsed time, reported input and cache counts, source reads and tool calls. Task source, case material and individual traces remain private. [Pilot 004 results](https://gosplash.dev/research/#ttcs-pilot-004)

| Pilot 004 arm | Context delivery |
| --- | --- |
| Control | Conventional source access |
| Pull | Matched semantic starter packet on request |
| Push | Same packet supplied automatically |
| Hybrid | Automatic delivery plus on-demand access |

Keep compiler, model, backend within each workload, shared tools, task instructions and budgets pinned. Protect the functional oracle and applicable authority baseline from candidate changes. Capture immutable revisions; grade functional correctness and authority preservation independently. Report time to accepted revision, visible verification and submission; context tokens, discovery and fallback reads, iterations, costs, failures and uncertainty. Publish negative and inconclusive outcomes.

**Next AX work, driven by evidence:** dependency-impact queries, finer policy diagnostics, whole-report bounds with explicit omitted counts, and paginated or incremental context where necessary. Continuations, if introduced, must bind to analysis identity, canonical target, query and ordering contract. Keep versioned interfaces compatible. Defer daemon, LSP/MCP or broader automatic context delivery until measured needs justify them.

**Longer-term research direction:** evaluate software quality and the effectiveness of the entire engineering workflow, from recorded intent through verification, integration and deployment. Measure independently accepted outcomes, authority preservation, review and rework, maintainability, cost, coordination, and elapsed time. TTCS remains a task-level metric, not the overall objective. Investigate compiler-derived change impact, test selection, semantic review and integration evidence as ways to reduce human-oriented discovery and handoff overhead. Treat alternative review and merge workflows as experiments, not established product commitments. Compare with strong conventional tooling, including semantically augmented Go, before making language-level efficacy claims.

The follow-up to Pilot 004 compares the evidence available during integration and measures independently accepted composition and verified sandbox deployment. [Concurrent integration study](docs/design/concurrent-integration-study.md)

The compiler reports semantic change impact. The archived four-command experiment demonstrates command-level test attribution. The closed pure-VM reference also compares hosted preparation and replay evidence under pinned policies. Selection and evidence applicability run in shadow mode, with full CI, replay and release verification still required. [Calibration and applicability evidence #96](https://github.com/gosplash/splash/pull/96)

See [TTCS protocol](docs/design/time-to-correct-software.md), [semantic compiler interface](docs/design/semantic-compiler-interface.md) and [invoice benchmarks](benchmarks/ttcs/invoice/README.md).

## Performance and conformance

Maintain fast deterministic feedback as verification and runtime coverage expand. The matched invoice benchmark measured median incremental edit-to-result latency of 277.69 ms (Rust), 307.33 ms (native Go), 315.40 ms (Splash through Go) and 4.39 ms (Splash VM) on Apple M5. These are workload-specific development feedback measurements, not native throughput or autonomous authoring results.

- Benchmark analysis, verification, backend admission, lowering, validation, execution, hashing and serialization separately; also measure full CLI feedback and agent-visible context.
- Include rejected and indeterminate inputs, wide graphs, overlapping policy roots, deeply shared values and exact resource boundaries. Track allocations, retained memory, output bytes/tokens and latency distributions.
- Preserve independent behavior oracles across supported backends. Go output is useful differential evidence, not the normative semantics of Splash. Keep unsupported cases explicit.
- Pin revisions and publish commands, environment, cache conditions and raw samples. The invoice harness now supports reproducible larger samples with the same matched oracle. Recheck integration candidates with relevant tests, race tests, vet, independent graders and platform CI. Keep research runs pinned independently of ongoing compiler changes. [Scaled invoice harness #133](https://github.com/gosplash/splash/pull/133)

## Release direction

| Horizon | Proposed capability gate |
| --- | --- |
| Current experimental prerelease | [v0.1.0-experimental.2](https://github.com/gosplash/splash/releases/tag/v0.1.0-experimental.2) is published from `5d7d92c`. The tag and all five public executable downloads were verified against the approved build matrix. |
| v0.2 target | Independent standalone execution and a governed VM slice with explicit host grants and tested approval and denial. Validate the exact release candidate and downloadable binaries against independent oracles. Document the supported governed artifact scope and the local or synthetic evidence. |
| Subsequent releases | Portable artifacts, protected deployment evidence, embedding and progressively broader application integrations. Decide version boundaries using conformance and adoption evidence rather than dates. |

These are proposed release gates, not commitments to a release date or a production-grade security guarantee.

## Later ecosystem work

Retain the original roadmap's application ambitions, but sequence them behind the relevant runtime and authority foundations:

| Area | Dependency |
| --- | --- |
| `std/db`, `std/http`, `std/cache`, `std/queue`, `std/storage` | Typed scoped host contracts, deterministic fixtures, adapter conformance and transaction/failure semantics; production backends follow demand. |
| `std/ai`, AI error recovery and `@budget` | Real provider execution, a reviewed failure/recovery model (`catch AIError` remains a proposal, not a settled replacement for typed results), trusted usage accounting and enforced runtime limits. |
| Approval integrations (webhook/Slack) | Request-bound approvals, authenticated decisions, nonblocking lifecycle and replay/denial tests. |
| `splash new`, `splash dev`, zero-infrastructure development | Stable reference applications and in-memory adapter contracts. |
| `std/safety`, audit and deployment tooling | Provenance, redacted auditable action/decision records, protected authority review and artifact linkage. |
| `splash migrate`, dependency grants and package resolution | Demonstrated application needs, typed database contracts and a defined package trust model. |
| Effect polymorphism, WASM, native machine code, self-hosting | Separate design and evidence-backed initiatives; not prerequisites for independent governed VM execution. |

## Non-negotiable constraints

- No ambient application access to host capabilities. Static effect checks and runtime grants complement rather than replace one another.
- No gradual `any` escape from checked type contracts. No bypass of a redline within its defined scope. The earlier `@bypass` proposal is deferred for explicit review: any exception to other policy must be externally authorized, narrowly scoped, attributable and visible in comparisons, never a candidate-controlled escape hatch.
- Canonical semantic facts are shared by checking, verification, inspection and executable lowering. Unsupported evidence cannot silently become a clean required-policy verdict.
- Preserve deterministic, bounded behavior and fail closed at applicable trust boundaries. State limitations explicitly, including trusted adapters, incomplete classification/data-flow coverage and the need for OS-level isolation of untrusted workloads.
- Treat functional correctness, authority preservation, research outcomes and adoption readiness as separate evidence gates. Do not claim universal authoring superiority or production security before those claims are independently supported.

The objective is not to recreate Go in another syntax. It is to establish an execution and development environment in which machines can produce correct software efficiently and humans can independently establish what that software is authorized to do.
