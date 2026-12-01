# Swift closed VM conformance

The [native macOS conformance](../../docs/design/splash-ir-and-vm.md#closed-swift-embedding) uses the `SplashVM` module and the hand-written C v1 header. The opt-in iOS command builds those same sources into a temporary simulator app. It needs macOS arm64, the local Go toolchain, Python 3.9 or later, and Xcode with an installed iOS simulator SDK and an already booted iOS simulator.

From the checkout root, select the simulator by its UUID.

```sh
xcrun simctl list devices booted
build_dir=$(mktemp -d)
CGO_ENABLED=0 GOTOOLCHAIN=local GOPROXY=off go build -o "$build_dir/splash" ./cmd/splash
python3 -B bindings/swift/ios_simulator_conformance.py "$build_dir/splash" --device "$SIMULATOR_UDID"
```

The command installs and launches one uniquely named test app on the selected simulator, reads its typed results, and uninstalls that app on success or failure. It grades the closed VM probe and public invoice fixtures, including exact limits, partial output, pre-cancellation, governed profile rejection, and the rounding control.

The verified configuration was an arm64 iPhone 17 simulator running iOS 27.2.

## Physical iOS test preparation

The device command builds the same probe for the iPhoneOS SDK with the closed v1 C archive. The app bundles the closed VM, invoice, limits, cancellation, and governed profile cases. Build it on macOS arm64 with the iPhoneOS SDK installed. Use a bundle identifier dedicated to this test and covered by your development provisioning profile.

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

A historical development-signed probe at [`1f7f795`](https://github.com/gosplash/splash/tree/1f7f795e133a5e58d5cda84147da0f5b0304ea43/bindings/swift) built with the iPhoneOS 27.2 SDK passed on a physical iPhone 17 running iOS 27.2.1. All 11 Warehouse orders passed, along with the exact limit, pre-cancellation and governed-profile rejection cases. Both nine-case invoice fixtures passed, and the known rounding defect was rejected. The probe ran without foreground activation, and the dedicated app was removed after grading.

See the [pinned Warehouse receiver and package experiments](../../examples/README.md#warehouse-native-receiver-experiment) to reproduce the governed Swift and XCFramework evidence.
