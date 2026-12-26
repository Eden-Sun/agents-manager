import AVFoundation
import CoreAudio
import Foundation

final class Lock {
    private let raw = UnsafeMutablePointer<os_unfair_lock>.allocate(capacity: 1)
    init() { raw.initialize(to: os_unfair_lock()) }
    func with<T>(_ body: () -> T) -> T {
        os_unfair_lock_lock(raw)
        defer { os_unfair_lock_unlock(raw) }
        return body()
    }
}

func loud(_ peak: Float) -> Bool { peak > 0.003 }

final class Feed {
    private let lock = Lock()
    private var ring = [Float](repeating: 0, count: bufferedSamples)
    private var head = 0
    private var count = 0
    private var previous: Float = 0
    private var current: Float = 0
    private var position = 0.0
    private var rate = 48000.0
    private var proc: AudioDeviceIOProcID?
    private let target: AudioObjectID
    private let queue = DispatchQueue(label: "agm-call.feed", qos: .userInteractive)

    init(target: AudioObjectID) { self.target = target }

    private func nominalRate() -> Double {
        var a = address(kAudioDevicePropertyNominalSampleRate)
        var value = Float64(0)
        var size = UInt32(MemoryLayout<Float64>.size)
        AudioObjectGetPropertyData(target, &a, 0, nil, &size, &value)
        return value > 0 ? value : 48000
    }

    private func next() -> Float {
        position += sampleRate / rate
        while position >= 1 {
            position -= 1
            previous = current
            if count > 0 {
                current = ring[head]
                head = (head + 1) % bufferedSamples
                count -= 1
            } else {
                current = 0
            }
        }
        return previous + (current - previous) * Float(position)
    }

    func start() -> Bool {
        rate = nominalRate()
        var size = address(kAudioDevicePropertyBufferFrameSize)
        var frames = feedBlockFrames
        AudioObjectSetPropertyData(target, &size, 0, nil, 4, &frames)
        let status = AudioDeviceCreateIOProcIDWithBlock(&proc, target, queue) { [unowned self] _, _, _, output, _ in
            let buffers = UnsafeMutableAudioBufferListPointer(output)
            guard let first = buffers.first else { return }
            let channels = max(1, Int(first.mNumberChannels))
            let frames = Int(first.mDataByteSize) / 4 / channels
            self.lock.with {
                for frame in 0..<frames {
                    let value = self.next()
                    for buffer in buffers {
                        guard let data = buffer.mData else { continue }
                        let out = data.assumingMemoryBound(to: Float.self)
                        let width = max(1, Int(buffer.mNumberChannels))
                        for channel in 0..<width { out[frame * width + channel] = value }
                    }
                }
            }
        }
        return status == 0 && AudioDeviceStart(target, proc) == 0
    }

    func keepRunning() {
        let value = nominalRate()
        lock.with { rate = value }
    }

    func push(_ pcm: Data) -> Bool {
        var peak: Float = 0
        pcm.withUnsafeBytes { raw in
            let samples = raw.bindMemory(to: Int16.self)
            lock.with {
                for sample in samples {
                    let value = Float(Int16(littleEndian: sample)) / 32768
                    peak = max(peak, abs(value))
                    if count == bufferedSamples {
                        head = (head + 1) % bufferedSamples
                        count -= 1
                    }
                    ring[(head + count) % bufferedSamples] = value
                    count += 1
                }
            }
        }
        return loud(peak)
    }

    func stop() {
        guard let proc else { return }
        AudioDeviceStop(target, proc)
        AudioDeviceDestroyIOProcID(target, proc)
        self.proc = nil
    }
}

final class Capture {
    private let lock = Lock()
    private var samples: [Int16] = []
    private var sum: Float = 0
    private var taken = 0
    private var phase = 0.0
    private(set) var lastSound = 0.0

    func take(_ list: UnsafePointer<AudioBufferList>, rate: Double) {
        let buffers = UnsafeMutableAudioBufferListPointer(UnsafeMutablePointer(mutating: list))
        guard let first = buffers.first, first.mData != nil else { return }
        let channels = buffers.count > 1 ? buffers.count : max(1, Int(first.mNumberChannels))
        let frames = Int(first.mDataByteSize) / 4 / (buffers.count > 1 ? 1 : channels)
        var out: [Int16] = []
        out.reserveCapacity(frames)
        var peak: Float = 0
        for frame in 0..<frames {
            var mix: Float = 0
            if buffers.count > 1 {
                for buffer in buffers { if let data = buffer.mData { mix += data.assumingMemoryBound(to: Float.self)[frame] } }
            } else {
                let data = first.mData!.assumingMemoryBound(to: Float.self)
                for channel in 0..<channels { mix += data[frame * channels + channel] }
            }
            sum += mix / Float(channels)
            taken += 1
            phase += sampleRate
            if phase >= rate {
                phase -= rate
                let value = max(-1, min(1, sum / Float(taken)))
                peak = max(peak, abs(value))
                out.append(Int16(value * 32767))
                sum = 0
                taken = 0
            }
        }
        lock.with {
            samples.append(contentsOf: out)
            if samples.count > bufferedSamples { samples.removeFirst(samples.count - bufferedSamples) }
            if loud(peak) { lastSound = now() }
        }
    }

