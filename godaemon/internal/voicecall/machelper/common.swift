import CoreAudio
import Darwin
import Foundation

let protocolVersion = 1
let virtualUID = "BlackHole2ch_UID"
let feedUID = "BlackHole2ch_2_UID"
let sampleRate = 24000.0
let frameSamples = 480
let frameBytes = 960
let bufferedSamples = 4800
let feedBlockFrames: UInt32 = 64

func log(_ text: String) {
    FileHandle.standardError.write((text + "\n").data(using: .utf8)!)
}

func now() -> Double { Date().timeIntervalSince1970 }

func callRoot() -> String { NSHomeDirectory() + "/.config/agents-manager/voice-call" }
func savedPath() -> String { callRoot() + "/saved-input.json" }

struct Saved: Codable {
    var saved_uid: String
    var virtual_uid: String
    var claude_pid: Int32
    var helper_pid: Int32
}

func loadSaved() -> Saved? {
    guard let data = FileManager.default.contents(atPath: savedPath()) else { return nil }
    return try? JSONDecoder().decode(Saved.self, from: data)
}

func writeSaved(_ saved: Saved) -> Bool {
    let dir = callRoot()
    try? FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
    guard let data = try? JSONEncoder().encode(saved) else { return false }
    let tmp = savedPath() + ".\(getpid())"
    guard FileManager.default.createFile(atPath: tmp, contents: data, attributes: [.posixPermissions: 0o600]) else { return false }
    return rename(tmp, savedPath()) == 0
}

func clearSaved() { unlink(savedPath()) }

struct Proc {
    var ppid: pid_t
    var uid: uid_t
    var name: String
}

func processes() -> [pid_t: Proc] {
    var mib: [Int32] = [CTL_KERN, KERN_PROC, KERN_PROC_ALL]
    var size = 0
    guard sysctl(&mib, 3, nil, &size, nil, 0) == 0 else { return [:] }
    size += size / 8
    var list = [kinfo_proc](repeating: kinfo_proc(), count: size / MemoryLayout<kinfo_proc>.stride)
    guard sysctl(&mib, 3, &list, &size, nil, 0) == 0 else { return [:] }
    var out: [pid_t: Proc] = [:]
    for item in list.prefix(size / MemoryLayout<kinfo_proc>.stride) {
        var comm = item.kp_proc.p_comm
        let name = withUnsafeBytes(of: &comm) { String(decoding: $0.prefix { $0 != 0 }, as: UTF8.self) }
        out[item.kp_proc.p_pid] = Proc(ppid: item.kp_eproc.e_ppid, uid: item.kp_eproc.e_ucred.cr_uid, name: name)
    }
    return out
}

func descendants(of root: pid_t, in procs: [pid_t: Proc]) -> Set<pid_t> {
    guard procs[root] != nil else { return [] }
    var kids: [pid_t: [pid_t]] = [:]
    for (pid, proc) in procs { kids[proc.ppid, default: []].append(pid) }
    var all: Set<pid_t> = [root]
    var queue = [root]
    while let next = queue.popLast() {
        for kid in kids[next] ?? [] where !all.contains(kid) {
            all.insert(kid)
            queue.append(kid)
        }
    }
    return all
}

func address(_ selector: AudioObjectPropertySelector, _ scope: AudioObjectPropertyScope = kAudioObjectPropertyScopeGlobal) -> AudioObjectPropertyAddress {
    AudioObjectPropertyAddress(mSelector: selector, mScope: scope, mElement: kAudioObjectPropertyElementMain)
}

let systemObject = AudioObjectID(kAudioObjectSystemObject)

func objectID(_ selector: AudioObjectPropertySelector) -> AudioObjectID {
    var a = address(selector)
    var id = AudioObjectID(0)
    var size = UInt32(MemoryLayout<AudioObjectID>.size)
    AudioObjectGetPropertyData(systemObject, &a, 0, nil, &size, &id)
    return id
}

func objectList(_ selector: AudioObjectPropertySelector) -> [AudioObjectID] {
    var a = address(selector)
    var size: UInt32 = 0
    guard AudioObjectGetPropertyDataSize(systemObject, &a, 0, nil, &size) == 0, size > 0 else { return [] }
    var ids = [AudioObjectID](repeating: 0, count: Int(size) / MemoryLayout<AudioObjectID>.size)
    guard AudioObjectGetPropertyData(systemObject, &a, 0, nil, &size, &ids) == 0 else { return [] }
    return ids
}

func number(_ object: AudioObjectID, _ selector: AudioObjectPropertySelector) -> UInt32 {
    var a = address(selector)
    var size = UInt32(4)
    var value: UInt32 = 0
    AudioObjectGetPropertyData(object, &a, 0, nil, &size, &value)
    return value
}

func text(_ object: AudioObjectID, _ selector: AudioObjectPropertySelector) -> String {
    var a = address(selector)
    var size = UInt32(MemoryLayout<CFString?>.size)
    var value: Unmanaged<CFString>?
    guard AudioObjectGetPropertyData(object, &a, 0, nil, &size, &value) == 0 else { return "" }
    return value?.takeRetainedValue() as String? ?? ""
}

func device(uid: String) -> AudioObjectID? {
    var a = address(kAudioHardwarePropertyTranslateUIDToDevice)
    var qualifier = uid as CFString
    var id = AudioObjectID(0)
    var size = UInt32(4)
    let status = withUnsafeMutablePointer(to: &qualifier) {
        AudioObjectGetPropertyData(systemObject, &a, UInt32(MemoryLayout<CFString>.size), $0, &size, &id)
    }
    return status == 0 && id != 0 ? id : nil
}

func deviceUID(_ id: AudioObjectID) -> String { text(id, kAudioDevicePropertyDeviceUID) }
func defaultInput() -> AudioObjectID { objectID(kAudioHardwarePropertyDefaultInputDevice) }
func defaultInputUID() -> String { deviceUID(defaultInput()) }

func setDefaultInput(_ id: AudioObjectID) -> Bool {
    var a = address(kAudioHardwarePropertyDefaultInputDevice)
    var value = id
    return AudioObjectSetPropertyData(systemObject, &a, 0, nil, 4, &value) == 0 && defaultInput() == id
}

func recordingPIDs() -> [pid_t] {
    objectList(kAudioHardwarePropertyProcessObjectList)
        .filter { number($0, kAudioProcessPropertyIsRunningInput) != 0 }
        .map { pid_t(bitPattern: number($0, kAudioProcessPropertyPID)) }
}

func claudeRecords(_ claude: pid_t) -> Bool {
    let recording = recordingPIDs()
    if recording.isEmpty { return false }
    let family = descendants(of: claude, in: processes())
    return recording.contains { family.contains($0) }
}

func restoreInput(_ saved: Saved) -> Bool {
    guard defaultInputUID() == saved.virtual_uid else { return false }
    guard let old = device(uid: saved.saved_uid) else { return false }
    return setDefaultInput(old)
}

func macOSVersion() -> String {
    let v = ProcessInfo.processInfo.operatingSystemVersion
    return "\(v.majorVersion).\(v.minorVersion).\(v.patchVersion)"
}

func tapSupported() -> Bool {
    ProcessInfo.processInfo.isOperatingSystemAtLeast(OperatingSystemVersion(majorVersion: 14, minorVersion: 2, patchVersion: 0))
}
