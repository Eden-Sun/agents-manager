#!/usr/bin/env python3
import hashlib
import json
import os
import stat
import sys
import time

BASE_NS = 978307200 * 10**9
SPAN_NS = 315360000 * 10**9
CLOCK_SLACK_NS = 60 * 10**9


def stamp(data):
    return BASE_NS + int.from_bytes(hashlib.sha256(data).digest()[:8], "big") % SPAN_NS


def read_file(path):
    with open(path, "rb") as f:
        return f.read()


def read_dir(path):
    with os.scandir(path) as it:
        entries = sorted((e.name, e.is_dir(follow_symlinks=False)) for e in it)
    return "\0".join(f"{int(d)}{n}" for n, d in entries).encode("utf-8", "surrogateescape")


def normalize(path, st, read):
    data = read(path)
    want = stamp(data)
    if st.st_mtime_ns != want:
        os.utime(path, ns=(st.st_atime_ns, want))
        if stamp(read(path)) != want:
            os.utime(path)
    st = os.lstat(path)
    return [path, read is read_dir, st.st_size, st.st_mtime_ns, hashlib.sha256(data).hexdigest()]


def fail(error):
    raise error


def stamp_tree(root, manifest):
    if not os.path.isdir(root) or os.path.islink(root):
        raise OSError(f"{root} is not a plain directory")
    started = time.time_ns()
    rows = []
    for top, dirs, files in os.walk(root, topdown=False, onerror=fail):
        for name in dirs + files:
            path = os.path.join(top, name)
            if os.path.islink(path):
                raise OSError(f"symlink below the module, its target is not stamped: {path}")
        for name in files:
            path = os.path.join(top, name)
            st = os.lstat(path)
            if stat.S_ISREG(st.st_mode):
                rows.append(normalize(path, st, read_file))
        rows.append(normalize(top, os.lstat(top), read_dir))
    with open(manifest, "w", encoding="utf-8") as f:
        json.dump({"started": started, "rows": rows}, f)


def verify(manifest):
    with open(manifest, encoding="utf-8") as f:
        data = json.load(f)
    if not data["rows"]:
        raise ValueError("empty manifest")
    bad = []
    for path, is_dir, size, mtime, digest in data["rows"]:
        try:
            st = os.lstat(path)
        except FileNotFoundError:
            continue
        plain = stat.S_ISDIR(st.st_mode) if is_dir else stat.S_ISREG(st.st_mode)
        same = plain and (is_dir or st.st_size == size)
        same = same and hashlib.sha256((read_dir if is_dir else read_file)(path)).hexdigest() == digest
        if not same and (st.st_mtime_ns == mtime or st.st_mtime_ns < data["started"] - CLOCK_SLACK_NS):
            bad.append(path)
    return bad


def main(args):
    if len(args) == 2 and args[0] != "--verify":
        stamp_tree(args[0], args[1])
        return 0
    if len(args) == 2:
        bad = verify(args[1])
        for path in bad[:5]:
            print(f"go-test-mtimes: changed during the run but carries an old mtime: {path}", file=sys.stderr)
        return 1 if bad else 0
    print("usage: go-test-mtimes.py <module dir> <manifest> | --verify <manifest>", file=sys.stderr)
    return 2


if __name__ == "__main__":
    try:
        sys.exit(main(sys.argv[1:]))
    except (OSError, ValueError, KeyError, TypeError) as e:
        print(f"go-test-mtimes: {e}", file=sys.stderr)
        sys.exit(1)
