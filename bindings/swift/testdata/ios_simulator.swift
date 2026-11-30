import SplashVM
import Foundation
import UIKit

struct ProbeCase: Decodable {
    let name: String
    let file: String
    let instructions: UInt64?
    let aggregateSlots: UInt64?
    let outputBytes: UInt64?
    let preCanceled: Bool?
}

struct ProbeResult: Encodable {
    #if targetEnvironment(simulator)
    let target = "iphonesimulator"
    #else
    let target = "iphoneos"
    #endif
    let runID = ProcessInfo.processInfo.environment["SPLASH_PROBE_RUN_ID"]
    let name: String
    let status: UInt32
    let code: String?
    let detail: String?
    let output: Data
}

func run(_ item: ProbeCase) throws -> ProbeResult {
    let bytes = try Data(contentsOf: Bundle.main.bundleURL.appendingPathComponent(item.file))
    var limits = Limits.defaults
    limits.instructions = item.instructions ?? limits.instructions
    limits.aggregateSlots = item.aggregateSlots ?? limits.aggregateSlots
    limits.outputBytes = item.outputBytes ?? limits.outputBytes
    do {
        let instance = try ClosedApplication(artifact: bytes).instantiate(limits: limits)
        let invocation = try Invocation()
        if item.preCanceled == true { try invocation.cancel() }
        let result = instance.run(invocation)
        return ProbeResult(name: item.name, status: result.failure?.status.rawValue ?? Status.ok.rawValue,
                           code: result.failure?.code, detail: result.failure?.detail, output: result.output)
    } catch let failure as Failure {
        return ProbeResult(name: item.name, status: failure.status.rawValue, code: failure.code,
                           detail: failure.detail, output: Data())
    }
}

@main
final class ProbeApp: UIResponder, UIApplicationDelegate {
    func application(_ application: UIApplication, configurationForConnecting session: UISceneSession,
                     options: UIScene.ConnectionOptions) -> UISceneConfiguration {
        let configuration = UISceneConfiguration(name: "VM Probe", sessionRole: session.role)
        configuration.delegateClass = ProbeScene.self
        return configuration
    }
}

final class ProbeScene: UIResponder, UIWindowSceneDelegate {
    var window: UIWindow?

    func scene(_ scene: UIScene, willConnectTo _: UISceneSession, options _: UIScene.ConnectionOptions) {
        guard let windowScene = scene as? UIWindowScene else { return }
        let window = UIWindow(windowScene: windowScene)
        window.rootViewController = UIViewController()
        window.makeKeyAndVisible()
        self.window = window
        DispatchQueue.main.async {
            let documents = FileManager.default.urls(for: .documentDirectory, in: .userDomainMask)[0]
            do {
                let casesURL = Bundle.main.bundleURL.appendingPathComponent("cases.json")
                let cases = try JSONDecoder().decode([ProbeCase].self, from: Data(contentsOf: casesURL))
                let results = try cases.map(run)
                try JSONEncoder().encode(results).write(to: documents.appendingPathComponent("result.json"), options: .atomic)
            } catch {
                try? Data(String(describing: error).utf8).write(to: documents.appendingPathComponent("failure.txt"), options: .atomic)
            }
        }
    }
}
