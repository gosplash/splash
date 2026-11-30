package dev.gosplash.vm

import java.lang.foreign.Arena
import java.lang.foreign.FunctionDescriptor
import java.lang.foreign.Linker
import java.lang.foreign.MemoryLayout
import java.lang.foreign.MemoryLayout.PathElement.groupElement
import java.lang.foreign.MemorySegment
import java.lang.foreign.SymbolLookup
import java.lang.foreign.ValueLayout.ADDRESS
import java.lang.foreign.ValueLayout.JAVA_BYTE
import java.lang.foreign.ValueLayout.JAVA_INT
import java.lang.foreign.ValueLayout.JAVA_LONG
import java.nio.file.Path

internal object NativeLayout {
    val limits = MemoryLayout.structLayout(
        JAVA_LONG.withName("instructions"),
        JAVA_LONG.withName("frames"),
        JAVA_LONG.withName("aggregate_slots"),
        JAVA_LONG.withName("output_bytes"),
    )
    val result = MemoryLayout.structLayout(
        ADDRESS.withName("output"),
        JAVA_LONG.withName("output_len"),
        ADDRESS.withName("code"),
        ADDRESS.withName("detail"),
        JAVA_LONG.withName("instruction_count"),
        JAVA_LONG.withName("frame_depth"),
    )
}

/**
 * Handle IDs are never reused by the native library. A call racing a successful close
 * can therefore reach the ABI with a stale ID, which the registry safely rejects.
 */
internal class NativeHandle(val native: NativeCalls, id: Long) {
    @Volatile
    var value: Long = id
        private set

    // Serialize releases only. A run and a release must be able to overlap.
    @Synchronized
    fun close() {
        if (value == 0L) return
        native.release(value)
        value = 0L
    }
}

internal class NativeCalls(path: Path) {
    private val linker = Linker.nativeLinker()
    // Keep the Go runtime and its symbols loaded for the life of the process.
    private val library = SymbolLookup.libraryLookup(path, Arena.global())

    init {
        val version = (downcall("abi_version", FunctionDescriptor.of(JAVA_INT)).invokeWithArguments() as Int).toUInt()
        require(version == 1u) { "Unsupported Splash C ABI version $version" }
    }

    private val readLimits = downcall("default_limits", FunctionDescriptor.of(JAVA_INT, ADDRESS))
    private val load = downcall("application_load", FunctionDescriptor.of(JAVA_INT, ADDRESS, JAVA_LONG, ADDRESS, ADDRESS))
    private val createInstance = downcall(
        "instance_create", FunctionDescriptor.of(JAVA_INT, JAVA_LONG, NativeLayout.limits, ADDRESS, ADDRESS)
    )
    private val createInvocation = downcall("invocation_create", FunctionDescriptor.of(JAVA_INT, ADDRESS))
    private val cancel = downcall("invocation_cancel", FunctionDescriptor.of(JAVA_INT, JAVA_LONG))
    private val run = downcall("instance_run", FunctionDescriptor.of(JAVA_INT, JAVA_LONG, JAVA_LONG, ADDRESS))
    private val release = downcall("handle_release", FunctionDescriptor.of(JAVA_INT, JAVA_LONG))
    private val dispose = downcall("result_dispose", FunctionDescriptor.ofVoid(ADDRESS))

    private fun downcall(name: String, descriptor: FunctionDescriptor) =
        linker.downcallHandle(library.findOrThrow("splash_vm_v1_$name"), descriptor)

    fun defaultLimits(): Limits = Arena.ofConfined().use { arena ->
        val limits = arena.allocate(NativeLayout.limits)
        requireSuccess(readLimits.invokeWithArguments(limits))
        Limits(
            limits.get(JAVA_LONG, instructions).toULong(),
            limits.get(JAVA_LONG, frames).toULong(),
            limits.get(JAVA_LONG, aggregateSlots).toULong(),
            limits.get(JAVA_LONG, outputBytes).toULong(),
        )
    }

