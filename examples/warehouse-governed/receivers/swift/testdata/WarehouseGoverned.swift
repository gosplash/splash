import Foundation
import SplashWarehouseABI

enum ProbeError: Error {
    case invalidArguments, invalidDigest, invalidAdapterReply
}

struct Line: Codable {
    let sku: Int64
    let quantity: Int64

    init(_ line: splash_warehouse_v1_line) {
        sku = line.sku
        quantity = line.quantity
    }

    var native: splash_warehouse_v1_line {
        splash_warehouse_v1_line(sku: sku, quantity: quantity)
    }
}

struct Target: Encodable {
    let role = "commit"
    let receiptSha256: String
    let artifactSha256: String
}

struct Authorization: Encodable {
    struct Operation: Encodable {
        let name = "inventory.reserve_batch"
        let version = 1
    }

    let operation = Operation()
    let lines: [Line]
    let scope: [Int64]
    let principal: String
    let invocation: String
    let expiresUnixSeconds: Int64
    let expiresNanoseconds: UInt32
}

struct IssuedRequest: Encodable {
    let issuer: String
    let issuanceId: String
    let target: Target
    let authorization: Authorization
}

struct AdapterReply: Decodable {
    struct Decision: Decodable {
        struct Receipt: Decodable {
            let id: Int64
            let lines: [Line]
        }

        let outcome: String
        let receipt: Receipt?
    }

    let requestDigest: String
    let state: String
    let consumption: String
    let result: Decision?
}

func nativeDigest(_ text: String) throws -> splash_warehouse_v1_digest {
    let digits = Array(text.utf8)
    guard digits.count == 64 else { throw ProbeError.invalidDigest }
    var digest = splash_warehouse_v1_digest()
    try withUnsafeMutableBytes(of: &digest.bytes) { bytes in
        for index in bytes.indices {
            let pair = digits[(2 * index)..<(2 * index + 2)]
            guard let byte = UInt8(String(decoding: pair, as: UTF8.self), radix: 16) else {
                throw ProbeError.invalidDigest
            }
            bytes[index] = byte
        }
    }
    return digest
}

func digestHex(_ value: splash_warehouse_v1_digest) -> String {
    withUnsafeBytes(of: value.bytes) { bytes in
        bytes.map { String(format: "%02x", $0) }.joined()
    }
}

func decodeSpan(_ span: splash_warehouse_v1_span) -> String {
    String(decoding: UnsafeBufferPointer(start: span.data, count: Int(span.size)), as: UTF8.self)
}

func nativeScope(_ skus: [Int64]) -> splash_warehouse_v1_scope {
    var scope = splash_warehouse_v1_scope()
    scope.count = UInt32(skus.count)
    withUnsafeMutableBytes(of: &scope.skus) { bytes in
        for (i, sku) in skus.enumerated() {
            bytes.storeBytes(of: sku, toByteOffset: i * MemoryLayout<Int64>.stride, as: Int64.self)
        }
    }
    return scope
}

final class Store {
    let python: String
    let adapter: String
    let database: String
    let expectedDigest: String
    let loseReply: Bool
    var calls = 0

    init(python: String, adapter: String, database: String, expectedDigest: String, loseReply: Bool) {
        self.python = python
        self.adapter = adapter
        self.database = database
        self.expectedDigest = expectedDigest
        self.loseReply = loseReply
    }

    func reserve(_ request: splash_warehouse_v1_request) throws -> splash_warehouse_v1_reply {
        calls += 1
        guard digestHex(request.request_digest) == expectedDigest else { throw ProbeError.invalidDigest }
        let issued = request.issuance
        let scope = withUnsafeBytes(of: issued.scope.skus) { bytes in
            Array(bytes.bindMemory(to: Int64.self).prefix(Int(issued.scope.count)))
        }
        let body = IssuedRequest(
            issuer: decodeSpan(issued.issuer),
            issuanceId: decodeSpan(issued.issuance_id),
            target: Target(receiptSha256: digestHex(issued.target.receipt_digest),
                           artifactSha256: digestHex(issued.target.artifact_digest)),
            authorization: Authorization(lines: [Line(issued.order.lines.0), Line(issued.order.lines.1)], scope: scope,
                                         principal: decodeSpan(issued.principal), invocation: decodeSpan(issued.invocation),
                                         expiresUnixSeconds: issued.expires_unix_seconds,
                                         expiresNanoseconds: issued.expires_nanoseconds)
        )
        let action = Process()
        let input = Pipe()
        let output = Pipe()
        action.executableURL = URL(fileURLWithPath: python)
        action.arguments = ["-B", adapter, "reserve", database]
        action.environment = ["PATH": ""]
        action.standardInput = input
        action.standardOutput = output
        let payload = try JSONEncoder().encode(body)
        try action.run()
        try input.fileHandleForWriting.write(contentsOf: payload)
        try input.fileHandleForWriting.close()
        let response = output.fileHandleForReading.readDataToEndOfFile()
        action.waitUntilExit()
        guard action.terminationStatus == 0, response.count <= 8192 else { throw ProbeError.invalidAdapterReply }
        let parsed = try JSONDecoder().decode(AdapterReply.self, from: response)
        var reply = splash_warehouse_v1_reply()
        reply.request_digest = try nativeDigest(parsed.requestDigest)
        switch (parsed.state, parsed.consumption, parsed.result?.outcome) {
        case ("no_dispatch", "unconsumed", nil):
            break
        case ("committed", "consumed", "committed"):
            guard let receipt = parsed.result?.receipt, receipt.lines.count == 2 else {
                throw ProbeError.invalidAdapterReply
            }
            reply.outcome.state = UInt32(SPLASH_WAREHOUSE_V1_COMMITTED)
            reply.outcome.consumption = UInt32(SPLASH_WAREHOUSE_V1_CONSUMED)
            reply.outcome.receipt = splash_warehouse_v1_receipt(
                id: receipt.id, order: splash_warehouse_v1_order(lines: (receipt.lines[0].native, receipt.lines[1].native))
            )
        case ("rejected", "consumed", "insufficient_stock"):
            guard parsed.result?.receipt == nil else { throw ProbeError.invalidAdapterReply }
            reply.outcome.state = UInt32(SPLASH_WAREHOUSE_V1_REJECTED)
            reply.outcome.consumption = UInt32(SPLASH_WAREHOUSE_V1_CONSUMED)
            reply.outcome.rejection = UInt32(SPLASH_WAREHOUSE_V1_INSUFFICIENT_STOCK)
        default:
            throw ProbeError.invalidAdapterReply
        }
        return reply
    }
}

