# Semantic compiler interface

Central compiler architecture proposal. Splash's language defines types, contracts and effects. The semantic compiler resolves those facts and exposes them to humans and agents. The trust architecture governs which verified facts can authorize artifact production and release. The [repository assessment](repository-assessment.md) describes the current implementation. This proposal extends the [April analyzed-program design](../superpowers/specs/2026-04-07-splash-language-positioning.md#L294).

The [kickoff decision](../decisions/2026-11-26-analyzed-program-and-verification.md) adopts this direction. The implemented compiler retains captured source and typed modules, resolves named calls, and requires an in-process `VerifiedProgram` after checking required source policies. Go emission, tool export, and VM lowering consume this handle. The `check` command now has a [versioned JSON report](#check-json-v1). Inspect and dependency reports include versioned capture identities. Persisted artifact provenance remains proposed. [Verification implementation](../../internal/compiler/verification.go)

## The analyzed program

The analyzed program is the compiler's canonical semantic representation. A shared entry point takes an explicit entry file, source reader and compilation configuration. It owns the source closure and retains typed modules, symbol bindings, call resolutions, provenance and policy evidence in an immutable snapshot. The parser, type checker, safety passes and backend keep distinct responsibilities and share those facts. Verification, tool export and lowering depend on this representation. Agent tooling consumes versioned projections of it. The public contract is the meaning of those projections and their coverage. Internal Go types can evolve independently.

```mermaid
flowchart LR
    S[Entry and source snapshot] --> P[Load, parse and bind]
    P --> T[Type and resolve calls]
    T --> G[Build semantic graph]
    G --> A[AnalyzedProgram]
    A --> C[Inspect and diagnose]
    A --> V[Verify required properties]
    V --> R[Property evidence and verdict]
    V -->|Complete passing evidence| W[VerifiedProgram]
    W --> B[Go emission and native build]
    W --> D[Authority snapshot and tool export]
```

Start with a small Go representation and indexes over existing compiler data. Keep pointer-keyed expression typing inside a snapshot. Make call resolutions and per-module ownership available to graph construction, effects, approval propagation and lowering. Flatten only at Go lowering, with deterministic, collision-safe emitted names.

Resolved edges carry caller and callee IDs, a call-site range, resolution kind, and a completeness state. Dynamic/indirect calls may require multiple candidate targets or an explicit unsupported or trusted boundary. Preserve reverse indexes and use stable ordering for witness selection. Record the policy rules applied and provenance for derived edges and annotations. A missing edge is unknown when analysis cannot account for the call site. An empty complete result has explicit coverage for its query scope.

Identify top-level symbols with a canonical module locator, declaration kind and declared name in the current snapshot. Use package identity and module-relative path today, with a future distinct dependency identity when a resolver exists. Import aliases, checkout paths, line numbers, display strings and generated Go names are unsuitable identity. Preserve locations separately. Detect ambiguous or duplicate declarations during binding. A rename normally appears as remove/add across revisions. A user-supplied rename map can help review and requires separate validation for policy decisions.

## Verified artifact production

Make verification a typed transition. `AnalyzedProgram` can retain incomplete facts for inspection. `VerifiedProgram` encapsulates the immutable analyzed snapshot and the passing evidence required by the verifier's artifact ruleset. Go emission, native build, verified tool export and verified authority snapshots consume this stronger type. The same verification path supplies `check` and the artifact commands. Model requirements by artifact purpose where they differ, and validate that the verified value covers the requested purpose.

```go
func Analyze(input SourceSnapshot, config Config) (*AnalyzedProgram, error)
func Verify(program *AnalyzedProgram) (*VerifiedProgram, VerificationReport, error)
func Emit(program *VerifiedProgram) ([]byte, error)
func Build(program *VerifiedProgram, config NativeBuildConfig) (NativeArtifact, error)
func ExportTools(program *VerifiedProgram) (*ToolManifest, error)
```

These signatures illustrate the broader design. The current `Verify` returns a report and a typed error for a rejection or indeterminate result, with no verified value. Keep the verified state private and construct it only inside the verifier. Because Go callers can still pass nil or create a zero value of an exported struct, centralize rejection of invalid handles in the artifact implementation and keep raw lowering private. Expose read-only projections or copies, never mutable maps, slices or AST pointers. Changing the source snapshot or any trust input requires fresh analysis and verification. A serialized report cannot construct a verified value.

Conformance tests should exercise these entry points and every artifact CLI command with passing, rejected and indeterminate fixtures. Include a test that changes source on disk between verification and emission. The artifact must come from the captured snapshot, or the operation must fail if its declared build inputs cannot be supplied. Native build and runtime test outcomes are separate from the static verifier's verdict.

## Declared authority and inferred effects

Proposed refinement of the documented caller–callee subset rule. Keep `needs` as an explicit declaration of permitted effects. Infer a conservative set of effects a function may exercise from its checked operations, resolved callees and trusted external summaries. For each function, require inferred effects to be a subset of declared authority. A diagnostic should identify the responsible operation or call site and a witness to the originating effect. Recompute summaries across recursive call groups to a fixed point. Unknown calls or unmodeled boundaries propagate uncertainty to the affected callers and roots. An empty complete set and an unknown set have different meanings.

Enforce both invariants in the initial design.

| Invariant | Check |
| --- | --- |
| Implementation conformance | `Inferred(f) ⊆ Declared(f)` for each function. |
| Call contract compatibility | `Declared(callee) ⊆ Declared(caller)` for every resolved target of a call. |

The second rule lets callers reason from a callee's contract even if a later conforming implementation starts exercising a previously unused grant. Inferred effects describe what the captured implementation may exercise. They support review of the exact build and identification of unused grants. Give the two failures distinct diagnostic codes and identify whether the witness leads to a grant or an operation. Reject unknown effect labels before computing either set. Independently replaceable boundaries need conservative reviewed declarations and defined revalidation rules. Keep inferred-only call checking as research for closed builds. It would require caller reanalysis when a substituted implementation expands its inferred set within its declared contract.

Show declared grants, inferred effects and coverage separately. With complete evidence, declared authority unused by the modeled implementation is a least-privilege review candidate. A narrower public grant can affect clients or future substitutions, so narrowing remains an explicit contract decision. A verified diff reports expanded grants even if inferred effects stay the same, and reports newly inferred effects even if grants already permit them.

| Change | Declared authority | Inferred effects |
| --- | --- | --- |
| Grant unused permission | Expands | Unchanged |
| Use an existing grant | Unchanged | Expands |
| Remove a privileged operation | Unchanged | Narrows if no remaining modeled use |
| Narrow a public contract | Narrows | Can stay unchanged if the implementation conforms |

## Commands and status

The CLI accepts source entries for checks, semantic queries, and verified Go emission. The source authority comparison accepts two entries.

```text
splash check app/main.splash --json
splash inspect app/main.splash billing.refund_customer --json
splash callers app/main.splash billing.refund_customer --json --depth 2
splash callees app/main.splash billing.refund_customer --json --transitive
splash graph app/main.splash
splash summary app/main.splash --json
splash emit app/main.splash --json
splash authority diff base/app/main.splash head/app/main.splash --json
```

Machine queries cover source verification diagnostics, one function contract, and resolved caller and callee relationships. Root classification, approval facts, and richer declaration ranges are candidates for later queries. Persisted authority snapshots and comparisons over authenticated evidence remain proposed. The agent-facing schema stays separate from provider-specific tool formats.

The full verification report design includes a schema version, source and analysis identities, entry scope, loaded files, phase status, property evidence, and an overall verdict. Report each property with its scope, status, and supporting or blocking evidence. Use `passed`, `failed`, `incomplete` and `notRun` for both phases and properties. One phase can establish several properties with different statuses.

| Verdict | Meaning |
| --- | --- |
| `verified` | All required phases completed and the applicable invariants hold for this scope and trust model. |
| `rejected` | A known language or policy invariant failed. Report any other incomplete phases independently. |
| `indeterminate` | Required evidence is incomplete and no violation has been established. Examples include an unsupported call form or a missing trusted summary. |

An undefined name with complete binding evidence can be rejected. A name whose module is unavailable can leave resolution indeterminate. An internal error sentinel can suppress follow-on diagnostics but cannot satisfy a completeness gate. Report invocation or tool failures, cancellation and stale output separately from a program verdict. Give stable documented exit classes for JSON mode. Emit one JSON envelope on stdout with process logs on stderr. Consider versioned JSON Lines for streaming use cases such as watch.

A report can show type conformance as passed, call-graph completeness, effect conformance and redline reachability as incomplete, and approval path verification as not run. Overall verification is indeterminate. The agent can still inspect established type facts. Each property identifies the unresolved call or prerequisite that limits its coverage. Diagnostics alone cannot express which properties have been established.

A full result applies to the selected entry plus all reachable imports resolved for that snapshot and policy. Whole-repository coverage needs an explicit complete entry set. A diagnostic-only partial result can serve navigation and repair but cannot authorize codegen, attest a snapshot, or serve as a green CI result. Where current analysis supports only a subset, disclose both the rules run and coverage limits. A successful invocation of an informational command carries no stronger claim than its reported phases.

### Check JSON v1

`splash check app/main.splash --json` runs the same source analysis and policy checks as text mode. It writes one JSON object to stdout with `schemaVersion: 1`, `entryPath`, `verdict`, `effectCoverage`, and a `diagnostics` array. An `identity` object is present when an analyzed snapshot is available, with the same meaning as on inspect reports. A completed check returns exit status 0 for `verified` and 1 otherwise. Normal process signal behavior applies, including a possible SIGPIPE if stdout is closed. Text mode keeps its success and diagnostic messages, with long diagnostic paths abbreviated as described below.

The verdict is `rejected` when the current compiler identifies a language or policy error. It is `indeterminate` when the verifier reports missing required policy coverage without an established violation. If both are present, the verdict is `rejected` and the array includes both findings. Failure to read the entry source has a null verdict and a `SOURCE_READ_ERROR` diagnostic. Import resolution errors reported by the front end are source diagnostics under the current rules. CLI usage errors and errors returned by the JSON encoder are reported on stderr.

`effectCoverage` has a `status` of `complete` when every function summary in the analyzed entry and its imports is complete under the current effect model. The status is `incomplete` when any summary has an effect gap, including ordinary callbacks and the trusted Go approval adapter. The field is `null` when source analysis cannot produce a snapshot. Coverage describes the effect summaries independently of policy outcomes. A `verified` verdict can accompany `incomplete` summaries outside the required source scope. Use `splash effects` or `splash inspect` to find affected functions and see known effects.

Diagnostic records have `code`, `phase`, `severity`, and a human-readable `message`. Consumers should branch on codes. Records are sorted by file, line, column, code, message, and policy rule ID. Optional `source.start` has `file`, a one-based `line`, and a one-based Unicode code-point `column`. Call-site diagnostics can include an exclusive `source.end` just after the closing parenthesis. The start uses the compiler's diagnostic anchor, which is the opening parenthesis for a call. Other locations may be point-only.

| Code | Phase | Evidence |
| --- | --- | --- |
| `PARSE_ERROR` | `parse` | Parser diagnostic, including imported files. |
| `TYPE_ERROR` | `type` | Other front-end type or binding diagnostic. |
| `TYPE_MISMATCH` | `type` | Assignment or return mismatch with `expectedType` and `actualType` display names. |
| `INVALID_ENUM_EXPRESSION` | `type` | Invalid unit enum value, qualification, constructor, or match. |
| `INVALID_RESULT_EXPRESSION` | `type` | Invalid checked Result constructor, return, or match. |
| `INVALID_HOST_EXPRESSION` | `type` | Invalid use of a checked host namespace or operation. |
| `DECLARED_EFFECT_MISSING` | `effect` | Missing atomic `effects` and the resolved call to the declaration requiring them. |
| `INFERRED_EFFECT_EXCEEDS_AUTHORITY` | `effect` | The modeled effect and an ordered `witness` from resolved calls to its operation. |
| `POLICY_VIOLATION` | `policy` | A violation of the current source safety checks. |
| `POLICY_COVERAGE_INCOMPLETE` | `policy` | Source site where required policy evidence is missing. |
| `SOURCE_READ_ERROR` | `input` | Entry source read failed before a program verdict could be determined. |
| `COMPILER_ERROR` | `verification` | Unexpected compiler failure without a program verdict. |

Policy producers also attach a stable `policyRuleId` to `POLICY_VIOLATION` and `POLICY_COVERAGE_INCOMPLETE`. The broad code continues to identify the category. Use the rule ID to distinguish findings within that category.

| Policy | Rule IDs |
| --- | --- |
| Approval | `approval.call_context`, `approval.required` |
| Redline | `redline.agent_reachable` |
| Containment | `containment.invalid_annotation`, `containment.none`, `containment.read_only`, `containment.approved_only` |
| Tool data classification | `tool.classified_return`, `tool.return_coverage` |
| Sandbox | `sandbox.duplicate`, `sandbox.invalid_effect_list`, `sandbox.denied_effect`, `sandbox.effect_not_allowed` |
| Budget | `budget.max_cost_literal`, `budget.max_calls_literal` |
| Required coverage | `coverage.required_source` |

Path diagnostics report `witnessLength` and `witnessTruncated`. An effect witness counts call or operation steps and shows at most eight, keeping the first seven calls and the origin operation when truncated. A redline path counts function names, including both endpoints, and appears in the message. When truncated, it shows the agent root and the seven names nearest the violation. Messages identify how many entries were omitted. Every individual finding still appears in the report.

A witness step has a `kind` of `call` or `operation` and a display `target`. Source sites identify the relevant calls. For a resolved call, `declaration` points to the actual target, including when accessed through an import alias. Interpret `verified` against the compiler's current entry-closure checks. Backend admission and functional correctness are separate outcomes. The report currently omits phase-level coverage, causal diagnostic links, and repair suggestions. Clients should tolerate additive fields and codes within v1.

The policy scaling benchmarks cover a rejected chain and overlapping sandbox, agent, and approval closures. The chain includes analysis, verification, and JSON encoding, with the writer counting bytes only. The overlapping-roots benchmark reuses captured analysis and times verification. In the `7b757c3` baseline profile on Apple M5 and Go 1.26.3, sandbox checks accounted for 1.23 s of 1.45 s sampled within verification and 82.13% of total sampled allocation space. The sandbox traversal still visits each root's reachable set independently. The profiled harness was only the overlapping-policy portion of `cmd/splash/policy_bench_test.go` copied onto a temporary `7b757c3` checkout. It generates a shared diamond graph with agent roots and an approval-gated tail. Collect the profile there with `go test ./cmd/splash -run '^$' -bench '^BenchmarkOverlappingPolicyRoots$' -benchmem -benchtime 300ms -count 3 -cpuprofile /tmp/splash-policy.cpu -memprofile /tmp/splash-policy.mem -o /tmp/splash-policy.test`.

```sh
go test ./cmd/splash -run '^$' -bench 'Benchmark(RejectedPolicyChain|OverlappingPolicyRoots)$' -benchtime 300ms -count 3 -benchmem
```

The sandbox checker skips a root's walk when the union of declared graph effects contains no possible violation of its policy. The exact reachable-set check still runs when that test finds a possible violation. This optimization leaves required coverage checks in place.

With the overlapping-policy harness above, comparing `4ba7f72` to `ce1d14f` on Apple M5 and Go 1.26.3, the 256-root, 128-layer fixture's median verification time fell from 12.89 ms to 0.53 ms. Allocated bytes per verification fell from 11,645,440 to 567,700. The separate 2,000-function check pipeline without sandbox annotations measured 6.13 ms and 6.16 ms, with the same median allocation count. Each median uses three 200 ms benchmark runs. This fixture declares no effect outside its sandbox allow list. The measurement excludes source analysis and does not characterize mixed graphs that need exact walks.

### Inspect JSON v1

`splash inspect app/main.splash inventory.reconcile --json` resolves one function in the analyzed entry and its loaded imports. A qualified selector uses the declared module name and the function name. A bare selector searches the entry file only, including an entry without a module declaration. Imported functions in files without a module declaration have no v1 selector. Import aliases belong to their source files. If two files with the same declared module name both define the requested function, inspection reports ambiguity. The function and its effects are linked by the resolved declaration, and the report uses the same captured snapshot and semantic facts that source verification consumes.

The command writes one object to stdout with `schemaVersion: 1`, `entryPath`, `query`, `contract`, and `diagnostics`. An `identity` object is present whenever source analysis succeeds, including on a missing or ambiguous selector. A resolved contract exits 0. A missing or ambiguous selector returns exit 1 with a null contract and `FUNCTION_NOT_FOUND` or `FUNCTION_AMBIGUOUS` in the `inspection` phase. Front-end and input failures return exit 1 with the corresponding [check diagnostics](#check-json-v1). CLI usage errors go to stderr.

| Contract field | Meaning |
| --- | --- |
| `symbol` | Function name qualified by its declared module where available. |
| `declaration` | File and one-based position of the function declaration. |
| `signature` | Ordered parameter names and declaration-scope type display names, return type, and applicable default-presence, variadic, async, and generic constraint information. Generic parameter names appear in the types, with bounds listed separately in `typeParameters`. Type display names may coincide for distinct declarations or fall back to `Unknown` when type information is incomplete. |
| `declaredAuthority` | Atomic authority labels from the declaration, including structural labels where applicable. |
| `inferredEffects` | Known effects from modeled operations and resolved calls. |
| `effectCoverage` | `complete` or `incomplete` under the current effect model. Incomplete coverage includes one representative gap with source provenance where available. |

An empty inferred array with incomplete coverage means the analyzer established no modeled effects for the function and still has missing evidence. Inspection can report a contract even when source verification would reject the program or be indeterminate. Use `splash check --json` for a source verdict. Each inspector invocation captures its own snapshot and reports its [source and analysis identities](#snapshot-and-artifact-provenance).

The existing signature display fields `type` and `returnType` remain strings. A parameter may also have a `typeIdentity` and its signature may have a `returnTypeIdentity`. Both are recursive objects derived from the checked signature.

| `kind` | Identity fields |
| --- | --- |
| `record`, `enum` | `path` is the normalized source locator of the bound declaration. `name` is its declared name. `arguments` carries any checked type arguments. |
| `primitive` | `name` is the primitive name, including `Void`. |
| `typeParameter` | `name` refers to the parameter scoped to this signature. The existing `typeParameters` lists its bounds. |
| `optional`, `list`, `result` | `arguments` carries the inner type, element type, or the success and error types in that order. |
| `function` | `parameters` carries ordered argument types and is omitted for zero arguments. `returnType` carries the result type. |

Within an entry closure’s layout, a bound record or enum keeps its locator through import aliases and edits that leave its path and declared name intact. The same collision rule as the source manifest can add a reserved `./` prefix when an entry path spelled through a symlink collides with an imported path. Same-name nominal types in different files have distinct locators. Compare analysis identities when the exact snapshot matters. Unresolved types and named types without checked declaration bindings, such as injected adapter types, retain their display string. A compound identity is omitted if a component is unavailable or the frontend discarded an explicit type application.

#### Inspection performance baseline

Measured at `97b637e` on an Apple M5 with macOS 27.0.1 (26A434) and Go 1.26.3 (arm64). Values are medians of five Go benchmark runs. Each steady-state value is a per-operation average within its run. The lookup benchmark includes construction of a detached contract and starts with existing analysis. The JSON benchmark starts with a prepared report and reuses its output buffer.

| Workload | Median | Observed range | Output | Allocated bytes / allocations per op |
| --- | ---: | ---: | ---: | ---: |
| Invoice lookup, two modules | 82 ns | 79–85 ns | — | 152 / 2 |
| Look up the last function in the 2,000-function chain | 5.42 µs | 5.41–5.90 µs | — | 16 / 1 |
| Look up the last function in the 10,000-function chain | 37.44 µs | 37.15–38.37 µs | — | 16 / 1 |
| Encode the prepared invoice report | 557 ns | 550–563 ns | 606 B | 80 / 1 |
| Invoice inspect, fresh process after the binary had run | 2.44 ms | 2.36–2.51 ms | 606 B | — |
| Invoice inspect, first launch of a newly built binary | 124.74 ms | 118.15–131.35 ms | 606 B | — |
| Check two policy findings as text, fresh process | 2.20 ms | 2.17–2.40 ms | 512 B | — |
| Check the same findings as JSON, fresh process | 2.22 ms | 2.19–2.49 ms | 1,721 B | — |

The first launch is a separate single invocation per run and excludes the preceding Go build. Fresh-process cases include process startup, source analysis, report generation, and output capture. Process allocations reported by Go's benchmark harness describe the parent test harness. Output sizes include source paths. This historical baseline includes a scan of declarations and summaries on each lookup. The single-fixture text and JSON timings do not establish equivalent costs or isolate diagnostic rendering from process startup.

```sh
go test ./cmd/splash -run '^$' -bench 'Benchmark(Inspect|CheckDiagnosticFeedback)$' -benchtime 300ms -count 5 -benchmem
```

### Dependency JSON v1

`splash callers <file.splash> <module.function> --json` and `splash callees <file.splash> <module.function> --json` use the same selectors as [inspect](#inspect-json-v1). The default depth is one call. Append `--depth N` for a positive maximum distance or `--transitive` to traverse the full modeled component in the chosen direction.

The envelope carries `schemaVersion: 1`, `entryPath`, `query`, `direction`, `result`, and `diagnostics`. It also carries the same `identity` object as inspect when source analysis succeeds. The result has these fields.

| Field | Meaning |
| --- | --- |
| `root` | Selected function, identified by its symbol and declaration location within this capture. |
| `maxDepth` | Requested upper bound in edges, or null for a transitive query. |
| `relationships` | Functions in breadth-first discovery order with one shortest-path witness edge each. Empty results use an empty array. |
| `coverage` | `complete` or `incomplete` for the stated scope of the modeled call evidence. Incomplete coverage includes a representative gap and its owner and source location. |

Each relationship contains `function`, `via`, `distance`, and `source`. The source range starts at the opening parenthesis, the compiler’s call-site diagnostic anchor, and ends just after the closing parenthesis when that position is available. The function and via fields each include the symbol and declaration position. Locations distinguish functions whose loaded files declare the same module name. The witness call runs from `via` to `function` for callees and from `function` to `via` for callers. Follow via through the shorter-distance records until reaching the root to reconstruct a path. A recursive root has one positive-distance relationship when a modeled cycle leads back to it. Ties follow captured module order, declaration order, and typed call traversal order. Multiple call sites between the same declarations contribute a single representative witness. Known edges come from the checked call evidence used by effect analysis.

Callee coverage has scope `expandedFunctions`. At a finite depth, this includes the root and discovered functions at distances strictly less than the bound. Caller coverage has scope `entryClosure`. A source gap anywhere in the closure can hide a caller, including in a function outside the known reverse graph. Modeled built-in operations and injected approval hosts are outside the relation between Splash declarations. These are static relationships within loaded source and its current analysis model. The report does not describe runtime call frequency or external callers.

A returned result exits 0 even when coverage is incomplete. Source and lookup failures exit 1 and produce a null result with diagnostics. CLI usage errors go to stderr. Inspect and dependency queries share a selector index that links checked declarations to their effect summaries. Each analysis builds the selector index on its first query and the adjacency index on its first resolved dependency query. Standard source checking builds neither index.

#### Dependency performance baseline

Measured at `c805568` on an Apple M5 with macOS 27.0.1 (26A434) and Go 1.26.3 (arm64). Values are medians of three Go benchmark runs. Each timing is a per-operation average within its run.

| Workload | Median | Observed range | Output | Allocated bytes / allocations per op |
| --- | ---: | ---: | ---: | ---: |
| Depth-four callers, 2,000-function chain, existing index | 3.56 µs | 3.28–4.38 µs | — | 1,816 / 15 |
| Depth-four callers, 10,000-function chain, existing index | 30.33 µs | 29.54–30.54 µs | — | 1,888 / 15 |
| Transitive callers across 40 branching modules, 80 relationships, existing index | 13.57 µs | 12.82–14.30 µs | — | 67,752 / 185 |
| First depth-four query after analysis, 2,000-function chain | 105.95 µs | 105.37–113.42 µs | — | 288,000 / 2,028 |
| Encode prepared 80-relationship report | 38.88 µs | 38.76–39.00 µs | 51,933 B | 159 / 1 |
| Fresh CLI process with a warmed binary, four relationships | 2.39 ms | 2.39–2.53 ms | 3,337 B | — |

This historical baseline includes a selector scan over eligible declarations and detached result construction. Traversal visits only adjacency lists within the requested scope. The first-use measurement includes building the index and excludes source analysis. It exceeds the provisional 100 µs target on this fixture. The JSON benchmark starts with a prepared report and reuses the buffer. Output sizes include source paths and vary with their lengths. The compact witness tree emits one relationship per reached declaration. Wide results can still consume substantial context even with a depth bound. The CLI case includes a fresh analysis, index construction, traversal and output capture. Allocations for that case would reflect the parent harness and are omitted.

```sh
go test ./cmd/splash -run '^$' -bench '^BenchmarkDependencies$' -benchtime 120ms -count 3 -benchmem
```

#### Shared selector index measurements

Medians of five runs on Apple M5, macOS 27.0.1 (26A434), Go 1.26.3 arm64. The baseline is `7b757c3` with the same inspect benchmark harness. Warm queries use a prebuilt index and include detached result construction. First-query measurements exclude analysis. Inspect lookup includes structured type projection after the change. These measurements exclude CLI encoding and capture digest calculation.

| Workload | Before | After | Bytes and allocations per operation, before → after |
| --- | ---: | ---: | ---: |
| Inspect last of 2,000, warm | 5.062 µs | 82.01 ns | 16 / 1 → 16 / 1 |
| Inspect last of 10,000, warm | 33.612 µs | 82.75 ns | 16 / 1 → 16 / 1 |
| Inspect invoice, warm | 79.28 ns | 429.2 ns | 152 / 2 → 472 / 2 |
| Depth-four callers, 2,000, warm | 2.917 µs | 548.4 ns | 1,816 / 15 → 1,816 / 15 |
| Depth-four callers, 10,000, warm | 28.294 µs | 519.4 ns | 1,888 / 15 → 1,888 / 15 |
| Transitive callers, 40 modules, warm | 10.353 µs | 10.523 µs | 67,752 / 185 → 67,752 / 185 |
| First inspect, 2,000 | 7.944 µs | 37.802 µs | 16 / 1 → 164,144 / 13 |
| First depth-four callers, 2,000 | 112.891 µs | 155.600 µs | 288,002 / 2,028 → 452,130 / 2,040 |
| Standard check pipeline, 100 | 0.266 ms | 0.226 ms | 762,646 / 3,107 → 762,725 / 3,107 |
| Standard check pipeline, 500 | 1.323 ms | 1.241 ms | 4,433,776 / 14,398 → 4,433,849 / 14,398 |
| Standard check pipeline, 2,000 | 5.807 ms | 5.824 ms | 19,824,143 / 56,620 → 19,824,238 / 56,620 |

Warm selection uses keyed lookups and dependency traversal remains scoped to the reached adjacency lists. The larger first-query timings include selector construction. The standard check measurements have the same median allocation counts and show no material timing regression on these fixtures.

```sh
go test ./cmd/splash -run '^$' -bench '^Benchmark(Inspect|Dependencies)$/(^Lookup|^Chain[[:digit:]]+Depth|^MultiModuleFanIn)' -benchtime 150ms -count 5 -benchmem
go test ./cmd/splash -run '^$' -bench '^Benchmark(Inspect|Dependencies)$/First' -benchtime 50x -count 5 -benchmem
go test ./cmd/splash -run '^$' -bench '^BenchmarkCheck_Pipeline_' -benchtime 200ms -count 5 -benchmem
```

For the pre-index baseline, copy the newer first-inspect benchmark case onto a temporary checkout at `7b757c3`. This isolates the harness difference from the compiler change. These results were recorded before restacking the compiler review fixes.

#### Digest-enabled JSON commands

At `ac450a4`, both inputs contain the same 2,000-function chain, policy declarations, and query target. The larger input appends 2 MiB of line comments. This varies captured bytes at fixed graph size and report volume.

| Operation | 100,058 source bytes | 2,197,210 source bytes | JSON response size |
| --- | ---: | ---: | ---: |
| `check --json` | 9.20 ms | 13.72 ms | 434 bytes |
| `inspect bench.f1000 --json` | 7.96 ms | 13.27 ms | 774 bytes |
| `callers bench.f1000 --json --depth 4` | 7.98 ms | 14.63 ms | 3,386 bytes |
| First identity computation on a prepared analysis | 45.44 µs | 1.04 ms | |

Apple M5, macOS 27.0.1 (26A434), Go 1.26.3 arm64. Each value is the median of five ten-iteration runs. CLI measurements include fresh process launch, source loading, analysis, digest computation, query or verification, and JSON output capture and comparison. The executable and OS caches are primed. Each measured CLI response matches the validated reference byte for byte. Temporary path lengths affect response size. The isolated identity benchmark excludes analysis and recomputes the digests for each new capture.

```sh
go test ./cmd/splash -run '^$' \
  -bench '^Benchmark(SemanticJSONCLI|CapturedIdentity)$' -benchtime=10x -count=5
```

## Compact semantic context

Use a compact view for navigation and request individual contracts or full call-site witnesses when needed.

```sh
splash summary app/main.splash --json --module inventory --limit 10
splash callers app/main.splash inventory.reconcile --json --compact --transitive --limit 10
splash callees app/main.splash inventory.reconcile --json --compact --depth 2
```

### Module summary

`splash summary <entry.splash> --json [--module NAME] [--limit N]` selects the entry file by default, including an unnamed entry. `--module` selects a declared module name from the loaded closure. Ambiguous and unknown names return a null result and structured diagnostics. Import aliases remain local to their file.

The v1 envelope contains `entryPath`, `identity` when analysis succeeds, `result`, and `diagnostics`. A successful result contains the declared `module` name, the capture-relative `sourcePath`, and a prefix of exported `declarations` in source order. An empty module name denotes an unnamed entry. Splash's `expose` rules apply. An absent or empty expose list makes all top-level functions, records, enums, and constraints eligible.

- Each row contains `kind`, `name`, and one-based `line` and `column` in the selected file. Function rows include the checked signature, declared authority, known inferred effects, and that function's effect coverage. A gap location inherits the selected file when its `file` is omitted.
- `totalDeclarations` counts eligible declarations and `omittedDeclarations` counts rows outside the returned prefix. The limit defaults to 20 and accepts 1–100. The report omits bodies and detailed relationships. Use `inspect`, `callers`, or `callees` for detail.
- The summary describes a captured analysis. It answers contract and coverage questions independently of source verification.

### Compact dependency queries

The compact dependency report is opt-in and identifies itself with `view: "compact"`. It carries the same entry, query, direction, analysis identity and diagnostics as the full report.

| Field | Meaning |
| --- | --- |
| `root` | Symbol, capture-relative declaration path, and one-based line. |
| `maxDepth` | Requested depth, or null for transitive traversal. |
| `matches` | Prefix of the full breadth-first traversal. Each row includes a symbol, capture-relative declaration path, one-based line, and distance. Paths distinguish identically named declarations in different files. |
| `limit` | Requested maximum number of returned rows. Defaults to 20 and accepts 1–100. |
| `total` and `omitted` | Number of known relationships within the requested scope, and how many of those rows the limit excluded. |
| `omittedFields` | `via` and call-site `source`, which the full query provides. |
| `coverage` | Scoped call evidence over the whole query, including functions excluded from the returned prefix. |

A compact query caps result rows. Counting and coverage still traverse the requested scope. Row size depends on the source identifiers, and analysis costs depend on the closure. A nonzero `omitted` count concerns the presentation. Coverage independently describes the available semantic evidence. Use the full query to recover call-site witnesses and compare `identity.analysisId` between captures if source may have changed. Queries without `--compact` retain their v1 shape.

### Compact context measurements

Measured at `a3a97ca` on an Apple M5 with macOS 27.0.1 (26A434) and Go 1.26.3 arm64. Values are medians of five benchmark runs. Timed queries reuse captured analysis. Dependency queries also reuse the adjacency index. Source analysis, digest computation, and process startup are outside the timed operations.

| Workload | Time | JSON bytes | Allocated bytes / allocations per operation |
| --- | ---: | ---: | ---: |
| Full caller report encoding, 80 relationships | 39.70 µs | 53,764 | 73 / 0 |
| Compact caller report encoding, 20 of 80 matches | 1.90 µs | 1,966 | 0 / 0 |
| Compact caller report encoding, all 80 matches | 6.06 µs | 5,786 | 1 / 0 |
| Full caller query, 80 returned | 10.14 µs | — | 67,752 / 185 |
| Compact caller query, 20 returned | 11.65 µs | — | 24,264 / 64 |
| Compact caller query, 80 returned | 48.05 µs | — | 71,848 / 186 |
| Module summary query, 20 of 33 declarations | 20.95 µs | — | 9,120 / 65 |
| Module summary projection and encoding | 10.45 µs | 7,258 | 6,181 / 22 |

The dependency workload traverses the same 40 branching modules at each limit. Its full report includes call-site witnesses and repeated absolute source paths, so exact sizes vary by checkout and fixture path. Returning all 80 compact matches isolates the effect of the projection from the row limit. The module fixture loads 40 modules with 32 functions each and summarizes one module. These are byte counts and local latency measurements. Pilot 003 will measure the context actually consumed by agents.

```sh
go test ./cmd/splash -run '^$' -bench '^Benchmark(DependencyContext|ModuleSummary)$' -benchmem -benchtime=100ms -count=5
```

## Change impact JSON v1

Run `splash impact <base.splash> <candidate.splash> --json [--limit N] [--authority] [--root PATH MODULE NAME]` on the pinned base and the exact integration candidate. The command analyzes the two entry files and their loaded Splash source closures. It reads the compiler’s captured bytes and checked relationships. It does not invoke a backend or run tests.

The JSON envelope carries `schemaVersion: 1`, `authorityRequested`, `base`, `candidate`, `result`, and `diagnostics`. `base` and `candidate` carry the check envelope’s source and analysis identities, source verification verdict, and effect coverage. Each capture returns a limited prefix of its sorted check diagnostics with `diagnosticProjection.limit`, `total`, and `truncated`. This metadata is available even when `result` is null. Use `splash check --json` for the full capture diagnostics. The command exits 0 when it produces an impact result, including for incomplete dependency coverage or when a source policy verdict is `rejected` or `indeterminate`. An input, parse, or type error that prevents either capture yields exit 1 and a null `result`. Usage errors go to stderr.

| Result field | Meaning |
| --- | --- |
| `changes` | Added, removed, and modified declarations with locations and reasons. A checked signature or effect change, changed dependency binding, or changed captured declaration text can all contribute. A body edit seeds impact even when the contract is unchanged. |
| `sourceChanges` | Added or removed captured files and changes to module headers, imports, exports, declaration order, or source text outside declarations. This includes changes in closures whose declarations are unchanged. |
| `affected` | Union of the reverse walks in the two captures. Each reason names the capture and can link to one representative dependency with `via` or the widened source scope with `path`. Base relationships include removed declarations and calls. Candidate relationships include surviving and added ones. |
| `root` | Exact function evidence for `--root PATH MODULE NAME`, independent of the row limit. It includes the requested declaration ID and per-capture ownership, membership, coverage, and reasons. Omitted when the command requests no root. |
| `coverage` | Per-capture status for source call edges, type dependencies, and source structure, scoped to the entry closure. Gaps identify their applicable scope and, when available, their owning declaration and source location. `outsideModel` identifies verification inputs outside that scope. |
| `projection` | Total counts for changed declarations, source changes, and affected declarations, plus `limit` and `truncated`. Each row list and gap list has a limit of 20 by default and accepts 1–100. Counts and coverage flags describe the full walk. This projection summarizes result rows. The capture diagnostic projections report their own truncation. |
| `authority` | The modeled semantic authority comparison. Request it with `--authority`. It is null when omitted or either capture fails source verification. Each section retains its own status, coverage, and full count when change or uncertainty rows are limited. The option runs the full semantic authority comparison before limiting output. Work can grow with the number of root-to-target relationships even for small limits. |
| `requiresFullSuite` | Always true. CV-001 supplies source impact evidence for review alongside the full relevant test suite. |

Declaration IDs use the source path relative to the entry directory, the declared module, the declaration kind, and its name. Import aliases remain local to each checked file. Changes and affected rows sort by path, module, name, and kind. Reverse walks use the checked source graph of each capture. Nominal record and enum connections come from checked type occurrences, signatures, and bindings, including construction and projection. Function references can link consumers independently of direct calls. The report selects a deterministic representative for each reason kind and capture. That representative is a single edge of the walk, and its target can be beyond the returned prefix.

The root query accepts the canonical relative path, declared module name, and function name. Pass an empty module argument for a moduleless file. For each capture, `status: matched` means the exact owner exists. `missing`, `owner_mismatch`, and `ambiguous` indicate unavailable membership. An owner mismatch includes a single similar function as `alternative` for inspection. Matched roots report `affected` for known edit or checked dependency reasons, `widened` for conservative reasons alone, `not_affected` when the complete modeled graph shows neither, and `indeterminate` when coverage leaves absence unresolved. `knownReasons` and `wideningReasons` stay separate. For matched roots, `complete` reflects that capture’s source graph coverage independently of general projection truncation. For unavailable roots, `complete` is false even when the capture’s graph coverage is complete. The exact lookup uses the same reverse walks as the general report.

An unresolved call may reference any declaration in the entry closure. When the comparison finds changes, the report includes the unresolved call’s owner and its known reverse dependents even if no resolved call crosses between them and a changed declaration. Other unmodeled source dependencies use the same widening. Incomplete type evidence and changes to source structure widen impact to the relevant module, transitive importers, and their known reverse dependents. Checked initializer, constraint, and generic evidence has gaps. Generated consumers, external callers and services, host implementation behavior, build and test inputs, compiler and toolchain changes, and runtime state require separate evidence. A complete source graph or passing source verification supplies no functional or promotion verdict.

## Public test dependency attribution JSON v1

From a trusted repository checkout, build Splash and collect the public harness attribution record.

```sh
go build -o /absolute/path/to/splash ./cmd/splash
python3 -B benchmarks/compiler/public_test_attribution.py --splash /absolute/path/to/splash
```

The attribution command uses Python 3.9 or later and an already built compiler. It loads the checkout's public Invoice grader to generate and stage the real probe. The command reads a fixed set of public repository paths and stages the Splash programs as data in temporary directories. Use a trusted copy of the attribution code, the public grader, and the supplied executable. The command collects source and emission evidence without running any test commands or building a host executable. The supplied binary is copied and hashed before the compiler queries run. Exit 0 means a report was produced. Consult the recorded statuses for unavailable evidence.

The JSON envelope contains `schemaVersion`, `evidence`, `inspectionCompiler`, `requiresFullSuite`, and `tests`. Each `testId` is a command-level unit. Case labels and scenarios are informational within that unit.

| `testId` | Public command and checked roots |
| --- | --- |
| `invoice.splash-vm.reference` | Public Invoice grader's `splash-vm` reference lane with the checked-in nine-case oracle table. The generated probe links `invoice_probe.main`. |
| `invoice.splash-go.reference` | The same grader, reference source, and case table with its `splash` native Go profile. The generated probe links `invoice_probe.main`. |
| `warehouse.vm2.oracle` | The standalone Warehouse VM 2.0 oracle. It links `warehouse.main` and declares the intentionally invalid generated input as a separate subcheck. |
| `warehouse.governed.oracle` | The standalone Go oracle build and invocation with an empty execution `PATH`. Roots are `governed_read.stock`, `governed_commit.main`, and `governed_shortage.main`. |

The Invoice IDs cover the positive Splash reference commands. The public starter controls, native Go and Rust competitors, and the Governed Go test controls have their existing commands outside these IDs. The attribution command has no arbitrary candidate, case table, or suite root option.

- `commands` records argument vectors relative to the repository root, with argument roles and environment overrides. Substitute an absolute path to the supplied compiler for `{splash}` and an absolute path for the oracle build output and invocation for `{governedOracle}`. The recorded runners retain their usual verification and behavioral verdicts.
- `inputs` records repo-relative declared inputs with roles, status, and SHA-256 digests. `generatedInputs` carries the actual generated Invoice probe bytes as base64 and their digest. `stagedInputs` maps local source paths to declared repository files or generated inputs. The input list describes staging and harness declarations. The exact captured closure is identified by the compiler's `sourceId` and `analysisId`. A redirected path, missing path, or nonregular declared input is unavailable. An unexpected Invoice staging layout or changed staged candidate bytes leaves the unsupported mapping unknown.
- `sourceCaptures` records the source check verdict, available effect coverage, and diagnostic codes. A root is `matched` when the compiler verifies the capture, inspection returns the same source and analysis IDs, and the checked symbol and declaration locator match the configured root. Unavailable evidence has a reason. Roots use entry-relative path, module, and declaration name so comparisons can link to compiler declaration IDs. `invocationKind` describes how the harness uses the declaration. Source verification is separate from runtime admission, host binding, and behavioral evidence.
- `generatedArtifacts` can include the executable Go source artifact emitted by Splash for the native Invoice lane. Its provenance must match the measured compiler, the verified capture, and the checked effect coverage. The digest and the derived verification and artifact IDs must match the versioned emission manifests. The native build receipt and executable remain unknown.
- `declaredRuntimeState` identifies where the harness declares fixtures and state. The Governed oracle supplies synthetic principals, grants, approvals, a fixed clock, opening stock, adapter behavior, and expected results. The `inspectionCompiler` digest applies to the attribution queries. The Governed runner embeds compiler packages in a separately built host. Its actual executable, build closure, and linkage to the inspecting compiler remain unknown.
- `dependencies` records unknown completeness and no observed execution dependencies. Actual and transitive reads, selected tools and caches, external behavior, and runtime state and outputs need separate evidence. The record contains no executed test result or authenticated build receipt. `requiresFullSuite` remains true.

## Local public shadow verification experiment

Run the opt-in public experiment from a trusted checkout with a local Go toolchain and Python 3.9 or later. The baseline revision below is the reviewed CV-002 merge used by the public pilot.

```sh
python3 -B benchmarks/compiler/public_shadow_experiment.py \
  --baseline db3ee99ecff875b9b5d91658119b3110e6797101 \
  --compiler-commit "$(git rev-parse HEAD)" \
  --output /absolute/path/to/a/new/evidence-directory
```

The experiment extracts a fixed set of tracked public paths from the pinned baseline and creates a temporary copy for each fixture. With `--compiler-commit`, it builds the explicitly pinned compiler and probes exact membership for a caller beyond a one-row projection. If the compiler cannot provide that evidence, the command exits 2 before writing proposals or replaying oracles. Omitting the option builds the baseline compiler and uses the historical bounded projection. Both evidence files record the baseline commit, compiler commit, compiler digest, and `rootEvidence` mode (`exact` or `projection`). The embedded Warehouse host builds from its staged fixture tree. The fixture manifest pins the bytes before and after each edit and records expected witnesses independently of the proposal. The candidate copies contain only the staged public repository paths. The synthetic survivor probe writes its case table to temporary storage outside those copies.

The proposal compares declared and generated inputs from public test attribution. A changed Splash capture is reconstructed from staged byte digests. Both modes require `splash impact` to echo the same source and analysis IDs on both sides. Exact mode checks ownership and location with the independent root result. Projection mode matches the checked declaration ID within the limited `affected` rows, so the bound can omit an affected root. Raw root reasons require a checked declaration or dependency witness and retain its kind and capture. Coverage widening alone requires fallback evidence. Non-source input changes can independently propose the owning lane. `proposals.json` records these raw reasons separately from coverage gaps and fallback causes. An altered candidate Python grader cannot execute in the proposal stage. A mismatched capture, omitted rows, unknown dependencies, and changes outside attribution remain visible.

The runner freezes `proposals.json` before the first oracle command with the impact limit, the digest of the fixture manifest bytes it loaded, and the measured harness digests. It rejects fixture or harness drift across proposal and replay. `outcomes.json` binds the proposal file digest and repeats the pinned inputs. It also records candidate snapshot digests, compiler and tool measurements, elapsed times, and hashed stdout and stderr logs. Go runs with persisted configuration disabled, empty build flag and experiment overrides, and the measured toolchain first on `PATH` for nested builds. Caches and other external execution state remain outside the recorded source model. Every candidate runs all four primary commands from the trusted baseline registry, regardless of its raw proposal. A failed build, missing executable, timeout, or other infrastructure failure stays in the observed outcomes. The native Go Invoice monitor and scratch-only sentinel are reported outside the primary universe.

The primary recall denominator consists of classified behavioral failures observed across candidate–test pairs in the four public lanes. Governed source failures use the named entry and phase reported by the embedded fixture compiler. The outcome carries that observation and compares its status with the separately pinned inspector. An unrecognized host diagnostic stays unclassified. Expectations only cross-check observed outcomes. Source-policy rejections, indeterminate source evidence, surviving fixtures, infrastructure failures, and ambiguous oracle failures have separate fields. An unclassified nonzero result marks recall partial and retains whether the proposal selected that pair. A failed positive baseline stops mutation replay and makes candidate recall unavailable. An empty denominator also has no recall value. Raw selection fraction and effective oracle-start fraction use the same four-lane universe. A lower raw selection fraction does not measure saved CI time because every runnable oracle still runs.

Replay with `--limit 1` to verify exact root membership when the general impact list is truncated. In the CV-003 control, the one-row list omitted both Invoice callers and reduced measured raw recall from 6/6 to 4/6. Exact membership addresses that projection gap. Source-graph uncertainty and open-world execution evidence still require fallback, and all four public lanes remain required. The public fixture families cover body-only arithmetic, removed and rebound calls, record layout and VM limits, fixture-only changes, detached synthetic state, source-policy rejection, an outside-attribution command, and a surviving mutant detected by the separate sentinel.

## Local typed Warehouse shadow calibration

Run the opt-in calibration with a trusted compiler that supports exact impact roots and a local Go toolchain.

```sh
python3 -B benchmarks/compiler/public_typed_warehouse_calibration.py \
  --splash /absolute/path/to/splash \
  --output /absolute/path/to/a/new/evidence-directory
```

The manifest pins the public snapshot and each fixture edit. The default expanded cohort replays six snapshots. Use `--cohort reference` for the original four or `--cohort compiler` to include the seventh, a compiler-lowering control. A comment in `read.splash` changes the synthetic promotion tree while leaving the typed capture unchanged. A worker fixture changes the receipt ID in its reported JSON, which the worker suite compares with its literal receipt. A source fixture prints the quote total one cent higher. The exact impact result links that edit to `governed_order.commit_order`.

The runner writes `proposals.json` before replay and binds its digest and the fixture snapshots to `outcomes.json`. The clean baseline must pass all six typed worker tests and match the literal native grader transcript before candidate replay starts. The runner builds the independent native grader from the pinned baseline. It verifies that the baseline and quote fixture artifacts match their checked source and analysis identities, compiler digest, and profile-3 tool selection. The outcome retains the artifact, grader input, executable, and log digests.

The SQLite fixture skips a single-unit stock debit. The runner accepts the exact failure from the existing read-only SQL assertion after the order commits and reconciles. The runtime fixture changes string output in `internal/vm/vm.go`, outside the estimator's declared inputs. The runner applies the same literal transcript oracle to byte-identical verified bytecode with the grader rebuilt against the edited runtime. It requires distinct grader digests, matching artifact and oracle identities, and the exact first-order output error with empty output.

The compiler control edits string-literal lowering in a temporary copy of the pinned compiler. The trusted inspector still produces the frozen comparison. The runner builds separate baseline and edited compilers from the two snapshots with the same Go command and build environment. They emit different bytecode for the same captured source and analysis. The independent native grader and literal transcript are the same as the baseline. The runner requires distinct compiler and bytecode digests, matching checked capture and verification scope, and the exact oracle error with empty output.

The source and runtime transcript fixtures stop in promotion setup before any worker test methods start. The existing cohorts combine the setup result with the independent native witness. In the compiler control the worker builds its own CLI and reports a generic setup error. The report keeps that command ungraded and records the independently witnessed native failure in `nativeCompilerControlFailures`. Each snapshot contributes one worker command pair to raw selection and effective run. The report counts native grader starts separately. It retains observed failure counts and withholds recall when classification is incomplete.

In the expanded replay, the raw proposal selected four of six pairs and three of the four observed failures. It missed the unmodeled runtime edit. Mandatory fallback started all six worker commands, and independent native grading caught the missed failure. The four-case reference selected both observed failures and replayed all four pairs. The seven-case compiler replay selected four pairs and started all seven worker commands. The raw proposal was empty for the compiler edit. Four independent native grades supplied the baseline and transcript witnesses. With the compiler fixture's worker outcome ungraded, worker recall is unavailable. The independent compiler failure remains visible separately. These are results for pinned synthetic edits. Full replay, fallback and release checks remain required.

## Local closed pure-VM shadow evidence

The closed lane exercises one controlled whole-program verification obligation. The rest of the public suite keeps its full-run requirements. Build a compiler from a trusted checkout, then run the independent launcher to stage the fixed public controls and retain matched evidence.

```sh
go build -trimpath -o /absolute/path/to/splash ./cmd/splash
python3 -B benchmarks/compiler/closed_vm_evidence.py \
  --splash /absolute/path/to/splash \
  --output /absolute/path/to/a/new/evidence-directory
```

The launcher measures the executable independently, calls the prebuilt binary with an empty `PATH`, and grades the recorded replay bytes against its own literal expectations. The individual command is `splash closed-vm-evidence BASE_DIR CANDIDATE_DIR OUTPUT_DIR [--mandatory] [--expected-executable-digest SHA256]`. The caller selects trusted fixture roots and an output parent under their control. The output directory must be new and outside both fixtures, including alternate filesystem spellings of the same directory. The operating system resolves the fixture roots’ parent directories. The worker treats symlinks in the roots’ final components or in declared input paths as unavailable evidence. Once each fixture root is opened, `os.Root` confines input reads to that directory. In the default mode, exit 0 means both evidence files were written. Read each side’s replay status for its outcome.

Each fixture has the following observed paths.

| Path | Role and limits |
| --- | --- |
| `main.splash` | The only compiler source input, at most 64 KiB. The checked root is `verification_probe.main`. |
| `oracle.txt` | Declared oracle bytes, at most 4 KiB. The harness independently expects `42\n`. Changed or missing bytes require fallback while an admitted program still replays against the literal result. |
| `limits.json` | Explicit execution configuration, at most 4 KiB. The supported positive profile is `{"instructions":100,"frames":4,"aggregateSlots":16,"outputBytes":32}`. Each field uses the shown spelling and occurs once. Lower limits can replay under fallback. Larger, missing, and invalid limits prevent admission. |
| `unrelated.splash` | Optional supplemental context, at most 64 KiB. It contributes only to the local input snapshot digest. |

The compiler uses its ordinary parser, loader, checker, and identity rules over a private copy of the allowed source bytes. The loader denies unlisted reads, including when a real file is present on disk. The closed profile rejects every source import, including unused built-in modules. The worker verifies and lowers the whole program, checks the lowered entry and effect evidence, and rejects host imports, tool exports, and source approval metadata. The VM validates the bytecode snapshot it executes. Both sides replay that prepared artifact with empty host access and the specified VM and output limits. The source size bound applies at capture. Instruction, frame, aggregate, and output limits apply after source analysis.

The command saves `proposal.json` before replay. It records the local observed snapshot and declared input digests, canonical source and analysis IDs, checked root, admission, bytecode digest, limits, and executable and platform measurements. The snapshot digest covers the four declared observations. It is separate from the compiler capture identity and any repository identity. The harness, compiler, and runtime roles share one observed executable. Go version, OS, and architecture describe the measured platform scope. The bytecode hash identifies the local structured bytecode snapshot. These measurements are local evidence for the stated run.

The proposal is `unaffected` only for identical closed inputs and matched admission and artifact evidence. Any changed source byte requires replay, including an edit to an unused declaration. Changed or unavailable oracle, limits, executable pin, or admission evidence results in fallback. A mandatory obligation requires the lane even when its inputs match. The supplemental context remains outside compilation, replay, and the oracle. Every admitted side executes after the proposal is published, including when the proposal calls for fallback. Unavailable preparation is recorded as `not_run`.

The worker checks the published proposal before replay and again before reporting confirmation. `replay.json` binds the proposal digest and records each execution and its bytecode and output digests. `output` is display text. `outputBase64` preserves the exact bytes, including data that is invalid UTF-8. `confirmedUnaffected` requires fresh passing executions, matching outputs, and stable published proposal and executable measurements. The result is a local shadow observation. CI and release gates still run in full. Protected staging, runtime verification, and authenticated evidence remain separate work.

### Prepare without replay

```sh
splash closed-vm-evidence BASE_DIR CANDIDATE_DIR OUTPUT_DIR \
  --prepare-only --expected-executable-digest "$WORKER_DIGEST"
```

Supply an independently measured executable digest in `sha256:<lowercase-hex>` format. The worker captures and verifies both fixtures, lowers and validates their bytecode, then checks the executable measurement again. It stops before replay and writes only `preparation.json`. The version 1 report uses `mode: "prepare_only"` and carries the same prepared snapshots and measurements as a shadow proposal.

A `prepared` status means the bounded fixtures met the closed preparation checks. `fallback` records reasons such as unavailable source, unsupported limits, or an executable digest mismatch. Exit 0 means the preparation report was written. It carries `requiresReplay: true` and records the selected `mandatory` setting. Full CI, protected shadow replay, and release verification continue to run.

## Snapshot and artifact provenance

Check, inspect, and dependency reports expose `identity.sourceId` and `identity.analysisId` for one successful capture. The analysis computes them lazily from captured data.

- `splash-source-v1:sha256:<hex>` identifies the file locators and exact bytes of the captured closure. File locators are lexical paths relative to the entry file’s directory, with forward slash separators. Relocating the whole source tree or spelling the same lexical entry path differently preserves the ID when the capture is equivalent. If an entry spelled through a symlink and a cleaned import would share a locator, the entry keeps a reserved `./` prefix to distinguish the two captures. Unloaded files, symlink targets, and filesystem metadata are outside the manifest.
- `splash-analysis-v1:sha256:<hex>` binds the source ID, the entry locator, and the compiler’s analysis rules version. The current resolver and built-in boundaries use fixed rules, so their inputs come from this manifest and rules version. The query, direction, depth, display paths, running binary build, verification rules, backend, and runtime are outside this ID’s scope.

Each v1 manifest starts with its full ID prefix as a domain marker. Strings use an unsigned base-128 varint byte length followed by their bytes. The source manifest appends each locator in byte order, followed by the 32 raw bytes of its SHA-256 content digest. The analysis manifest appends the source ID string, entry locator, and rules version string in that order. Each final digest is lowercase hex. The compiler defines the [analysis rules version](../../internal/compiler/identities.go). Version `8` introduced the checked `inventory.reserve@1` binding, and version `9` added `inventory.reserve_batch@1`. Both operations contribute modeled `DB.write`. Update the rules version whenever front-end semantics, import binding, or the modeled call and effect rules change. A manifest encoding or normalization change requires a new corresponding format version. Add any future configurable analysis inputs to the manifest before claiming that it binds those inputs.

These digests support content and input comparison. Authenticity requires trusted reanalysis or authenticated evidence from a protected verifier.

### Go source emission provenance

`splash emit <entry.splash> --json` produces a v1 report after the shared verification gate admits the captured input. `verification` records the capture's source and analysis IDs, the executable file's measured SHA-256 digest, the source verification rules version, and the scope `required-source-policies`. `effectCoverage` reports overall modeled effect-summary completeness separately from the required policy gate. A permitted source can have incomplete summaries outside required scopes.

The `artifact` contains kind `go-source`, the generated source as a UTF-8 string, and the SHA-256 digest of the decoded source bytes. The new identities use the same length-prefixed UTF-8 field encoding as the source manifest:

| Identity | Fields in order |
| --- | --- |
| `splash-verification-v1:sha256:<hex>` | Full version prefix, analysis ID, compiler digest, rules version, scope, effect coverage |
| `splash-artifact-v1:sha256:<hex>` | Full version prefix, verification ID, artifact kind, artifact digest |

`splash emit <entry.splash> --json --executable` reports kind `go-executable-source` and binds the exact output of the executable emission used by `splash build`, including its `package main` form. Both modes use the same verified capture and the v1 provenance fields. The artifact kind distinguishes the two identities even when their source bytes match. `--executable` requires `--json`. This evidence covers compilation input. Native executable provenance also needs build inputs and the digest of the produced binary.

Digest fields use `sha256:<hex>`. All hex is lowercase. Increment the source verification rules version when required policies or their scope change. The compiler measures the file at its executable path. A protected workflow must launch a pinned executable from a stable, protected location and validate evidence independently. These manifests are informational until trusted reanalysis or authenticated evidence establishes provenance. Native binaries, VM execution, and tool schemas have distinct build and runtime inputs that future provenance formats must bind separately.

## Diagnostic contract

Extend `diagnostic.Diagnostic` at its producers. Attach a stable code and phase with typed evidence, then render readable text from the same record. Human text may improve independently. Preserve severity and notes as the migration begins. Source locations use file-relative UTF-8 byte offsets with half-open ranges. A source table maps them to lines and columns, and an LSP adapter can negotiate the editor’s position encoding. Where a token end is unavailable, represent a point honestly. Validate ranges against the input digest.

This research sketch illustrates possible future diagnostic evidence for the same effect invariant. The implemented v1 report is documented above.

```json
{
  "scope": {"kind": "entryClosure", "entry": "app/main.splash"},
  "diagnostics": [{
    "code": "SPLASH_EFFECT_CALL_NEEDS",
    "severity": "error",
    "phase": "effects",
    "invariant": "callee-declared-authority-covered-by-caller",
    "message": "The callee declares DB.write but billing.refund_customer declares DB.read.",
    "range": {"file": "app/billing.splash", "startByte": 181, "endByte": 216},
    "symbol": "billing::function::refund_customer",
    "declaredAuthority": ["DB.read"],
    "requiredEffectsAtCall": ["DB.write"],
    "related": [{
      "message": "DB.write is declared here.",
      "range": {"file": "app/payments.splash", "startByte": 42, "endByte": 50}
    }],
    "callPath": ["billing::function::refund_customer", "payments::function::issue_refund"],
    "repairs": [
      {"kind": "remove-unauthorized-call", "applicability": "manual", "authorityImpact": "narrows"},
      {"kind": "review-authority-expansion", "applicability": "reviewRequired",
       "authorityImpact": "expands", "publicInterfaceImpact": "unknown"}
    ]
  }]
}
```

Add typed expected/actual values for relevant type errors, structured witnesses for graphs, related locations, and a causal diagnostic ID only when the producer can identify a predecessor. Sort deterministically by canonical file, byte range, severity, phase, code and a stable tie-breaker. Suppress cascades from invalid expressions or unresolved modules while keeping independent failures. Include confidence or applicability with fixes, independently of safety. Mechanical fixes require exact source preconditions and reanalysis. Unknown impact, public contract changes or any authority increase require review before presenting a machine-applicable edit. For a redline error, describe the modeled path and point to a boundary-preserving alternative when the compiler has evidence. Policy changes remain review decisions.

Version the wire contract independently of Splash grammar. Document exit behavior, required fields and enum semantics with examples and golden tests. Use additive optional fields within a major schema and declare a new major for incompatible changes. Consumers ignore unfamiliar optional fields and fail closed on unsupported versions, coverage states or policy rules in enforcement contexts. Produce semantic ordering in the model so a renderer or transport cannot introduce flaky differences.

For repair, return primary diagnostics and their evidenced causal relationships, with enough context to request a contract or witness by ID. An expected-type diagnostic can link to a constructor with a compatible signature. Semantic compatibility may still depend on units and business rules. A client applies an edit to the identified snapshot, reruns analysis, compares requested semantic invariants, and runs functional tests. Each step reports independent evidence. A stale fix or an indeterminate comparison cannot stand in for the corresponding check.

## Queries and compact context

Build indexes for definitions and references, module exports, caller/callee edges and policy-relevant roots. Add interaction depth in this order:

| Query | Data and scope |
| --- | --- |
| Inspect one symbol | Signature, defaults, types/constraints covered by checking, declarations, direct edges, approval and source. Distinguish omitted, unresolved and absent fields. |
| Module summary | Public symbols, types, declared and derived effects, dependencies, classification and gate facts, tool membership for an explicit root, and test references when a trusted manifest supplies them. |
| Callers/callees and impact | Direct and transitive navigation with depth, path or count limits. Impact returns a conservative affected set within declared coverage. A source edit needs before/after analysis for a verified impact claim. |
| Resource and alternative queries | Once checked boundary and resource identities exist, query potential writers and approved uses. A matching capability or signature yields a candidate, with business semantics left to documentation/tests. |
| Data and interface queries | Interface implementations need resolved constraint satisfaction. Flow tracing needs defined sources, propagation and sinks. Current field annotations can support classification lookup. |

Start inspection with the signature and source location. Let callers request authority contracts, direct dependencies, transitive witnesses or source detail as needed. Return deterministic depth and item limits, counts or truncation markers, and continuations tied to the same snapshot. For example, a module summary can list `refund_customer(customer_id: Int, amount: Int) -> Refund`, distinguish `declaredAuthority` from `inferredEffects`, link to the declaration and gate source, and include `omitted: ["body", "callers beyond depth 1", "runtime destinations"]`. Keep authors’ notes labeled separately from compiler facts. Avoid estimating token counts in the compiler. The benchmark can measure the actual context passed to each model.

## Verification latency and integration

Keep single-shot full verification as the default. The synthetic startup-inclusive M5 medians of 2.594–6.817 ms justify experimenting with the CLI before investing in a daemon or incremental analysis. Measure representative imports, several roots, failing edits and output costs first. Phase timings should be opt-in telemetry outside canonical facts. In-memory overlays can run the same full pipeline with explicit content versions. Watch can initially rerun full checks, debounce edits, cancel superseded requests and publish only the newest snapshot. [Measured baseline](repository-assessment.md#validation-and-performance)

A later cache may reuse lexical/parse results and module summaries keyed by source, compiler, resolver inputs and all relevant dependency interfaces. Body edits can change authority with identical signatures, so invalidate callers and affected root reachability when edges or policy facts change. Include negative name-resolution dependencies, renamed/deleted files, cycles, root and policy changes and boundary version changes. Prove parity against full analysis through edited sequences and fail back to the full verifier when coverage is uncertain. Changed-function analysis first provides impact or a full rerun with change-focused reporting. Partial/file/module checks require conspicuous scope and have no release authority. Parallelize independent work only after profiling and deterministic equivalence tests.

Use an immutable in-process Go representation, deterministic projections and a single-shot CLI to validate the design. Defer a daemon, incremental invalidation, external graph storage, a serialized intermediate representation, comprehensive LSP or MCP integrations, and a public SDK. Revisit latency investments when representative measurements or TTCS show that repeated analysis, startup or serialization matters. A later editor or agent adapter should use the same fact and coverage contracts.

## Authority snapshots and diffs

### Source authority comparison v1

```sh
splash authority diff base/app/main.splash head/app/main.splash --json
```

Use corresponding entries in two source trees. One compiler process captures and verifies each entry and its imports. The report embeds v1 `base` and `head` check reports with capture identity, verdict, effect coverage, and diagnostics. The command returns exit 1 and `comparison: null` when either source cannot be verified or comparison itself fails. A successfully evaluated report exits 0, including when differences or indeterminate signature details are present. Usage errors go to stderr.

Functions match by capture-relative file locator, declared module name and function name. The report treats a move or rename as individual removal and addition. Changes are ordered by locator, module and name.

| Property | Comparison scope |
| --- | --- |
| `declaredAuthority` | Atomic declared labels on every checked function in the closure, including private functions. Equivalent label spellings such as `DB` and `DB.read, DB.write` compare equal. Each row distinguishes added, removed and modified declarations, even when a declaration has zero grants. Added and removed label lists measure grant changes, and the source points refer to the corresponding captures. `Agent` is a structural entry marker included in the declared labels. |
| `publicSignatures` | Exposed functions, or all functions when the owner has no nonempty `expose` list. Compare checked parameter and return type identities, parameter names and order, default presence, variadic mode and async status. A change in nominal type owner is observable even when display names match. Generic signatures and unavailable checked identities leave signature evidence incomplete. |

Each property reports `unchanged`, `changed`, or `indeterminate`. Public membership changes are established from the exposed declaration sets. A known change keeps the status `changed` when another signature is indeterminate. In that case `complete` is false and the report includes the uncertain entries and reasons alongside the known changes. Function body behavior, default expressions, type declaration layouts, inferred effects, approval paths, tool schemas and agent reachability require separate evidence.

For example, a body edit can make an existing function with a `DB.write` grant newly reachable from an agent while `declaredAuthority.status` stays `unchanged`. That status compares declared labels and declaration membership. Review newly reachable operations and changes to approval paths using separate evidence.

This command supports source review. A release gate still needs protected base and head acquisition, a pinned verifier, coverage of the properties it enforces, and linkage to the released artifact.

### Semantic authority comparison v2

```sh
splash authority diff base/app/main.splash head/app/main.splash --json --semantic
```

The opt-in v2 report adds implementation and policy evidence using the same function identities, verification requirement and exit behavior. The original invocation retains the v1 schema. `comparison.inferredEffects` compares the known inferred effect labels on each checked function, including private functions. Declared labels and signatures remain independent properties.

Each row records `addedKnown` and `removedKnown` evidence, with witnesses from the corresponding head or base capture. Each witness shows the start of a shortest resolved path and its modeled origin. `witnessLength` and `witnessTruncated` identify omitted steps. Locations use paths relative to the corresponding capture. The report includes a representative `beforeGap` or `afterGap` when that side's effect summary is incomplete, including unmodeled approval host boundaries.

`changed` means the known sets differ. With incomplete coverage, the difference can represent newly available or lost evidence. `indeterminate` means the known sets agree but some coverage is incomplete. `unchanged` requires agreement and complete effect summaries in both captures. A known change stays visible alongside incomplete evidence, with `complete: false`.

`comparison.privilegedReachability` compares resolved source membership from each agent or tool root to declarations with a non-`Agent` grant or an `approve` marker. Root declarations can reach themselves. Changes distinguish added and removed root-target pairs, ordered by root and target identity. Each change shows the root and a suffix of a shortest path in the corresponding capture, with its full length and explicit truncation. Verification requires source call coverage in this scope. Approval host behavior remains part of the separate inferred-effect coverage. A different path between retained endpoints leaves the membership unchanged. Behavioral equivalence requires separate evidence.

`comparison.approvalDeclarations` records `before` and `after` approval markers by declaration identity. It includes approval additions and removals even when call membership or declared grants stay unchanged. `comparison.redlineDeclarations` reports redline marker changes by the same identity, including protected declarations that neither capture currently reaches from an agent root.

`comparison.moduleContainment` compares module policies by capture-relative path and declared module name. It uses the verifier's checked values `none`, `read_only`, and `approved_only`. The report uses `unrestricted` for a side without a containment declaration under that identity. This includes a module that was added or removed. Function approvals, permissions, and source reachability remain separate from the module policy.

`comparison.agentAllowedDeclarations` records explicit `@agent_allowed` permission changes by function declaration identity. A change is visible when the owning module's containment policy and current reachability agree. This evidence describes the declared exception. The applicable containment rule still determines whether an agent call can use it.

`comparison.sandboxPolicies` reports the verifier's checked allow and deny sets under each sandboxed function's declaration identity. Presence of a `before` or `after` shape means that side declares `@sandbox`. A shape without `allow` has no allow list. An explicit `allow: []` permits no effects. The `deny` set can be empty. Effect names use the canonical atomic vocabulary and omit the structural `Agent` marker. The comparison reports the declared constraints, even with unchanged currently reachable effects.

`comparison.fieldClassifications` compares checked record field labels by capture-relative path, declared module, record and field. Label changes include a change to or from a retained `public` field. An added or removed classified field omits the missing side. Public field additions and removals carry no classification change. Annotation order and weaker annotations do not affect the checked label.

Duplicate field identities and missing checked field labels produce side-specific uncertainties. Known changes remain visible with `complete: false`. If only uncertainties remain, the comparison says `indeterminate`. This report concerns declared fields across the captured source closure. Tool return and logging policies still have their own coverage and enforcement. Data-flow coverage requires separate evidence.

`comparison.toolDeclarations` records `before` and `after` tool markers by declaration identity. A tool can be added or removed with the same public signature and declared grants. Schema admission, provider representation and invocation eligibility require separate evidence.

`comparison.toolInputSchemas` compares provider-neutral input constraints for each tool declaration using the checked signature and the same schema builder as `splash tools`. It reports added, removed, or modified schemas with the available `before` and `after` shapes. Required properties and enum values are compared as sets, including enum values nested in list items. Descriptions are excluded from the input constraints.

If the builder cannot project a declaration on either side, the report lists its identity and the unavailable sides in `uncertainties` and sets `complete: false`. Known changes to other declarations remain visible and yield `changed`. A report with uncertainty and no known changes says `indeterminate`. The comparison uses the exporter's current models, including plain object schemas for records and its optional-type projection. Duplicate provider-facing names can still prevent export even when both declaration schemas are available. Provider and runtime validation require separate evidence.

`comparison.gateFreeReachability` compares the same root-target pairs using only paths that contain no declaration marked `approve`, including at the root and target. Adding a longer gate-free path changes this membership even if a shorter gated path already reaches the same target. The comparison uses verified, resolved source calls.

`comparison.requiredApprovalPaths` compares individual approval declarations that occur on every resolved source call path for each agent or tool root and reachable privileged declaration. It includes approved roots and targets. The property can change even if every path still crosses some approval. Each row adds or removes a canonical root, target and approval relationship.

Each row's `bypassStatus` describes the evidence from the capture without that requirement. With `available`, `bypass` shows the root and a suffix of a shortest path, with its full length and explicit truncation. With `approvalDeclared: true` the path avoids that declaration. With `approvalDeclared: false` the path can visit the same function with its approval marker absent.

`no_path` means the other capture has no eligible path. This can happen when a target loses its last grant but the same declared approval still dominates it. `work_limit` means the search budget was exhausted before evidence could be determined. Searches share a report-wide budget of 100,000 node and outgoing-edge visits. Search groups follow canonical root, change kind and approval order. Within a group, sorted callees determine the order of traversal. Roots can share comparison work when neither root is approved or has incoming calls and both have the same single callee within each capture. Reusing a complete batch of witnesses consumes the same budget as recomputing it. Each relationship and witness retain the actual root identity. The budget governs explanatory paths. The exact changes and their `status` and `complete` fields describe the verified source comparison. Runtime request authorization needs separate evidence.

`comparison.modeledOperationReachability` compares the set of checked operation names reachable from each verified agent or tool root. A row identifies the root, canonical operation name, and change direction. For example, the checked binding identifies `std/ai.prompt`. Aliases of imported helper modules on the call path preserve the operation's identity. Multiple sites for one operation contribute one membership per root. A site move that preserves membership leaves this property unchanged.

Each changed membership includes the first checked site in the lowest canonical reachable declaration for that operation, along with a shortest resolved path to that declaration. `witnessLength` counts declarations, including the root and the operation owner. `witnessTruncated` indicates when the path contains only the root and a suffix. Completeness is scoped to checked operation names and verified source roots. Inferred effect gaps outside that scope and runtime behavior have separate evidence.

### Entry-closure preservation contracts

```sh
splash authority preserve base/app/main.splash head/app/main.splash --contract /review/contract.json --json
```

The v1 contract is a JSON object containing `schemaVersion: 1`, `scope: "entryClosure"`, `baseAnalysisId`, `headAnalysisId` and a nonempty `preserve` array. The two identities come from trusted captures of the exact baseline and candidate entries and their imported source. The array names properties from the v2 comparison, such as `declaredAuthority`, `publicSignatures` or `requiredApprovalPaths`. The command rejects duplicate keys, duplicate properties, unknown fields and unsupported properties.

The command captures and verifies both inputs in the current process, then requires both captured identities to match the contract. A v1 result includes the SHA-256 identity of the exact bytes when the contract parses successfully. It includes both check reports when capture was attempted, selected properties in contract order and the full semantic comparison when it was available. Each selected property carries its own status and completeness.

The exit status is zero only for `preserved`, which requires complete agreement on every selected property. `review_required` requires complete evidence for every selected property and at least one known change, and returns exit 1. Incomplete evidence returns `indeterminate` and exit 1, while keeping available changes visible. Invalid contracts, unavailable comparisons, failed source verification and mismatched identities also fail with `indeterminate` and a reason.

A protected workflow must supply the contract, baseline, candidate inputs and pinned compiler from outside candidate write access. The contract digest identifies the file used by this invocation. Authenticating the contract and deciding whether to authorize a known change belong to the protected workflow. This entry-closure evaluator has no approval override.

The [protected GitHub review example](../../examples/authority-review/README.md) provisions those inputs from a separate reviewer-owned repository. It uses exact Git commits, a protected baseline identity and property selection, and a digest-pinned verifier. The workflow can separately accept an authorized reviewer's signature over complete evidence for specific changes. It retains the compiler's verdict and the signed request's digest.

### Module preservation contracts

Pass a version 2 contract to the same command to protect selected modules in the verified entry closure.

```json
{
  "schemaVersion": 2,
  "scope": "modules",
  "modules": [{"path": "modules/inventory.splash", "module": "inventory"}],
  "baseAnalysisId": "<trusted baseline analysis identity>",
  "headAnalysisId": "<trusted candidate analysis identity>",
  "preserve": ["declaredAuthority", "publicSignatures", "requiredApprovalPaths"]
}
```

Each selector pairs a captured path relative to the entry directory with the declared module name. Import aliases have no effect on the identity. Both captures must contain each selected identity exactly once. Once verification and analysis identity checks pass, the report retains the module list and resolution evidence in contract order. A deleted module, renamed module or module removed from the entry's imports yields `indeterminate` with `scope_unavailable`, retaining known comparison rows. Name-only, duplicate and malformed selectors are invalid contracts.

The compiler verifies both complete entry closures before comparing them. It applies the module scope according to the selected property.

| Properties | Module scope |
| --- | --- |
| Declared grants, public signatures, inferred effects, declaration markers, tool input schemas and sandbox policies | Declarations owned by a selected module. Checked signature bindings and inferred effects include evidence from dependencies in other modules. |
| Privileged and gate-free reachability | Resolved root-target relationships with a selected root or a selected target. Paths can traverse any module in the entry closure. |
| Required approval paths | Relationships with a selected root, target or approval declaration. An external path or gate can affect a protected relationship. |
| Modeled operation reachability | Overall operation membership for selected roots, plus membership per selected operation-owning module for every root. An `owner` in a row identifies the module-specific membership. |
| Module containment | Checked policies of selected modules, plus resolved incoming calls to restricted modules with a selected root or selected target. An incoming row identifies the root, caller and target, with a bounded witness. |
| Field classifications | Labels on fields owned by a selected module, plus the checked return boundaries of tools owned by a selected module or returning a selected record. The boundary includes nested foreign fields and uses the compiler's classification coverage rules. |

Changes in unselected properties do not affect the verdict. Uncertainty for a selected property or unresolved selected module prevents preservation and reviewer authorization. The v2 contract uses the `splash-preservation-contract-v2:sha256:` prefix for its exact-byte digest. The command keeps report version 1 and adds `modules` for the scoped form. Existing v1 entry-closure contracts retain their original format, digest and comparison semantics.

### Further authority snapshot work

Current graph facts can seed a labeled observational report of declarations, modeled direct reachability changes, tool declarations/schemas, and approval markers/caller sets. A verified diff requires the release gates in the [engineering plan](engineering-plan.md) and two comparable passing, complete analyses with matched rules and scope. Reject stale, failed, incompatible or missing result inputs. Compare canonical sets and policy-relevant relationships before choosing a shortest witness. Treat authority added to an existing root, newly reachable privileged functions, added tool membership, tool contract expansion and gate weakening as distinct events. A gate marker diff establishes a declaration change. Proving all paths remain gated requires a policy-specific path property, plus runtime request binding for an approval claim. Track removals and mixed changes, and flag renames or unknowns for review.

Dependency grants and foreign summaries need a resolver and reviewed manifests. External destinations, resource IDs, classified flow paths and policy across delegation require models for those entities. Runtime configuration or external service actions remain boundary evidence. Absence of a model yields unavailable coverage. Public API changes can use a parallel contract comparison of signatures, exports and dependency edges. Behavioral compatibility still needs tests.

An agent can inspect `billing.refund_customer`, edit its implementation, run structured `check`, compare the verified result against the preservation contract, and then run independent functional tests. Each step supplies distinct evidence. The CLI can present the same result to a reviewer.

Example review output for an entry whose root already declared DB.write but whose previous implementation only used reads:

```text
Root support.route_request
  Expanded grant: DB.write on billing.refund_customer
  New inferred effect: DB.write
  Witness: support.route_request → billing.refund_customer → ledger.update
  Removed grant: DB.read on billing.lookup_legacy
  Runtime destination coverage: unavailable
```

Preserve individual additions, removals and witnesses in the wire output and the review view. An aggregate score would hide simultaneous reductions and consequential expansions.

Initially CI generates review output. For enforcement use a pinned verifier and evaluator outside the proposed change’s write access, protected baseline creation and change approval, same ruleset for base and head, trusted inputs from both exact revisions, and release linkage to the checked digest. A compiler or ruleset upgrade should reanalyze both versions and record a reviewed baseline migration. Separate agent file and shell permissions from Splash runtime authority. Never let a change under review overwrite its own baseline or label incomplete analysis as approved.
