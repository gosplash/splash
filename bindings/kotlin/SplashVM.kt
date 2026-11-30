package dev.gosplash.vm

import java.nio.file.Path

/** A stable unsigned status from the closed VM C ABI. */
@JvmInline
value class Status(val rawValue: UInt) {
    companion object {
        val OK = Status(0u)
        val INVALID_ARGUMENT = Status(1u)
        val INVALID_ARTIFACT = Status(2u)
        val INVALID_LIMITS = Status(3u)
        val INVALID_HANDLE = Status(4u)
        val BUSY = Status(5u)
        val INVOCATION_USED = Status(6u)
        val CANCELED = Status(7u)
        val EXECUTION_FAULT = Status(8u)
        val HANDLE_EXHAUSTED = Status(9u)
    }
}

/** Resource limits for each run. Zero grants zero units. */
data class Limits(val instructions: ULong, val frames: ULong, val aggregateSlots: ULong, val outputBytes: ULong)

/** Copied diagnostics. Code and counters describe a VM fault when available. */
class Failure internal constructor(
    val status: Status,
    val code: String? = null,
    val detail: String? = null,
    val instructionCount: ULong = 0uL,
    val frameDepth: ULong = 0uL,
) : RuntimeException(listOfNotNull(code, detail).joinToString(": ").ifEmpty { "Splash status ${status.rawValue}" })

/** Kotlin-owned output, including completed writes before cancellation or a fault. */
class RunResult internal constructor(val output: ByteArray, val failure: Failure?)

/** Loads closed artifacts and creates invocations using one process-lifetime native library. */
class SplashVM private constructor(private val native: NativeCalls) {
    companion object {
        /** Maximum closed v1 artifact size in bytes, including the frame header. */
        const val MAX_CLOSED_ARTIFACT_BYTES = 256 * 1024

        /** Opens the closed v1 shared library on macOS or Linux arm64. */
        fun open(library: Path): SplashVM {
            val os = System.getProperty("os.name")
            require((os == "Mac OS X" || os == "Linux") && System.getProperty("os.arch") == "aarch64") {
                "Splash Kotlin/JVM embedding requires macOS or Linux arm64"
            }
            return SplashVM(NativeCalls(library.toAbsolutePath()))
        }
    }

    fun defaultLimits(): Limits = native.defaultLimits()

    /** The application owns a validated snapshot. Empty or oversized input yields INVALID_ARGUMENT. */
    fun load(artifact: ByteArray): ClosedApplication = ClosedApplication(native.load(artifact))

    fun invocation(): Invocation = Invocation(native.invocation())
}

/** A validated artifact. Instances can outlive this application. */
class ClosedApplication internal constructor(private val handle: NativeHandle) : AutoCloseable {
    fun instantiate(limits: Limits = handle.native.defaultLimits()): Instance =
        Instance(handle.native.instantiate(handle.value, limits))

    override fun close() = handle.close()
}

/** A one-shot token. Cancellation is cooperative and can be signaled from another thread. */
class Invocation internal constructor(private val handle: NativeHandle) : AutoCloseable {
    fun cancel() = handle.native.cancel(handle.value)

    internal fun valueFor(native: NativeCalls): Long = if (native === handle.native) handle.value else 0L

    /** Throws a BUSY failure if an active run owns the token. Retry after that run returns. */
    override fun close() = handle.close()
}

/** A reusable isolated runtime with at most one active run. */
class Instance internal constructor(private val handle: NativeHandle) : AutoCloseable {
    /** Pass a token from the same SplashVM. A busy rejection preserves a fresh token. */
    fun run(invocation: Invocation): RunResult = handle.native.run(handle.value, invocation.valueFor(handle.native))

    /** Throws a BUSY failure during an active run. Retry after that run returns. */
    override fun close() = handle.close()
}
