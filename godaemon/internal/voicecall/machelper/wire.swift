import Darwin
import Foundation

enum Incoming {
    case audio(Data)
    case control([String: Any])
    case closed(String)
}

final class Connection {
    let fd: Int32
    private let out = DispatchQueue(label: "agm-call.out")
    private var sequence: UInt32 = 0
    private var broken = false

    init(fd: Int32) {
        self.fd = fd
        var on: Int32 = 1
        setsockopt(fd, SOL_SOCKET, SO_NOSIGPIPE, &on, socklen_t(MemoryLayout<Int32>.size))
        var limit = timeval(tv_sec: 2, tv_usec: 0)
        setsockopt(fd, SOL_SOCKET, SO_SNDTIMEO, &limit, socklen_t(MemoryLayout<timeval>.size))
    }

    func send(type: UInt8, _ payload: Data) {
        out.async {
            if self.broken { return }
            var frame = Data([type, 0, UInt8(payload.count >> 8), UInt8(payload.count & 0xff)])
            let seq = self.sequence
            self.sequence &+= 1
            frame.append(contentsOf: [UInt8(seq >> 24), UInt8((seq >> 16) & 0xff), UInt8((seq >> 8) & 0xff), UInt8(seq & 0xff)])
            frame.append(payload)
            frame.withUnsafeBytes { raw in
                var sent = 0
                while sent < raw.count {
                    let n = write(self.fd, raw.baseAddress! + sent, raw.count - sent)
                    if n <= 0 { self.broken = true; return }
                    sent += n
                }
            }
        }
    }

    func control(_ name: String, _ fields: [String: Any] = [:]) {
        var all = fields
        all["type"] = name
        guard let data = try? JSONSerialization.data(withJSONObject: all, options: [.sortedKeys]) else { return }
        send(type: 2, data)
    }

    func flush() { out.sync {} }

    func close() {
        out.sync { self.broken = true }
        shutdown(fd, SHUT_RDWR)
    }

    private func readExact(_ count: Int) -> Data? {
        var data = Data(count: count)
        var got = 0
        while got < count {
            let n = data.withUnsafeMutableBytes { read(fd, $0.baseAddress! + got, count - got) }
            if n <= 0 { return nil }
            got += n
        }
        return data
    }

    func readLoop(_ deliver: @escaping (Incoming) -> Void) {
        Thread.detachNewThread {
            while true {
                guard let head = self.readExact(8) else { deliver(.closed("eof")); return }
                let length = Int(head[2]) << 8 | Int(head[3])
                if head[1] != 0 { deliver(.closed("bad_flags")); return }
                if head[0] == 1 {
                    guard length == frameBytes, let body = self.readExact(length) else { deliver(.closed("bad_audio")); return }
                    deliver(.audio(body))
                } else if head[0] == 2 {
                    guard length <= 4096, let body = self.readExact(length),
                          let object = try? JSONSerialization.jsonObject(with: body) as? [String: Any] else { deliver(.closed("bad_control")); return }
                    deliver(.control(object))
                } else {
                    deliver(.closed("bad_type"))
                    return
                }
            }
        }
    }
}

func listen(at path: String) -> Int32? {
    let fd = socket(AF_UNIX, SOCK_STREAM, 0)
    guard fd >= 0 else { return nil }
    var addr = sockaddr_un()
    addr.sun_family = sa_family_t(AF_UNIX)
    let bytes = Array(path.utf8)
    guard bytes.count < MemoryLayout.size(ofValue: addr.sun_path) else { return nil }
    withUnsafeMutableBytes(of: &addr.sun_path) { $0.copyBytes(from: bytes) }
    unlink(path)
    let old = umask(0o177)
    let bound = withUnsafePointer(to: &addr) {
        $0.withMemoryRebound(to: sockaddr.self, capacity: 1) { bind(fd, $0, socklen_t(MemoryLayout<sockaddr_un>.size)) }
    }
    umask(old)
    guard bound == 0, Darwin.listen(fd, 1) == 0 else { return nil }
    return fd
}

func acceptOne(_ server: Int32, within seconds: Int32) -> Int32? {
    var item = pollfd(fd: server, events: Int16(POLLIN), revents: 0)
    guard poll(&item, 1, seconds * 1000) > 0 else { return nil }
    let fd = accept(server, nil, nil)
    guard fd >= 0 else { return nil }
    var uid: uid_t = 0
    var gid: gid_t = 0
    guard getpeereid(fd, &uid, &gid) == 0, uid == getuid() else { Darwin.close(fd); return nil }
    return fd
}

func sameBytes(_ a: [UInt8], _ b: [UInt8]) -> Bool {
    guard a.count == b.count else { return false }
    var diff: UInt8 = 0
    for i in 0..<a.count { diff |= a[i] ^ b[i] }
    return diff == 0
}
