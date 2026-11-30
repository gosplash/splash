package dev.gosplash.warehouse

import java.lang.foreign.Arena
import java.lang.foreign.FunctionDescriptor
import java.lang.foreign.Linker
import java.lang.foreign.MemoryLayout.PathElement.groupElement
import java.lang.foreign.MemoryLayout.paddingLayout
import java.lang.foreign.MemoryLayout.sequenceLayout
import java.lang.foreign.MemoryLayout.structLayout
import java.lang.foreign.MemorySegment
import java.lang.foreign.StructLayout
import java.lang.foreign.SymbolLookup
import java.lang.foreign.ValueLayout.ADDRESS
import java.lang.foreign.ValueLayout.JAVA_BYTE
import java.lang.foreign.ValueLayout.JAVA_INT
import java.lang.foreign.ValueLayout.JAVA_LONG
import java.lang.invoke.MethodHandles
import java.lang.invoke.MethodType
import java.nio.ByteBuffer
import java.nio.CharBuffer
import java.nio.charset.CharacterCodingException
import java.nio.file.Path
import java.util.HexFormat

private const val MAX_IDENTITY_BYTES = 1024
private const val MAX_SCOPE = 32
private const val DIGEST_BYTES = 32
private const val FAULT_CODE_BYTES = 96

internal object WarehouseLayout {
    val span = structLayout(ADDRESS.withName("data"), JAVA_LONG.withName("size"))
    val digest = structLayout(sequenceLayout(DIGEST_BYTES.toLong(), JAVA_BYTE).withName("bytes"))
    val line = structLayout(JAVA_LONG.withName("sku"), JAVA_LONG.withName("quantity"))
    val order = structLayout(sequenceLayout(2, line).withName("lines"))
    val scope = structLayout(
        sequenceLayout(MAX_SCOPE.toLong(), JAVA_LONG).withName("skus"), JAVA_INT.withName("count"), paddingLayout(4),
    )
    val grant = structLayout(
        JAVA_INT.withName("role"), paddingLayout(4), span.withName("principal"), span.withName("invocation"),
        scope.withName("scope"),
    )
    val target = structLayout(JAVA_INT.withName("role"), digest.withName("receipt_digest"), digest.withName("artifact_digest"))
    val issuance = structLayout(
        span.withName("issuer"), span.withName("issuance_id"), target.withName("target"), paddingLayout(4),
        order.withName("order"), span.withName("principal"), span.withName("invocation"), scope.withName("scope"),
        JAVA_LONG.withName("expires_unix_seconds"), JAVA_INT.withName("expires_nanoseconds"), paddingLayout(4),
    )
    val limits = structLayout(
        JAVA_LONG.withName("instructions"), JAVA_LONG.withName("frames"), JAVA_LONG.withName("aggregate_slots"),
        JAVA_LONG.withName("output_bytes"),
    )
    val receipt = structLayout(JAVA_LONG.withName("id"), order.withName("order"))
    val outcome = structLayout(
        JAVA_INT.withName("state"), JAVA_INT.withName("consumption"), JAVA_INT.withName("rejection"), paddingLayout(4),
        receipt.withName("receipt"),
    )
    val request = structLayout(issuance.withName("issuance"), digest.withName("request_digest"))
    val reply = structLayout(digest.withName("request_digest"), outcome.withName("outcome"))
    val invocation = structLayout(
        span.withName("envelope"), digest.withName("receipt_pin"), order.withName("order"), grant.withName("grant"),
        issuance.withName("issuance"), limits.withName("limits"),
    )
    val result = structLayout(outcome.withName("outcome"), sequenceLayout(FAULT_CODE_BYTES.toLong(), JAVA_BYTE).withName("fault_code"))

    fun describe(): List<String> = buildList {
        for ((name, layout) in listOf(
            "span" to span, "digest" to digest, "line" to line, "order" to order, "scope" to scope, "grant" to grant,
            "target" to target, "issuance" to issuance, "limits" to limits, "receipt" to receipt, "outcome" to outcome,
            "request" to request, "reply" to reply, "invocation" to invocation, "result" to result,
        )) {
            add("$name ${layout.byteSize()} ${layout.byteAlignment()}")
            for (member in layout.memberLayouts()) {
                val field = member.name().orElse(null) ?: continue
                add("$name.$field ${layout.offset(field)}")
            }
        }
    }
}

internal class WarehouseNativeCalls(path: Path) {
    private val linker = Linker.nativeLinker()
    private val library = SymbolLookup.libraryLookup(path, Arena.global())

