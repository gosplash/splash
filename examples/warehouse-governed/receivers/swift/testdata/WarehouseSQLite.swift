import CryptoKit
import Darwin
import Foundation
import SplashWarehouseABI
import SQLite3

private enum WarehouseSQLiteError: Error {
    case invalidRequest, wrongRequestDigest, invalidDatabase, invalidClock
    case sqlite(Int32)
}

private struct WarehouseStoredLine: Encodable {
    let sku: Int64
    let quantity: Int64
}

private func warehouseIdentity(_ span: splash_warehouse_v1_span) throws -> Data {
    guard (1...UInt64(SPLASH_WAREHOUSE_V1_MAX_IDENTITY_BYTES)).contains(span.size), let bytes = span.data else {
        throw WarehouseSQLiteError.invalidRequest
    }
    let data = Data(bytes: bytes, count: Int(span.size))
    guard String(data: data, encoding: .utf8) != nil else { throw WarehouseSQLiteError.invalidRequest }
    return data
}

private func warehouseDigestBytes(_ digest: splash_warehouse_v1_digest) -> Data {
    withUnsafeBytes(of: digest.bytes) { Data($0) }
}

private struct WarehouseBinding {
    let issuer: Data
    let issuanceID: Data
    let lines: [WarehouseStoredLine]
    let bytes: Data

    init(_ request: splash_warehouse_v1_request) throws {
        let issued = request.issuance
        let count = Int(issued.scope.count)
        guard issued.target.role == UInt32(SPLASH_WAREHOUSE_V1_ROLE_COMMIT),
              issued.expires_nanoseconds < 1_000_000_000,
              (1...Int(SPLASH_WAREHOUSE_V1_MAX_SCOPE)).contains(count) else {
            throw WarehouseSQLiteError.invalidRequest
        }
        let scope = withUnsafeBytes(of: issued.scope.skus) { storage in
            (0..<count).map { storage.loadUnaligned(fromByteOffset: $0 * MemoryLayout<Int64>.stride, as: Int64.self) }
        }
        lines = [issued.order.lines.0, issued.order.lines.1].map {
            WarehouseStoredLine(sku: $0.sku, quantity: $0.quantity)
        }
        guard scope[0] > 0, zip(scope, scope.dropFirst()).allSatisfy({ $0.0 < $0.1 }),
              lines.allSatisfy({ $0.quantity > 0 && scope.contains($0.sku) }) else {
            throw WarehouseSQLiteError.invalidRequest
        }

        issuer = try warehouseIdentity(issued.issuer)
        issuanceID = try warehouseIdentity(issued.issuance_id)
        let principal = try warehouseIdentity(issued.principal)
        let invocation = try warehouseIdentity(issued.invocation)
        // V1 uses length-prefixed UTF-8 and 64-bit big-endian fields. The callback
        // contract supplies the fixed operation and the checked issuance scope.
        var binding = Data("splash-durable-reservation-batch-v1\0".utf8)
        func append(_ number: UInt64) {
            withUnsafeBytes(of: number.bigEndian) { binding.append(contentsOf: $0) }
        }
        func appendText(_ text: Data) {
            append(UInt64(text.count))
            binding.append(text)
        }
        appendText(issuer)
        appendText(issuanceID)
        binding.append(warehouseDigestBytes(issued.target.receipt_digest))
        appendText(Data("commit".utf8))
        binding.append(warehouseDigestBytes(issued.target.artifact_digest))
        appendText(Data("inventory.reserve_batch".utf8))
        append(1)
        append(UInt64(lines.count))
        for line in lines {
            append(UInt64(line.sku))
            append(UInt64(line.quantity))
        }
        append(UInt64(scope.count))
        for sku in scope { append(UInt64(sku)) }
        appendText(principal)
        appendText(invocation)
        append(UInt64(bitPattern: issued.expires_unix_seconds))
        append(UInt64(issued.expires_nanoseconds))
        guard Data(SHA256.hash(data: binding)) == warehouseDigestBytes(request.request_digest) else {
            throw WarehouseSQLiteError.wrongRequestDigest
        }
        bytes = binding
    }

    var key: [WarehouseSQLValue] { [.bytes(issuer), .bytes(issuanceID)] }
}

