# Closed runtime packages

The macOS and Linux packages include the v1 C header, a native shared library, and the Kotlin/JVM binding JAR. The macOS arm64 package also includes a static archive, the Swift 6 wrapper source, and its Clang module map. The packages run closed v1 `.spb` applications without a Go toolchain at runtime.

## Build and grade a local macOS arm64 archive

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

## Build and grade a local Linux arm64 archive

Use a glibc-based Linux arm64 checkout with Python 3.9 or later, Go as required by [go.mod](../go.mod), a C compiler, GNU `readelf`, and locally provisioned Linux arm64 Eclipse Temurin 25.0.5.1+2 and Kotlin/JVM 2.4.21. The reference build and grade use Debian Bookworm with glibc 2.36. Set `java_home` to the unpacked JDK directory and `kotlinc` to an absolute path to the compiler.

```sh
java_home=/absolute/path/to/jdk-25.0.5.1+2
kotlinc=/absolute/path/to/kotlinc/bin/kotlinc
build_dir=$(mktemp -d)
archive="$build_dir/splash-vm-linux-arm64.zip"

python3 -B bindings/package_runtime.py --java-home "$java_home" --kotlinc "$kotlinc" build "$archive"
shasum -a 256 "$archive"
CGO_ENABLED=0 GOTOOLCHAIN=local GOPROXY=off go build -o "$build_dir/splash" ./cmd/splash
python3 -B bindings/package_runtime.py --java-home "$java_home" --kotlinc "$kotlinc" test "$archive" "$build_dir/splash"
```

The archive contains `include/splash_vm.h`, `lib/libsplash_vm.so`, `kotlin/SplashVM.jar`, the license, and the manifest. The fresh-extraction grader links the native C consumer against the packaged shared library and loads it from Kotlin/JVM. Both receivers run the same lifecycle, Warehouse, and invoice oracles with an empty runtime directory and `PATH`.

The manifest field `soRequiredGLIBC` records the highest numeric GLIBC symbol version the ELF library requires. The reference ZIP reports `2.34` and ran on glibc `2.36`. The operating system, loader, and JDK can impose additional requirements. Use the Debian Bookworm baseline for the validated profile.

## Build and verify an attested Actions archive

The [Closed runtime provenance workflow](../.github/workflows/closed-runtime-provenance.yml) runs on manual dispatch from the default branch. Supply the independently approved full commit as `expected_sha`. The workflow checks it against the dispatch commit, builds from a clean checkout, and grades each ZIP against its target's receivers before uploading it. Each target has a separate job that checks the downloaded ZIP against its graded digest and attests those bytes. Graded Actions artifacts are retained for 30 days.

Approve the exact source and workflow commit independently of the run and archive. The default branch is currently unprotected. A run's supplied SHA, current branch tip, or archive manifest alone does not establish approval. Use your approved SHA as both the source and signing workflow digest.

