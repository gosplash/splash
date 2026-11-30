# Swift closed VM conformance

The [native macOS conformance](../../docs/design/splash-ir-and-vm.md#closed-swift-embedding) uses the `SplashVM` module and the hand-written C v1 header. The opt-in iOS command builds those same sources into a temporary simulator app. It needs macOS arm64, the local Go toolchain, Python 3.9 or later, and Xcode with an installed iOS simulator SDK and an already booted iOS simulator.

From the checkout root, select the simulator by its UUID.

```sh
xcrun simctl list devices booted
build_dir=$(mktemp -d)
CGO_ENABLED=0 GOTOOLCHAIN=local GOPROXY=off go build -o "$build_dir/splash" ./cmd/splash
python3 -B bindings/swift/ios_simulator_conformance.py "$build_dir/splash" --device "$SIMULATOR_UDID"
```

The command installs and launches one uniquely named test app on the selected simulator, reads its typed results, and uninstalls that app on success or failure. It grades the existing public Warehouse and invoice fixtures, including exact limits, partial output, pre-cancellation, governed profile rejection, and the rounding control.

The verified configuration was an arm64 iPhone 17 simulator running iOS 27.2.

## Physical iOS test preparation

The device command builds the same probe for the iPhoneOS SDK with the closed v1 C archive. The app bundles the Warehouse, invoice, limits, cancellation, and governed profile cases. Build it on macOS arm64 with the iPhoneOS SDK installed. Use a bundle identifier dedicated to this test and covered by your development provisioning profile.

```sh
python3 -B bindings/swift/ios_device_conformance.py "$build_dir/splash" prepare \
  --bundle-id "$PROBE_BUNDLE_ID" --output "$build_dir/device"
```

Development-sign `device/VMProbe.app` with a profile covering the bundle identifier and the chosen test device. The device must be paired and have Developer Mode enabled. [Apple device setup](https://developer.apple.com/documentation/Xcode/running-your-app-on-simulated-or-physical-devices) · [Apple provisioning profile reference](https://developer.apple.com/documentation/technotes/tn3125-inside-code-signing-provisioning-profiles)

Remove any previous installation of this dedicated test app before installing the signed probe. Launch with a fresh run ID, then retrieve `Documents/result.json` from its app container. [Apple fresh-install guidance](https://developer.apple.com/documentation/xcode/testing-a-release-build) · [Xcode command-line tools](https://developer.apple.com/documentation/xcode/xcode-command-line-tool-reference)

```sh
xcrun devicectl device install app --device "$DEVICE_UDID" "$build_dir/device/VMProbe.app"
run_id=$(uuidgen | tr '[:upper:]' '[:lower:]')
xcrun devicectl device process launch --device "$DEVICE_UDID" --no-activate \
  --environment-variables "$(printf '{"SPLASH_PROBE_RUN_ID":"%s"}' "$run_id")" "$PROBE_BUNDLE_ID"
```

Retry the copy if the app is still running its cases. The app writes `Documents/failure.txt` instead of a result if the probe itself fails.

```sh
xcrun devicectl device copy from --device "$DEVICE_UDID" \
  --domain-type appDataContainer --domain-identifier "$PROBE_BUNDLE_ID" \
  --source Documents/result.json --destination "$build_dir/device-$run_id.json" &&
python3 -B bindings/swift/ios_device_conformance.py "$build_dir/splash" \
  grade "$build_dir/device-$run_id.json" --run-id "$run_id"
```

After grading, remove the test app.

```sh
xcrun devicectl device uninstall app --device "$DEVICE_UDID" "$PROBE_BUNDLE_ID"
```

The grader reconstructs the expected outputs on the host and checks the reported iPhoneOS build marker and current run ID in each result. Retain the selected test device, OS version, signed app identity, compiler revision, and copied result alongside the grade for a device conformance record.

A development-signed probe built with the iPhoneOS 27.2 SDK passed on a physical iPhone 17 running iOS 27.2.1. All 11 Warehouse orders passed, along with the exact limit, pre-cancellation and governed-profile rejection cases. Both nine-case invoice fixtures passed, and the known rounding defect was rejected. The probe ran without foreground activation, and the dedicated app was removed after grading.

## Governed Warehouse on macOS arm64

The opt-in [Warehouse C interface](../../examples/warehouse-governed/cabi/splash_warehouse.h) runs one synchronous profile-3 commit with a trusted store callback. It accepts the [supervisor's exact protected promotion input](../../examples/warehouse-durable-reservation/README.md#stage-and-run-a-hosted-typed-promotion), an independent raw receipt digest, and separate order, grant, and issuance values. The store validates the issued request against its own state and records the decision and stock update together.

Build the example's static archive and import its header through a Clang module.

```sh
build_dir=$(mktemp -d)
CGO_ENABLED=1 go build -trimpath -tags=splash_warehouse_c_abi \
  -buildmode=c-archive -o "$build_dir/libsplash.a" ./examples/warehouse-governed/cabi
cp examples/warehouse-governed/cabi/splash_warehouse.h "$build_dir/"
printf '%s\n' 'module SplashWarehouseABI { header "splash_warehouse.h" export * }' \
  > "$build_dir/module.modulemap"
```

Import `SplashWarehouseABI` from Swift and supply a C-compatible synchronous callback. The [Swift conformance host](testdata/WarehouseGoverned.swift) calls the reference SQLite adapter and passes its checked reply back to the committer. The callback's request and reply storage are borrowed for the call. The C function stores disposition and receipt in the caller-owned result even when it reports a VM fault. Reconcile an unknown outcome through the independently controlled store. The synchronous callback owns its own timeout policy.

Run the C and Swift conformance with the local Go toolchain, Python, Xcode and the Swift compiler.

```sh
python3 -B examples/warehouse-governed/cabi/warehouse_conformance.py
```

The direct C client checks admission, handoff, limits, and malformed results with a simulated store. The Swift client uses actual SQLite in separate processes to verify one durable commit under competing invocations, replay denial after restart, a rejected order, a lost reply, and a VM output fault after commit. The fixture uses profile-3 bytecode and real locally protected build evidence with simulated GitHub metadata. See the [desktop Kotlin/JVM replay](../README.md#governed-warehouse-on-kotlinjvm) for the same governed ABI. Android and iOS Simulator source replays also exercise the reference adapter. Physical and independently administered hosted replay have separate evidence.

## Governed Warehouse on iOS Simulator

Use a macOS arm64 host with Xcode, Go, Python and an already booted arm64 iOS simulator. Select its UUID with `xcrun simctl list devices booted`.

```sh
python3 -B bindings/swift/ios_governed_conformance.py --device "$simulator_uuid"
```

The Swift 6 probe links the Warehouse C ABI and SQLite into the iOS app. The host stages the exact profile-3 envelope, separate receipt pin, grant, issuance and independently provisioned databases in the private app container after installation. Every launch gets a fresh run ID. The host grades the report and durable state separately, including a successful commit, replay denial after restart, a wrong pin before dispatch, insufficient stock, a lost reply after commit and receipt retention after an output fault.

This probe uses the reference SQLite schema and simulated GitHub promotion metadata. Its in-process adapter is a conformance fixture. The script removes its temporary app after grading.

For reproduction of the Warehouse XCFramework experiment, use the [pinned packaging instructions](../../examples/README.md#warehouse-package-experiment).