    func frame() -> Data {
        var out = [Int16](repeating: 0, count: frameSamples)
        lock.with {
            let n = min(frameSamples, samples.count)
            for i in 0..<n { out[i] = samples[i].littleEndian }
            samples.removeFirst(n)
        }
        return out.withUnsafeBufferPointer { Data(buffer: $0) }
    }

    func heard() -> Double { lock.with { lastSound } }
}

final class Tap {
    let capture = Capture()
    private var objects: [AudioObjectID] = []
    private var tap = AudioObjectID(0)
    private var aggregate = AudioObjectID(0)
    private var proc: AudioDeviceIOProcID?
    private let queue = DispatchQueue(label: "agm-call.tap")

    var running: Bool { proc != nil }

    func follow(_ pids: Set<pid_t>) -> Bool {
        var found: [AudioObjectID] = []
        for pid in pids.sorted() where pid != getpid() {
            var a = address(kAudioHardwarePropertyTranslatePIDToProcessObject)
            var value = pid
            var id = AudioObjectID(0)
            var size = UInt32(4)
            if AudioObjectGetPropertyData(systemObject, &a, UInt32(MemoryLayout<pid_t>.size), &value, &size, &id) == 0, id != 0 { found.append(id) }
        }
        if found == objects { return true }
        stop()
        objects = found
        return found.isEmpty || begin()
    }

    private func begin() -> Bool {
        guard #available(macOS 14.2, *) else { return false }
        let description = CATapDescription(stereoMixdownOfProcesses: objects)
        description.uuid = UUID()
        description.muteBehavior = .mutedWhenTapped
        description.isPrivate = true
        description.name = "agm-call"
        guard AudioHardwareCreateProcessTap(description, &tap) == 0 else { tap = 0; return false }
        var a = address(kAudioTapPropertyFormat)
        var format = AudioStreamBasicDescription()
        var size = UInt32(MemoryLayout<AudioStreamBasicDescription>.size)
        guard AudioObjectGetPropertyData(tap, &a, 0, nil, &size, &format) == 0,
              format.mFormatFlags & kAudioFormatFlagIsFloat != 0, format.mBitsPerChannel == 32, format.mSampleRate > 0 else { stop(); return false }
        let output = deviceUID(objectID(kAudioHardwarePropertyDefaultOutputDevice))
        let settings: [String: Any] = [
            kAudioAggregateDeviceNameKey: "agm-call",
            kAudioAggregateDeviceUIDKey: UUID().uuidString,
            kAudioAggregateDeviceMainSubDeviceKey: output,
            kAudioAggregateDeviceIsPrivateKey: true,
            kAudioAggregateDeviceIsStackedKey: false,
            kAudioAggregateDeviceTapAutoStartKey: true,
            kAudioAggregateDeviceSubDeviceListKey: [[kAudioSubDeviceUIDKey: output]],
            kAudioAggregateDeviceTapListKey: [[kAudioSubTapDriftCompensationKey: true, kAudioSubTapUIDKey: description.uuid.uuidString]],
        ]
        guard AudioHardwareCreateAggregateDevice(settings as CFDictionary, &aggregate) == 0 else { aggregate = 0; stop(); return false }
        let rate = format.mSampleRate
        let capture = self.capture
        guard AudioDeviceCreateIOProcIDWithBlock(&proc, aggregate, queue, { _, input, _, _, _ in capture.take(input, rate: rate) }) == 0,
              AudioDeviceStart(aggregate, proc) == 0 else { stop(); return false }
        return true
    }

    func stop() {
        if aggregate != 0 {
            if let proc {
                AudioDeviceStop(aggregate, proc)
                AudioDeviceDestroyIOProcID(aggregate, proc)
            }
            AudioHardwareDestroyAggregateDevice(aggregate)
        }
        if tap != 0, #available(macOS 14.2, *) { AudioHardwareDestroyProcessTap(tap) }
        proc = nil
        aggregate = 0
        tap = 0
        objects = []
    }
}

func microphoneCheck() -> String {
    switch AVCaptureDevice.authorizationStatus(for: .audio) {
    case .authorized: return "ok"
    case .denied, .restricted: return "missing"
    default: return "unknown"
    }
}

func checks() -> [String: String] {
    [
        "microphone": microphoneCheck(),
        "audio_capture": "unknown",
        "blackhole": device(uid: virtualUID) != nil && device(uid: feedUID) != nil ? "ok" : "missing",
        "process_tap": tapSupported() ? "ok" : "missing",
    ]
}
