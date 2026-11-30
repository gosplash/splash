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

The verified configuration was an arm64 iPhone 17 simulator running iOS 27.2. Physical device execution and distribution require separate validation.
