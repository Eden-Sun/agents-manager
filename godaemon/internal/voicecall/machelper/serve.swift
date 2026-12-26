import CoreAudio
import Darwin
import Foundation

final class Screen {
    let pane: String
    let socket: String
    let claude: pid_t

    init(pane: String, socket: String, claude: pid_t) {
        self.pane = pane
        self.socket = socket
        self.claude = claude
    }

    private func binary() -> String? {
        var places = [ProcessInfo.processInfo.environment["HERDR_BIN_PATH"] ?? "", "/opt/homebrew/bin/herdr", "/usr/local/bin/herdr"]
        places += (ProcessInfo.processInfo.environment["PATH"] ?? "").split(separator: ":").map { $0 + "/herdr" }
        return places.first { !$0.isEmpty && FileManager.default.isExecutableFile(atPath: $0) }
    }

    private func run(_ args: [String]) -> String? {
        guard let path = binary() else { return nil }
        let task = Process()
        task.executableURL = URL(fileURLWithPath: path)
        task.arguments = args
        var env = ProcessInfo.processInfo.environment
        env["HERDR_SOCKET_PATH"] = socket
        task.environment = env
        let pipe = Pipe()
        task.standardOutput = pipe
        task.standardError = FileHandle.nullDevice
        task.standardInput = FileHandle.nullDevice
        guard (try? task.run()) != nil else { return nil }
        let limit = DispatchWorkItem { if task.isRunning { task.terminate() } }
        DispatchQueue.global().asyncAfter(deadline: .now() + 5, execute: limit)
        let data = pipe.fileHandleForReading.readDataToEndOfFile()
        task.waitUntilExit()
        limit.cancel()
        return task.terminationStatus == 0 ? String(decoding: data, as: UTF8.self) : nil
    }

    private func holds(_ value: Any, pid: pid_t) -> Bool {
        if let map = value as? [String: Any] {
            if let found = map["pid"] as? Int, found == Int(pid) { return true }
            return map.values.contains { holds($0, pid: pid) }
        }
        if let list = value as? [Any] { return list.contains { holds($0, pid: pid) } }
        return false
    }

    func hangUp() -> String {
        guard let info = run(["pane", "process-info", "--pane", pane]),
              let object = try? JSONSerialization.jsonObject(with: Data(info.utf8)), holds(object, pid: claude) else { return "other_process" }
        guard let shown = run(["pane", "read", pane, "--lines", "14"]),
              shown.range(of: #"Call( muted)? · [^\n]*ctrl\+x h to hang up"#, options: .regularExpression) != nil else { return "no_call_shown" }
        return run(["pane", "send-keys", pane, "ctrl+x", "h"]) != nil ? "pressed" : "send_failed"
    }
}

final class Session {
    enum Phase { case hello, ready, open, stopping, lost }

    private let conn: Connection
    private let token: [UInt8]
    private var phase = Phase.hello
    private var claude: pid_t = 0
    private var saved: Saved?
    private var feed: Feed?
    private let tap = Tap()
    private var screen: Screen?
    private var connected = true
    private var lastFrame = now()
    private var phaseStart = now()
    private var reported: [String: Any] = [:]
    private var guardState = "held"
    private var keepChoice = false
    private var lostSince = 0.0
    private var nextPress = 0.0
    private var sender: DispatchSourceTimer?
    private var watcher: DispatchSourceTimer?

    init(conn: Connection, token: [UInt8]) {
        self.conn = conn
        self.token = token
    }

    func run() {
        conn.readLoop { item in DispatchQueue.main.async { self.receive(item) } }
        let timer = DispatchSource.makeTimerSource(queue: .main)
        timer.schedule(deadline: .now() + 0.1, repeating: 0.1)
        timer.setEventHandler { self.watch() }
        timer.resume()
        watcher = timer
    }

    private func finish(_ code: Int32) -> Never {
        sender?.cancel()
        tap.stop()
        feed?.stop()
        conn.flush()
        conn.close()
        exit(code)
    }