    init {
        val version = downcall("abi_version", FunctionDescriptor.of(JAVA_INT)).invokeExact() as Int
        require(version == 1) { "Unsupported Splash Warehouse C ABI version ${version.toUInt()}" }
    }

    private val readLimits = downcall("default_limits", FunctionDescriptor.of(JAVA_INT, ADDRESS))
    private val runCommit = downcall("commit", FunctionDescriptor.of(JAVA_INT, ADDRESS, ADDRESS, ADDRESS, ADDRESS))

    fun defaultLimits(): WarehouseLimits = Arena.ofConfined().use { arena ->
        val limits = arena.allocate(WarehouseLayout.limits)
        val status = readLimits.invokeExact(limits) as Int
        check(status == WarehouseStatus.OK.code) { "Could not read Splash Warehouse limits (status $status)" }
        with(WarehouseLayout.limits) {
            WarehouseLimits(
                limits.get(JAVA_LONG, offset("instructions")).toULong(),
                limits.get(JAVA_LONG, offset("frames")).toULong(),
                limits.get(JAVA_LONG, offset("aggregate_slots")).toULong(),
                limits.get(JAVA_LONG, offset("output_bytes")).toULong(),
            )
        }
    }

    fun commit(
        envelope: ByteArray,
        receiptPin: String,
        order: WarehouseOrder,
        grant: WarehouseGrant,
        issuance: WarehouseIssuance,
        limits: WarehouseLimits,
        store: WarehouseStore,
    ): WarehouseResult {
        if (envelope.size !in 1..WarehouseVM.MAX_ENVELOPE_BYTES) return invalidArgument()

        return Arena.ofShared().use { arena ->
            val layout = WarehouseLayout.invocation
            val input = arena.allocate(layout)
            try {
                input.member(layout, "envelope").writeSpan(arena, envelope)
                input.member(layout, "receipt_pin").writeDigest(receiptPin)
                input.member(layout, "order").writeOrder(order)
                input.member(layout, "grant").writeGrant(arena, grant)
                input.member(layout, "issuance").writeIssuance(arena, issuance)
                input.member(layout, "limits").writeLimits(limits)
            } catch (_: IllegalArgumentException) {
                return invalidArgument()
            }

            val callback = linker.upcallStub(reserveMethod.bindTo(ReserveCallback(store)), reserveDescriptor, arena)
            val result = arena.allocate(WarehouseLayout.result)
            val code = runCommit.invokeExact(input, callback, MemorySegment.NULL, result) as Int
            val status = checkNotNull(WarehouseStatus.entries.find { it.code == code }) { "Unsupported Warehouse status $code" }
            val outcome = result.member(WarehouseLayout.result, "outcome").readOutcome()
            val fault = result.member(WarehouseLayout.result, "fault_code").toArray(JAVA_BYTE)
            val end = fault.indexOf(0.toByte())
            check(end >= 0) { "Warehouse fault code must be NUL-terminated" }
            WarehouseResult(status, outcome, if (end == 0) null else decodeUtf8(fault.copyOf(end)))
        }
    }

    private fun downcall(name: String, descriptor: FunctionDescriptor) =
        linker.downcallHandle(library.findOrThrow("splash_warehouse_v1_$name"), descriptor)

    private companion object {
        val reserveDescriptor = FunctionDescriptor.of(
            JAVA_INT, ADDRESS, ADDRESS.withTargetLayout(WarehouseLayout.request), ADDRESS.withTargetLayout(WarehouseLayout.reply),
        )
        val reserveMethod = MethodHandles.lookup().findVirtual(
            ReserveCallback::class.java, "invoke", MethodType.methodType(
                Int::class.javaPrimitiveType, MemorySegment::class.java, MemorySegment::class.java, MemorySegment::class.java,
            ),
        )
    }
}

private class ReserveCallback(private val store: WarehouseStore) {
    // The bound method handle supplies the store, so the C context is unused.
    @Suppress("UNUSED_PARAMETER")
    fun invoke(context: MemorySegment, request: MemorySegment, reply: MemorySegment): Int = try {
        require(request.address() != 0L && reply.address() != 0L)
        val issuance = request.member(WarehouseLayout.request, "issuance").readIssuance()
        val digest = request.member(WarehouseLayout.request, "request_digest").readDigest()
        val response = store.reserve(WarehouseRequest(issuance, digest))
        reply.fill(0)
        reply.member(WarehouseLayout.reply, "request_digest").writeDigest(response.requestDigest)
        reply.member(WarehouseLayout.reply, "outcome").writeOutcome(response.outcome)
        0
    } catch (_: Throwable) {
        // No exception may cross an upcall. A nonzero status supplies no durable facts.
        1
    }
}

