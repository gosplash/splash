import Foundation
import SplashWarehouseABI
import UIKit

private enum WarehouseProbeError: String, Error {
    case invalidArguments, invalidFile, invalidFixture, invalidDigest, invalidIdentity
    case incompatibleABI, invalidFaultCode, requestDigestMismatch, adapterFailed
}

private enum WarehouseProbeMode: String {
    case commit, lost
    case wrongPin = "wrong-pin"
    case postFault = "post-fault"
}

private struct WarehouseProbeInput: Decodable {
    struct Line: Decodable {
        let sku: Int64
        let quantity: Int64

        var native: splash_warehouse_v1_line {
            splash_warehouse_v1_line(sku: sku, quantity: quantity)
        }
    }

    struct Grant: Decodable {
        let role: String
        let principal: String
        let invocation: String
        let scope: [Int64]
    }

    struct Issued: Decodable {
        struct Target: Decodable {
            let role: String
            let receiptSha256: String
            let artifactSha256: String
        }

        struct Authorization: Decodable {
            struct Operation: Decodable {
                let name: String
                let version: Int
            }

            let operation: Operation
            let lines: [Line]
            let scope: [Int64]
            let principal: String
            let invocation: String
            let expiresUnixSeconds: Int64
            let expiresNanoseconds: UInt32
        }

        let issuer: String
        let issuanceId: String
        let target: Target
        let authorization: Authorization
    }

    let receiptPin: String
    let order: [Line]
    let grant: Grant
    let issued: Issued
    let expectedDigest: String
}

private struct WarehouseProbeResult: Encodable {
    let status: UInt32
    let state: UInt32
    let consumption: UInt32
    let rejection: UInt32
    let receipt: Int64
    let callbackCount: Int
    let code: String
    let lines: [[Int64]]

    init(status: UInt32, native: splash_warehouse_v1_result, callbackCount: Int) throws {
        self.status = status
        self.callbackCount = callbackCount
        state = native.outcome.state
        consumption = native.outcome.consumption
        rejection = native.outcome.rejection
        receipt = native.outcome.receipt.id
        let order = native.outcome.receipt.order.lines
        lines = [[order.0.sku, order.0.quantity], [order.1.sku, order.1.quantity]]
        code = try withUnsafeBytes(of: native.fault_code) { bytes in
            guard let end = bytes.firstIndex(of: 0),
                  let text = String(bytes: bytes[..<end], encoding: .utf8) else {
                throw WarehouseProbeError.invalidFaultCode
            }
            return text
        }
    }
}

private struct WarehouseProbeReport: Encodable {
    #if targetEnvironment(simulator)
    let sdk = "iphonesimulator"
    #else
    let sdk = "iphoneos"
    #endif
    let runId: String
    let fixture: String
    let mode: String
    let result: WarehouseProbeResult?
    let error: String?
}

private func fixtureFileSize(_ url: URL, limit: Int) throws -> Int {
    let values = try url.resourceValues(forKeys: [.isRegularFileKey, .isSymbolicLinkKey, .fileSizeKey])
    guard values.isRegularFile == true, values.isSymbolicLink == false,
          let size = values.fileSize, size > 0, size <= limit else {
        throw WarehouseProbeError.invalidFile
    }
    return size
}

private func readFixture(_ url: URL, limit: Int) throws -> Data {
    let expectedSize = try fixtureFileSize(url, limit: limit)
    let file = try FileHandle(forReadingFrom: url)
    defer { try? file.close() }
    var data = Data()
    while let chunk = try file.read(upToCount: min(64 * 1024, limit + 1 - data.count)), !chunk.isEmpty {
        data.append(chunk)
        guard data.count <= limit else { throw WarehouseProbeError.invalidFile }
    }
    guard data.count == expectedSize else { throw WarehouseProbeError.invalidFile }
    return data
}

private func nativeDigest(_ text: String) throws -> splash_warehouse_v1_digest {
    func digit(_ value: UInt8) throws -> UInt8 {
        switch value {
        case 48...57: return value - 48
        case 97...102: return value - 87
        default: throw WarehouseProbeError.invalidDigest
        }
    }

    let digits = Array(text.utf8)
    guard digits.count == 2 * Int(SPLASH_WAREHOUSE_V1_DIGEST_SIZE) else {
        throw WarehouseProbeError.invalidDigest
    }
    var digest = splash_warehouse_v1_digest()
    try withUnsafeMutableBytes(of: &digest.bytes) { bytes in
        for index in bytes.indices {
            bytes[index] = try digit(digits[2 * index]) << 4 | digit(digits[2 * index + 1])
        }
    }
    return digest
}