    fun load(artifact: ByteArray): NativeHandle {
        if (artifact.isEmpty() || artifact.size > SplashVM.MAX_CLOSED_ARTIFACT_BYTES) {
            throw Failure(Status.INVALID_ARGUMENT, detail = "artifact requires a nonempty span within the closed artifact byte limit")
        }
        val size = artifact.size.toLong()
        return withResult { arena, result ->
            val span = arena.allocate(size).copyFrom(MemorySegment.ofArray(artifact))
            val out = arena.allocate(JAVA_LONG)
            requireSuccess(load.invokeWithArguments(span, size, out, result), result)
            NativeHandle(this, out.get(JAVA_LONG, 0))
        }
    }

    fun instantiate(application: Long, limits: Limits): NativeHandle = withResult { arena, result ->
        val nativeLimits = arena.allocate(NativeLayout.limits)
        nativeLimits.set(JAVA_LONG, instructions, limits.instructions.toLong())
        nativeLimits.set(JAVA_LONG, frames, limits.frames.toLong())
        nativeLimits.set(JAVA_LONG, aggregateSlots, limits.aggregateSlots.toLong())
        nativeLimits.set(JAVA_LONG, outputBytes, limits.outputBytes.toLong())
        val out = arena.allocate(JAVA_LONG)
        requireSuccess(createInstance.invokeWithArguments(application, nativeLimits, out, result), result)
        NativeHandle(this, out.get(JAVA_LONG, 0))
    }

    fun invocation(): NativeHandle = Arena.ofConfined().use { arena ->
        val out = arena.allocate(JAVA_LONG)
        requireSuccess(createInvocation.invokeWithArguments(out))
        NativeHandle(this, out.get(JAVA_LONG, 0))
    }

    fun cancel(invocation: Long) = requireSuccess(cancel.invokeWithArguments(invocation))

    fun release(handle: Long) = requireSuccess(release.invokeWithArguments(handle))

    fun run(instance: Long, invocation: Long): RunResult = withResult { _, result ->
        val status = Status((run.invokeWithArguments(instance, invocation, result) as Int).toUInt())
        val size = result.get(JAVA_LONG, outputLength).toULong()
        check(size <= Int.MAX_VALUE.toULong()) { "Splash output exceeds the JVM byte array range" }
        val bytes = if (size == 0uL) ByteArray(0) else {
            result.get(ADDRESS, output).reinterpret(size.toLong()).toArray(JAVA_BYTE)
        }
        RunResult(bytes, if (status == Status.OK) null else result.failure(status))
    }

    private fun <T> withResult(call: (Arena, MemorySegment) -> T): T = Arena.ofConfined().use { arena ->
        val result = arena.allocate(NativeLayout.result)
        try {
            call(arena, result)
        } finally {
            dispose.invokeWithArguments(result)
        }
    }

    private fun requireSuccess(value: Any?, result: MemorySegment? = null) {
        val status = Status((value as Int).toUInt())
        if (status != Status.OK) throw result?.failure(status) ?: Failure(status)
    }

    private fun MemorySegment.failure(status: Status) = Failure(
        status,
        copyString(code),
        copyString(detail),
        get(JAVA_LONG, instructionCount).toULong(),
        get(JAVA_LONG, frameDepth).toULong(),
    )

    private fun MemorySegment.copyString(offset: Long): String? {
        val pointer = get(ADDRESS, offset)
        // The ABI owns this NUL-terminated UTF-8 string until result disposal.
        return if (pointer == MemorySegment.NULL) null else pointer.reinterpret(Int.MAX_VALUE.toLong()).getString(0)
    }

    private companion object {
        val instructions = NativeLayout.limits.byteOffset(groupElement("instructions"))
        val frames = NativeLayout.limits.byteOffset(groupElement("frames"))
        val aggregateSlots = NativeLayout.limits.byteOffset(groupElement("aggregate_slots"))
        val outputBytes = NativeLayout.limits.byteOffset(groupElement("output_bytes"))
        val output = NativeLayout.result.byteOffset(groupElement("output"))
        val outputLength = NativeLayout.result.byteOffset(groupElement("output_len"))
        val code = NativeLayout.result.byteOffset(groupElement("code"))
        val detail = NativeLayout.result.byteOffset(groupElement("detail"))
        val instructionCount = NativeLayout.result.byteOffset(groupElement("instruction_count"))
        val frameDepth = NativeLayout.result.byteOffset(groupElement("frame_depth"))
    }
}