private enum WarehouseSQLValue {
    case bytes(Data), integer(Int64), null
}

private func requireSQLiteOK(_ status: Int32) throws {
    guard status == SQLITE_OK else { throw WarehouseSQLiteError.sqlite(status) }
}

private struct WarehouseDecision {
    let name: String
    let receiptID: Int64?
    let rejection: UInt32

    static let shortage = Self(name: "insufficient_stock", receiptID: nil,
                               rejection: UInt32(SPLASH_WAREHOUSE_V1_INSUFFICIENT_STOCK))
    static let overflow = Self(name: "quantity_overflow", receiptID: nil,
                               rejection: UInt32(SPLASH_WAREHOUSE_V1_QUANTITY_OVERFLOW))
    static let exhausted = Self(name: "receipt_exhausted", receiptID: nil,
                                rejection: UInt32(SPLASH_WAREHOUSE_V1_RECEIPT_EXHAUSTED))
}

private struct WarehouseLedger {
    let db: OpaquePointer

    func execute(_ sql: String) throws {
        try requireSQLiteOK(sqlite3_exec(db, sql, nil, nil, nil))
    }

    func statement<T>(_ sql: String, _ values: [WarehouseSQLValue], _ run: (OpaquePointer) throws -> T) throws -> T {
        var prepared: OpaquePointer?
        try requireSQLiteOK(sqlite3_prepare_v2(db, sql, -1, &prepared, nil))
        guard let prepared else { throw WarehouseSQLiteError.invalidDatabase }
        defer { sqlite3_finalize(prepared) }
        for (index, value) in values.enumerated() {
            let parameter = Int32(index + 1)
            let status: Int32
            switch value {
            case .bytes(let bytes):
                // Bind text fields as BLOBs and cast in SQL to preserve the full UTF-8 span.
                status = bytes.withUnsafeBytes {
                    sqlite3_bind_blob(prepared, parameter, $0.baseAddress, Int32($0.count),
                                      unsafeBitCast(-1, to: sqlite3_destructor_type.self))
                }
            case .integer(let integer): status = sqlite3_bind_int64(prepared, parameter, integer)
            case .null: status = sqlite3_bind_null(prepared, parameter)
            }
            try requireSQLiteOK(status)
        }
        return try run(prepared)
    }

    func permits(_ binding: WarehouseBinding) throws -> Bool {
        try statement("""
            SELECT i.binding, d.outcome FROM issuances i LEFT JOIN decisions d USING (issuer, issuance_id)
            WHERE i.issuer = CAST(? AS TEXT) AND i.issuance_id = CAST(? AS TEXT)
            """, binding.key) { query in
            let result = sqlite3_step(query)
            if result == SQLITE_DONE { return false }
            guard result == SQLITE_ROW else { throw WarehouseSQLiteError.sqlite(result) }
            guard sqlite3_column_type(query, 1) == SQLITE_NULL, sqlite3_column_type(query, 0) == SQLITE_BLOB,
                  Int(sqlite3_column_bytes(query, 0)) == binding.bytes.count,
                  let stored = sqlite3_column_blob(query, 0) else { return false }
            return binding.bytes == Data(bytes: stored, count: binding.bytes.count)
        }
    }

    func integer(_ sql: String, _ values: [WarehouseSQLValue]) throws -> Int64? {
        try statement(sql, values) { query in
            let result = sqlite3_step(query)
            if result == SQLITE_DONE { return nil }
            guard result == SQLITE_ROW else { throw WarehouseSQLiteError.sqlite(result) }
            guard sqlite3_column_type(query, 0) == SQLITE_INTEGER else { throw WarehouseSQLiteError.invalidDatabase }
            return sqlite3_column_int64(query, 0)
        }
    }

    func change(_ sql: String, _ values: [WarehouseSQLValue]) throws {
        try statement(sql, values) { query in
            let status = sqlite3_step(query)
            guard status == SQLITE_DONE else { throw WarehouseSQLiteError.sqlite(status) }
            guard sqlite3_changes(db) == 1 else { throw WarehouseSQLiteError.invalidDatabase }
        }
    }

