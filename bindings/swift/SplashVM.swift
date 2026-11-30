import CSplashVM
import Foundation

/// The stable status returned by the closed VM's C ABI.
public struct Status: RawRepresentable, Equatable, Sendable {
    public let rawValue: UInt32

    public init(rawValue: UInt32) {
        self.rawValue = rawValue
    }

    public static let ok = Status(rawValue: UInt32(SPLASH_VM_V1_OK))
    public static let invalidArgument = Status(rawValue: UInt32(SPLASH_VM_V1_INVALID_ARGUMENT))
    public static let invalidArtifact = Status(rawValue: UInt32(SPLASH_VM_V1_INVALID_ARTIFACT))
    public static let invalidLimits = Status(rawValue: UInt32(SPLASH_VM_V1_INVALID_LIMITS))
    public static let invalidHandle = Status(rawValue: UInt32(SPLASH_VM_V1_INVALID_HANDLE))
    public static let busy = Status(rawValue: UInt32(SPLASH_VM_V1_BUSY))
    public static let invocationUsed = Status(rawValue: UInt32(SPLASH_VM_V1_INVOCATION_USED))
    public static let canceled = Status(rawValue: UInt32(SPLASH_VM_V1_CANCELED))
    public static let executionFault = Status(rawValue: UInt32(SPLASH_VM_V1_EXECUTION_FAULT))
    public static let handleExhausted = Status(rawValue: UInt32(SPLASH_VM_V1_HANDLE_EXHAUSTED))
}

/// Per-run limits. Zero grants zero units of the resource.
public struct Limits: Equatable, Sendable {
    public var instructions: UInt64
    public var frames: UInt64
    public var aggregateSlots: UInt64
    public var outputBytes: UInt64

    public init(instructions: UInt64, frames: UInt64, aggregateSlots: UInt64, outputBytes: UInt64) {
        self.instructions = instructions
        self.frames = frames
        self.aggregateSlots = aggregateSlots
        self.outputBytes = outputBytes
    }

    public static let defaults: Limits = {
        var limits = splash_vm_v1_limits()
        precondition(splash_vm_v1_default_limits(&limits) == Status.ok.rawValue)
        return Limits(
            instructions: limits.instructions, frames: limits.frames,
            aggregateSlots: limits.aggregate_slots, outputBytes: limits.output_bytes
        )
    }()

    fileprivate var native: splash_vm_v1_limits {
        splash_vm_v1_limits(
            instructions: instructions, frames: frames,
            aggregate_slots: aggregateSlots, output_bytes: outputBytes
        )
    }
}

/// A copied diagnostic. Code and counters describe an execution fault when available.
public struct Failure: Error, CustomStringConvertible, Sendable {
    public let status: Status
    public let code: String?
    public let detail: String?
    public let instructionCount: UInt64
    public let frameDepth: UInt64

    fileprivate init(status: UInt32, result: splash_vm_v1_result = splash_vm_v1_result()) {
        self.status = Status(rawValue: status)
        code = result.code.map { String(cString: $0) }
        detail = result.detail.map { String(cString: $0) }
        instructionCount = result.instruction_count
        frameDepth = result.frame_depth
    }

    public var description: String {
        if let code, let detail { return "\(code): \(detail)" }
        return code ?? detail ?? "Splash status \(status.rawValue)"
    }
}

/// Output and any failure from a run. Output includes completed writes before a failure.
public struct RunResult: Sendable {
    public let output: Data
    public let failure: Failure?
}

/// A validated closed artifact. The native application is released when its last reference goes away.
public final class ClosedApplication: Sendable {
    private let handle: UInt64

    public init(artifact: Data) throws {
        var application: UInt64 = 0
        var result = splash_vm_v1_result()
        defer { splash_vm_v1_result_dispose(&result) }
        let status = artifact.withUnsafeBytes { bytes in
            splash_vm_v1_application_load(
                bytes.bindMemory(to: UInt8.self).baseAddress, UInt64(bytes.count), &application, &result
            )
        }
        guard status == Status.ok.rawValue else { throw Failure(status: status, result: result) }
        handle = application
    }

    deinit {
        _ = splash_vm_v1_handle_release(handle)
    }

    /// Creates an isolated runtime that can outlive this application.
    public func instantiate(limits: Limits = .defaults) throws -> Instance {
        var instance: UInt64 = 0
        var result = splash_vm_v1_result()
        defer { splash_vm_v1_result_dispose(&result) }
        let status = withExtendedLifetime(self) {
            splash_vm_v1_instance_create(handle, limits.native, &instance, &result)
        }
        guard status == Status.ok.rawValue else { throw Failure(status: status, result: result) }
        return Instance(handle: instance)
    }
}

/// A one-shot cancellation token. An accepted run consumes it.
public final class Invocation: Sendable {
    fileprivate let handle: UInt64

    public init() throws {
        var invocation: UInt64 = 0
        let status = splash_vm_v1_invocation_create(&invocation)
        guard status == Status.ok.rawValue else { throw Failure(status: status) }
        handle = invocation
    }

    deinit {
        _ = splash_vm_v1_handle_release(handle)
    }

    /// Signals cancellation before or during a run. Repeated signals are harmless.
    public func cancel() throws {
        let status = withExtendedLifetime(self) { splash_vm_v1_invocation_cancel(handle) }
        guard status == Status.ok.rawValue else { throw Failure(status: status) }
    }
}

/// A reusable runtime. Each instance accepts one active run at a time.
public final class Instance: Sendable {
    private let handle: UInt64

    fileprivate init(handle: UInt64) {
        self.handle = handle
    }

    deinit {
        _ = splash_vm_v1_handle_release(handle)
    }

    /// Runs main synchronously and copies output and diagnostics into Swift storage.
    /// An overlapping run reports busy and preserves its fresh invocation token.
    public func run(_ invocation: Invocation) -> RunResult {
        var result = splash_vm_v1_result()
        defer { splash_vm_v1_result_dispose(&result) }
        let status = withExtendedLifetime((self, invocation)) {
            splash_vm_v1_instance_run(handle, invocation.handle, &result)
        }
        let output = result.output.map { Data(bytes: $0, count: Int(result.output_len)) } ?? Data()
        let failure = status == Status.ok.rawValue ? nil : Failure(status: status, result: result)
        return RunResult(output: output, failure: failure)
    }
}