private fun invalidArgument() = WarehouseResult(
    WarehouseStatus.INVALID_ARGUMENT, WarehouseOutcome(WarehouseState.NO_DISPATCH, WarehouseConsumption.UNCONSUMED), null,
)

private fun StructLayout.offset(name: String): Long = byteOffset(groupElement(name))

private fun MemorySegment.member(layout: StructLayout, name: String): MemorySegment {
    val path = groupElement(name)
    return asSlice(layout.byteOffset(path), layout.select(path).byteSize())
}

private fun MemorySegment.writeSpan(arena: Arena, value: ByteArray) {
    val data = arena.allocate(value.size.toLong()).copyFrom(MemorySegment.ofArray(value))
    set(ADDRESS, WarehouseLayout.span.offset("data"), data)
    set(JAVA_LONG, WarehouseLayout.span.offset("size"), value.size.toLong())
}

private fun MemorySegment.writeIdentity(arena: Arena, identity: String) {
    require(identity.length in 1..MAX_IDENTITY_BYTES)
    val buffer = try {
        Charsets.UTF_8.newEncoder().encode(CharBuffer.wrap(identity))
    } catch (error: CharacterCodingException) {
        throw IllegalArgumentException("Warehouse identities must be UTF-8", error)
    }
    require(buffer.remaining() in 1..MAX_IDENTITY_BYTES)
    val bytes = ByteArray(buffer.remaining())
    buffer.get(bytes)
    writeSpan(arena, bytes)
}

private fun MemorySegment.readIdentity(): String {
    val data = get(ADDRESS, WarehouseLayout.span.offset("data"))
    val size = get(JAVA_LONG, WarehouseLayout.span.offset("size"))
    require(data.address() != 0L && size in 1L..MAX_IDENTITY_BYTES.toLong())
    return decodeUtf8(data.reinterpret(size).toArray(JAVA_BYTE))
}

private fun decodeUtf8(bytes: ByteArray): String = Charsets.UTF_8.newDecoder().decode(ByteBuffer.wrap(bytes)).toString()

private val lowerHex = HexFormat.of()

private fun MemorySegment.writeDigest(hex: String) {
    require(hex.length == 2 * DIGEST_BYTES && hex.all { it in '0'..'9' || it in 'a'..'f' })
    copyFrom(MemorySegment.ofArray(lowerHex.parseHex(hex)))
}

private fun MemorySegment.readDigest(): String = lowerHex.formatHex(toArray(JAVA_BYTE))

private fun MemorySegment.writeOrder(order: WarehouseOrder) {
    val lines = member(WarehouseLayout.order, "lines")
    for ((index, line) in listOf(order.first, order.second).withIndex()) {
        val native = lines.asSlice(index * WarehouseLayout.line.byteSize(), WarehouseLayout.line.byteSize())
        native.set(JAVA_LONG, WarehouseLayout.line.offset("sku"), line.sku)
        native.set(JAVA_LONG, WarehouseLayout.line.offset("quantity"), line.quantity)
    }
}

private fun MemorySegment.readOrder(): WarehouseOrder {
    val lines = member(WarehouseLayout.order, "lines")
    fun readLine(index: Long): WarehouseLine = with(WarehouseLayout.line) {
        val start = index * byteSize()
        WarehouseLine(lines.get(JAVA_LONG, start + offset("sku")), lines.get(JAVA_LONG, start + offset("quantity")))
    }
    return WarehouseOrder(readLine(0), readLine(1))
}

private fun MemorySegment.writeScope(skus: List<Long>) {
    require(skus.size in 1..MAX_SCOPE)
    val native = member(WarehouseLayout.scope, "skus")
    for ((index, sku) in skus.withIndex()) native.setAtIndex(JAVA_LONG, index.toLong(), sku)
    set(JAVA_INT, WarehouseLayout.scope.offset("count"), skus.size)
}

private fun MemorySegment.readScope(): List<Long> {
    val count = get(JAVA_INT, WarehouseLayout.scope.offset("count"))
    require(count in 1..MAX_SCOPE)
    val skus = member(WarehouseLayout.scope, "skus")
    return List(count) { skus.getAtIndex(JAVA_LONG, it.toLong()) }
}

private fun MemorySegment.writeGrant(arena: Arena, grant: WarehouseGrant) {
    val layout = WarehouseLayout.grant
    set(JAVA_INT, layout.offset("role"), grant.role.code)
    member(layout, "principal").writeIdentity(arena, grant.principal)
    member(layout, "invocation").writeIdentity(arena, grant.invocation)
    member(layout, "scope").writeScope(grant.scope)
}

