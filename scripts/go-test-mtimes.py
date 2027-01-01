#!/usr/bin/env python3
import hashlib
import os
import stat
import sys

BASE_NS = 978307200 * 10**9
SPAN_NS = 315360000 * 10**9


def number(data, span):
    return int.from_bytes(hashlib.sha256(data).digest()[:8], "big") % span


def fail(error):
    raise error


def stamp_copy(root):
    data = []
    for top, dirs, files in os.walk(root, topdown=False, onerror=fail):
        entries = []
        for name in sorted(dirs + files):
            path = os.path.join(top, name)
            st = os.lstat(path)
            if stat.S_ISLNK(st.st_mode):
                raise OSError(f"symlink below the module, its target is not copied: {path}")
            entries.append(f"{int(stat.S_ISDIR(st.st_mode))}{name}")
            if stat.S_ISREG(st.st_mode):
                with open(path, "rb") as f:
                    content = f.read()
                os.utime(path, ns=(st.st_atime_ns, BASE_NS + number(content, SPAN_NS)))
                rel = os.path.relpath(path, root)
                if not name.endswith(".go") or "testdata" in rel.split(os.sep):
                    data.append(f"{rel}\0{st.st_mode}\0{hashlib.sha256(content).hexdigest()}")
        mtime = BASE_NS + number("\0".join(entries).encode("utf-8", "surrogateescape"), SPAN_NS)
        os.utime(top, ns=(os.lstat(top).st_atime_ns, mtime))
    return number("\n".join(sorted(data)).encode("utf-8", "surrogateescape"), 10**9)


if __name__ == "__main__":
    try:
        print(stamp_copy(sys.argv[1]))
    except (OSError, IndexError) as e:
        print(f"go-test-mtimes: {e}", file=sys.stderr)
        sys.exit(1)
