# 🏄‍♂️ Splash

**Designed for machines to write and humans to trust.**

Splash is a statically typed programming language, semantic compiler, and independent execution environment designed for autonomous software engineering. It combines fast deterministic feedback, machine-queryable program semantics, explicit authority contracts, and verifiable changes.

Software development was built around the constraints of human authorship. As machines increasingly write software, the systems surrounding them must evolve. Splash aims to reduce not just the time it takes to write code, but the time between human intent and trustworthy software in production.

[Website](https://gosplash.dev) · [Research](https://gosplash.dev/research/) · [Releases](https://github.com/gosplash/splash/releases) · [Specification](SPEC.md) · [Roadmap](ROADMAP.md)

## Why Splash?

We've accelerated the author of software without fundamentally changing the system through which software is produced.

Programming languages, compilers, version control, pull requests, CI, and release processes evolved around the economics of human engineering. These systems weren't wrong. They were optimized for a different author.

Faster code generation does not necessarily mean faster software delivery. Understanding, verification, integration, and trust remain significant constraints.

Splash explores a different foundation.

| Objective | Approach |
| --- | --- |
| **Authorship** | Help machines understand, write, repair, and verify software through fast execution and compiler-derived semantic knowledge. |
| **Authority** | Make what software is permitted to do explicit, inspectable, and enforceable within defined boundaries. |
| **Delivery** | Investigate how semantic comparisons, provenance, and compiler-directed verification can reduce the cost of safely integrating and releasing changes. |

Authorship and authority are established language design objectives. Delivery is an emerging research direction.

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

The Go package also exposes the typed Warehouse stock read for an authenticated promoted snapshot. The embedding host supplies the verified receipt pin and authorizes the exact SKU separately for each lookup. [Promoted Warehouse stock reads](examples/warehouse-governed/README.md#read-promoted-stock-from-go)

The project is experimental. Mainline capabilities may be ahead of the latest published release.

## A fast feedback loop

Splash is designed to make verification and execution inexpensive enough to become a continuous part of software engineering.

The following measurements use equivalent invoice implementations evaluated against the same independent behavioral oracle.

**Median incremental edit-to-result latency, Apple M5:**

| Execution path | Latency |
| --- | ---: |
| Rust | 277.69 ms |
| Native Go | 307.33 ms |
| Splash through Go | 315.40 ms |
| **Splash VM** | **4.39 ms** |

On this workload, Splash VM provides approximately 63× lower feedback latency than Rust and 70× lower latency than native Go.

Separate synthetic compiler benchmarks measured median in-process analysis of 2,000 functions at 3.24 ms and 10,000 functions at 17.14 ms.

These are workload-specific measurements from pinned compiler revisions, not claims about native runtime throughput, equivalent static guarantees, or autonomous coding productivity.

All executable samples in the Rust and Go comparison passed the independent oracle.

[Benchmark methodology and raw results](https://gosplash.dev/research/)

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

These guarantees depend on the supported source semantics and explicit trust boundaries. Production host authorization, durable approval issuance, and generalized information-flow enforcement remain under development.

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

Supported comparisons include declared authority, public signatures, inferred effects, privileged reachability, approval and redline declarations, gate-free reachability, tool input contracts, sandbox policies, and module containment.

Comparisons distinguish known changes from incomplete evidence.

The long-term objective is to make software changes reviewable through their consequences, not just their textual differences.

Compiler-directed change verification, protected integration evidence, and authenticated release authorization remain research and engineering initiatives.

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

Splash is an engineering project and an empirical investigation into autonomous software development.

**Time to Correct Software (TTCS)** measures the time required for a coding agent to produce independently accepted software. We also examine context consumption, repair iterations, completion rates, regressions, and economic cost.

Initial experiments investigate:

- Whether faster compiler and execution feedback improves autonomous authoring.
- Whether compiler-derived context can replace repository discovery work.
- Whether structured diagnostics improve repair outcomes.
- Whether explicit authority contracts improve the reliability of software changes.
- Whether semantic verification and integration evidence can reduce time to production.

Completed exploratory pilots establish that existing coding agents can successfully maintain supported Splash software. They have not established a comparative autonomous authoring advantage.

We publish reproducible measurements, experimental limitations, and negative or inconclusive results.

[Research program](https://gosplash.dev/research/) · [TTCS protocol](docs/design/time-to-correct-software.md)

## Current state

Splash is early, but independently executable.

| Area | Status |
| --- | --- |
| Typed language and semantic analysis | Implemented within documented scope |
| Independent VM and standalone execution | Experimental, integration-tested |
| Machine-readable compiler diagnostics | Implemented |
| Semantic contract and dependency queries | Implemented |
| Declared and inferred effects | Implemented for modeled operations |
| Source verification and artifact boundaries | Implemented |
| Semantic authority comparisons | Implemented for supported properties |
| Persisted provenance | Initial Go source emission support |
| Governed stateful VM execution | In development |
| Protected release authorization | Planned |
| Closed portable VM artifacts | Experimental, integration-tested |
| Governed portable artifacts and Swift/Kotlin embedding | Planned |
| Compiler-directed change verification | Research direction |

Production infrastructure adapters, broader language coverage, durable approval issuance, governed artifact loading, and authenticated deployment evidence remain active roadmap areas.

The [roadmap](ROADMAP.md) tracks capability gates and implementation evidence. The [specification](SPEC.md) defines language semantics and intended behavior.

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

- [Language specification](SPEC.md)
- [Language guide](GUIDE.md)
- [Roadmap](ROADMAP.md)
- [Original whitepaper](WHITEPAPER.md)
- [Agent Experience](docs/design/agent-experience.md)
- [Semantic compiler interface](docs/design/semantic-compiler-interface.md)
- [IR and VM architecture](docs/design/splash-ir-and-vm.md)
- [Research and evaluation methodology](docs/design/time-to-correct-software.md)

## License

[MIT License](LICENSE).
