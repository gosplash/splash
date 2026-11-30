import Foundation
import SplashVM

private struct TestFailure: Error {
    let message: String
}

private func require(_ condition: @autoclosure () -> Bool, _ message: String) throws {
    if !condition() { throw TestFailure(message: message) }
}

private func prepare(_ artifact: Data, limits: Limits = .defaults) throws -> Instance {
    var input = Data([UInt8](artifact))
    let application = try ClosedApplication(artifact: input)
    input.resetBytes(in: 0..<input.count)
    return try application.instantiate(limits: limits)
}

private let ready = Data("ready\n".utf8)

private func testDetachedOutput(_ artifact: Data) throws {
    func runAfterApplicationRelease() throws -> RunResult {
        let instance = try prepare(artifact)
        return instance.run(try Invocation())
    }
    let result = try runAfterApplicationRelease()
    try require(result.output == ready, "output after releasing application and instance changed")
    try require(result.failure == nil, "valid instance failed")
}

private func testPartialOutput(_ artifact: Data) throws {
    var limits = Limits.defaults
    limits.instructions = 4
    func runBounded() throws -> RunResult {
        try prepare(artifact, limits: limits).run(Invocation())
    }
    let result = try runBounded()
    try require(result.output == ready, "partial output did not survive the fault")
    try require(result.failure?.status == .executionFault, "expected a typed execution fault")
    try require(result.failure?.code == "SPLASH_VM_INSTRUCTION_LIMIT", "instruction limit code changed")
    try require(result.failure?.instructionCount == 4 && result.failure?.frameDepth == 1, "incorrect fault counters")

    limits = Limits.defaults
    limits.frames = 0
    let zero = try runBounded()
    try require(zero.output.isEmpty && zero.failure?.code == "SPLASH_VM_FRAME_LIMIT", "zero frame limit changed")
}

private func testInvalidLimits(_ artifact: Data) throws {
    var limits = Limits.defaults
    limits.frames = UInt64.max
    do {
        _ = try prepare(artifact, limits: limits)
        throw TestFailure(message: "out-of-range frame limit was accepted")
    } catch let failure as Failure {
        try require(failure.status == .invalidLimits, "wrong limit status")
    }
}

private func testCancellationAndReuse(_ artifact: Data) throws {
    let instance = try prepare(artifact)
    let canceled = try Invocation()
    try canceled.cancel()
    try canceled.cancel()
    let first = instance.run(canceled)
    try require(first.output.isEmpty && first.failure?.status == .canceled, "pre-canceled invocation ran")
    let repeatRun = instance.run(canceled)
    try require(repeatRun.output.isEmpty && repeatRun.failure?.status == .invocationUsed, "accepted token could be reused")

    let fresh = try Invocation()
    try canceled.cancel()
    let result = instance.run(fresh)
    try require(result.output == ready && result.failure == nil, "late cancel affected a fresh invocation")
}

private func testRejection(_ artifact: Data, status: Status) throws {
    do {
        _ = try ClosedApplication(artifact: artifact)
        throw TestFailure(message: "invalid artifact was admitted")
    } catch let failure as Failure {
        try require(failure.status == status, "wrong admission status")
    }
}

@main
private enum LifecycleTests {
    static func main() throws {
        let paths = CommandLine.arguments.dropFirst()
        try require(paths.count == 2, "expected closed and governed fixtures")
        let fixture = try Data(contentsOf: URL(fileURLWithPath: paths[1]))
        try testDetachedOutput(fixture)
        try testPartialOutput(fixture)
        try testInvalidLimits(fixture)
        try testCancellationAndReuse(fixture)
        try testRejection(Data([0]), status: .invalidArtifact)
        let governed = try Data(contentsOf: URL(fileURLWithPath: paths[2]))
        try testRejection(governed, status: .invalidArtifact)
    }
}
