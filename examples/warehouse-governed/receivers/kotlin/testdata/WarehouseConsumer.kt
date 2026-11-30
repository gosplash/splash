package dev.gosplash.warehouse

import java.nio.file.Files
import java.nio.file.Path
import java.util.concurrent.CountDownLatch
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicIntegerArray

private fun WarehouseOrder.values() = listOf(first.sku, first.quantity, second.sku, second.quantity)

private fun String.bytesHex() = toByteArray(Charsets.UTF_8).toHexString()

private fun runStoreAdapter(
    request: WarehouseRequest, python: String, adapter: String, database: String,
): WarehouseReply {
    val issue = request.issuance
    check(issue.target.role == WarehouseRole.COMMIT)
    val input = listOf(
        request.requestDigest, issue.issuer.bytesHex(), issue.issuanceId.bytesHex(),
        issue.target.receiptSha256, issue.target.artifactSha256, issue.principal.bytesHex(), issue.invocation.bytesHex(),
        issue.expiresUnixSeconds.toString(), issue.expiresNanoseconds.toString(), issue.scope.joinToString(","),
    ) + issue.order.values().map { it.toString() }
    val process = ProcessBuilder(python, "-B", adapter, "reserve", database).apply {
        environment().clear()
        environment()["PATH"] = ""
        redirectError(ProcessBuilder.Redirect.INHERIT)
    }.start()
    try {
        process.outputStream.bufferedWriter(Charsets.US_ASCII).use { it.write(input.joinToString("\n", postfix = "\n")) }
        val raw = process.inputStream.use { it.readNBytes(8193) }
        check(raw.size <= 8192)
        check(process.waitFor() == 0)
        val rows = raw.toString(Charsets.US_ASCII).trimEnd('\n').split('\n')
        check(rows.size == 9)
        val id = rows[4].toLong()
        val lines = rows.drop(5).map { it.toLong() }
        val receipt = if (id > 0) {
            WarehouseReceipt(id, WarehouseOrder(WarehouseLine(lines[0], lines[1]), WarehouseLine(lines[2], lines[3])))
        } else {
            check(id == 0L && lines.all { it == 0L })
            null
        }
        val outcome = when (Triple(rows[1], rows[2], rows[3])) {
            Triple("no_dispatch", "unconsumed", "-") -> {
                check(receipt == null)
                WarehouseOutcome(WarehouseState.NO_DISPATCH, WarehouseConsumption.UNCONSUMED)
            }
            Triple("committed", "consumed", "committed") ->
                WarehouseOutcome(WarehouseState.COMMITTED, WarehouseConsumption.CONSUMED, receipt = checkNotNull(receipt))
            Triple("rejected", "consumed", "insufficient_stock") -> {
                check(receipt == null)
                WarehouseOutcome(WarehouseState.REJECTED, WarehouseConsumption.CONSUMED, WarehouseRejection.INSUFFICIENT_STOCK)
            }
            else -> error("unrecognized SQLite adapter outcome")
        }
        return WarehouseReply(rows[0], outcome)
    } finally {
        if (process.isAlive) process.destroyForcibly()
    }
}

private fun testLayout(args: Array<String>) {
    check(args.size == 3)
    check(WarehouseLayout.describe() == Files.readAllLines(Path.of(args[2])))
    check(WarehouseVM.open(Path.of(args[1])).defaultLimits().instructions > 0uL)
    println("Kotlin layouts and governed ABI version checks passed")
}

