import Darwin
import Foundation

func startGuard() -> Bool {
    guard let path = Bundle.main.executablePath else { return false }
    var attr: posix_spawnattr_t?
    posix_spawnattr_init(&attr)
    posix_spawnattr_setflags(&attr, Int16(POSIX_SPAWN_SETSID))
    var actions: posix_spawn_file_actions_t?
    posix_spawn_file_actions_init(&actions)
    for fd in 0...2 { posix_spawn_file_actions_addopen(&actions, Int32(fd), "/dev/null", O_RDWR, 0) }
    let args = [path, "guard", String(getpid())]
    var argv: [UnsafeMutablePointer<CChar>?] = args.map { strdup($0) } + [nil]
    var pid: pid_t = 0
    let status = posix_spawn(&pid, path, &actions, &attr, &argv, environ)
    for item in argv { free(item) }
    posix_spawn_file_actions_destroy(&actions)
    posix_spawnattr_destroy(&attr)
    return status == 0
}

func runGuard(helper: pid_t) -> Never {
    for sig in [SIGHUP, SIGINT, SIGTERM, SIGPIPE] { signal(sig, SIG_IGN) }
    while true {
        usleep(200_000)
        guard let saved = loadSaved(), saved.helper_pid == helper else { exit(0) }
        if helperRuns(saved) { continue }
        if claudeRecords(saved.claude_pid) { continue }
        if restoreInput(saved) == inputNone {
            usleep(1_800_000)
            continue
        }
        clearSaved()
        exit(0)
    }
}

func runRestore(wait: Double) -> Never {
    func answer(_ fields: [String: Any], _ code: Int32) -> Never {
        let data = try! JSONSerialization.data(withJSONObject: fields, options: [.sortedKeys])
        print(String(decoding: data, as: UTF8.self))
        exit(code)
    }
    guard let saved = loadSaved() else { answer(["restored": false, "reason": "nothing_saved", "default_input": defaultInputUID()], 0) }
    if helperRuns(saved) { answer(["restored": false, "reason": "helper_running"], 4) }
    let end = now() + wait
    while claudeRecords(saved.claude_pid) {
        if now() > end { answer(["restored": false, "reason": "still_recording"], 3) }
        usleep(200_000)
    }
    if defaultInputUID() != saved.virtual_uid {
        clearSaved()
        answer(["restored": false, "reason": "input_changed", "default_input": defaultInputUID()], 0)
    }
    let result = restoreInput(saved)
    let ok = inputIsBack(result)
    if ok { clearSaved() }
    answer(["restored": ok, "reason": ok ? "restored" : "no_input_device", "input": result, "default_input": defaultInputUID()], ok ? 0 : 5)
}
