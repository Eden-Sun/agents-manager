#!/usr/bin/env python3
import hashlib
import os
import stat
import sys

BASE_NS = 978307200 * 10**9
SPAN_NS = 315360000 * 10**9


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
    want = stamp(read(path))
    if st.st_mtime_ns == want:
        return 0
    os.utime(path, ns=(st.st_atime_ns, want))
    if stamp(read(path)) != want:
        os.utime(path)
    return 1


def fail(error):
    raise error


def main(root):
    if not os.path.isdir(root):
        raise NotADirectoryError(root)
    changed = 0
    for top, _, files in os.walk(root, topdown=False, onerror=fail):
        for name in files:
            path = os.path.join(top, name)
            st = os.lstat(path)
            if stat.S_ISREG(st.st_mode):
                changed += normalize(path, st, read_file)
        changed += normalize(top, os.lstat(top), read_dir)
    return changed


if __name__ == "__main__":
    try:
        main(sys.argv[1])
    except (OSError, IndexError) as e:
        print(f"go-test-mtimes: {e}", file=sys.stderr)
        sys.exit(1)