    private func bye(_ reason: String, input: String) {
        if connected { conn.control("bye", ["reason": reason, "input_restored": inputIsBack(input), "input": input]) }
        log("bye \(reason) input=\(input)")
    }

    private func receive(_ item: Incoming) {
        switch item {
        case .audio(let pcm):
            lastFrame = now()
            guard phase == .open, let feed else { return }
            _ = feed.push(pcm)
        case .control(let message):
            lastFrame = now()
            control(message)
        case .closed(let why):
            connected = false
            log("connection closed: \(why)")
            switch phase {
            case .hello, .ready: finish(why == "eof" ? 0 : 1)
            case .open, .stopping: lose()
            case .lost: break
            }
        }
    }

    private func control(_ message: [String: Any]) {
        let type = message["type"] as? String ?? ""
        switch (phase, type) {
        case (.hello, "hello"):
            let given = Array((message["token"] as? String ?? "").utf8)
            guard message["v"] as? Int == protocolVersion, sameBytes(given, token) else {
                log("hello refused")
                finish(1)
            }
            let pid = pid_t(message["claude_pid"] as? Int ?? 0)
            guard let proc = processes()[pid], proc.uid == getuid(), proc.name == "claude" else {
                conn.control("failed", ["code": "claude_not_found"])
                finish(1)
            }
            claude = pid
            phase = .ready
            phaseStart = now()
            conn.control("ready", ["v": protocolVersion, "build": buildID, "macos": macOSVersion(), "checks": checks()])
        case (.ready, "open"):
            if let pane = message["pane"] as? String, let socket = message["herdr_socket"] as? String, !pane.isEmpty, !socket.isEmpty {
                screen = Screen(pane: pane, socket: socket, claude: claude)
            }
            if let code = open() {
                conn.control("failed", ["code": code])
                log("open failed: \(code)")
                finish(1)
            }
            phase = .open
            phaseStart = now()
            conn.control("opened")
            startSending()
        case (.open, "stop"):
            phase = .stopping
            phaseStart = now()
        default:
            log("unexpected message in this state")
            if phase == .hello { finish(1) }
        }
    }

    private func open() -> String? {
        guard tapSupported() else { return "macos_too_old" }
        guard let virtual = device(uid: virtualUID), let target = device(uid: feedUID) else { return "blackhole_missing" }
        if loadSaved().map({ helperRuns($0) }) ?? false { return "call_running" }
        let before = defaultInput()
        if before != virtual, number(before, kAudioDevicePropertyDeviceIsRunningSomewhere) != 0 || !recordingPIDs().isEmpty { return "input_busy" }
        if before != virtual {
            let entry = Saved(saved_uid: deviceUID(before), virtual_uid: virtualUID, claude_pid: claude, helper_pid: getpid(), helper_started: processes()[getpid()]?.started)
            guard writeSaved(entry), startGuard() else { clearSaved(); return "error" }
            saved = entry
            guard setDefaultInput(virtual) else {
                clearSaved()
                return "input_refused"
            }
        }
        let feed = Feed(target: target)
        guard feed.start() else {
            if let saved { _ = restoreInput(saved); clearSaved() }
            return "feed_failed"
        }
        self.feed = feed
        return nil
    }

    private func startSending() {
        let timer = DispatchSource.makeTimerSource(flags: .strict, queue: DispatchQueue(label: "agm-call.send"))
        timer.schedule(deadline: .now(), repeating: .milliseconds(20), leeway: .milliseconds(1))
        let tap = self.tap
        let conn = self.conn
        timer.setEventHandler { conn.send(type: 1, tap.capture.frame()) }
        timer.resume()
        sender = timer
    }

    private func lose() {
        if phase == .lost { return }
        phase = .lost
        lostSince = now()
        nextPress = max(lostSince, lastFrame + 10)
        log("connection lost; feeding silence until Claude stops recording")
    }

