#!/usr/bin/env python3
import argparse
import json
import os
import secrets
import socket
import struct
import subprocess
import sys
import time
import wave

FRAME = 960
SILENCE = bytes(FRAME)


def say(text):
    print("%.3f %s" % (time.time(), text), flush=True)


def prepare(args):
    os.makedirs(args.dir, mode=0o700, exist_ok=True)
    os.chmod(args.dir, 0o700)
    token = secrets.token_hex(32)
    for name in ("token", "client-token"):
        fd = os.open(os.path.join(args.dir, name), os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
        os.write(fd, token.encode())
        os.close(fd)
    say("prepared")


def load(path):
    with wave.open(path) as w:
        if (w.getframerate(), w.getnchannels(), w.getsampwidth()) != (24000, 1, 2):
            sys.exit("%s must be 24 kHz mono 16 bit" % path)
        data = w.readframes(w.getnframes())
    data += bytes(-len(data) % FRAME)
    return [data[i:i + FRAME] for i in range(0, len(data), FRAME)]


class Link:
    def __init__(self, path):
        end = time.time() + 15
        while not os.path.exists(path):
            if time.time() > end:
                sys.exit("no socket")
            time.sleep(0.05)
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.connect(path)
        self.seq = 0
        self.buf = b""
        self.closed = False

    def send(self, kind, payload):
        self.sock.sendall(struct.pack(">BBHI", kind, 0, len(payload), self.seq) + payload)
        self.seq += 1

    def control(self, name, **fields):
        fields["type"] = name
        self.send(2, json.dumps(fields).encode())

    def frames(self, wait):
        self.sock.settimeout(wait)
        try:
            data = self.sock.recv(65536)
            if not data:
                self.closed = True
            self.buf += data
        except (socket.timeout, BlockingIOError):
            pass
        except OSError:
            self.closed = True
        out = []
        while len(self.buf) >= 8:
            kind, flags, length, seq = struct.unpack(">BBHI", self.buf[:8])
            if len(self.buf) < 8 + length:
                break
            out.append((kind, seq, self.buf[8:8 + length]))
            self.buf = self.buf[8 + length:]
        return out

    def expect(self, wait):
        end = time.time() + wait
        while time.time() < end and not self.closed:
            for kind, seq, body in self.frames(0.1):
                if kind == 2:
                    return json.loads(body)
        return None


def peak(body):
    return max(abs(v) for v in struct.unpack("<%dh" % (len(body) // 2), body))


def run(args):
    path = os.path.join(args.dir, "client-token")
    token = open(path).read().strip()
    os.unlink(path)
    link = Link(os.path.join(args.dir, "a.sock"))
    link.control("hello", v=args.version, token="0" * 64 if args.wrong_token else token, claude_pid=args.claude_pid)
    ready = link.expect(6)
    say("after hello: %s" % (json.dumps(ready, sort_keys=True) if ready else "connection closed, no answer"))
    if not ready or ready.get("type") != "ready" or args.no_open:
        return
    link.control("open", pane=args.pane, herdr_socket=args.herdr_socket)
    opened = link.expect(10)
    say("after open: %s" % json.dumps(opened, sort_keys=True))
    if not opened or opened.get("type") != "opened":
        return
    start = time.time()
    plays = []
    for item in args.play:
        name, at = item.rsplit("@", 1)
        plays.append([float(at), load(name), name])
    if args.on_opened:
        subprocess.Popen(args.on_opened, shell=True)
    sent = got = late = 0
    last_seq = None
    sound_from = None
    sound_last = 0.0
    queue = []
    stopping = False
    stop_at = None
    tick = start
    while True:
        elapsed = time.time() - start
        if args.cut_at and elapsed >= args.cut_at:
            link.sock.close()
            say("connection cut by the client at %.1f s; frames sent %d received %d" % (elapsed, sent, got))
            return
        if not stopping and elapsed >= args.duration:
            if args.before_stop:
                subprocess.call(args.before_stop, shell=True)
            link.control("stop")
            say("stop sent")
            stopping = True
            stop_at = time.time()
        for entry in plays:
            if entry[1] and elapsed >= entry[0]:
                say("speech %s starts, %.2f s long" % (entry[2], len(entry[1]) * 0.02))
                queue = entry[1]
                entry[1] = None
                entry.append(time.time() + len(queue) * 0.02)
        try:
            while tick <= time.time():
                link.send(1, queue.pop(0) if queue else SILENCE)
                sent += 1
                tick += 0.02
        except OSError:
            say("helper no longer reads; frames sent %d received %d" % (sent, got))
            return
        for kind, seq, body in link.frames(max(0.0, min(0.02, tick - time.time()))):
            if last_seq is not None and seq != last_seq + 1:
                late += 1
            last_seq = seq
            if kind == 2:
                message = json.loads(body)
                say("helper: %s" % json.dumps(message, sort_keys=True))
                if message.get("type") == "bye":
                    say("frames sent %d received %d in %.1f s, sequence gaps %d" % (sent, got, time.time() - start, late))
                    return
                continue
            got += 1
            if peak(body) > 100:
                if sound_from is None:
                    sound_from = time.time()
                    say("claude sound starts")
                sound_last = time.time()
            elif sound_from is not None and time.time() - sound_last > 0.6:
                say("claude sound ended, %.2f s long" % (sound_last - sound_from))
                sound_from = None
        if link.closed:
            say("helper closed the connection; frames sent %d received %d" % (sent, got))
            return
        if stopping and time.time() - stop_at > 20:
            say("no bye within 20 s")
            return


def main():
    parser = argparse.ArgumentParser(description="plays the daemon's part of the agm-call contract against a helper")
    sub = parser.add_subparsers(dest="command", required=True)
    p = sub.add_parser("prepare", help="create the private call directory and its token")
    p.add_argument("--dir", required=True)
    r = sub.add_parser("run", help="connect, open the call, stream audio, stop")
    r.add_argument("--dir", required=True)
    r.add_argument("--claude-pid", type=int, required=True)
    r.add_argument("--pane", default="")
    r.add_argument("--herdr-socket", default="")
    r.add_argument("--version", type=int, default=1)
    r.add_argument("--wrong-token", action="store_true")
    r.add_argument("--no-open", action="store_true")
    r.add_argument("--play", action="append", default=[], metavar="WAV@SECONDS")
    r.add_argument("--duration", type=float, default=20)
    r.add_argument("--cut-at", type=float, default=0)
    r.add_argument("--on-opened", default="")
    r.add_argument("--before-stop", default="")
    args = parser.parse_args()
    prepare(args) if args.command == "prepare" else run(args)


if __name__ == "__main__":
    main()
