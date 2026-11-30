package dev.gosplash.vm

import java.lang.foreign.MemoryLayout
import java.lang.foreign.MemoryLayout.PathElement.groupElement
import java.lang.foreign.ValueLayout.ADDRESS
import java.lang.foreign.ValueLayout.JAVA_INT
import java.lang.foreign.ValueLayout.JAVA_LONG
import java.nio.file.Files
import java.nio.file.Path
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit

private val ready = "ready\n".encodeToByteArray()

private fun expectFailure(status: Status, operation: () -> Unit): Failure {
    val failure = try {
        operation()
        error("expected status ${status.rawValue}")
    } catch (failure: Failure) {
        failure
    }
    check(failure.status == status) { "expected status ${status.rawValue}, got ${failure.status.rawValue}" }
    return failure
}

private fun testLayout(path: Path) {
    val cValues = Files.readString(path).trim().split(Regex("\\s+")).map(String::toLong)
    fun fields(layout: MemoryLayout, vararg names: String): List<Long> =
        listOf(layout.byteSize(), layout.byteAlignment()) + names.map { layout.byteOffset(groupElement(it)) }
    val statuses = listOf(
        Status.OK, Status.INVALID_ARGUMENT, Status.INVALID_ARTIFACT, Status.INVALID_LIMITS, Status.INVALID_HANDLE,
        Status.BUSY, Status.INVOCATION_USED, Status.CANCELED, Status.EXECUTION_FAULT, Status.HANDLE_EXHAUSTED,
    )
    val kotlinValues = listOf(JAVA_INT.byteSize(), JAVA_LONG.byteSize(), ADDRESS.byteSize()) +
        fields(NativeLayout.limits, "instructions", "frames", "aggregate_slots", "output_bytes") +
        fields(NativeLayout.result, "output", "output_len", "code", "detail", "instruction_count", "frame_depth") +
        statuses.map { it.rawValue.toLong() } + SplashVM.MAX_CLOSED_ARTIFACT_BYTES.toLong()
    check(kotlinValues == cValues) { "FFM layouts, statuses or artifact cap differ from splash_vm.h" }
}

private fun testVersion(path: Path) {
    val failure = runCatching { SplashVM.open(path) }.exceptionOrNull()
    check(failure is IllegalArgumentException && failure.message?.contains("version 2") == true) {
        "an incompatible library was accepted or reported the wrong version"
    }
}

private fun testLoadSpanBound(path: Path) {
    val probe = SplashVM.open(path)
    // The probe returns INVALID_ARTIFACT whenever Kotlin reaches application_load.
    expectFailure(Status.INVALID_ARTIFACT) { probe.load(ByteArray(SplashVM.MAX_CLOSED_ARTIFACT_BYTES)).close() }
    expectFailure(Status.INVALID_ARGUMENT) { probe.load(ByteArray(SplashVM.MAX_CLOSED_ARTIFACT_BYTES + 1)).close() }
    expectFailure(Status.INVALID_ARGUMENT) { probe.load(byteArrayOf()).close() }
}

private fun testDetachedOutput(vm: SplashVM, artifact: ByteArray) {
    val input = artifact.copyOf()
    val app = vm.load(input)
    input.fill(0)
    val instance = app.instantiate()
    app.close()
    app.close()
    expectFailure(Status.INVALID_HANDLE) { app.instantiate().close() }

    val invocation = vm.invocation()
    val result = instance.run(invocation)
    invocation.close()
    invocation.close()
    expectFailure(Status.INVALID_HANDLE) { invocation.cancel() }
    check(instance.run(invocation).failure?.status == Status.INVALID_HANDLE)
    instance.close()
    instance.close()
    vm.invocation().use { check(instance.run(it).failure?.status == Status.INVALID_HANDLE) }
    check(result.failure == null && result.output.contentEquals(ready))
}

private fun testLimits(vm: SplashVM, artifact: ByteArray) {
    val defaults = vm.defaultLimits()
    check(defaults == Limits(1_000_000uL, 256uL, 1_000_000uL, 131_072uL))
    vm.load(artifact).use { app ->
        expectFailure(Status.INVALID_LIMITS) { app.instantiate(defaults.copy(frames = ULong.MAX_VALUE)).close() }
        expectFailure(Status.INVALID_LIMITS) { app.instantiate(defaults.copy(outputBytes = ULong.MAX_VALUE)).close() }
        val fault = app.instantiate(defaults.copy(instructions = 4uL)).use { instance ->
            vm.invocation().use(instance::run)
        }
        check(fault.output.contentEquals(ready)) { "completed output disappeared on fault" }
        val failure = checkNotNull(fault.failure)
        check(failure.status == Status.EXECUTION_FAULT)
        check(failure.code == "SPLASH_VM_INSTRUCTION_LIMIT" && !failure.detail.isNullOrEmpty())
        check(failure.instructionCount == 4uL && failure.frameDepth == 1uL)

        val zeroFrames = app.instantiate(defaults.copy(frames = 0uL)).use { instance ->
            vm.invocation().use(instance::run)
        }
        check(zeroFrames.output.isEmpty() && zeroFrames.failure?.code == "SPLASH_VM_FRAME_LIMIT")
    }
}

