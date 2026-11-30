# 🏄‍♂️ Splash

**Designed for machines to write and humans to trust.**

Splash is a statically typed programming language, semantic compiler, and independent execution environment designed for autonomous software engineering. It combines machine-queryable program knowledge, deterministic execution, explicit authority contracts, and verifiable changes.

Software development was built around the constraints of human authorship. As machines increasingly write software, the foundations of software production must evolve. Splash explores whether an integrated, inherently fast toolchain can help produce better software and make it less expensive to understand, verify, integrate, and deploy.

[Website](https://gosplash.dev) · [Research](https://gosplash.dev/research/) · [Releases](https://github.com/gosplash/splash/releases) · [Specification](SPEC.md) · [Roadmap](ROADMAP.md)

## Why Splash?

We've accelerated the author of software without fundamentally changing the system through which software is produced. Programming languages, compilers, version control, pull requests, CI, and release processes evolved around the economics of human engineering. These systems were optimized for a different author.

Splash explores a different foundation. Its capabilities are designed to work together:

| Capability | Engineering purpose |
| --- | --- |
| **Authorship** | Give coding agents deterministic feedback and explicit contracts for implementation and repair. |
| **Semantic understanding** | Make checked types, declarations, dependencies, effects, and coverage available to machines and humans. |
| **Authority** | Make what software may do explicit, reviewable, and enforceable within supported boundaries. |
| **Verification** | Establish modeled invariants and support independent behavioral testing with evidence tied to exact inputs. |
| **Integration** | Compare semantic changes and investigate safe composition, review, and release. |
| **Execution** | Run supported software consistently through validated bytecode and mediated host operations. |

Performance is a property of this foundation: it makes frequent semantic queries, verification, and execution practical. It is not a substitute for evidence that the resulting software or workflow is better.

The ultimate evaluation is the quality of software and the effectiveness of the system that produces it: correctness, maintainability, preserved authority, reliability, human oversight, effort, cost, rework, and elapsed time from intent to trustworthy production. Comparative advantages remain research questions.

Splash initially focuses on typed backend and control-plane software, including conventional applications that contain no AI runtime.

## Quick start

Download a prebuilt compiler from [Releases](https://github.com/gosplash/splash/releases), or build from source:

```bash
git clone https://github.com/gosplash/splash.git
cd splash
go build -o splash ./cmd/splash
```

Save the following as `main.splash`:

```splash
module invoice

fn total(quantity: Int, unit_cents: Int) -> Int {
    return quantity * unit_cents
}

fn main() {
    println(total(4, 2500))
}
```

Run it:

```bash
./splash run main.splash --backend vm
```

```text
10000
```

The Splash VM executes supported programs through its own typed intermediate representation and validated bytecode. An existing Splash binary requires no installed Go toolchain for VM execution.

Build a closed VM application once and run it from the portable `.spb` file:

```bash
./splash build main.splash --target vm -o invoice.spb
./splash run invoice.spb --backend vm
```

The build verifies the source and its imports. The runner validates the artifact before execution and uses the same instruction, frame, and aggregate limits as source execution, with an additional 128 KiB output limit. Version 1 supports a closed subset of pure applications and omits source locations from runtime diagnostics. `splash build` defaults to the Go-backed native build. [Closed application artifact format](internal/bytecode/closed-artifact.md)

Go applications can load the same closed artifact with `gosplash.dev/splash/vm`. Instances run `main` with explicit limits, cooperative cancellation, and caller-owned output. [Closed Go embedding](docs/design/splash-ir-and-vm.md#closed-go-embedding)

The Warehouse example includes a Go adapter for typed stock reads from an authenticated promoted snapshot. The embedding host supplies the verified receipt pin and authorizes the exact SKU separately for each lookup. [Promoted Warehouse stock reads](examples/warehouse-governed/README.md#read-promoted-stock-from-go)

The project is experimental. Mainline capabilities may be ahead of the latest published release.

## A compiler that agents can query

Coding agents typically reconstruct their understanding of software by reading source files, searching repositories, and interpreting compiler output.

Splash exposes established program semantics directly through its compiler.

```bash
# Structured verification results
splash check main.splash --json

# Inspect a checked function contract
splash inspect main.splash invoice.total --json

# Discover resolved callers and callees
splash callers main.splash invoice.total --json
splash callees main.splash invoice.main --json --transitive

# Retrieve bounded semantic context
splash summary main.splash --json

# Compare two analyzed source closures
splash impact base/main.splash candidate/main.splash --json
```

The semantic interface exposes checked signatures, nominal type identities, declared authority, inferred effects, dependency relationships, diagnostic witnesses, and analysis coverage.

Compact views reduce unnecessary context while preserving the distinction between omitted information and incomplete semantic evidence.

The impact report follows affected declarations through both captures and shows where the dependency model leaves gaps. Add `--authority` to compare modeled authority when both captures verify. Run the full relevant test suite on the candidate. [Impact report format](docs/design/semantic-compiler-interface.md#change-impact-json-v1)

The compiler's knowledge is available to humans and machines through the same underlying analyzed program.

## Authority by construction

Authority is an explicit part of a Splash function's contract.

```splash
fn fetch_report(id: Int) needs DB.read -> String {
    return "report data"
}

fn generate_summary(id: Int) needs DB.read, AI -> String {
    return fetch_report(id)
}
```

The compiler checks that a caller's declared authority covers its callee's declared requirements, including capabilities the current implementation leaves unused.

Declared authority and inferred effects are separate properties:

- **Declared authority:** what the contract permits.
- **Inferred effects:** what the compiler establishes the implementation may exercise under its modeled operations and boundaries.

Splash also provides first-class authority declarations:

| Construct | Purpose |
| --- | --- |
| `needs` | Declare permitted effects |
| `agent fn` | Identify agent entry points |
| `tool fn` | Declare candidates for tool-schema export |
| `redline fn` | Prohibit modeled agent reachability |
| `approve fn` | Declare an approval boundary |
| `@sandbox` | Constrain reachable declared effects |
| `@containment` | Define module-level agent policy |

Tool argument schemas are derived from checked signatures rather than maintained separately.

```bash
splash effects examples/effects/effects.splash
splash tools examples/agent_tools/agent_tools.splash
```

These checks depend on supported source semantics and explicit trust boundaries. For supported Warehouse operations, runtime grants and exact request-bound approvals supplement source effects. The local durable reference tests transactional issuance consumption and replay across workers. Generalized information-flow enforcement and production authorization integrations remain open. See [Warehouse Governed](examples/warehouse-governed/README.md) and the [durable reference](examples/warehouse-durable-reservation/README.md).

## Verification with explicit uncertainty

Splash distinguishes three source verification outcomes:

| Verdict | Meaning |
| --- | --- |
| `verified` | Required source checks completed successfully within their defined scope. |
| `rejected` | A known language or policy violation was established. |
| `indeterminate` | Required evidence is incomplete. |

Unknown authority is not treated as absent authority.

Artifact-producing compiler operations require an encapsulated `VerifiedProgram` bound to the captured analysis. Rejected and indeterminate programs remain available for semantic inspection but cannot pass the required source verification gate.

Source verification, backend admission, bytecode validation, runtime authorization, and functional correctness establish different properties. None substitutes for the others.

## Understand what changed

Traditional version control describes changes to source text. Splash can additionally compare established semantic properties across verified source captures.

```bash
splash authority diff base/main.splash head/main.splash \
  --json --semantic
```

Supported comparisons include declared authority, public signatures, inferred effects, privileged and modeled-operation reachability, approval and redline declarations, required approval paths, gate-free reachability, tool input contracts, sandbox policies, and module containment.

Comparisons distinguish known changes from incomplete evidence.

The long-term objective is to make software changes reviewable through their consequences, not just their textual differences.

Protected review and promotion references bind decisions and graded artifacts to exact candidates. Compiler-directed change verification runs in shadow mode; full CI and release checks remain required. See the [authority-preserving delivery study](https://gosplash.dev/research/authority-preserving-delivery/) and [roadmap](ROADMAP.md).

## Architecture

```mermaid
flowchart TD
    S[Splash source] --> A[Canonical semantic analysis]
    A --> Q[Diagnostics and semantic queries]
    A --> V[Source verification]
    V --> P[VerifiedProgram]
    P --> IR[Typed IR]
    IR --> B[Validated bytecode]
    B --> VM[Splash VM]
    P --> G[Transitional Go backend]
    P --> T[Tool schema export]
    P --> E[Artifact provenance]
    P --> D[Semantic authority comparisons]
```

Splash owns its execution semantics through a typed IR and independent stack-based VM.

The compiler and runtime are implemented in Go. Go source generation remains a transitional backend and differential testing target, rather than the normative definition of Splash's language semantics.

The VM currently supports checked signed 64-bit arithmetic, recursive functions, qualified module calls, immutable nominal records, supported optional and list types, lazy coalescing, short-circuit evaluation, and ordered list iteration.

A trusted in-process host can authorize a verified `Int -> Int` approval-gated call with an exact, single-use approval. Host operations keep their own authorization requirements. Ordinary CLI runs carry empty authority. [VM source approval](docs/design/splash-ir-and-vm.md#source-level-approval)

Execution includes configurable instruction, frame, and logical aggregate-allocation limits. These limits do not constitute a complete process sandbox. Use OS-level isolation when executing untrusted source.

See the [execution design](docs/design/splash-ir-and-vm.md) and [semantic compiler interface](docs/design/semantic-compiler-interface.md) for precise supported behavior.

## Research

Splash investigates whether this integrated architecture improves software engineering outcomes. The [research program](https://gosplash.dev/research/) publishes methods, raw measurements, independently graded experiments, and negative or inconclusive results.

Research evaluates authoring quality and effort, semantic understanding, authority and verification decisions, concurrent integration, and execution consistency. **Time to Correct Software (TTCS)** is one narrowly defined authoring metric, not the project's ultimate objective. Completion, correctness, context use, regressions, costs, and delivery outcomes matter as well.

Completed exploratory authoring pilots establish feasibility, not comparative superiority. The Warehouse composition control demonstrates why separately accepted changes need fresh evidence when combined. Protected promotion and governed runtime references provide infrastructure for testing the broader hypothesis.

## A fast feedback loop

Performance enables these capabilities rather than defining the project's success. Published benchmarks on an Apple M5 include:

- Millisecond-scale edit-to-result execution on the independently graded invoice workload (4.39 ms median for the Splash VM in the original small-fixture comparison).
- In-process analysis of 10,000 synthetic functions in 17.14 ms.
- Prepared semantic comparison of 40,000 changed approval relationships across 40 equivalent roots in 296.04 ms, retaining every known comparison row; explanatory witnesses have a separate budget.

These are different workloads, with distinct pinned revisions and measurement boundaries. They do not establish equivalent guarantees across languages, native throughput, improved authoring outcomes, or better production delivery. See the [research page](https://gosplash.dev/research/) for the full Rust and Go comparisons, larger workloads, raw samples, and limitations.

## Current state

<a id="implementation-status"></a>

Splash is experimental and independently executable. The [roadmap](ROADMAP.md) is the canonical capability and evidence tracker; [release notes](https://github.com/gosplash/splash/releases) define what is in each published build. Mainline may be ahead of the latest release.

Start with the [standalone Warehouse application](examples/warehouse-vm2/README.md), [governed Warehouse](examples/warehouse-governed/README.md), [durable SQLite reference](examples/warehouse-durable-reservation/README.md), or [embedding and runtime packages](bindings/README.md). These have documented scopes and independent oracles. They are not evidence of general production readiness.

## Contributing

Splash welcomes contributions from programming language designers, compiler engineers, security researchers, software engineers, and researchers studying autonomous coding systems.

Particularly interesting areas include:

- Compiler and VM conformance.
- Performance and allocation scaling.
- Semantic compiler interfaces.
- Effect systems and capability security.
- Autonomous software engineering evaluations.
- Language interoperability.
- Semantic change verification.

Run the test suite:

```bash
go test ./...
```

Read [CONTRIBUTING.md](CONTRIBUTING.md) and the repository's engineering guidance before proposing changes.

## Documentation

Each document has a distinct responsibility. Refer to its owner rather than duplicating changing status or technical rules.

| Document | Responsibility |
| --- | --- |
| [README](README.md) | Purpose, architecture, and getting started |
| [Specification](SPEC.md) | Normative intended language semantics and scope |
| [Writing guide](GUIDE.md) | Practical usage and illustrative patterns |
| [Roadmap](ROADMAP.md) | Current capabilities, remaining work, and evidence gates |
| [Contributing](CONTRIBUTING.md) | Engineering standards, tests, reviews, and contribution process |
| [Agent instructions](CLAUDE.md) | Repository-specific instructions for coding assistants |
| [Research](https://gosplash.dev/research/) | Experiments, reproducible measurements, and limitations |
| [Designs](docs/design/) and [decisions](docs/decisions/) | Technical contracts, architecture decisions, and rationale |
| [Original whitepaper](WHITEPAPER.md) and [original PRD](PRD.md) | Historical design intent, not current implementation claims |

For technical interfaces, see [semantic compiler](docs/design/semantic-compiler-interface.md), [IR and VM](docs/design/splash-ir-and-vm.md), [governed runtime](docs/design/independent-execution-and-governed-runtime.md), and [authoring protocol](docs/design/time-to-correct-software.md).

## License

[MIT License](LICENSE).
