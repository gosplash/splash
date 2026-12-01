# Splash IR and VM

Approved execution architecture with a deliberately small first implementation. Splash owns its executable semantics through a typed IR and VM, with native machine code as a later target. The compiler and initial VM are implemented in Go. A distributed compiler can run supported VM programs without invoking an external Go toolchain. Self-hosting is a separate project.

The earlier roadmap scoped out a custom runtime in favor of Go. The [execution architecture decision](../decisions/2026-11-26-own-execution-semantics.md) supersedes that constraint. Go transpilation remains the transitional execution target for existing commands and differential tests. Changing the default requires its own release decision. The [semantic compiler interface](semantic-compiler-interface.md) governs shared analysis and verification.

## Backend choices

| Approach | Relevance to Splash |
| --- | --- |
| Go transpilation | Existing bootstrap and comparison target. It supplies a mature toolchain and runtime. Splash lowering must translate any language semantics that differ from Go. |
| LLVM | Mature optimization and native code generation. Integrating its IR and runtime conventions would be substantial work before Splash has defined its execution model. [LLVM language reference](https://llvm.org/docs/LangRef.html) |
| Cranelift | Useful reference for an embeddable backend designed around fast code generation. Consider it when measuring native backend tradeoffs. [Cranelift](https://cranelift.dev/) |
| WebAssembly | Useful reference for typed validation, explicit imports and portable modules. Targeting it would require mapping Splash's runtime contracts onto a second execution model. [Validation](https://webassembly.github.io/spec/core/valid/index.html) · [Modules and imports](https://webassembly.github.io/spec/core/syntax/modules.html) |
| Lua | Useful reference for shipping a VM as an embeddable library and standalone program. Lua's register VM and dynamic value model serve different language semantics. [Lua reference manual](https://www.lua.org/manual/5.4/manual.html#1) |
| Splash VM, then native code | Choose this direction to own errors, resource accounting and host calls. Start with a stack machine and pay the costs of garbage collection, concurrency, native ABIs and deployment only as the language needs them. |

## Compiler migration

```mermaid
flowchart LR
    S[Captured Splash source] --> A[Shared semantic analysis]
    A --> G[Existing Go lowering]
    A --> L[VM subset checks and IR lowering]
    L --> I[Typed control-flow IR]
    I --> IV[IR validation]
    IV --> B[Stack bytecode]
    B --> V[Bytecode validation]
    V --> M[Splash VM]
    G --> O[Independent behavior oracle]
    M --> O
    I -. future .-> N[Native code generation]
```

At the reviewed #9 revision, the analyzed program already retains captured bytes, module-owned type results, named declaration references, and the call graph. Go emission consumes a flattened AST plus target-specific options. The existing `Backend.Emit` interface returns Go source. The CLI adapts the package name, writes a synthetic module and invokes `go build` itself. That source-emission interface is too narrow for a VM or an artifact that carries verification evidence. [Analyzed program](https://github.com/gosplash/splash/blob/f09ebd9b82961a8323afd2616831e2f2d23e3f07/cmd/splash/main.go#L98) · [Go backend interface](https://github.com/gosplash/splash/blob/f09ebd9b82961a8323afd2616831e2f2d23e3f07/internal/codegen/codegen.go#L18) · [Go build path](https://github.com/gosplash/splash/blob/f09ebd9b82961a8323afd2616831e2f2d23e3f07/cmd/splash/main.go#L242)

Add a parallel lowering path from the same captured analyzed program. Read module-owned typed declarations and call references directly, including alias-qualified calls. Keep Go-specific flattening and approval return-tuple rewriting on the Go path. A backend consumes the compiler's binding decisions and does not re-resolve calls from source names. Use deterministic program-local ordinals for function, record, field and slot operands. These can change between compilations. Cross-revision declaration identity belongs to the compiler and must remain distinct from ordinals and display names.

Compiler completeness is still a dependency for a policy-bearing target. Closures and unsupported match forms can leave incomplete effect evidence. The special `ai.prompt` path needs explicit external or unresolved evidence. The VM can reject unsupported source forms while that work continues. The frontend also needs more type conformance before its current success alone can admit a program to a typed IR. The lowerer requires established types and structural support for every accepted form, including the entry and captured dependencies. [Semantic compiler interface](semantic-compiler-interface.md#verified-artifact-production) · [Named-call implementation](https://github.com/gosplash/splash/pull/9)

## Typed control-flow IR

Keep semantic IR distinct from execution bytecode. IR functions have typed inputs and results, local slots, and basic blocks with explicit terminators. VM-002 uses block-local temporaries and local slots for values that cross blocks. Its IR validator checks control-flow targets, value definitions and uses, initialized locals, call signatures, and terminators before backend lowering. The bytecode backend lowers those validated operations into stack instructions. Native lowering can consume the same semantic operations later. Defer SSA, optimization passes, and a general memory model.

The IR should be able to attach declaration identity, source range, and relevant verified policy evidence to operations. Keep calls, record construction and projection, branches, returns, and failure explicit. When the supported subset grows, add typed allocation, error edges, host operations and approval requests. Keep the security-relevant operation and its trust requirements explicit through lowering. Generated code and bytecode must preserve the evaluation and error behavior the compiler verified.

This sketch illustrates future record and host operations. The instruction names are illustrative.

```text
func billing.calculate_total(quantity: i64, price: i64) -> i64
entry:
  total = mul.checked.i64 quantity, price
  return total

func billing.issue_refund(request: RefundRequest) -> Refund
entry:
  approval = approval.request ledger.refund, request
  branch approval, approved, denied
approved:
  refund = host.call ledger.refund, request, approval
  return refund
denied:
  raise ApprovalDenied
```

Start with `String` and `Void` for the hello milestone. Add signed integer and boolean operations, typed calls and branches for recursion. Add immutable record construction and field projection for invoice. Evaluate arguments and field initializers once in source order. Require condition and operand types to be established. Keep mutation, general memory and optionals outside the first fixture set.

The [accepted integer contract](../decisions/2026-11-27-checked-integer-semantics.md) defines `Int` as signed 64-bit, with checked arithmetic, no implicit numeric conversions, and left-to-right evaluation. Division truncates toward zero. Division and remainder by zero report an arithmetic error. Dividing the minimum integer by minus one or negating it reports overflow. Its remainder by minus one is zero. Go remains a differential comparison within its documented parity domain, where applicable integer intermediates fit both backends and evaluation succeeds. All invoice inputs fit signed 32-bit intermediates, including the rounding offset. The VM contract and independent expected results govern boundary tests.

## Stack VM and artifacts

Represent executable code as private in-memory stack instructions. Validate bytecode independently of the IR before creating a runtime. Check instruction operands, branch destinations, stack types and heights at joins, initialized local reads, and call and return signatures. Resolve recursive signatures from the function table before checking function bodies. The dependency direction is frontend analysis to IR lowering, IR to bytecode lowering, and validated bytecode to execution. Execution packages depend on runtime types and source provenance without importing the AST, parser, or type checker.

Retain stack and local-initialization states at reachable basic-block entries. Simulate instructions in order within each block and revisit entries when a predecessor weakens an initialization fact. IR and bytecode validation check string constants for UTF-8. `Invoke` checks incoming string arguments before dispatch. The closed artifact loader enforces the same string invariant at its input boundary.

Each invocation starts a monotonic dispatch counter at zero shared across all frames. Charge each dispatched opcode, including a call that hits the frame limit or arithmetic that reports an error. If the instruction budget is exhausted, report that before dispatching the next opcode. Count the entry invocation as the first frame. Each frame has its own locals and operand stack. Calls take their declared arguments from the caller and returns transfer only the declared result. Distinguish admission failure, invalid IR, invalid bytecode, arithmetic errors, and limit exhaustion. Preserve source locations and include dispatch count and frame depth for runtime failures. Use malformed fixtures as seeds when extending validator fuzz coverage.

Trusted Go callers of the governed runtime can set `vm.Limits.HostCalls`. A nil limit uses the instruction allowance. An explicit zero admits no host calls. The runtime copies the limit at construction and applies it across all frames of each invocation. Each reached host opcode uses one slot before adapter dispatch, including a batch operation with multiple inputs. When the allowance is exhausted, the VM returns `SPLASH_VM_HOST_CALL_LIMIT` at that opcode. The VM stops before adapter dispatch or consumption of an unused reservation approval. Reservation calls report the existing redacted budget-exhaustion audit outcome. Context cancellation and instruction exhaustion take precedence when observed before the opcode is reached.

The version 1 `.spb` closed application artifact persists canonical runtime types, constants, function signatures and code in a bounded format. Its loader validates instruction operands, types and control flow. The format omits source locations, so relocated builds produce the same bytes and runtime diagnostics preserve codes and details without source locations. A future policy-bearing profile needs typed host imports and authenticated compiler evidence or trusted reanalysis bound to the exact artifact. [Closed application artifact format](../../internal/bytecode/closed-artifact.md)

`RunMain` invokes the declared entry point. Internal `Invoke(functionID, arguments)` checks the supplied arguments against the selected function signature and starts a fresh invocation under the configured limits. The function ID is local to the compiled program. A published typed export contract, library-only source admission, and ABI remain future work. `splash test` and `splash trace` can follow deterministic adapters. Native targets such as `arm64-macos` and `x86_64-linux` are later product decisions. They require an ABI, runtime and artifact-format strategy and independent target conformance.

### Closed Go embedding

Import `gosplash.dev/splash/vm` to execute a closed v1 artifact in a Go process. `LoadClosed` validates one complete frame and owns the decoded program. Keep the input slice unchanged during the call. After it returns, the caller can reuse the slice. The loader establishes structure and types. Artifact provenance belongs to the surrounding delivery process.

```go
func runClosed(ctx context.Context, artifact []byte) ([]byte, error) {
    app, err := vm.LoadClosed(artifact)
    if err != nil {
        return nil, err
    }
    instance, err := app.Instantiate(vm.DefaultLimits())
    if err != nil {
        return nil, err
    }
    return instance.Run(ctx)
}
```

Load the application once and keep the instance for repeated runs. Each instance owns a runtime snapshot and invokes the zero-argument `main` with fresh limits and no host grants. Instances live as long as their Go references. A loaded application can instantiate independent runtimes concurrently. Each instance accepts one active invocation, including calls through copies of its handle. An overlapping call reports `vm.ErrInstanceBusy`.

`DefaultLimits()` grants one million dispatched instructions, 256 active frames including `main`, one million logical aggregate slots, and 128 KiB of output per invocation. Set each limit explicitly when supplying a `Limits` value. Zero grants zero units. Negative frame or output limits return `vm.ErrInvalidLimits`. Invocation limits bound these resources within the VM. Process isolation is a separate host control.

`Run` returns caller-owned bytes on success or failure. The output limit counts all bytes, including newlines, and rejects a write in full if it would exceed the limit. Earlier writes remain available. Cancellation is cooperative and returns the context's standard cancellation or deadline error when observed. Execution faults can be inspected with `errors.As` and `*vm.Error`, which carries the code, diagnostic detail, dispatched instruction count, and frame depth.

### Closed C ABI v1

The [closed runtime packages](../../bindings/README.md) bundle the C ABI and Kotlin/JVM binding for macOS and Linux arm64. The macOS package also includes the Swift wrapper source. The opt-in C library uses the same closed Go API to load v1 artifacts and run `main`. The first validated host is macOS arm64. Build with Go and the local C toolchain, and include the checked-in [v1 header](../../cmd/splash-cabi/splash_vm.h) from the C caller.

```sh
build_dir=$(mktemp -d)
CGO_ENABLED=0 go build -o "$build_dir/splash" ./cmd/splash
CGO_ENABLED=1 go build -tags=splash_c_abi -buildmode=c-archive \
  -o "$build_dir/libsplash_vm.a" ./cmd/splash-cabi
xcrun clang -std=c11 -Icmd/splash-cabi cmd/splash-cabi/testdata/consumer.c \
  "$build_dir/libsplash_vm.a" -o "$build_dir/consumer"
"$build_dir/splash" build testdata/closed/main.splash --target vm -o "$build_dir/closed.spb"
mkdir "$build_dir/runtime"
(cd "$build_dir/runtime" && env PATH= "$build_dir/consumer" "$build_dir/closed.spb")
python3 -B cmd/splash-cabi/conformance.py "$build_dir/splash"
```

Use the `splash_vm_v1_` symbols. The application owns its decoded snapshot, and instances can outlive their application handle. For each run, create a fresh invocation token. Cancellation can happen before or during execution. An accepted run consumes its token, and a busy rejection leaves a fresh token available. Calls on distinct instances can execute concurrently. Release each live handle after its use.

The caller provides valid, live C memory for the borrowed artifact span and each output pointer. The header specifies alignment, disjoint storage, synchronization, and result ownership. Each result holds allocator-owned output and diagnostics until `splash_vm_v1_result_dispose`, even after all handles have been released. Stable status codes distinguish cancellation and VM faults. Fault results include the Go VM code text and execution counters. Run the conformance command to check lifecycle and failure controls and to grade the native C consumer against the closed VM probe and public invoice oracle.

### Closed Swift embedding

On macOS arm64, compile the `SplashVM` Swift module against the v1 C header and link the same C archive into the client. With Swift 6 and the `build_dir` from the C example, stage a Clang module map and build the reference consumer.

```sh
mkdir "$build_dir/swift"
cp cmd/splash-cabi/splash_vm.h "$build_dir/swift/splash_vm.h"
cat > "$build_dir/swift/module.modulemap" <<'EOF'
module CSplashVM [system] { header "splash_vm.h" export * }
EOF
xcrun swiftc -swift-version 6 -parse-as-library -I "$build_dir/swift" \
  -emit-module -emit-module-path "$build_dir/swift/SplashVM.swiftmodule" \
  -emit-object -module-name SplashVM bindings/swift/SplashVM.swift \
  -o "$build_dir/swift/SplashVM.o"
xcrun swiftc -swift-version 6 -parse-as-library -I "$build_dir/swift" \
  bindings/swift/testdata/consumer.swift "$build_dir/swift/SplashVM.o" \
  "$build_dir/libsplash_vm.a" -o "$build_dir/swift/consumer"
(cd "$build_dir/runtime" && env PATH= "$build_dir/swift/consumer" "$build_dir/closed.spb")
python3 -B bindings/swift/conformance.py "$build_dir/splash"
```

Import `SplashVM` in the client. Create a `ClosedApplication` from artifact `Data`, instantiate with `Limits.defaults` or explicit limits, and pass a fresh `Invocation` to each synchronous `Instance.run`. Class references own the native handles. The application can be released after instantiation. An invocation can signal cancellation from another thread. An overlapping run returns `.busy` and leaves its fresh token available.

`RunResult` returns Swift-owned `Data` and an optional `Failure`. Inspect the output even if the run fails or is canceled. The failure carries a stable `Status` and the VM code and counters when available. The conformance command checks native lifetime and error behavior and reuses the closed VM probe and invoice oracle in an empty directory with an empty `PATH`. iOS device and simulator execution require separate runtime validation.

### Closed Kotlin/JVM embedding

On macOS and Linux arm64, Kotlin/JVM can call the v1 shared library through the JDK Foreign Function and Memory API. The reference profile uses locally provisioned Eclipse Temurin 25.0.5.1+2 and Kotlin 2.4.21. Linux also needs a native C compiler for cgo and the harness's C probes. Set the paths below to those tools and run from the repository root. [Temurin 25.0.5.1+2](https://github.com/adoptium/temurin25-binaries/releases/tag/jdk-25.0.5.1%2B2) · [Kotlin 2.4.21](https://github.com/JetBrains/kotlin/releases/tag/v2.4.21)

```sh
build_dir=$(mktemp -d)
jdk=/absolute/path/to/jdk-25.0.5.1+2/Contents/Home
kotlinc=/absolute/path/to/kotlinc/bin/kotlinc
shared="$build_dir/libsplash_vm.dylib"
# On Linux arm64, use the unpacked JDK directory and an ELF shared library.
# jdk=/absolute/path/to/jdk-25.0.5.1+2
# shared="$build_dir/libsplash_vm.so"
CGO_ENABLED=0 go build -o "$build_dir/splash" ./cmd/splash
CGO_ENABLED=1 go build -tags=splash_c_abi -buildmode=c-shared \
  -o "$shared" ./cmd/splash-cabi
JAVA_HOME="$jdk" "$kotlinc" -jdk-home "$jdk" -jvm-target 25 -module-name SplashVM \
  bindings/kotlin/SplashVM.kt bindings/kotlin/NativeCalls.kt -d "$build_dir/SplashVM.jar"
JAVA_HOME="$jdk" "$kotlinc" -jdk-home "$jdk" -jvm-target 25 -include-runtime \
  -classpath "$build_dir/SplashVM.jar" bindings/kotlin/testdata/Consumer.kt -d "$build_dir/consumer.jar"
"$build_dir/splash" build testdata/closed/main.splash --target vm -o "$build_dir/closed.spb"
mkdir "$build_dir/runtime"
(cd "$build_dir/runtime" && env PATH= "$jdk/bin/java" \
  --enable-native-access=ALL-UNNAMED --illegal-native-access=deny \
  -cp "$build_dir/consumer.jar:$build_dir/SplashVM.jar" dev.gosplash.vm.reference.ConsumerKt \
  "$shared" "$build_dir/closed.spb")
python3 -B bindings/kotlin/conformance.py "$build_dir/splash" --java-home "$jdk" --kotlinc "$kotlinc"
```

Open the library with `dev.gosplash.vm.SplashVM.open(Path)` and use one `SplashVM` per client. The library stays loaded for the process lifetime. Use Kotlin's `use` for the application returned by `load`, the instance returned by `instantiate`, and each token returned by `invocation`. An instance can outlive its application. `defaultLimits()` reads the Go defaults as unsigned values. A successful `close()` can be repeated. Closing an active instance or token throws a `Failure` with `Status.BUSY`, and the handle can be closed after the run returns.

`Instance.run` accepts one token from the same `SplashVM`. An accepted run consumes its token. `Status.BUSY` leaves a fresh token available, and `Invocation.cancel()` can signal from another thread. Read `RunResult.output` even when `RunResult.failure` is set. Output and diagnostics are copied into Kotlin storage before C result disposal. Because output is a JVM byte array, configure an output limit that fits the client’s memory budget.

`load` rejects empty or oversized input with `Status.INVALID_ARGUMENT` before allocating a native span. `SplashVM.MAX_CLOSED_ARTIFACT_BYTES` includes the frame header, and the reference runner reads at most one byte beyond that limit to detect oversized files.

The conformance command checks the FFM layouts, status values, and artifact cap against the C header, checks native handle and fault behavior, and replays the closed VM probe and public invoice oracle with an empty runtime directory and `PATH`. The Linux arm64 conformance ran on Debian Bookworm with Go 1.26.3 and GCC 12.2. Android, Kotlin/Native, and physical iOS have separate toolchain and runtime requirements.

## Admission, authority and runtime evidence

VM-001 admitted one parameterless `main` and resolved builtin `println` calls on string literals. VM-002 extends admission to top-level named functions in one unannotated, import-free module, with `Int`, `Bool`, and `String` values and `Void` results. The supported forms are literals, local bindings, `if` and `else`, returns, resolved named calls, builtin `println`, integer arithmetic and ordering, integer and boolean equality, and boolean negation. A statement following a termination in the same block is outside this subset. The application entry has no parameters and can omit its result annotation or spell it `Void`. Use the implicit result spelling `fn main()` for Go differential tests because the Go backend fails to generate the required return when `main` has an explicit `Void` result. Loops, records, and module imports remain outside the subset. The internal entry point runs the existing source checks and validates admitted source forms explicitly before lowering. Reject unknown semantic facts, unresolved calls, unsupported syntax, and policy-bearing annotations or operations. A rejected VM input yields a diagnostic without silently changing targets.

VM-003 admits captured user modules, aliases, declared exports, and resolved calls across modules. It adds immutable nominal records with `Int`, `Bool`, or `String` fields, explicit construction, and field projection. Each resolved type declaration receives its own program-local record ID. Initializers run once in source order before packing fields in declaration order. The runtime keeps fields private and accepts a record argument only from the same runtime with the expected record ID. The record table describes field types by slot and defines no native memory layout or cross-runtime ABI. Record fields require explicit initializers and support neither defaults nor annotations. Nested records, mutation, record equality, host adapter imports, and public embedding remain outside VM-003. The Go backend still flattens record names, so same-named record declarations across modules have VM-only conformance coverage. The public CLI continues to use Go for builds.

The first VM-005 value slice extends record fields to nested immutable nominal records. The lowerer assigns every record ID before it lowers field schemas from checked type references, including forward declarations and qualified imports. IR and bytecode validation reject invalid field kinds and cycles of required record fields, even in unused schemas. Construction copies the immediate field values and retains the immutable handles of nested records. Projection returns the selected value, preserving its nominal kind and runtime owner. This slice covers finite record trees and shared subrecords with primitive leaves.

The immutable list slice adds `List<Int>`, `List<Bool>`, `List<String>`, and lists of admitted nominal records in locals, parameters, and results. Elements evaluate once in source order. An empty literal requires a declared list type at a binding, return, call, or record field. Indexing uses zero-based `Int` indices. Negative indices and indices at or above the length produce `SPLASH_RUNTIME_LIST_INDEX_OUT_OF_BOUNDS`. Source admission, IR, and bytecode enforce a maximum of 4,096 elements before runtime construction copies the element values. Immutable handles preserve the owning runtime and exact list kind.

The shared type checker retains existing Go backend inference for nonempty literals, and VM admission checks that every element has the same admitted kind. Optional elements, whole-list printing and binary operators, mutation, and source-level length calls remain outside the supported subset. The IR and bytecode expose a typed length operation for iteration lowering.

Records can store admitted lists as fields. The VM checks the exact element kind, including the originating declaration for nominal elements, and preserves initializer source order. Field projection yields the existing immutable list handle. A new record charges one slot for each stored handle under the aggregate budget. Both validators check every list field's element kind. A list field permits an empty value, so recursive schemas can pass through list fields. Cycles formed entirely by required record fields remain invalid.

The VM admits optionals of nominal records in bindings, function parameters and results, and record fields. A record value becomes present when used at a boundary declared with its exact optional type. Direct `none` uses the declared type at that boundary. Coalescing with `??` evaluates the fallback only when the left operand is absent. Optional fields can end recursive record schemas with an absent value. Both validators require declared payload identities, and invocation accepts present and absent aggregate optionals only from the same runtime and of the expected type. Wrapping, testing, unwrapping, and projecting an existing optional uses the stored handle or runtime's absence marker without charging aggregate slots. Record construction still charges one slot per field, including optional fields. Scalar optional record fields and optional member access remain outside the supported subset.

Lists can contain other admitted lists, and lists can be optional, including nested lists. A direct empty literal nested inside another list requires an existing checked list context, as in `let groups: List<List<Int>> = [[1], []]`. Direct empty literals can also use a checked type at a binding, argument, return, record field, or coalescing fallback. An empty list injected into an optional is present. Both validators check a canonical program-local descriptor table for the nested or optional list types. Each descriptor refers to an existing list kind, and descriptor references point only to earlier entries. Nominal record identities survive through every layer. The VM copies only the immediate values when constructing a list and shares inner immutable handles. Each list still has a limit of 4,096 elements and charges its own object and copied slots once. Lists of optional elements, nested optionals, deep equality, and deep serialization remain outside this slice.

The Go backend emits list literals as `[]any`. Typed parameters, returns, and record fields can instead require a slice such as `[]Order` or `[][]Order`, which can cause the generated Go to fail compilation. The batch-of-orders conformance fixture runs through the VM.

The VM-006 iteration slice admits `for item in values` over supported lists. It evaluates the iterable once, then visits each element by index in source order. The loop binding follows the checked lexical declaration, including when a nested loop shadows the same name. Empty lists skip the body at execution. Source verification and VM admission still check the body, and every dispatched loop instruction counts against the invocation budget.

The VM admits unannotated, nonempty nominal enum declarations. Unit variants use `Status.Empty`. Variants with one `Int`, `Bool`, `String` or supported plain nominal record payload use constructors such as `shipping.Status.Packed(package)`. The constructor evaluates its argument once and requires the exact declared type. Enum values retain their declaration identity in locals, record fields, parameters and function results. A payload enum stores one immutable immediate value or record handle. Construction costs two aggregate slots for a payload variant, while a unit variant uses the runtime's shared enum identity and costs none. The IR and bytecode validators independently check the nominal kind, variant ordinal and operand types. The runtime checks ownership and payload shape at invocation and checks the selected variant when projecting a payload.

A match such as `match state { Status.Packed(p) => p.price, Status.Empty => 0 }` names each variant exactly once and requires one result type across its arms. Each payload pattern binds one value in that arm's lexical scope. An underscore inside a payload pattern discards the payload. The subject evaluates once and only the selected arm executes. Source verification checks calls and effects in every checked arm, including unselected arms and arms with an unknown result type. An unknown result leaves coverage incomplete even when some effects are known. Legacy forms, including bare binding or wildcard patterns and payload literal patterns, retain incomplete coverage and the VM rejects them at admission. Mixed enum matches retain known calls, effects, and diagnostics from checked variant arms alongside incomplete coverage. Parenthesize a subject containing an empty record literal when its braces could be read as the match body.

Go artifact production rejects unit and payload enum constructors and fully checked unit-enum matches that would be emitted. The Go backend keeps the historical panic stub for payload-enum and legacy matches. Go omits field and parameter defaults, which VM admission rejects. Lists and optionals of enums, compound payload types beyond supported records, and standalone enum comparison and printing remain outside the VM subset.

The VM also admits `Result<T, E>` with the same supported payload types. Direct returns construct `Result.Ok(value)` or `Result.Err(value)` using the declared pair. Result parameters, returns, and immutable locals carry the exact ordered pair of checked types. An exhaustive match binds or discards each payload with the corresponding qualified pattern. Results share the enum storage and checked projection operations. The compiler interns each distinct ordered pair separately from named enums. Construction costs two aggregate slots, and passing or matching an existing result shares its immutable handle. The Go backend rejects checked Result constructors it would emit and retains the existing match stub. Result record fields and nested Result shapes remain outside the supported subset.

Within a function returning a supported `Result<U, E>`, `try value` evaluates a supported `Result<T, E>` once. An `Ok` projects its `T` and continues. An `Err` returns from the current function before evaluating later operands or statements. If the ordered Result types agree, the VM returns the existing handle with zero aggregate slots. When the success types differ, the VM constructs the target `Err` with the same checked error payload for two aggregate slots. Arithmetic faults and limit failures terminate the VM invocation. Go artifact production rejects checked `try` expressions it would render.

### Read-only inventory lookup

`use std/inventory` binds the built-in `inventory` namespace. It accepts `as` aliases for direct calls. The checked `inventory.lookup(sku)` call uses contract `inventory.lookup@1`, takes one `Int`, returns `Int?`, and contributes the modeled `DB.read` effect. The calling functions declare `needs DB.read`. VM admission permits these read declarations when complete source evidence establishes a direct or transitive read. Go artifact production rejects rendered lookup calls.

IR and bytecode carry an explicit typed import with the operation name and version. Both validate the import, index and operands. The VM accepts positive SKUs. A trusted in-process invocation can pair an exact positive SKU grant with a read-only in-memory adapter. That adapter snapshots one SKU and independently checks its own scope. The default invocation, including `splash run`, starts with no grants. `needs` and `@sandbox` are static policies. Invalid SKUs, missing or mismatched grants, and exhausted instruction budgets stop execution before the adapter is called. The adapter returns a nonnegative quantity for a hit, including zero stock, or `none` for a miss. Adapter errors and responses outside that contract terminate execution.

### Request-bound inventory reservation

`inventory.reserve(sku, quantity)` is the VM-only `inventory.reserve@1` contract. It takes two `Int` operands, produces `Int?`, and contributes `DB.write` through the same checked host-import path as lookup. VM admission requires complete source evidence for the declared inventory effects. The trusted in-process caller supplies the reservation binding and authenticated invocation context separately from the verified program.

The VM checks positive operands, exact SKU scope, and approval binding to the operation version, canonical operands, scope, principal and invocation. At dispatch admission, it checks the trusted clock and consumes the approval under the same lock. Copies of an issued approval share its consumption state. Preflight failures, including a missing adapter or exhaustion of the instruction budget at the host call, leave the approval available. Once dispatched, a business rejection or runtime result error leaves the approval consumed.

The simulated adapter owns a single SKU. Its transaction checks available stock, issues a positive receipt ID in commit order, and records the receipt and stock decrement under one lock. A receipt identifies the exact typed request. Insufficient stock returns `none` and leaves the transaction state unchanged. Receipt ID exhaustion fails before stock changes. The audit sink receives the operation and redacted decision and outcome events separately from dispatch counts and stock state.

An invalid response after dispatch is a result-contract error. Adapter errors and invalid responses provide no usable commitment evidence to the VM, so the error and audit event mark the reservation outcome as unknown. The in-memory transaction snapshot lets the trusted test harness check the actual stock change and receipt independently.

### Atomic inventory reservation

`inventory.reserve_batch(skus, quantities)` is the VM-only `inventory.reserve_batch@1` contract. It takes two `List<Int>` operands, produces `Int?`, and contributes modeled `DB.write`. Both lists must have the same length of 1 through 32. Each position supplies a positive SKU and positive quantity. The VM checks the list types, ownership, and lengths before reading elements. The exact request retains order and repeated lines.

Source analysis checks the declared operand types and directly supplied list literals. It retains legacy list inference for inputs passed through local variables. VM lowering checks each constructed list element, so a heterogeneous list inferred through a local fails backend admission before execution.

The trusted invocation grant identifies a canonical set of positive SKUs. Approval binds the identical set, the exact ordered request, the operation version, the authenticated principal and invocation, and an expiry evaluated against the trusted clock. The VM checks every line against the grant before it admits a dispatch. Each issued approval is consumed at most once, including when the adapter rejects the batch. Copies share that admission state.

The simulated adapter combines quantities for each repeated SKU using checked addition. It checks the aggregated stock requirements and receipt ID availability under one lock before changing inventory. One commit updates all requested SKUs and records one positive receipt bound to the exact ordered request. Insufficient stock, quantity overflow, or exhausted receipt IDs return `none` with distinct audit outcomes and leave all stock and the prior receipt unchanged. Unexpected adapter errors or invalid results after dispatch mark the outcome as unknown. The transaction snapshot, dispatch observations, and redacted audit events supply independent evidence.

A cross-process binding will also need cancellation, durable request identity, and disposition lookup for uncertain outcomes. The in-memory adapter exposes its last committed request and receipt through the same locked snapshot as stock.

### Source-level approval

An ordinary capture with `main` can contain a synchronous, nongeneric `approve fn` with zero or more checked scalar parameters and a checked scalar result. Each type can be `Int`, `Bool`, or `String`. The source verifier applies its existing call-context restrictions and requires coverage throughout the source closure. The synthetic Go adapter gap describes the Go backend's host boundary. The VM lowers the checked source body and admits only its supported effects, annotations and expressions. Go retains its configured approval adapter and error propagation.

Typed IR and bytecode carry the verified capture's analysis identity, a gate table linking each declaration to its checked signature and callable, and each gated callable's owner. Each validator checks that these entries agree and are unique. The identity includes captured sources, entry selection and frontend analysis rules. The trusted in-process host obtains it from the analysis that produced the `VerifiedProgram`. The representation checks establish structure and types. Portable loading and authenticated evidence binding for arbitrary artifact bytes are follow-ups.

A trusted Go caller of `VerifiedProgram.RunVMWithHost` supplies `vm.HostAccess.SourceApproval`. It authenticates the principal and invocation and issues a `vm.SourceApproval` bound to that identity, the capture's `AnalysisID`, the declaration's capture-relative path, module and function name, and every argument’s exact type, value and position. Set `SourceApprovalRequest.Arguments` to the ordered scalar values. An explicitly empty list represents a zero-argument call. Existing single-argument callers can still use `TypedArgument` or the signed integer field `Argument`. Use one request form. String matching uses the exact UTF-8 bytes. The host supplies time. At entry, the VM checks for an available frame and enough instructions to begin executing the body. It checks the request and expiry and consumes the matching approval before creating the frame. Copies and concurrent invocations share consumption for one issuance. The current host binding supplies one source approval per run and admits at most one gated entry. After consumption, a later call that reaches approval admission ends the invocation with an authorization failure. Denials before store dispatch and pre-entry budget exhaustion leave an unused handle available. Once admitted, a body failure leaves the approval consumed. Body instructions and aggregate allocations continue to use ordinary runtime budget accounting.

Ordinary `main` can reach a source gate through checked calls, including qualified calls. The CLI and internal raw numeric `Invoke` use empty authority. The role-bound inventory tool path requires its read-only artifact and rejects source approval declarations. Source approval grants body entry. Every host operation still requires its own exact runtime grant and, where applicable, its own approval. Source gate denials produce `SPLASH_VM_SOURCE_APPROVAL_DENIED`. The optional audit callback records the declaration and capture with denied, budget-exhausted, admitted, returned, or interrupted outcomes. Source audit events exclude argument values and caller identity. Host operation audit remains separate. An in-process host can also use `vm.NewDurableSourceApproval` to load a decision provisioned independently in a trusted store. The issuance binding covers the issuer and issuance ID, capture, declaration, ordered typed arguments, invocation identity and expiry. Exactly one scalar argument keeps the V1 digest. V2 binds the argument count and each ordered typed value when the count is zero or greater than one. The callback receives the store key and digest. It must verify the pre-provisioned record, check expiry using trusted time, and claim the issuance atomically before returning a positive reply. Recreated workers share that store. A positive reply with the exact binding digest admits the body. A store error or mismatched reply reports `SPLASH_VM_SOURCE_APPROVAL_INDETERMINATE` with a redacted `consumption_unknown` audit event. Each dispatch spends the local handle, including store refusal and indeterminate consumption. The caller reconciles it with the trusted store. This covers consumption of ordinary source approvals. Durable effects inside the body require their own authority and transaction semantics.

For cooperative cancellation, call `VerifiedProgram.RunVMWithSourceApprovalContext` and use `vm.NewDurableSourceApprovalWithContext` to pass the invocation context to a participating store. A pre-canceled invocation never reaches the gate. Cancellation observed before the local claim leaves the handle available and emits a redacted `canceled` event. Once dispatch begins, a callback error, including cancellation, still leaves consumption unknown. A matching positive reply confirms consumption even if cancellation has arrived. Execution then stops before the body runs and emits `admitted` followed by `interrupted`. This entry point supplies source approval only. Inventory reservations continue to use their own grants and outcome-reporting paths. Both callback forms are synchronous. A legacy callback manages its own deadlines, and the context-aware form relies on the store to cooperate.

### Role-bound inventory tool

A trusted internal Go host can bind one verified `tool fn` to one role using its capture-relative file path, module, and declaration name. The tool has the checked signature `Int -> Int?` and a complete direct or transitive `DB.read` effect for the inventory lookup. Source verification applies sandbox, containment, and tool-return classification rules before binding. An explicit module `expose` list limits tool eligibility. An unexposed tool can remain internal to the verified program.

The tool artifact carries the selected declaration and its checked signature. Each validator checks that the export targets the owned function with that signature and that its `module.function` selector is unique. Binding also requires that selector to be unique across exposed tools in the source closure. All declarations must fit the read-only VM subset. The artifact supports verified internal calls and admits only `DB.read` host operations. Only the verified compiler can create the opaque role-bound handle. Each handle permits one role and one exact selector. Governed tool artifacts have a dedicated entry path. Ordinary CLI invocations still carry empty host grants.

The trusted Go caller authenticates the role before invoking the bound handle and supplies the adapter and exact positive SKU grant for each call. Role, selector, argument, and initial SKU scope checks precede execution. A lookup inside the tool also checks the same invocation scope before dispatch. A successful `Int?` distinguishes a stock count, including zero, from a miss. Authorization, argument, adapter, and VM failures return errors.

### Public VM execution

`splash run main.splash --backend vm` analyzes the source and imports, applies the current safety checks, lowers to IR and bytecode, validates both representations, and runs `main` in-process. `splash build main.splash --target vm -o main.spb` saves the verified closed application. `splash run main.spb --backend vm` validates that file before `main` runs and bounds stdout to 128 KiB. `splash build` defaults to the Go-backed native build.

| Option | Default | Meaning |
| --- | ---: | --- |
| `--backend vm` | Required | Select the VM explicitly. Unsupported backends fail before source analysis. |
| `--max-instructions N` | 1,000,000 | Maximum dispatched VM instructions per invocation. |
| `--max-frames N` | 256 | Maximum active frames, including `main`. |
| `--max-aggregate-slots N` | 1,000,000 | Maximum logical allocation slots for record, list, payload enum, and Result construction per invocation. |
| `--max-output-bytes N` | Unset for source, 128 KiB for artifacts | Maximum stdout bytes across all call frames per invocation. Portable runs cap this value at 128 KiB. |

The output limit includes UTF-8 bytes and newlines. It rejects an oversized line before constructing it or calling the writer, and earlier completed lines remain in stdout. Source execution reports `SPLASH_VM_OUTPUT_LIMIT`. Portable CLI execution uses its existing `SPLASH_VM_OUTPUT_ERROR` limit diagnostic. A write failure from the output sink still reports an output error.

Zero grants none of the corresponding resource. Before constructing a record or list, the VM charges one slot for the object and one slot for each field or element copied into it. An empty record or list costs one slot. A constructed payload enum or Result costs two slots. Charges accumulate across all call frames until the invocation ends. Passing an existing value, reading its length, indexing it, or projecting a field incurs no allocation charge. Excess construction stops with `SPLASH_VM_AGGREGATE_SLOT_LIMIT` at the source location of the construction. Go callers can omit `vm.Limits.AggregateSlots` to use the default or supply a pointer to a specific limit, including zero. `vm.New` copies the configured value.

The allocation limit measures logical construction work. Use OS-level process isolation with memory, time, and filesystem limits for untrusted source. Program output goes to stdout. Failures exit nonzero and report on stderr. Source and safety failures retain their analysis diagnostics. Admission, IR and bytecode validation, and runtime failures report their existing error codes. A runtime failure can follow earlier successful output.

An artifact-specific `VerifiedProgram` establishes what a program may request under the compiler's rules. Concrete access comes from invocation-local host configuration matched to verified imports and operation contracts. Resource selection, destination rules, credentials and request-specific approvals belong to trusted host configuration. Avoid ambient filesystem, network, process or provider access.

| Runtime concern | Design requirement for the later policy-bearing runtime |
| --- | --- |
| Resource accounting | Meter instructions and frames deterministically. Account for language allocations separately from the host process's actual memory. Enforce deadlines at dispatch and propagate cancellation into host operations. Use OS isolation for untrusted candidates. |
| Host authority | Check operation grants and resource restrictions at invocation. Require the adapter to enforce destination and resource scope in its own external calls. |
| Approval | Bind the approval to the exact operation, normalized request, principal and invocation context. Define expiry, replay and denial behavior. The host operation validates the approval before performing the mutation. |
| External costs | Propagate explicit limits to the provider where supported. Charge from trusted usage evidence and specify how estimated, unknown and exceeded costs affect the call. |
| Observability | Capture deterministic sequence numbers and source-correlated call, branch, outcome and authority events. Keep classified values and credentials out of traces by default. Treat richer value tracing as separately authorized debugging. |

The runtime and bound adapters remain trusted. Source verification establishes modeled language and policy properties. Independent IR and bytecode validation establishes structural properties at each representation. Runtime grants and controls establish what this invocation can access and spend. TTCS candidates still require the protected grader and process isolation. [Verification completeness](semantic-compiler-interface.md#commands-and-status) · [TTCS isolation design](ttcs-harness.md#isolation-and-run-lifecycle)

Make deterministic execution under deterministic host inputs a design objective. Use a virtual clock, seeded randomness, in-memory state, scripted HTTP and AI responses, and request-bound test approval. A controlled scheduler can follow defined concurrency semantics. Capture reproducible execution events and consider replay when the host contracts define what must be recorded. Runtime evidence should link back to static contracts for repair without exposing classified payloads or secrets.

### Internal cooperative cancellation

`vm.Runtime.RunMainContext` launches the zero-argument `main` with empty host grants. It checks for cancellation before entry work and before each instruction dispatch. An observed cancellation returns the original `context.Canceled` or `context.DeadlineExceeded` error and consumes no budget for the next instruction. A nil context reports `SPLASH_VM_INVALID_INVOCATION`. Instruction, frame, and aggregate limits still apply. A running instruction can finish or report its ordinary VM fault before the next cancellation check.

Cancellation belongs to one invocation. Output already written remains visible, and a synchronous writer must return before the VM can observe cancellation again. A caller that needs bounded blocking must supply a cooperating writer. `vm.Runtime.RunMainContext` supplies no inventory binding or source approval.

`compiler.VMToolRuntime.InvokeContext` takes a cooperative inventory lookup for one scoped read. The existing role, exact selector, typed argument, and SKU grant checks apply before entry. The lookup receives the same context and the SKU checked at dispatch. The VM checks that context immediately before and after the lookup and before returning a successful tool result. An observed cancellation returns the invocation's context error and discards the read result. Ordinary provider errors and invalid responses retain their sanitized VM errors. The trusted adapter must cooperate to bound time spent in a synchronous lookup.

`vm.Runtime.RunMainWithReservationBatchContext` supplies only the trusted binding for one approved `inventory.reserve_batch@1` operation. The VM checks cancellation under the approval lock before and after the clock call. A cancellation observed before consumption leaves the approval available. The redacted `approved` event records consumption. The VM checks cancellation again after that audit callback and before dispatch. A `canceled_before_dispatch` event records a cancellation observed during these approval and dispatch checks. The invocation reports whether it consumed the approval.

The batch adapter receives the exact context and checked ordered request. After dispatch, the VM validates the adapter's reply and returns the resulting disposition separately from the invocation error. A validated commit retains its exact receipt, and a known business rejection retains its outcome, even if later execution stops. An adapter error or unusable reply reports an unknown write outcome and retains the sanitized VM fault. If the context has also been canceled, the invocation error includes its cancellation or deadline error. Cancellation provides no rollback guarantee. The VM never repeats the adapter call. The clock, audit callback, and adapter run synchronously and must return for execution to proceed.

## Cross-platform execution and contracts

Treat portable business logic and data contracts as IR requirements. Preserve fixed-width values, explicit typed record layouts and structured errors. Keep backend storage layouts separate from any published ABI or wire layout. Export identity, value ownership and lifetimes, cancellation and async behavior, and compatibility checks need explicit contracts before a target exposes them.

| Capability | Purpose and boundary |
| --- | --- |
| Local embedding and bindings | Execute the same Splash implementation through host-language interfaces. An embedded VM can come first for Swift and Kotlin. Ahead-of-time native libraries and a WebAssembly web target can follow shared conformance. |
| Remote SDK generation | Derive typed requests, responses, serialization, validation and error contracts for a remote Splash service. Clients have no local implementation or server authority by virtue of the SDK. |
| Source transpilation | Consider readable Swift, Kotlin or TypeScript for a supported portable subset. Preserve evaluation and error semantics through independent conformance before expanding the subset. |

Target deployment policies describe which effects a deployment admits. Export admission must check transitive authority against that policy once compiler evidence supports the check. Runtime host grants still define the concrete operations for a particular execution. Client-side validation can give fast feedback. The server independently validates inputs and authorizes operations. VM-001 introduces no export syntax, binding generator, SDK, source target or target policy enforcement.

## Acceptance and rollout

| Milestone | Implementation | Independent evidence |
| --- | --- | --- |
| VM-001 · Hello world | Lower a tiny source program through one typed IR block and a handful of stack instructions. | The same source prints `Hello, world` in Go and the VM. The validator rejects a wrong stack shape and the backend rejects an unsupported source form before dispatch. |
| VM-002 · Recursion | Add checked arithmetic, branches, typed call frames, and internal named invocation. | Compare recursive base and recursive cases to independent expected values and to Go within its parity domain. Test arithmetic failures, argument validation, frame isolation, and deterministic dispatch and frame exhaustion. |
| VM-003 · Invoice | Add qualified imports, records, and field projection for the existing probe. | The exact same Splash driver and source passes all nine cases through Go and VM. Both execute the truncating starter and fail on the half-cent case. The Go-language comparator stays independently graded. [Invoice fixture](https://github.com/gosplash/splash/pull/10) |
| VM-004 · Public execution | Expose opt-in `splash run main.splash --backend vm`. Keep public library embedding as a follow-up. | Run the invoice oracle from a standalone binary with an empty tool search path. Compare fresh-process execution workflows for the three invoice targets. |
| VM-007 first slice · Static sandbox admission | Admit already-verified `@sandbox` on an ordinary function without declared effects. Keep the existing entry point and output hook. | Run an imported sandboxed function without a Go toolchain. Reject source-policy violations and unsupported runtime policy forms before producing output. |

The [independent execution and governed runtime plan](independent-execution-and-governed-runtime.md) sequences value-model work, governed execution, portable artifacts and embedding after VM-004.

Keep the hello fixture small enough to isolate entry, constant, output and return. The invoice oracle covers the internal VM path and the standalone CLI. The standalone grader also has a VM lane. Differential results help find backend drift. Independent expected behavior and the specified semantics decide correctness when backends disagree.

Grow the shared conformance suite from independently expected `SPEC.md` results. Cover precedence and associativity, type compatibility, evaluation order and short-circuiting, arithmetic bounds, function and record semantics, error propagation, Unicode, and modeled authority. Select cases by target support and run the same oracles for each admitted case.

The Go reference path at `f09ebd9` passed native smoke checks for literal hello and factorial. It printed `Hello, world`, then `1` and `120` for factorial inputs 0 and 5. The run used Go 1.26.3 on darwin/arm64. These are Go-side baselines for the first two milestones.

Record native Go from Go source, Splash through Go transpilation, and the same Splash source through Splash VM as separate conditions. Compare the two Splash paths on identical inputs to examine backend effects without changing the authoring language. Measure frontend analysis, lowering, validation, external build where applicable, startup, execution, memory and total edit-to-test latency separately. Keep these measurements distinct from TTCS, which measures end-to-end production of independently accepted solutions.

After the fixture milestones, expand the executable subset with optionals, typed errors and an explicit allocation model. Then introduce host capabilities, deterministic adapters and execution tracing. Run the conventional inventory demonstration before the policy-bearing support demonstration. The latter requires effect and call coverage, native approval and denial behavior, trustworthy artifact admission, and audited host integrations. Measure analysis, IR lowering, validation, cold startup, execution, and repair loops separately before claiming a performance or AX improvement.

Treat changing the default away from Go as a release decision. Require supported-application parity, documented behavior on boundary inputs, debugger and error-reporting readiness, packaging and migration instructions. Once execution semantics and the runtime ABI stabilize, evaluate the first native target. A Splash compiler written in Splash comes later, after the language can express and maintain the toolchain and an independent bootstrap can verify it.