    func decide(_ lines: [WarehouseStoredLine]) throws -> WarehouseDecision {
        var totals: [Int64: Int64] = [:]
        for line in lines {
            let (quantity, overflow) = totals[line.sku, default: 0].addingReportingOverflow(line.quantity)
            if overflow { return .overflow }
            totals[line.sku] = quantity
        }
        for (sku, quantity) in totals {
            guard let stock = try integer("SELECT quantity FROM stock WHERE sku = ?", [.integer(sku)]),
                  stock >= quantity else { return .shortage }
        }
        guard let lastID = try integer("SELECT COALESCE(MAX(receipt_id), 0) FROM decisions", []), lastID >= 0 else {
            throw WarehouseSQLiteError.invalidDatabase
        }
        if lastID == Int64.max { return .exhausted }
        for (sku, quantity) in totals {
            try change("UPDATE stock SET quantity = quantity - ? WHERE sku = ?", [.integer(quantity), .integer(sku)])
        }
        return WarehouseDecision(name: "committed", receiptID: lastID + 1, rejection: 0)
    }

    func record(_ decision: WarehouseDecision, for binding: WarehouseBinding) throws {
        var values = binding.key + [.bytes(Data(decision.name.utf8))]
        if let receiptID = decision.receiptID {
            values += [.integer(receiptID), .bytes(try JSONEncoder().encode(binding.lines))]
        } else {
            values += [.null, .null]
        }
        try change("""
            INSERT INTO decisions (issuer, issuance_id, outcome, receipt_id, receipt_lines)
            VALUES (CAST(? AS TEXT), CAST(? AS TEXT), CAST(? AS TEXT), ?, CAST(? AS TEXT))
            """, values)
    }
}

private func warehouseIssuanceIsLive(_ issuance: splash_warehouse_v1_issuance) throws -> Bool {
    var now = timespec()
    guard clock_gettime(CLOCK_REALTIME, &now) == 0, (0..<1_000_000_000).contains(now.tv_nsec) else {
        throw WarehouseSQLiteError.invalidClock
    }
    return (Int64(now.tv_sec), UInt32(now.tv_nsec)) < (issuance.expires_unix_seconds, issuance.expires_nanoseconds)
}

/// Test-only store for the Python-provisioned fixture database in the app container.
func reserveWarehouse(database: URL, request: splash_warehouse_v1_request) throws -> splash_warehouse_v1_reply {
    let binding = try WarehouseBinding(request)
    guard database.isFileURL, !database.path.utf8.contains(0) else { throw WarehouseSQLiteError.invalidDatabase }
    var connection: OpaquePointer?
    let openStatus = sqlite3_open_v2(database.path, &connection, SQLITE_OPEN_READWRITE, nil)
    defer { if let connection { sqlite3_close(connection) } }
    try requireSQLiteOK(openStatus)
    guard let connection else { throw WarehouseSQLiteError.invalidDatabase }
    try requireSQLiteOK(sqlite3_busy_timeout(connection, 5_000))
    let ledger = WarehouseLedger(db: connection)
    try ledger.execute("PRAGMA foreign_keys = ON")
    try ledger.execute("PRAGMA synchronous = FULL")
    try ledger.execute("BEGIN IMMEDIATE")
    var committed = false
    defer { if !committed { try? ledger.execute("ROLLBACK") } }

    var reply = splash_warehouse_v1_reply()
    reply.request_digest = request.request_digest
    if try ledger.permits(binding), try warehouseIssuanceIsLive(request.issuance) {
        let decision = try ledger.decide(binding.lines)
        try ledger.record(decision, for: binding)
        reply.outcome.consumption = UInt32(SPLASH_WAREHOUSE_V1_CONSUMED)
        if let id = decision.receiptID {
            reply.outcome.state = UInt32(SPLASH_WAREHOUSE_V1_COMMITTED)
            reply.outcome.receipt = splash_warehouse_v1_receipt(id: id, order: request.issuance.order)
        } else {
            reply.outcome.state = UInt32(SPLASH_WAREHOUSE_V1_REJECTED)
            reply.outcome.rejection = decision.rejection
        }
    }
    try ledger.execute("COMMIT")
    committed = true
    return reply
}
