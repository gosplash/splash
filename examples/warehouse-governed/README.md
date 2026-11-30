# Warehouse Governed

A warehouse reader observes live inventory before and after an operator reserves a two-line order. The reservation creates one receipt and changes both warehouses in one transaction. A later order quotes successfully against the opening snapshot, then encounters live stock shortage on its last line. The fixed oracle checks that the first receipt and both live balances survive that failure.

## Run the prebuilt oracle

From the repository root, build once with Go, then clear `PATH` for execution.

```sh
build_dir=$(mktemp -d)
CGO_ENABLED=0 go build -trimpath -o "$build_dir/warehouse-governed-oracle" ./examples/warehouse-governed
env PATH= "$build_dir/warehouse-governed-oracle" "$PWD/examples/warehouse-governed"
```

The binary loads Splash files from the argument and runs the compiler and VM in one process. It generates no Go and launches no toolchain. Exit 0 prints checked evidence. Exit 1 reports a failed check. Exit 2 reports incorrect command usage.

## Grade portable artifacts

Run the prebuilt oracle with `--artifact-fixture` to grade the same Warehouse scenario from governed bytecode. Supply a JSON object on standard input with `read`, `commit`, and `shortage` fields containing the base64 artifact bytes for those three roles. The grader can run in an empty directory with an empty `PATH`.

Use this mode inside the protected promotion environment after it has independently checked the candidate and the three artifact selections. The example revalidates each bytecode frame and uses only its own synthetic roles, approvals, and inventory. On success it writes the same transcript as source grading. On a failed check it returns exit 1 without a success transcript.

Use `--typed-order-fixture` to grade the verified `commit_order` export in governed profile 3. Supply the exact bytes in a compact JSON object with one `commit` field containing standard padded base64. A single trailing newline is allowed. The grader runs with an empty working directory and `PATH`.

The prebuilt host provisions synthetic stock and three independently issued orders. It checks two distinct orders through one artifact, an out-of-order attempt with zero store calls, and an atomic live-stock rejection. Each case checks the application result and quote, exact handoff, full balances, and retained receipts. Standard output contains the fixed transcript only after all checks pass. The store lives within the grading process. [Expected typed order transcript](testdata/typed-order-oracle.txt)

## Run a promoted Warehouse snapshot

The trusted supervisor supplies the exact SHA-256 of the raw `hosted-promotion-receipt.json` through a separate, authenticated channel. Pass that pin as 64 lowercase hexadecimal digits.

```sh
env PATH= "$build_dir/warehouse-governed-oracle" --promoted-fixture \
  --receipt-sha256 "$protected_receipt_sha256" < "$warehouse_envelope"
```

The bounded stdin envelope is one JSON object with five standard padded base64 strings. Use `hostedReceipt` and `localReceipt` for the unchanged hosted and local promotion receipt bytes. Use `read`, `commit`, and `shortage` for the three staged `.spb` files. Each receipt is limited to 64 KiB and each artifact to 256 KiB.

The host checks the raw pin, the inner receipt digest and identity, the shared candidate tuple, and each role's integration and artifact identity before decoding any bytecode. It reads exact V1 member names, rejects duplicate members and malformed Unicode, and tolerates additional promotion evidence fields. It passes the exact admitted bytes to the existing synthetic scenario, with the same host-owned roles, per-call grants and approvals. A success transcript is written only after it matches the promotion receipt's transcript digest. The host can run without source files or Go on `PATH`.

### Read promoted stock from Go

Import `gosplash.dev/splash/examples/warehouse-governed/embedding` for the example's adapter. It accepts the same complete envelope and separately supplied lowercase raw receipt SHA-256 through `embedding.LoadPromotedWarehouseReader(envelope, trustedPin, vm.DefaultLimits())`. The trusted supervisor authenticates the envelope's origin and freshness before loading and obtains the pin independently. The loader checks all three bound artifacts and instantiates only the stock tool.

After authenticating and authorizing the caller, supply the host's role, the independently granted SKU, and a cooperative lookup adapter to the reader.

```go
result, err := reader.LookupStock(ctx, requestedSKU, embedding.WarehouseStockAccess{
    Role:       authenticatedRole,
    GrantedSKU: authorizedSKU,
    Lookup:     lookupInventory,
})
```

The role must equal `embedding.WarehouseStockReaderRole`, and the requested SKU must match the grant. The adapter receives the invocation context and exact SKU when the tool dispatches. A zero quantity with `Found: true` represents observed empty stock. `Found: false` represents absence. Errors yield an empty result. Use `errors.As` with `*vm.Error` for execution faults and `errors.Is` for admission, lifecycle, and context errors.