private fun testCancellationAndReuse(vm: SplashVM, artifact: ByteArray, library: Path) {
    val other = SplashVM.open(library)
    vm.load(artifact).use { it.instantiate() }.use { instance ->
        other.invocation().use { foreign ->
            check(instance.run(foreign).failure?.status == Status.INVALID_HANDLE)
            other.load(artifact).use { app ->
                app.instantiate().use { check(it.run(foreign).failure == null) }
            }
        }
        vm.invocation().use { canceled ->
            canceled.cancel()
            canceled.cancel()
            val result = instance.run(canceled)
            check(result.output.isEmpty() && result.failure?.status == Status.CANCELED)
            check(instance.run(canceled).failure?.status == Status.INVOCATION_USED)
            canceled.cancel()
        }
        vm.invocation().use {
            val result = instance.run(it)
            check(result.output.contentEquals(ready) && result.failure == null)
        }
    }
}

private fun testLiveCancellation(vm: SplashVM) {
    // This closed v1 fixture prints ready once, then jumps to itself.
    val loop = byteArrayOf(
        83, 80, 66, 67, 1, 0, 1, 0, 30, 0, 0, 0,
        0, 0, 0, 0, 1, 0, 0, 0,
        1, 0, 0, 0, 0, 0, 3, 0,
        1, 4, 0, 5, 0, 114, 101, 97, 100, 121, 18, 21, 2, 0,
    )
    val limits = vm.defaultLimits().copy(instructions = ULong.MAX_VALUE)
    vm.load(loop).use { it.instantiate(limits) }.use { instance ->
        vm.invocation().use { active ->
            val executor = Executors.newSingleThreadExecutor(Thread.ofPlatform().daemon().factory())
            val future = executor.submit<RunResult> {
                // A pre-canceled contender can briefly acquire the instance first.
                var result: RunResult
                do {
                    result = instance.run(active)
                    if (result.failure?.status == Status.BUSY) Thread.sleep(1)
                } while (result.failure?.status == Status.BUSY)
                result
            }
            try {
                val started = System.nanoTime()
                while (System.nanoTime() - started < TimeUnit.SECONDS.toNanos(5)) {
                    vm.invocation().use { contender ->
                        contender.cancel()
                        val result = instance.run(contender)
                        check(result.output.isEmpty())
                        if (result.failure?.status == Status.BUSY) {
                            expectFailure(Status.BUSY) { instance.close() }
                            expectFailure(Status.BUSY) { active.close() }
                            active.cancel()
                            val finished = future.get(5, TimeUnit.SECONDS)
                            check(finished.failure?.status == Status.CANCELED)
                            check(finished.output.isEmpty() || finished.output.contentEquals(ready))
                            check(instance.run(contender).failure?.status == Status.CANCELED)
                            check(instance.run(contender).failure?.status == Status.INVOCATION_USED)
                            return
                        }
                        check(result.failure?.status == Status.CANCELED)
                        Thread.sleep(1)
                    }
                }
                error("no busy status observed")
            } finally {
                active.cancel()
                executor.shutdown()
                check(executor.awaitTermination(5, TimeUnit.SECONDS)) { "live cancellation did not finish" }
            }
        }
    }
}

fun main(args: Array<String>) {
    check(args.size == 6)
    val library = Path.of(args[0])
    val readyArtifact = Files.readAllBytes(Path.of(args[1]))
    val governedArtifact = Files.readAllBytes(Path.of(args[2]))
    val vm = SplashVM.open(library)
    testLayout(Path.of(args[3]))
    testVersion(Path.of(args[4]))
    testLoadSpanBound(Path.of(args[5]))
    testDetachedOutput(vm, readyArtifact)
    testLimits(vm, readyArtifact)
    testCancellationAndReuse(vm, readyArtifact, library)
    testLiveCancellation(vm)
    expectFailure(Status.INVALID_ARGUMENT) { vm.load(byteArrayOf()).close() }
    expectFailure(Status.INVALID_ARGUMENT) { vm.load(ByteArray(SplashVM.MAX_CLOSED_ARTIFACT_BYTES + 1)).close() }
    expectFailure(Status.INVALID_ARTIFACT) { vm.load(byteArrayOf(0)).close() }
    val rejected = expectFailure(Status.INVALID_ARTIFACT) { vm.load(governedArtifact).close() }
    check(rejected.detail?.contains("unsupported closed bytecode profile") == true)
}
