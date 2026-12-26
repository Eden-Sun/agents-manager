import Foundation

let usage = "usage: agm-call serve --dir <dir> | restore [--wait <seconds>] | check"
let arguments = Array(CommandLine.arguments.dropFirst())

func value(after flag: String) -> String? {
    guard let at = arguments.firstIndex(of: flag), at + 1 < arguments.count else { return nil }
    return arguments[at + 1]
}

switch arguments.first {
case "serve":
    guard let dir = value(after: "--dir") else { log(usage); exit(2) }
    runServe(dir: dir)
case "restore":
    runRestore(wait: Double(value(after: "--wait") ?? "") ?? 10)
case "check":
    let answer: [String: Any] = ["v": protocolVersion, "build": buildID, "macos": macOSVersion(), "checks": checks()]
    print(String(decoding: try! JSONSerialization.data(withJSONObject: answer, options: [.sortedKeys]), as: UTF8.self))
case "selftest":
    guard selfTest() else { exit(1) }
    print("selftest ok")
case "guard":
    guard arguments.count == 2, let helper = pid_t(arguments[1]) else { exit(2) }
    runGuard(helper: helper)
default:
    log(usage)
    exit(2)
}