private func nativeOrder(_ lines: [WarehouseProbeInput.Line]) throws -> splash_warehouse_v1_order {
    guard lines.count == 2 else { throw WarehouseProbeError.invalidFixture }
    return splash_warehouse_v1_order(lines: (lines[0].native, lines[1].native))
}

private func nativeScope(_ skus: [Int64]) throws -> splash_warehouse_v1_scope {
    guard (1...Int(SPLASH_WAREHOUSE_V1_MAX_SCOPE)).contains(skus.count) else {
        throw WarehouseProbeError.invalidFixture
    }
    var scope = splash_warehouse_v1_scope()
    scope.count = UInt32(skus.count)
    withUnsafeMutableBytes(of: &scope.skus) { bytes in
        for (index, sku) in skus.enumerated() {
            bytes.storeBytes(of: sku, toByteOffset: index * MemoryLayout<Int64>.stride, as: Int64.self)
        }
    }
    return scope
}

private func identityBytes(_ identity: String) throws -> [UInt8] {
    let bytes = Array(identity.utf8)
    guard (1...Int(SPLASH_WAREHOUSE_V1_MAX_IDENTITY_BYTES)).contains(bytes.count) else {
        throw WarehouseProbeError.invalidIdentity
    }
    return bytes
}

private final class WarehouseProbeStore {
    let database: URL
    let expectedDigest: splash_warehouse_v1_digest
    let loseReply: Bool
    var calls = 0
    var failure: WarehouseProbeError?

    init(database: URL, expectedDigest: splash_warehouse_v1_digest, loseReply: Bool) {
        self.database = database
        self.expectedDigest = expectedDigest
        self.loseReply = loseReply
    }
}

private let reserveForProbe: splash_warehouse_v1_reserve = { context, request, reply in
    guard let context, let request, let reply else { return 1 }
    let store = Unmanaged<WarehouseProbeStore>.fromOpaque(context).takeUnretainedValue()
    store.calls += 1
    let matches = withUnsafeBytes(of: request.pointee.request_digest.bytes) { actual in
        withUnsafeBytes(of: store.expectedDigest.bytes) { expected in actual.elementsEqual(expected) }
    }
    guard matches else {
        store.failure = .requestDigestMismatch
        return 1
    }
    do {
        let decision = try reserveWarehouse(database: store.database, request: request.pointee)
        if store.loseReply, decision.outcome.state == UInt32(SPLASH_WAREHOUSE_V1_COMMITTED) {
            return 1
        }
        reply.pointee = decision
        return 0
    } catch {
        store.failure = .adapterFailed
        return 1
    }
}

private func runWarehouseProbe(in directory: URL, mode: WarehouseProbeMode) throws -> WarehouseProbeResult {
    let envelope = try readFixture(directory.appendingPathComponent("envelope.json"),
                                    limit: Int(SPLASH_WAREHOUSE_V1_MAX_ENVELOPE_BYTES))
    let invocation = try readFixture(directory.appendingPathComponent("invocation.json"), limit: 64 * 1024)
    let fixture = try JSONDecoder().decode(WarehouseProbeInput.self, from: invocation)
    let database = directory.appendingPathComponent("stock.sqlite")
    _ = try fixtureFileSize(database, limit: 16 * 1024 * 1024)

    let issued = fixture.issued
    let authorization = issued.authorization
    guard fixture.grant.role == "commit", issued.target.role == "commit",
          authorization.operation.name == "inventory.reserve_batch", authorization.operation.version == 1,
          authorization.expiresNanoseconds < 1_000_000_000 else {
        throw WarehouseProbeError.invalidFixture
    }
    let identifiers = try [fixture.grant.principal, fixture.grant.invocation, issued.issuer, issued.issuanceId,
                           authorization.principal, authorization.invocation].map(identityBytes)
    let pool = identifiers.flatMap { $0 }
    let store = try WarehouseProbeStore(database: database, expectedDigest: nativeDigest(fixture.expectedDigest),
                                        loseReply: mode == .lost)
    var input = splash_warehouse_v1_invocation()
    guard splash_warehouse_v1_abi_version() == 1,
          splash_warehouse_v1_default_limits(&input.limits) == SPLASH_WAREHOUSE_V1_OK else {
        throw WarehouseProbeError.incompatibleABI
    }
    input.receipt_pin = try nativeDigest(fixture.receiptPin)
    if mode == .wrongPin { input.receipt_pin.bytes.0 ^= 1 }
    if mode == .postFault { input.limits.output_bytes = 92 }
    input.order = try nativeOrder(fixture.order)
    let role = UInt32(SPLASH_WAREHOUSE_V1_ROLE_COMMIT)
    input.grant.role = role
    input.grant.scope = try nativeScope(fixture.grant.scope)
    input.issuance.target = try splash_warehouse_v1_target(
        role: role, receipt_digest: nativeDigest(issued.target.receiptSha256),
        artifact_digest: nativeDigest(issued.target.artifactSha256)
    )
    input.issuance.order = try nativeOrder(authorization.lines)
    input.issuance.scope = try nativeScope(authorization.scope)
    input.issuance.expires_unix_seconds = authorization.expiresUnixSeconds
    input.issuance.expires_nanoseconds = authorization.expiresNanoseconds

    var result = splash_warehouse_v1_result()
    let status = try pool.withUnsafeBufferPointer { bytes in
        guard var cursor = bytes.baseAddress else { throw WarehouseProbeError.invalidIdentity }
        let spans = identifiers.map { identifier in
            let span = splash_warehouse_v1_span(data: cursor, size: UInt64(identifier.count))
            cursor = cursor.advanced(by: identifier.count)
            return span
        }
        input.grant.principal = spans[0]
        input.grant.invocation = spans[1]
        input.issuance.issuer = spans[2]
        input.issuance.issuance_id = spans[3]
        input.issuance.principal = spans[4]
        input.issuance.invocation = spans[5]
        return envelope.withUnsafeBytes { bytes in
            input.envelope = splash_warehouse_v1_span(data: bytes.bindMemory(to: UInt8.self).baseAddress,
                                                       size: UInt64(bytes.count))
            return withExtendedLifetime(store) {
                splash_warehouse_v1_commit(&input, reserveForProbe, Unmanaged.passUnretained(store).toOpaque(), &result)
            }
        }
    }
    if let failure = store.failure { throw failure }
    return try WarehouseProbeResult(status: status, native: result, callbackCount: store.calls)
}

