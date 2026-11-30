# Closed runtime package for macOS arm64

The package includes the v1 C header and static archive, the Swift 6 wrapper source and its Clang module map, and the Kotlin/JVM binding JAR with the macOS shared library. It runs closed v1 `.spb` applications without a Go toolchain at runtime.

## Build and grade a local archive

Use a macOS arm64 checkout with Python 3.9 or later, the Go version required by [go.mod](../go.mod), Xcode with the macOS SDK, and locally provisioned arm64 Eclipse Temurin 25.0.5.1+2 and Kotlin/JVM 2.4.21. Select Xcode with `xcode-select` or `DEVELOPER_DIR`. The build uses those local toolchains.

Run these commands from the repository root.

```sh
java_home=/absolute/path/to/jdk-25.0.5.1+2/Contents/Home
kotlinc=/absolute/path/to/kotlinc/bin/kotlinc
build_dir=$(mktemp -d)
archive="$build_dir/splash-vm-darwin-arm64.zip"

python3 -B bindings/package_macos.py --java-home "$java_home" --kotlinc "$kotlinc" build "$archive"
shasum -a 256 "$archive"
CGO_ENABLED=0 GOTOOLCHAIN=local GOPROXY=off go build -o "$build_dir/splash" ./cmd/splash
python3 -B bindings/package_macos.py --java-home "$java_home" --kotlinc "$kotlinc" test "$archive" "$build_dir/splash"
```

The test command checks the archive inventory and SHA-256 of each payload, extracts it into a new temporary directory, and runs the existing lifecycle tests and independent Warehouse and invoice oracles. The C and Swift test clients link the extracted static archive. The Kotlin test client loads the extracted JAR and shared library with the JVM native-access flags. The consumers run with an empty runtime directory and `PATH`.

`manifest.json` records the target, ABI version, bytecode version and profile, Git revision and working tree status at build start, the observed toolchain versions, and the SHA-256 of every other member. `dylibMinimumMacOS` records the shared library's Mach-O deployment version, which depends on the build toolchain. The manifest and hashes establish internal consistency. Verify publisher provenance separately before linking or loading a downloaded runtime.

## Use the extracted files

| Consumer | Inputs |
| --- | --- |
| C | Include `include/splash_vm.h` and link `lib/libsplash_vm.a`. |
| Swift 6 | Compile `swift/SplashVM.swift` as the `SplashVM` module using `-I <package>/include`. Link the resulting Swift object and `lib/libsplash_vm.a` into the client. |
| Kotlin/JVM | Add `kotlin/SplashVM.jar` and the Kotlin standard library to the Java 25 classpath. Use `--enable-native-access=ALL-UNNAMED --illegal-native-access=deny` for classpath consumers. Pass the path of `lib/libsplash_vm.dylib` to `SplashVM.open`. |

See the [C, Swift, and Kotlin consumer commands](../docs/design/splash-ir-and-vm.md#closed-c-abi-v1) for examples. The archive targets macOS arm64. [iOS Simulator](swift/README.md) and [Linux arm64 Kotlin/JVM](../docs/design/splash-ir-and-vm.md#closed-kotlinjvm-embedding) have separate source conformance instructions.
