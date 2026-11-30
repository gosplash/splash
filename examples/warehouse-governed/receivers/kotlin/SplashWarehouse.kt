package dev.gosplash.warehouse

import java.nio.file.Path

/** The trusted host authenticates the promotion, grant and stored issuance independently. */
class WarehouseVM private constructor(private val native: WarehouseNativeCalls) {
    companion object {
        const val MAX_ENVELOPE_BYTES = 1024 * 1024
        /** Opens a trusted shared library for the lifetime of this JVM process. */
        fun open(library: Path): WarehouseVM {
            val os = System.getProperty("os.name")
            require((os == "Mac OS X" || os == "Linux") && System.getProperty("os.arch") == "aarch64") {
                "Governed Warehouse Kotlin/JVM requires macOS or Linux arm64"
            }
            return WarehouseVM(WarehouseNativeCalls(library.toRealPath()))
        }
    }

    fun defaultLimits(): WarehouseLimits = native.defaultLimits()

    /**
     * Commit one two-line order through a synchronous store. Keep the envelope and input lists
     * unchanged until the call returns. The store receives detached request data and supplies the
     * checked outcome, including the correlation digest, from its own durable transaction.
     */
    fun commit(
        envelope: ByteArray,
        receiptPin: String,
        order: WarehouseOrder,
        grant: WarehouseGrant,
        issuance: WarehouseIssuance,
        limits: WarehouseLimits,
        store: WarehouseStore,
    ): WarehouseResult = native.commit(envelope, receiptPin, order, grant, issuance, limits, store)
}

data class WarehouseLimits(
    val instructions: ULong, val frames: ULong, val aggregateSlots: ULong, val outputBytes: ULong,
)

data class WarehouseLine(val sku: Long, val quantity: Long)
data class WarehouseOrder(val first: WarehouseLine, val second: WarehouseLine)

enum class WarehouseRole(val code: Int) {
    UNSPECIFIED(0), COMMIT(1),
}

data class WarehouseGrant(
    val role: WarehouseRole, val principal: String, val invocation: String, val scope: List<Long>,
)

/** Digests use exactly 64 lowercase hexadecimal characters. */
data class WarehouseTarget(
    val role: WarehouseRole, val receiptSha256: String, val artifactSha256: String,
)

data class WarehouseIssuance(
    val issuer: String,
    val issuanceId: String,
    val target: WarehouseTarget,
    val order: WarehouseOrder,
    val principal: String,
    val invocation: String,
    val scope: List<Long>,
    val expiresUnixSeconds: Long,
    val expiresNanoseconds: UInt,
)

data class WarehouseRequest(val issuance: WarehouseIssuance, val requestDigest: String)

enum class WarehouseState(val code: Int) {
    NO_DISPATCH(0), COMMITTED(1), REJECTED(2), UNKNOWN(3),
}

enum class WarehouseConsumption(val code: Int) {
    UNCONSUMED(0), CONSUMED(1), UNKNOWN(2),
}

enum class WarehouseRejection(val code: Int) {
    INSUFFICIENT_STOCK(1), QUANTITY_OVERFLOW(2), RECEIPT_EXHAUSTED(3),
}

data class WarehouseReceipt(val id: Long, val order: WarehouseOrder)

data class WarehouseOutcome(
    val state: WarehouseState,
    val consumption: WarehouseConsumption,
    val rejection: WarehouseRejection? = null,
    val receipt: WarehouseReceipt? = null,
)

data class WarehouseReply(val requestDigest: String, val outcome: WarehouseOutcome)

/** A thrown exception supplies no durable facts. Reconcile by issuer and issuance ID. */
fun interface WarehouseStore {
    fun reserve(request: WarehouseRequest): WarehouseReply
}

enum class WarehouseStatus(val code: Int) {
    OK(0), INVALID_ARGUMENT(1), INVALID_ARTIFACT(2), INVALID_LIMITS(3), EXECUTION_FAULT(4),
}

/** A validated durable outcome can accompany a VM fault. */
data class WarehouseResult(val status: WarehouseStatus, val outcome: WarehouseOutcome, val faultCode: String?)