    private func report(recording: Bool, stuck: Bool) {
        let state: [String: Any] = ["claude_recording": recording, "input_guard": guardState, "mic_silent": false, "stuck_recording": stuck]
        if NSDictionary(dictionary: state).isEqual(to: reported) { return }
        reported = state
        if connected { conn.control("state", state) }
        log("state recording=\(recording) guard=\(guardState) stuck=\(stuck)")
    }

    private func restore() -> String {
        guard let saved else { return inputKept }
        let result = restoreInput(saved)
        if result != inputNone {
            clearSaved()
            self.saved = nil
        }
        if inputIsBack(result) { guardState = "restored" }
        return result
    }

    private func abandon(_ reason: String) {
        guardState = "changed"
        keepChoice = true
        clearSaved()
        saved = nil
        report(recording: claudeRecords(claude), stuck: false)
        bye(reason, input: inputChanged)
        if connected || !claudeRecords(claude) { finish(0) }
        lose()
    }

    private func watch() {
        switch phase {
        case .hello:
            if now() - phaseStart > 5 { log("no hello in time"); finish(1) }
            return
        case .ready:
            if now() - phaseStart > 30 { log("no open in time"); finish(1) }
            return
        case .open, .stopping, .lost:
            break
        }
        let procs = processes()
        let family = descendants(of: claude, in: procs)
        let recording = !family.isEmpty && recordingPIDs().contains { family.contains($0) }
        if !keepChoice {
            if device(uid: virtualUID) == nil { abandon("device_lost"); return }
            if defaultInputUID() != virtualUID { abandon("input_changed"); return }
        }
        if family.isEmpty {
            let result = restore()
            report(recording: false, stuck: false)
            bye("claude_gone", input: result)
            finish(0)
        }
        feed?.keepRunning()
        _ = tap.follow(family)
        switch phase {
        case .open:
            report(recording: recording, stuck: false)
            if now() - lastFrame > 10 { lose() }
        case .stopping:
            if !recording {
                let result = restore()
                report(recording: false, stuck: false)
                bye("stopped", input: result)
                finish(0)
            }
            report(recording: true, stuck: now() - phaseStart > 3)
        case .lost:
            if !recording {
                let result = keepChoice ? inputChanged : restore()
                log("ended after connection loss, input=\(result)")
                finish(0)
            }
            if now() >= nextPress, let screen {
                let result = screen.hangUp()
                log("hang-up attempt: \(result)")
                nextPress = now() + (now() - lostSince < 60 ? 5 : 30)
            }
        case .hello, .ready:
            break
        }
    }
}

func runServe(dir: String) -> Never {
    var info = stat()
    guard stat(dir, &info) == 0, info.st_uid == getuid(), info.st_mode & 0o077 == 0 else {
        log("call directory must exist, belong to this user and be private")
        exit(2)
    }
    let tokenPath = dir + "/token"
    guard stat(tokenPath, &info) == 0, info.st_uid == getuid(), info.st_mode & 0o077 == 0,
          let raw = FileManager.default.contents(atPath: tokenPath) else {
        log("token file missing or not private")
        exit(2)
    }
    unlink(tokenPath)
    let token = Array(String(decoding: raw, as: UTF8.self).trimmingCharacters(in: .whitespacesAndNewlines).utf8)
    guard token.count >= 32 else { log("token too short"); exit(2) }
    let path = dir + "/a.sock"
    guard let server = listen(at: path) else { log("cannot listen"); exit(2) }
    for sig in [SIGHUP, SIGINT, SIGTERM] { signal(sig) { _ in _exit(1) } }
    signal(SIGPIPE, SIG_IGN)
    log("listening")
    guard let fd = acceptOne(server, within: 30) else {
        unlink(path)
        log("no connection in time")
        exit(1)
    }
    close(server)
    unlink(path)
    let session = Session(conn: Connection(fd: fd), token: token)
    session.run()
    dispatchMain()
}