private fun MemorySegment.writeTarget(target: WarehouseTarget) {
    val layout = WarehouseLayout.target
    set(JAVA_INT, layout.offset("role"), target.role.code)
    member(layout, "receipt_digest").writeDigest(target.receiptSha256)
    member(layout, "artifact_digest").writeDigest(target.artifactSha256)
}

private fun MemorySegment.readTarget(): WarehouseTarget = with(WarehouseLayout.target) {
    val role = get(JAVA_INT, offset("role"))
    WarehouseTarget(
        checkNotNull(WarehouseRole.entries.find { it.code == role }), member(this, "receipt_digest").readDigest(),
        member(this, "artifact_digest").readDigest(),
    )
}

private fun MemorySegment.writeIssuance(arena: Arena, issued: WarehouseIssuance) {
    require(issued.expiresNanoseconds < 1_000_000_000u)
    val layout = WarehouseLayout.issuance
    member(layout, "issuer").writeIdentity(arena, issued.issuer)
    member(layout, "issuance_id").writeIdentity(arena, issued.issuanceId)
    member(layout, "target").writeTarget(issued.target)
    member(layout, "order").writeOrder(issued.order)
    member(layout, "principal").writeIdentity(arena, issued.principal)
    member(layout, "invocation").writeIdentity(arena, issued.invocation)
    member(layout, "scope").writeScope(issued.scope)
    set(JAVA_LONG, layout.offset("expires_unix_seconds"), issued.expiresUnixSeconds)
    set(JAVA_INT, layout.offset("expires_nanoseconds"), issued.expiresNanoseconds.toInt())
}

private fun MemorySegment.readIssuance(): WarehouseIssuance = with(WarehouseLayout.issuance) {
    val nanos = get(JAVA_INT, offset("expires_nanoseconds")).toUInt()
    require(nanos < 1_000_000_000u)
    WarehouseIssuance(
        issuer = member(this, "issuer").readIdentity(),
        issuanceId = member(this, "issuance_id").readIdentity(),
        target = member(this, "target").readTarget(),
        order = member(this, "order").readOrder(),
        principal = member(this, "principal").readIdentity(),
        invocation = member(this, "invocation").readIdentity(),
        scope = member(this, "scope").readScope(),
        expiresUnixSeconds = get(JAVA_LONG, offset("expires_unix_seconds")),
        expiresNanoseconds = nanos,
    )
}

private fun MemorySegment.writeLimits(limits: WarehouseLimits) = with(WarehouseLayout.limits) {
    set(JAVA_LONG, offset("instructions"), limits.instructions.toLong())
    set(JAVA_LONG, offset("frames"), limits.frames.toLong())
    set(JAVA_LONG, offset("aggregate_slots"), limits.aggregateSlots.toLong())
    set(JAVA_LONG, offset("output_bytes"), limits.outputBytes.toLong())
}

private fun MemorySegment.writeOutcome(outcome: WarehouseOutcome) {
    val layout = WarehouseLayout.outcome
    set(JAVA_INT, layout.offset("state"), outcome.state.code)
    set(JAVA_INT, layout.offset("consumption"), outcome.consumption.code)
    set(JAVA_INT, layout.offset("rejection"), outcome.rejection?.code ?: 0)
    val receipt = outcome.receipt ?: return
    val native = member(layout, "receipt")
    native.set(JAVA_LONG, WarehouseLayout.receipt.offset("id"), receipt.id)
    native.member(WarehouseLayout.receipt, "order").writeOrder(receipt.order)
}

private fun MemorySegment.readOutcome(): WarehouseOutcome = with(WarehouseLayout.outcome) {
    val state = get(JAVA_INT, offset("state"))
    val consumption = get(JAVA_INT, offset("consumption"))
    val rejection = get(JAVA_INT, offset("rejection"))
    val native = member(this, "receipt")
    val receipt = if (state == WarehouseState.COMMITTED.code) {
        WarehouseReceipt(native.get(JAVA_LONG, WarehouseLayout.receipt.offset("id")),
                         native.member(WarehouseLayout.receipt, "order").readOrder())
    } else null
    WarehouseOutcome(
        checkNotNull(WarehouseState.entries.find { it.code == state }),
        checkNotNull(WarehouseConsumption.entries.find { it.code == consumption }),
        if (rejection == 0) null else checkNotNull(WarehouseRejection.entries.find { it.code == rejection }),
        receipt,
    )
}