fun main(args: Array<String>) {
    if (args.firstOrNull() == "--layout") {
        testLayout(args)
        return
    }
    if (args.firstOrNull() == "--unsupported-host") {
        check(args.size == 2)
        val denied = runCatching { WarehouseVM.open(Path.of(args[1])) }.exceptionOrNull()
        check(denied is IllegalArgumentException &&
            denied.message == "Governed Warehouse Kotlin/JVM requires macOS or Linux arm64")
        return
    }
    if (args.firstOrNull() == "--closed" || args.firstOrNull() == "--wrong-version") {
        check(args.size == 2)
        val error = runCatching { WarehouseVM.open(Path.of(args[1])) }.exceptionOrNull()
        if (args[0] == "--closed") {
            check(error is NoSuchElementException)
        } else {
            check(error is IllegalArgumentException)
        }
        return
    }
    check(args.size == 9)
    val vm = WarehouseVM.open(Path.of(args[0]))
    val envelope = Files.readAllBytes(Path.of(args[1]))
    val pin = args[2]
    val target = WarehouseTarget(WarehouseRole.COMMIT, pin, args[3])
    val digest = args[4]
    val mode = args[8]
    val order = WarehouseOrder(WarehouseLine(2307, 3), WarehouseLine(1412, 4))
    val grant = WarehouseGrant(WarehouseRole.COMMIT, "warehouse-operator", "commit-order-1", listOf(2307L, 1412L))
    val issue = WarehouseIssuance(
        "warehouse-supervisor", "order-1", target, order, grant.principal, grant.invocation,
        listOf(1412L, 2307L), 2_000_000_000L, 0u,
    )
    val defaults = vm.defaultLimits()
    if (mode == "guards") {
        var calls = 0
        val probe = WarehouseStore {
            calls++
            error("invalid input must fail before entering the store")
        }
        val empty = WarehouseOutcome(WarehouseState.NO_DISPATCH, WarehouseConsumption.UNCONSUMED)
        check(vm.commit(envelope, "0".repeat(64), order, grant, issue, defaults, probe) ==
            WarehouseResult(WarehouseStatus.INVALID_ARTIFACT, empty, null))
        check(vm.commit(envelope, pin, order, grant.copy(scope = listOf(1412L)), issue, defaults, probe) ==
            WarehouseResult(WarehouseStatus.EXECUTION_FAULT, empty, "SPLASH_VM_HOST_OPERATION_DENIED"))
        check(vm.commit(ByteArray(WarehouseVM.MAX_ENVELOPE_BYTES + 1), pin, order, grant, issue, defaults, probe) ==
            WarehouseResult(WarehouseStatus.INVALID_ARGUMENT, empty, null))
        check(vm.commit(envelope, pin, order, grant, issue, defaults.copy(frames = ULong.MAX_VALUE), probe) ==
            WarehouseResult(WarehouseStatus.INVALID_LIMITS, empty, null))
        check(calls == 0)
        println("Kotlin rejected invalid evidence, grants, envelope size and limits before callback")

        val unknown = WarehouseOutcome(WarehouseState.UNKNOWN, WarehouseConsumption.UNKNOWN)
        val malformed = vm.commit(envelope, pin, order, grant, issue, defaults) {
            WarehouseReply("0".repeat(64), WarehouseOutcome(WarehouseState.COMMITTED, WarehouseConsumption.CONSUMED,
                                                            receipt = WarehouseReceipt(1, order)))
        }
        check(malformed == WarehouseResult(WarehouseStatus.EXECUTION_FAULT, unknown, "SPLASH_VM_HOST_INVALID_RESPONSE"))

        // Both stubs must keep their own receiver live during overlapping upcalls.
        val entered = CountDownLatch(2)
        val dispatches = AtomicIntegerArray(2)
        val denied = WarehouseResult(WarehouseStatus.EXECUTION_FAULT, empty, "SPLASH_VM_HOST_OPERATION_DENIED")
        Executors.newFixedThreadPool(2).use { executor ->
            val pending = List(2) { receiver ->
                executor.submit<WarehouseResult> {
                    vm.commit(envelope, pin, order, grant, issue, defaults) { request ->
                        check(request == WarehouseRequest(issue, digest))
                        dispatches.incrementAndGet(receiver)
                        entered.countDown()
                        check(entered.await(5, TimeUnit.SECONDS))
                        WarehouseReply(request.requestDigest, empty)
                    }
                }
            }
            check(pending.all { it.get(10, TimeUnit.SECONDS) == denied })
        }
        check((0..1).all { dispatches.get(it) == 1 })
        println("Kotlin rejected a malformed reply and kept overlapping callback receivers independent")
        return
    }

    check(mode in listOf("commit", "lost", "post-fault"))
    val limits = if (mode == "post-fault") defaults.copy(outputBytes = 92u) else defaults
    val calls = mutableListOf<WarehouseRequest>()
    val result = vm.commit(envelope, pin, order, grant, issue, limits) { request ->
        calls.add(request)
        check(request == WarehouseRequest(issue, digest))
        val response = runStoreAdapter(request, args[5], args[6], args[7])
        if (mode == "lost") throw AssertionError("withhold the adapter reply after the transaction")
        response
    }
    // Requests and results remain usable after the native call closes its arena.
    check(calls.single() == WarehouseRequest(issue, digest))
    val outcome = result.outcome
    val values = outcome.receipt?.order?.values() ?: listOf(0L, 0L, 0L, 0L)
    val code = result.faultCode.orEmpty()
    check(code.all { it == '_' || it in 'A'..'Z' || it in '0'..'9' })
    println(
        """{"status":${result.status.code},"state":${outcome.state.code},"consumption":${outcome.consumption.code},""" +
            """"rejection":${outcome.rejection?.code ?: 0},"receipt":${outcome.receipt?.id ?: 0},""" +
            """"callbackCount":${calls.size},"code":"$code","lines":[[${values[0]},${values[1]}],[${values[2]},${values[3]}]]}"""
    )
}