let reserve: splash_warehouse_v1_reserve = { context, request, reply in
    guard let context, let request, let reply else { return 1 }
    let store = Unmanaged<Store>.fromOpaque(context).takeUnretainedValue()
    do {
        let decision = try store.reserve(request.pointee)
        if store.loseReply { return 1 }
        reply.pointee = decision
        return 0
    } catch {
        FileHandle.standardError.write(Data("\(error)\n".utf8))
        return 1
    }
}

func run(_ args: [String]) throws {
    guard args.count == 9, splash_warehouse_v1_abi_version() == 1 else { throw ProbeError.invalidArguments }
    let envelope = try Data(contentsOf: URL(fileURLWithPath: args[1]))
    let pin = try nativeDigest(args[2])
    let artifact = try nativeDigest(args[3])
    let mode = args[8]
    guard ["commit", "lost", "post-fault"].contains(mode) else { throw ProbeError.invalidArguments }
    let store = Store(python: args[5], adapter: args[6], database: args[7],
                      expectedDigest: args[4], loseReply: mode == "lost")
    let identifiers = ["warehouse-operator", "commit-order-1", "warehouse-supervisor", "order-1"].map { Array($0.utf8) }
    let pool = identifiers.flatMap { $0 }
    var input = splash_warehouse_v1_invocation()
    guard splash_warehouse_v1_default_limits(&input.limits) == SPLASH_WAREHOUSE_V1_OK else {
        throw ProbeError.invalidArguments
    }
    if mode == "post-fault" {
        // The independent first-order transcript needs 93 bytes.
        input.limits.output_bytes = 92
    }
    let role = UInt32(SPLASH_WAREHOUSE_V1_ROLE_COMMIT)
    input.receipt_pin = pin
    input.order = splash_warehouse_v1_order(lines: (
        splash_warehouse_v1_line(sku: 2307, quantity: 3), splash_warehouse_v1_line(sku: 1412, quantity: 4)
    ))
    input.grant.role = role
    input.grant.scope = nativeScope([2307, 1412])
    input.issuance.target = splash_warehouse_v1_target(role: role, receipt_digest: pin, artifact_digest: artifact)
    input.issuance.order = input.order
    input.issuance.scope = nativeScope([1412, 2307])
    input.issuance.expires_unix_seconds = 2_000_000_000

    var result = splash_warehouse_v1_result()
    let status = pool.withUnsafeBufferPointer { identities in
        var start = identities.baseAddress!
        let spans = identifiers.map { bytes in
            let span = splash_warehouse_v1_span(data: start, size: UInt64(bytes.count))
            start = start.advanced(by: bytes.count)
            return span
        }
        input.grant.principal = spans[0]
        input.grant.invocation = spans[1]
        input.issuance.issuer = spans[2]
        input.issuance.issuance_id = spans[3]
        input.issuance.principal = spans[0]
        input.issuance.invocation = spans[1]
        return envelope.withUnsafeBytes { bytes in
            input.envelope = splash_warehouse_v1_span(data: bytes.bindMemory(to: UInt8.self).baseAddress,
                                                       size: UInt64(bytes.count))
            return withExtendedLifetime(store) {
                splash_warehouse_v1_commit(&input, reserve, Unmanaged.passUnretained(store).toOpaque(), &result)
            }
        }
    }
    let code = withUnsafeBytes(of: result.fault_code) { raw in String(decoding: raw.prefix { $0 != 0 }, as: UTF8.self) }
    let receipt = result.outcome.receipt
    let report: [String: Any] = [
        "status": status, "state": result.outcome.state, "consumption": result.outcome.consumption,
        "rejection": result.outcome.rejection, "receipt": receipt.id, "callbackCount": store.calls, "code": code,
        "lines": [[receipt.order.lines.0.sku, receipt.order.lines.0.quantity],
                  [receipt.order.lines.1.sku, receipt.order.lines.1.quantity]]
    ]
    FileHandle.standardOutput.write(try JSONSerialization.data(withJSONObject: report, options: [.sortedKeys]))
    FileHandle.standardOutput.write(Data([10]))
}

do {
    try run(CommandLine.arguments)
} catch {
    FileHandle.standardError.write(Data("\(error)\n".utf8))
    exit(1)
}