The macOS build uses GitHub's Apple Silicon `xcode-27` runner. Check `dylibMinimumMacOS` before deploying the shared library to another macOS release. The Linux build uses a digest-pinned Debian Bookworm container on GitHub's `ubuntu-24.04-arm` runner. [GitHub-hosted runners](https://docs.github.com/en/actions/how-tos/write-workflows/choose-where-workflows-run/choose-the-runner-for-a-job)

Select the successful run and the attempt that ran the build job. An attestation-only retry can reuse an earlier build artifact. Download and verify the ZIP with an authenticated GitHub CLI v2.102.0 or later so the workflow identity is matched exactly. The download unwraps the Actions artifact and leaves the runtime ZIP intact. The verification command authenticates that ZIP before its contents are extracted.

```sh
approved_sha=FULL_APPROVED_COMMIT_SHA
run_id=SUCCESSFUL_RUN_ID
attempt=RUN_ATTEMPT_NUMBER
target=darwin-arm64 # Or linux-arm64
download_dir=$(mktemp -d)
archive="$download_dir/splash-vm-$target.zip"

gh run download "$run_id" --repo gosplash/splash \
  --name "splash-closed-runtime-$target-$attempt" --dir "$download_dir" &&
gh attestation verify "$archive" \
  --repo gosplash/splash \
  --signer-workflow gosplash/splash/.github/workflows/closed-runtime-provenance.yml@refs/heads/master \
  --signer-digest "$approved_sha" \
  --source-ref refs/heads/master \
  --source-digest "$approved_sha" \
  --predicate-type https://slsa.dev/provenance/v1 \
  --deny-self-hosted-runners &&
unzip -q "$archive" -d "$download_dir/runtime"
```

A missing attestation or a mismatch in the archive bytes or any identity pin must stop extraction, linking, and loading. The attestation establishes which workflow produced the exact ZIP. The package integrity and receiver conformance checks establish the separate format and compatibility evidence. [Artifact attestations](https://docs.github.com/en/actions/concepts/security/artifact-attestations) · [GitHub CLI verification](https://cli.github.com/manual/gh_attestation_verify) · [Exact workflow matching fix](https://github.com/cli/cli/security/advisories/GHSA-wjmr-j3rp-mh2g)

## Use the extracted files

| Consumer | Inputs |
| --- | --- |
| C | Include `include/splash_vm.h` and link `lib/libsplash_vm.a` on macOS or `lib/libsplash_vm.so` on Linux. The Linux loader must be able to locate the packaged shared library. |
| Swift 6 on macOS | Compile `swift/SplashVM.swift` as the `SplashVM` module using `-I <package>/include`. Link the resulting Swift object and `lib/libsplash_vm.a` into the client. |
| Kotlin/JVM | Add `kotlin/SplashVM.jar` and the Kotlin standard library to the Java 25 classpath. Use `--enable-native-access=ALL-UNNAMED --illegal-native-access=deny` for classpath consumers. Pass the path of `lib/libsplash_vm.dylib` on macOS or `lib/libsplash_vm.so` on Linux to `SplashVM.open`. |

See the [C, Swift, and Kotlin consumer commands](../docs/design/splash-ir-and-vm.md#closed-c-abi-v1) for examples. The [iOS Simulator](swift/README.md) has separate source conformance instructions.

## Governed Warehouse on Kotlin/JVM

The opt-in `dev.gosplash.warehouse.WarehouseVM` binding uses the [governed Warehouse C ABI v1](../cmd/splash-cabi/splash_warehouse.h) through JDK 25's Foreign Function and Memory API. Build the shared library with both Go tags and compile the two Kotlin binding files with Eclipse Temurin 25.0.5.1+2 and Kotlin/JVM 2.4.21.

```sh
build_dir=$(mktemp -d)
suffix=dylib # Use so on Linux
CGO_ENABLED=1 go build -trimpath -tags=splash_c_abi,splash_warehouse_c_abi \
  -buildmode=c-shared -o "$build_dir/libsplash_warehouse.$suffix" ./cmd/splash-cabi
JAVA_HOME="$java_home" "$kotlinc" -jdk-home "$java_home" -jvm-target 25 \
  bindings/kotlin/SplashWarehouse.kt bindings/kotlin/WarehouseNativeCalls.kt \
  -d "$build_dir/SplashWarehouse.jar"
```

Open the trusted library with `WarehouseVM.open(path)` on an ARM64 host. The native library stays loaded for the JVM process lifetime. The call to `commit` uses the [supervisor's protected envelope](../examples/warehouse-durable-reservation/README.md#stage-and-run-a-hosted-typed-promotion), its separate raw-receipt SHA-256 in lowercase hex, and independently provided order, grant, and issuance. Supply a synchronous `WarehouseStore` that verifies the issued request, owns the transaction, and reports the durable outcome with the binding digest. Request and result values are detached from native storage. An exception in the callback returns a failure to the runtime. Inspect the durable outcome even on a VM fault, and reconcile unknown results in the store using the original issuer and issuance ID.

Use `--enable-native-access=ALL-UNNAMED --illegal-native-access=deny` for classpath consumers. Run the conformance on macOS or Linux arm64.

```sh
python3 -B bindings/kotlin/governed_conformance.py \
  --java-home "$java_home" --kotlinc "$kotlinc"
```

The conformance checks sizes, alignments, and field offsets against the C header. It exercises version rejection, pre-dispatch denial, overlapping JVM callbacks, and real SQLite commits across separate processes. A controlled Kotlin exception discards a reply after commit and exercises reconciliation. The host also verifies a business rejection and a VM fault with a known receipt. The promotion fixture uses real local build evidence with simulated GitHub metadata. Governed mobile validation remains open. [JDK 25 Foreign Function and Memory API](https://docs.oracle.com/en/java/javase/25/docs/api/java.base/java/lang/foreign/package-summary.html)

## Governed Warehouse desktop packages

The macOS and Linux arm64 ZIPs ship the Warehouse C ABI v1 header and a thin `kotlin/SplashWarehouse.jar`. macOS includes `lib/libsplash_warehouse.dylib`, `lib/libsplash_warehouse.a`, and the `SplashWarehouseABI` Clang module map for Swift. Linux includes `lib/libsplash_warehouse.so`. Each manifest records the profile-3 artifact format, compatibility floor, clean source revision, toolchains, and member digests.

To prepare a local archive, use a clean checkout and the pinned toolchains above. The package tests compile fresh receiver clients against the extracted files. They use fixture approval inputs and compare the committed or reconciled outcome against SQLite.

```sh
approved_sha=$(git rev-parse HEAD)
package_dir=$(mktemp -d)
target=darwin-arm64 # Or linux-arm64
archive="$package_dir/splash-warehouse-$target.zip"

python3 -B bindings/package_warehouse.py --java-home "$java_home" --kotlinc "$kotlinc" build "$archive"
python3 -B bindings/package_warehouse.py --java-home "$java_home" --kotlinc "$kotlinc" \
  test "$archive" --expected-sha "$approved_sha"
```

The [governed runtime provenance workflow](../.github/workflows/governed-runtime-provenance.yml) builds and grades both archives on manual dispatch from the default branch. It checks `expected_sha` against the dispatch commit. A separate job verifies the graded digest and attests the same ZIP. Independently approve the full source and workflow commit and authenticate the ZIP before passing it to a receiver or extracting it. GitHub CLI v2.102.0 or later can match the signing workflow exactly. [GitHub CLI verification](https://cli.github.com/manual/gh_attestation_verify)

```sh
approved_sha=FULL_APPROVED_COMMIT_SHA
run_id=SUCCESSFUL_RUN_ID
attempt=BUILD_JOB_ATTEMPT_NUMBER
target=darwin-arm64 # Or linux-arm64
download_dir=$(mktemp -d)
archive="$download_dir/splash-warehouse-$target.zip"

gh run download "$run_id" --repo gosplash/splash \
  --name "splash-governed-runtime-$target-$attempt" --dir "$download_dir" &&
gh attestation verify "$archive" \
  --repo gosplash/splash \
  --signer-workflow gosplash/splash/.github/workflows/governed-runtime-provenance.yml@refs/heads/master \
  --signer-digest "$approved_sha" \
  --source-ref refs/heads/master \
  --source-digest "$approved_sha" \
  --predicate-type https://slsa.dev/provenance/v1 \
  --deny-self-hosted-runners &&
python3 -B bindings/package_warehouse.py --java-home "$java_home" --kotlinc "$kotlinc" \
  test "$archive" --expected-sha "$approved_sha"
```

After authentication, extract the ZIP into a fresh directory. C consumers compile with `-I <package>/include` and link the packaged archive on macOS or the shared library on Linux. The Linux loader needs the packaged shared library on its search path. Swift 6 imports `SplashWarehouseABI` from the same include directory and links the static archive. Kotlin/JVM uses the packaged JAR and the Kotlin standard library on the Java 25 classpath, then opens the packaged shared library by its absolute path.

The workflow attestation authenticates the runtime distribution. Production invocation still uses a separately authenticated promotion envelope and receipt digest, the host's grant and exact issuance, and a trusted store adapter. The receiver grade uses simulated GitHub promotion metadata.

## Run the Android arm64 native probe

Use an Android arm64 emulator with API 24 or later and ADB `shell_v2` support, the Android NDK LLVM host binaries, a local Go toolchain matching `go.mod`, and a prebuilt host Splash CLI. Boot the emulator and use `adb devices` to select its explicit serial. Set `NDK_BIN` to the NDK's `toolchains/llvm/prebuilt/<host>/bin` directory and `ADB` to the platform-tools `adb` executable.

```sh
python3 -B bindings/android/conformance.py /absolute/path/to/splash \
  --ndk-bin "$NDK_BIN" --adb "$ADB" --serial emulator-5554
```

The probe builds the closed C ABI shared library and two native executables for Android arm64 with API 24 as the build floor. It checks the ELF interpreter and dependency, then exercises ownership, active cancellation, exact resource limits, Warehouse and invoice behavior, and rejection of the governed profile. The host grades bytecode output with the public oracles. ADB stages the executables and bytecode in a fresh directory on the selected emulator and removes it after replay. Runtime commands execute with an empty `PATH`. This probe covers native shell execution.

On Android 7.x, the probe consumes the single known Bionic advisory about the PIE flag for the exact probe executable and passes the remaining diagnostics to the grader unchanged. [Android NDK tools](https://developer.android.com/ndk/guides/other_build_systems) · [ADB shell protocol](https://android.googlesource.com/platform/packages/modules/adb/+/c362e05a76d7238f684234fe4ad6768c0c461b8d/SERVICES.TXT) · [Android 7.0 linker](https://android.googlesource.com/platform/bionic/+/android-7.0.0_r1/linker/linker.cpp#3772)

## Run the Android arm64 APK probe

Use the same emulator, C toolchain and host compiler as the native probe. Supply Android SDK Platform 35's `android.jar`, Build Tools 35.0.0 and a local JDK with `javac`, `keytool` and native access support. The tested JDK is Temurin 25. Pass `--aar /absolute/path/to/splash-android-arm64.aar` to grade an existing library archive. The command builds one locally when the flag is omitted.

```sh
python3 -B bindings/android/apk_conformance.py /absolute/path/to/splash \
  --ndk-bin "$NDK_BIN" --adb "$ADB" --serial emulator-5554 \
  --android-jar "$ANDROID_SDK_ROOT/platforms/android-35/android.jar" \
  --build-tools "$ANDROID_SDK_ROOT/build-tools/35.0.0" --java-home "$JAVA_HOME"
```

The debug APK compiles against the AAR classes and packages the archive's exact ARM64 libraries. The command verifies the APK signature and 16 KiB ZIP alignment before installing it as Android user 0 under a randomly generated package name. It reads back the exact bytecode staged in the app's private directory, grades nonce-bound results with the Warehouse, invoice and lifecycle oracles, and removes the temporary app after replay. Physical Android testing remains a separate gate. [Android instrumentation CLI](https://developer.android.com/studio/test/command-line) · [Zipalign](https://developer.android.com/tools/zipalign)

## Governed Warehouse on Android arm64

Run the instrumentation probe with the same NDK, SDK and JDK as the closed APK probe. Supply one or more already booted ARM64 emulator serials.

```sh
python3 -B bindings/android/governed_conformance.py \
  --adb "$ADB" --ndk-bin "$NDK_BIN" --android-jar "$ANDROID_JAR" \
  --build-tools "$BUILD_TOOLS" --java-home "$java_home" \
  --serial "$api24_serial" --serial "$api36_serial"
```

The signed debug APK calls the Warehouse C ABI through JNI and uses Android's SQLite API inside the app. The host stages a separately pinned profile-3 envelope, invocation inputs and seeded ledgers in private app storage after installation. Each launch returns a nonce-bound disposition. The host checks the returned disposition and the retrieved SQLite state for wrong-pin denial, commit, restart replay denial, insufficient stock, lost-reply reconciliation and receipt retention after a VM fault. Both targets in one run use the same captured fixture and signed APK.

The fixture uses simulated GitHub promotion metadata. The harness removes its temporary package after grading. Governed Android package distribution and physical-device evidence have separate gates.

## Build and consume the closed Android library

Build the AAR with the local Go toolchain, Android NDK r28 or newer LLVM host binaries, and a JDK with `javac`. The producer verifies the ARM64 target, Android API 24 identification note, and 16 KiB load-segment alignment. NDK r30 and Temurin 25 are the verified configuration. [Android NDK alignment guidance](https://developer.android.com/guide/practices/page-sizes#compile-your-app-with-16kb-alignment)

```sh
python3 -B bindings/android/package_aar.py \
  --ndk-bin "$NDK_BIN" --java-home "$JAVA_HOME" \
  --output /absolute/path/to/splash-android-arm64.aar
```

Add the archive to an Android application that targets `arm64-v8a` and has a minimum SDK of 24. For Gradle, copy the file to the app module's `libs` directory.

```kotlin
dependencies {
    implementation(files("libs/splash-android-arm64.aar"))
}
```

The Java API runs one closed artifact synchronously. Each call owns its native handles and returns independent copies of output and diagnostic bytes. Artifact input must be nonempty and at most 256 KiB. An admitted invocation returns exit code 0 on success and 1 on VM fault or cancellation. A nonempty artifact rejected by the VM also returns 1. The AAR includes consumer rules for the native entry point and result constructor.

```java
import dev.gosplash.android.ClosedVm;

ClosedVm.Result result = ClosedVm.run(artifactBytes);
if (result.exitCode() == 0) {
    byte[] output = result.output();
}
```

Use `ClosedVm.Limits.defaults()` with the `run(byte[], Limits, boolean)` overload to set resource limits or pre-cancel the invocation. Output and diagnostic bytes use the VM's representation. Establish publisher provenance for an AAR and provenance for each bytecode artifact before using them as trusted application inputs. [Android library packaging](https://developer.android.com/studio/projects/android-library)

## Download and authenticate the Android AAR

The same manually dispatched [Closed runtime provenance workflow](../.github/workflows/closed-runtime-provenance.yml) also builds an ARM64 AAR on GitHub-hosted Ubuntu x64 with Go 1.26.3, checksum-pinned NDK r30, and Temurin 25.0.5.1+2. The build checks the package inventory, JNI dependency, API 24 notes, and ELF load alignment. A separate job downloads the build's artifact by ID and checks its raw digest before signing it. [Android NDK releases](https://developer.android.com/ndk/downloads) · [Temurin archive checksum](https://github.com/adoptium/temurin25-binaries/releases/download/jdk-25.0.5.1%2B2/OpenJDK25U-jdk_x64_linux_hotspot_25.0.5.1_2.tar.gz.sha256.txt)

Select a successful run and the attempt that built the archive. Use the independently approved source and workflow SHA with GitHub CLI v2.102.0 or later, as for the desktop ZIPs.

```sh
approved_sha=FULL_APPROVED_COMMIT_SHA
run_id=SUCCESSFUL_RUN_ID
attempt=BUILD_ATTEMPT_NUMBER
download_dir=$(mktemp -d)
aar="$download_dir/splash-android-arm64.aar"

gh run download "$run_id" --repo gosplash/splash \
  --name "splash-closed-runtime-android-arm64-$attempt" --dir "$download_dir" &&
gh attestation verify "$aar" \
  --repo gosplash/splash \
  --signer-workflow gosplash/splash/.github/workflows/closed-runtime-provenance.yml@refs/heads/master \
  --signer-digest "$approved_sha" \
  --source-ref refs/heads/master \
  --source-digest "$approved_sha" \
  --predicate-type https://slsa.dev/provenance/v1 \
  --deny-self-hosted-runners
```

Authenticate the raw AAR before opening it or supplying it to Gradle. The attestation establishes the producer and exact package digest. For compatibility evidence on a particular Android configuration, use the signed APK probe with `--aar "$aar"` and an explicit ARM64 target.
