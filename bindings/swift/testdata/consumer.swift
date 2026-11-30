import Foundation
import SplashVM

private struct UsageError: Error, CustomStringConvertible {
    let description: String
}

@main
private enum Consumer {
    static func main() {
        do {
            try execute()
        } catch {
            let diagnostic = Data("\(error)\n".utf8)
            try? FileHandle.standardError.write(contentsOf: diagnostic)
            exit(1)
        }
    }

    private static func execute() throws {
        var args = CommandLine.arguments.dropFirst()
        var limits = Limits.defaults
        var canceled = false
        while let option = args.first, option.hasPrefix("--") {
            args = args.dropFirst()
            if option == "--pre-canceled" {
                canceled = true
                continue
            }
            guard let raw = args.first, let value = UInt64(raw) else {
                throw UsageError(description: "expected unsigned limit")
            }
            args = args.dropFirst()
            switch option {
            case "--max-instructions": limits.instructions = value
            case "--max-aggregate-slots": limits.aggregateSlots = value
            case "--max-output-bytes": limits.outputBytes = value
            default: throw UsageError(description: "unknown option \(option)")
            }
        }
        guard args.count == 1, let path = args.first else {
            throw UsageError(description: "expected one closed VM artifact")
        }

        let bytes = try Data(contentsOf: URL(fileURLWithPath: path))
        let instance = try ClosedApplication(artifact: bytes).instantiate(limits: limits)
        let invocation = try Invocation()
        if canceled { try invocation.cancel() }
        let result = instance.run(invocation)
        try FileHandle.standardOutput.write(contentsOf: result.output)
        if let failure = result.failure { throw failure }
    }
}