Each lookup has fresh limits. Incidental output counts against the private byte limit and is discarded. A reader and its copies share one active invocation. Independent readers can run concurrently. Cancellation is cooperative, so a synchronous adapter must return for the lookup to finish.

The promoted oracle's internal reservation approvals bind the exact hosted receipt, write role, and admitted bytecode in addition to the invocation and ordered request. The trusted host issues each approval from the prepared write runtime. These approvals are single-use within one process. Durable issuance, replay prevention across workers, and reconciliation of uncertain writes require a separate deployment contract.

### Commit a promoted typed order from Go

Load the single-commit envelope from the protected supervisor with `embedding.LoadPromotedWarehouseCommitter(envelope, trustedPin, limits, reserve)`. The supervisor authenticates the promotion, checks freshness, and supplies the lowercase SHA-256 of the exact hosted receipt separately. The committer accepts the checked two-line order export and binds the trusted store adapter at load. `committer.Target()` returns the receipt, artifact, and role identity for the independent issuer.

```go
result, err := committer.Commit(ctx, embedding.WarehouseOrder{
    {SKU: 2307, Quantity: 3},
    {SKU: 1412, Quantity: 4},
}, authenticatedGrant, independentlyIssuedApproval)
```

The host assigns `embedding.WarehouseCommitterRole` and independently authenticates the principal, invocation, and granted SKU scope. The issuance binds the same identity and canonical scope, exact ordered lines, target, issuer, issuance ID, and expiry. The scope accepts up to 32 distinct positive SKUs, and identities accept up to 1024 UTF-8 bytes each. The store callback receives the exact canonical request and its correlation digest after the authority checks. The store verifies the independently provisioned issuance, checks expiry, and records the decision, consumption, and any stock mutation in one transaction. The [SQLite reference](../warehouse-durable-reservation/README.md) illustrates this trust model with a single local database.

Inspect the result even when the call returns an error. A known commit preserves its ordered receipt through later VM faults or cancellation. A known rejection carries its business reason. An unknown write outcome requires reconciliation through the trusted store before further action. Consumption describes this attempt independently of the write state. Use `errors.As` for a public `*vm.Error` and `errors.Is` for context and lifecycle errors. The committer and its copies share one active invocation. Each invocation gets fresh limits, and its incidental output is bounded and discarded.

## Native conformance

The Warehouse C ABI v1 header and adapter belong to this example. Source builds use `./examples/warehouse-governed/cabi` with the `splash_warehouse_c_abi` tag. That command exports the Warehouse v1 symbols. The ordinary closed command remains `./cmd/splash-cabi` with the `splash_c_abi` tag.

