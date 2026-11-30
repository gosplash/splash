# Contributing to Splash

**Designed for machines to write and humans to trust.**

Splash is building a programming language, semantic compiler, and independent execution environment for autonomous software engineering. We welcome contributions from human developers, AI-assisted teams, and researchers.

Our goal is better software and more effective engineering workflows: explicit, verifiable authority; informed authorship; reliable execution; and independently supported verification and integration. Evaluate correctness, effort, cost, maintainability, rework, and delivery outcomes rather than optimizing one latency metric alone. We value small, well-evidenced improvements as much as ambitious language research.

Read the [README](README.md), [roadmap](ROADMAP.md), and [repository engineering guidance](CLAUDE.md) before starting. The roadmap describes current capability gates; the [specification](SPEC.md) defines intended language semantics. The [research program](https://gosplash.dev/research/) documents experiments and their limitations.

## Where to contribute

| Area | Useful contributions |
| --- | --- |
| Language and compiler | Type checking, resolved declaration identity, effect analysis, diagnostics, and independent conformance cases. |
| Execution and runtime | Typed IR, bytecode validation, deterministic execution, resource accounting, and the Warehouse application milestones. |
| Authority and provenance | Policy coverage, semantic authority comparisons, trusted artifact boundaries, and evidence-bound integration. |
| Agent Experience (AX) | Compact semantic context, actionable diagnostics, dependency queries, and evidence about how agents actually use them. |
| Performance | Reproducible latency, allocation, memory, and context-size measurements on representative workloads. |
| Research | Matched authoring tasks, independent oracles, experimental controls, and analysis of positive, negative, or inconclusive results. |
| Documentation and examples | Accurate supported-subset guides, runnable examples, and clearer explanations of language and trust boundaries. |

For a first contribution, consider a minimal regression test, an actionable diagnostic, or a documentation correction. Look for issues labeled `good first issue` or `help wanted` when available.

Before starting substantial work, discuss the scope in an issue or an existing design discussion. Use the roadmap to identify dependencies. Production adapters, portable artifacts, embedding, and new language features should follow their documented evidence gates rather than bypass them.

## Development setup

You need Git and the Go version declared in [go.mod](go.mod). Python 3.9 or later is needed for the invoice grader; Rust and Cargo are optional for its Rust comparison lane.

```sh
git clone https://github.com/gosplash/splash.git
cd splash

go test ./...
go build -o splash ./cmd/splash
```

Try the standalone execution path. Save the following as `main.splash`:

```splash
module invoice

fn total(quantity: Int, unit_cents: Int) -> Int {
    return quantity * unit_cents
}

fn main() {
    println(total(4, 2500))
}
```

```sh
./splash check main.splash --json
./splash inspect main.splash invoice.total --json
./splash run main.splash --backend vm
```

The last command prints `10000`. A prebuilt Splash binary does not require an installed Go toolchain to execute the supported VM subset. Go is still required to build the compiler and use the transitional Go backend.

Use OS-level isolation when executing untrusted source. The VM's resource limits are not a complete host sandbox.

## Engineering principles

- **Use one semantic source of truth.** Binding, type checking, effect analysis, policy enforcement, inspection, and lowering must agree on resolved declarations and captured inputs. Do not introduce a second resolver for a new consumer.
- **Keep verification structurally required.** Preserve the encapsulated `VerifiedProgram` boundary. Missing required evidence is indeterminate, not safe. Known violations remain visible even when other analysis is incomplete.
- **Separate the guarantees.** Source verification, backend admission, bytecode validation, runtime authorization, and functional correctness establish different properties. A trusted host declaration is not proof of the behavior of the external service.
- **Preserve language semantics across targets.** Go is a transitional backend, not the definition of Splash semantics. When targets disagree, the specification and independent behavioral evidence take precedence.
- **Protect fast feedback and semantic locality.** Measure analysis, execution, allocations, and payload size where relevant. Prefer bounded, deterministic projections and explicit coverage over expensive or ambiguous reports.
- **Do not broaden authority to make a change pass.** Changes to policy grants, approval boundaries, classifications, or trusted bindings require explicit review. Preserve existing trust assumptions unless the proposed design changes them deliberately.

Use the package responsibilities and test patterns in [CLAUDE.md](CLAUDE.md). Keep implementation changes focused and avoid unnecessary abstractions.

## Tests and evidence

Run the Go suite before and after changes. Write a failing regression test first for a bug fix or new enforcement or executable behavior.

```sh
go test ./...
go vet ./...

# Independent invoice oracle and negative controls
python3 -B -m unittest discover -s benchmarks/ttcs/invoice -p test_grade.py
```

Format modified Go files with `gofmt`. Run targeted race tests when changing shared state, compiler handles, runtime ownership, or invocation behavior.

Choose tests that establish the actual invariant:

- Compiler and policy changes need both permitted and prohibited cases, including unknown or incomplete evidence where applicable.
- Lowering and VM changes need independent expected outputs and failure cases. Differential agreement between backends alone can miss a shared frontend defect.
- Artifact-boundary changes need negative tests for rejected, indeterminate, stale, or mismatched inputs, as applicable.
- Semantic interface changes need stable output, coverage and omission tests, and compatibility tests for existing wire formats.
- Performance changes need representative fixtures, recorded commands, exact revisions, sample counts, and allocation or memory evidence where relevant.

The [examples](examples/README.md) distinguish analysis-only and executable demonstrations. Do not interpret a successful source check as evidence that every example builds or runs.

For benchmark and research contributions, follow the [TTCS protocol](docs/design/time-to-correct-software.md), [harness design](docs/design/ttcs-harness.md), and [invoice benchmark method](benchmarks/ttcs/invoice/README.md). Keep protected grading and sealed cases outside candidate write access. Report failed runs and limitations; never invent measurements or infer agent productivity from compiler latency alone.

## Pull requests

1. Work on a focused branch from the appropriate base. For stacked changes, identify the dependency and keep each diff independently reviewable.
2. Explain the problem, proposed behavior, invariants affected, and compatibility implications. Use the [pull request template](.github/PULL_REQUEST_TEMPLATE.md).
3. Include the tests and commands actually run, their results, and any remaining limitations. If a check could not run, say so rather than marking it as passed.
4. For substantial compiler or VM changes, follow the pre-PR review requirement in [CLAUDE.md](CLAUDE.md): pin the diff and run three independent read-only reviews in parallel covering language semantics and compatibility, compiler and runtime boundaries, and conformance and repository standards. Address blocking findings, rerun relevant tests, and return corrections to the reviewer who identified the issue. Coordinate with maintainers if you cannot perform the required independent reviews.
5. Review and validate the exact integration candidate. Preserve intermediate branches until dependent PRs are retargeted; rerun CI if the integration tree differs from the checked tree.

CI runs the Go test suite and builds for five supported platform targets. Green CI is necessary evidence, not a substitute for independent conformance or review.

Use descriptive commit and PR titles, such as `fix:`, `feat:`, `test:`, `docs:`, or `refactor:`.

### AI-assisted contributions

AI-assisted and agent-authored changes are welcome. The same engineering standard applies regardless of authorship. The submitter is responsible for the change, its tests, and its claims.

Describe material automated work or review when it helps reproduce or understand the change. Do not submit generated code, diagnostics, review conclusions, or benchmark data that you cannot substantiate. Never let an agent modify its own protected grader, verification baseline, or release authorization to obtain acceptance.

## Design changes and security reports

Discuss new syntax, language semantics, authority rules, runtime boundaries, or public interface changes before implementing them. Record accepted decisions using the repository's design and decision-document conventions. Preserve historical rationale, identify migration implications, and distinguish proposed behavior from implemented evidence.

For ordinary bugs, open an issue with the exact revision, operating system and toolchain, a minimal reproduction, command, expected behavior, and actual output. Remove credentials and private data.

For a suspected security vulnerability or verification bypass, request a private reporting channel from the maintainers or use GitHub's private vulnerability reporting if available. Avoid publishing an exploitable reproduction or sensitive data before coordinated review.

## Further reading

Keep documentation responsibilities separate: the [README documentation map](README.md#documentation) identifies the owner of each kind of information. Update the roadmap for changing capability status, the specification for accepted semantics, and the research materials for measured evidence. Preserve original design documents as historical context; do not silently turn proposals into implemented guarantees.


- [Language specification](SPEC.md) and [writing guide](GUIDE.md)
- [Roadmap and capability gates](ROADMAP.md)
- [Repository engineering guidance](CLAUDE.md)
- [Semantic compiler interface](docs/design/semantic-compiler-interface.md)
- [IR and VM architecture](docs/design/splash-ir-and-vm.md)
- [Agent Experience](docs/design/agent-experience.md)
- [Research and reproducible results](https://gosplash.dev/research/)

Splash is licensed under the [MIT License](LICENSE).

We welcome careful experiments, constructive disagreement, and contributions that make the project more correct, useful, and understandable.