private func writeWarehouseReport(_ arguments: [String]) {
    guard arguments.count > 1, let nonce = UUID(uuidString: arguments[1]),
          nonce.uuidString.lowercased() == arguments[1].lowercased(),
          let documents = FileManager.default.urls(for: .documentDirectory, in: .userDomainMask).first else { return }
    let runId = arguments[1]
    let fixture = arguments.count > 2 ? arguments[2] : ""
    let mode = arguments.count > 3 ? arguments[3] : ""
    let report: WarehouseProbeReport
    do {
        guard arguments.count == 4, ["normal", "shortage", "lost", "post-fault"].contains(fixture),
              let probeMode = WarehouseProbeMode(rawValue: mode) else { throw WarehouseProbeError.invalidArguments }
        let directory = documents.appendingPathComponent("warehouse", isDirectory: true)
            .appendingPathComponent(fixture, isDirectory: true)
        let result = try runWarehouseProbe(in: directory, mode: probeMode)
        report = WarehouseProbeReport(runId: runId, fixture: fixture, mode: mode, result: result, error: nil)
    } catch {
        let code = (error as? WarehouseProbeError)?.rawValue ?? "couldNotReadFixture"
        report = WarehouseProbeReport(runId: runId, fixture: fixture, mode: mode, result: nil, error: code)
    }
    do {
        let url = documents.appendingPathComponent("warehouse-report-\(runId).json")
        try JSONEncoder().encode(report).write(to: url, options: .atomic)
    } catch {
        FileHandle.standardError.write(Data("couldNotWriteWarehouseReport\n".utf8))
    }
}

@main
final class WarehouseProbeApp: UIResponder, UIApplicationDelegate {
    func application(_ application: UIApplication, configurationForConnecting session: UISceneSession,
                     options: UIScene.ConnectionOptions) -> UISceneConfiguration {
        let configuration = UISceneConfiguration(name: "Warehouse Probe", sessionRole: session.role)
        configuration.delegateClass = WarehouseProbeScene.self
        return configuration
    }
}

final class WarehouseProbeScene: UIResponder, UIWindowSceneDelegate {
    private static var started = false
    var window: UIWindow?

    func scene(_ scene: UIScene, willConnectTo _: UISceneSession, options _: UIScene.ConnectionOptions) {
        guard let windowScene = scene as? UIWindowScene else { return }
        let window = UIWindow(windowScene: windowScene)
        window.rootViewController = UIViewController()
        window.makeKeyAndVisible()
        self.window = window
        guard !Self.started else { return }
        Self.started = true
        DispatchQueue.main.async { writeWarehouseReport(CommandLine.arguments) }
    }
}