The [pinned packaging instructions](../README.md#warehouse-package-experiment) retain the earlier Go import and combined native build for archive reproduction.

### Governed Warehouse on macOS arm64

The opt-in [Warehouse C interface](cabi/splash_warehouse.h) runs one synchronous profile-3 commit with a trusted store callback. It accepts the [supervisor's exact protected promotion input](../warehouse-durable-reservation/README.md#stage-and-run-a-hosted-typed-promotion), an independent raw receipt digest, and separate order, grant, and issuance values. The store validates the issued request against its own state and records the decision and stock update together.

Build the example's static archive and import its header through a Clang module.

```sh
build_dir=$(mktemp -d)
CGO_ENABLED=1 go build -trimpath -tags=splash_warehouse_c_abi \
  -buildmode=c-archive -o "$build_dir/libsplash.a" ./examples/warehouse-governed/cabi
cp examples/warehouse-governed/cabi/splash_warehouse.h "$build_dir/"
printf '%s\n' 'module SplashWarehouseABI { header "splash_warehouse.h" export * }' \
  > "$build_dir/module.modulemap"
```

Import `SplashWarehouseABI` from Swift and supply a C-compatible synchronous callback. The [Swift conformance host](receivers/swift/testdata/WarehouseGoverned.swift) calls the reference SQLite adapter and passes its checked reply back to the committer. The callback's request and reply storage are borrowed for the call. The C function stores disposition and receipt in the caller-owned result even when it reports a VM fault. Reconcile an unknown outcome through the independently controlled store. The synchronous callback owns its own timeout policy.

Run the C and Swift conformance with the local Go toolchain, Python, Xcode and the Swift compiler.

```sh
python3 -B examples/warehouse-governed/cabi/warehouse_conformance.py
```

The direct C client checks admission, handoff, limits, and malformed results with a simulated store. The Swift client uses actual SQLite in separate processes to verify one durable commit under competing invocations, replay denial after restart, a rejected order, a lost reply, and a VM output fault after commit. The fixture uses profile-3 bytecode and real locally protected build evidence with simulated GitHub metadata. See the [desktop Kotlin/JVM replay](#governed-warehouse-on-kotlinjvm) for the same governed ABI. Android and iOS Simulator source replays also exercise the reference adapter. Physical and independently administered hosted replay have separate evidence.

### Governed Warehouse on iOS Simulator

Use a macOS arm64 host with Xcode, Go, Python and an already booted arm64 iOS simulator. Select its UUID with `xcrun simctl list devices booted`.

```sh
python3 -B examples/warehouse-governed/receivers/swift/ios_governed_conformance.py --device "$simulator_uuid"
```

The Swift 6 probe links the Warehouse C ABI and SQLite into the iOS app. The host stages the exact profile-3 envelope, separate receipt pin, grant, issuance and independently provisioned databases in the private app container after installation. Every launch gets a fresh run ID. The host grades the report and durable state separately, including a successful commit, replay denial after restart, a wrong pin before dispatch, insufficient stock, a lost reply after commit and receipt retention after an output fault.

This probe uses the reference SQLite schema and simulated GitHub promotion metadata. Its in-process adapter is a conformance fixture. The script removes its temporary app after grading.

### Governed Warehouse on Kotlin/JVM

The opt-in `dev.gosplash.warehouse.WarehouseVM` binding uses the [governed Warehouse C ABI v1](cabi/splash_warehouse.h) through JDK 25's Foreign Function and Memory API. Build the example's shared library and compile the two Kotlin binding files with Eclipse Temurin 25.0.5.1+2 and Kotlin/JVM 2.4.21.

```sh
build_dir=$(mktemp -d)
suffix=dylib # Use so on Linux
CGO_ENABLED=1 go build -trimpath -tags=splash_warehouse_c_abi \
  -buildmode=c-shared -o "$build_dir/libsplash_warehouse.$suffix" ./examples/warehouse-governed/cabi
JAVA_HOME="$java_home" "$kotlinc" -jdk-home "$java_home" -jvm-target 25 \
  examples/warehouse-governed/receivers/kotlin/SplashWarehouse.kt examples/warehouse-governed/receivers/kotlin/WarehouseNativeCalls.kt \
  -d "$build_dir/SplashWarehouse.jar"
```

Open the trusted library with `WarehouseVM.open(path)` on an ARM64 host. The native library stays loaded for the JVM process lifetime. The call to `commit` uses the [supervisor's protected envelope](../warehouse-durable-reservation/README.md#stage-and-run-a-hosted-typed-promotion), its separate raw-receipt SHA-256 in lowercase hex, and independently provided order, grant, and issuance. Supply a synchronous `WarehouseStore` that verifies the issued request, owns the transaction, and reports the durable outcome with the binding digest. Request and result values are detached from native storage. An exception in the callback returns a failure to the runtime. Inspect the durable outcome even on a VM fault, and reconcile unknown results in the store using the original issuer and issuance ID.

Use `--enable-native-access=ALL-UNNAMED --illegal-native-access=deny` for classpath consumers. Run the conformance on macOS or Linux arm64.

```sh
python3 -B examples/warehouse-governed/receivers/kotlin/governed_conformance.py \
  --java-home "$java_home" --kotlinc "$kotlinc"
```

The conformance checks sizes, alignments, and field offsets against the C header. It exercises version rejection, pre-dispatch denial, overlapping JVM callbacks, and real SQLite commits across separate processes. A controlled Kotlin exception discards a reply after commit and exercises reconciliation. The host also verifies a business rejection and a VM fault with a known receipt. The promotion fixture uses real local build evidence with simulated GitHub metadata. Governed simulator and emulator probes also use the reference adapter. [JDK 25 Foreign Function and Memory API](https://docs.oracle.com/en/java/javase/25/docs/api/java.base/java/lang/foreign/package-summary.html)

### Governed Warehouse on Android arm64

Run the instrumentation probe with the same NDK, SDK and JDK as the [closed APK probe](../../bindings/README.md#run-the-android-arm64-apk-probe). Supply one or more already booted ARM64 emulator serials.

```sh
python3 -B examples/warehouse-governed/receivers/android/governed_conformance.py \
  --adb "$ADB" --ndk-bin "$NDK_BIN" --android-jar "$ANDROID_JAR" \
  --build-tools "$BUILD_TOOLS" --java-home "$java_home" \
  --serial "$api24_serial" --serial "$api36_serial"
```

The signed debug APK calls the Warehouse C ABI through JNI and uses Android's SQLite API inside the app. The host stages a separately pinned profile-3 envelope, invocation inputs and seeded ledgers in private app storage after installation. Each launch returns a nonce-bound disposition. The host checks the returned disposition and the retrieved SQLite state for wrong-pin denial, commit, restart replay denial, insufficient stock, lost-reply reconciliation and receipt retention after a VM fault. Both targets in one run use the same captured fixture and signed APK.

The fixture uses simulated GitHub promotion metadata. The harness removes its temporary package after grading.

## Source and trust boundaries

- [read.splash](read.splash) captures a read-only closure with the exact `governed_read.stock(Int) -> Int?` tool. The trusted host supplies the authenticated reader role and a fresh grant for the requested SKU. The read adapter takes a separate, exact-SKU snapshot from live transaction state for each call.
- [commit.splash](commit.splash) and [shortage.splash](shortage.splash) capture write-only closures. Both use the same checked [planning](planning.splash) and [commitment](fulfillment.splash) code. Each entry carries a fixed order because the current VM entry takes zero arguments. Typed host-supplied order input is a separate integration step. Both profiles share the pure [catalog](catalog.splash).
- The Go harness verifies each closure through `VerifiedProgram`. It binds the read tool by exact declaration and builds each write VM from the verified IR. The write VMs import only `inventory.reserve_batch@1` with `DB.write`. The first write runtime is reused to test per-invocation grant isolation. Each invocation has a 4,096-instruction limit, a 12-frame limit, and the VM's default aggregate budget.
- The oracle is a fixed in-process simulation with synthetic principals, roles, a fixed clock, independently specified approvals, and a fresh in-memory stock adapter. The source directory determines only the Splash under test. The prebuilt host owns every expected result, identity, scope, and approval issuance.

## Fixture and evidence

The west resource is SKU 2307 with 9 units. The east resource is SKU 1412 with 10 units. An unrelated resource, SKU 8080, starts and ends with 11 units. Splash checks SKU identity, quantity, unit price, and quoted availability before allocating each line. It rejects duplicate SKUs and uses checked `Result` propagation. It derives both ordered reservation lists from the accepted plan. The quote uses bounded integer cents, 1,200 cents freight for the two warehouses, a 10% discount at ten units, and a 7.25% tax on discounted goods. Discount and tax round half up.

| Order | Ordered request | Subtotal | Discount | Freight | Tax | Total |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| First | 2307 × 3, then 1412 × 4 | 4190 | 0 | 1200 | 304 | 5694 |
| Second | 2307 × 2, then 1412 × 8 | 7460 | 746 | 1200 | 487 | 8401 |

The first order leaves 6 units at each warehouse and returns receipt 1 with the same ordered lines. When the second order reaches the adapter, west can supply 2 and east can supply only 6 of the requested 8. The batch makes one host dispatch and returns the typed `NoCommit` business outcome. Its audit identifies `insufficient_stock`, and both balances and receipt 1 are unchanged.

For each write invocation, the harness checks exact VM output, error code, dispatch count, live stock, retained receipt, and redacted batch audit. It matches the authorized dispatches against literal ordered quantities and checks that `approved` precedes the dispatch and each known outcome follows it. Missing approval, missing per-call write grant, replay after commit, out-of-scope second line, and replay after shortage each dispatch zero times. A wrong role and a missing read grant also dispatch zero times. Fresh scoped reads observe `9, 10` initially and `6, 6` after commit and at the end. The oracle prints the actual dispatched requests and the exact VM output for the two authorized orders.

Run the independent error controls and determinism check with `go test ./examples/warehouse-governed`. The controls change a quoted price, restrict the write sandbox, and reverse the host request while keeping the printed quote intact.

## Source-to-result timing

Measure the prebuilt application oracle in fresh processes with an empty `PATH` and a priming run. Each timed sample includes process launch, reading and verifying the three source captures, lowering, bytecode validation, all VM calls, the in-memory adapter and oracle checks, and receipt of the evidence output. Building the oracle and comparing the process outputs are outside the timer. OS caches remain warm after priming.

```sh
python3 -B - "$build_dir/warehouse-governed-oracle" "$PWD/examples/warehouse-governed" <<'PY'
import json
import math
import statistics
import subprocess
import sys
import time

def run():
    return subprocess.run(sys.argv[1:], env={"PATH": ""}, capture_output=True, check=True)

expected = run()
assert expected.stdout and not expected.stderr
samples = []
for _ in range(24):
    start = time.perf_counter_ns()
    result = run()
    samples.append(time.perf_counter_ns() - start)
    assert (result.stdout, result.stderr) == (expected.stdout, b"")
print(json.dumps({
    "samples_ns": samples,
    "median_ns": statistics.median(samples),
    "p95_ns": sorted(samples)[math.ceil(0.95 * len(samples)) - 1],
}))
PY
```
