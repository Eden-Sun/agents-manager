import ctypes
import errno
import json
import os
import stat
import sys
import time

DIR = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW


class Untrusted(Exception):
    pass


def identity(info):
    return info.st_dev, info.st_ino


def rename_exclusive(src, name, dst, target):
    libc = ctypes.CDLL(None, use_errno=True)
    if sys.platform == "darwin":
        rename, flag = libc.renameatx_np, 4
    else:
        rename, flag = libc.renameat2, 1
    if rename(src, os.fsencode(name), dst, os.fsencode(target), flag) != 0:
        error = ctypes.get_errno()
        raise OSError(error, os.strerror(error))


def remove_empty(parent, name, child):
    try:
        if identity(os.stat(name, dir_fd=parent, follow_symlinks=False)) == identity(os.fstat(child)):
            os.rmdir(name, dir_fd=parent)
            return True
    except OSError:
        pass
    return False


def close_all(directories):
    for fd in reversed(directories):
        os.close(fd)


def regular(info):
    return stat.S_ISREG(info.st_mode) and info.st_nlink == 1


def open_chain(root, create):
    if not os.path.isabs(root):
        raise Untrusted()
    directories = [os.open("/", DIR)]
    try:
        for part in root.split("/")[1:]:
            if not part or part in (".", ".."):
                raise Untrusted()
            try:
                fd = os.open(part, DIR, dir_fd=directories[-1])
            except FileNotFoundError:
                if not create:
                    raise
                os.mkdir(part, 0o700, dir_fd=directories[-1])
                fd = os.open(part, DIR, dir_fd=directories[-1])
            directories.append(fd)
        if os.fstat(directories[-1]).st_uid != os.geteuid():
            raise Untrusted()
    except BaseException:
        close_all(directories)
        raise
    return directories


def walk_subdirs(directories, parts, create):
    for part in parts:
        try:
            fd = os.open(part, DIR, dir_fd=directories[-1])
        except FileNotFoundError:
            if not create:
                raise
            os.mkdir(part, 0o700, dir_fd=directories[-1])
            fd = os.open(part, DIR, dir_fd=directories[-1])
        directories.append(fd)
        if os.fstat(fd).st_uid != os.geteuid():
            raise Untrusted()


def suffixed(name, n):
    i = name.rfind(".")
    if i > 0:
        return name[:i] + " (%d)" % n + name[i:]
    return name + " (%d)" % n


def restore(expired_root, live_root, relative):
    parts = relative.split("/")
    if any(not part or part.startswith(".") for part in parts):
        return "untrusted"
    expired_dirs = open_chain(expired_root, False)
    live_dirs = []
    try:
        live_dirs = open_chain(live_root, True)
        first_expired = len(expired_dirs) - 1
        walk_subdirs(expired_dirs, parts[:-1], False)
        walk_subdirs(live_dirs, parts[:-1], True)
        parent, name = expired_dirs[-1], parts[-1]
        before = os.stat(name, dir_fd=parent, follow_symlinks=False)
        if not regular(before):
            return "untrusted"
        fd = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=parent)
        try:
            info = os.fstat(fd)
            if not regular(info) or identity(info) != identity(before):
                return "changed"
            head = os.read(fd, 64)
            if head.startswith(b"SQLite format 3\0") or (head.startswith(b"-----BEGIN") and b"PRIVATE KEY" in head):
                return "untrusted"
            live_parent = live_dirs[-1]
            cand = name
            n = 1
            while True:
                try:
                    rename_exclusive(parent, name, live_parent, cand)
                    break
                except OSError as error:
                    if error.errno != errno.EEXIST:
                        raise
                    n += 1
                    if n > 1000:
                        return "changed"
                    cand = suffixed(name, n)
            moved_fd = os.open(cand, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=live_parent)
            try:
                moved = os.fstat(moved_fd)
                if not regular(moved) or identity(moved) != identity(info):
                    os.unlink(cand, dir_fd=live_parent)
                    return "changed"
                os.fchmod(moved_fd, 0o600)
                now = time.time_ns()
                os.utime(cand, ns=(now, now), dir_fd=live_parent, follow_symlinks=False)
            finally:
                os.close(moved_fd)
        finally:
            os.close(fd)
        for offset in reversed(range(len(parts) - 1)):
            if not remove_empty(expired_dirs[first_expired + offset], parts[offset], expired_dirs[first_expired + offset + 1]):
                break
        return "restored " + "/".join(parts[:-1] + [cand])
    finally:
        close_all(expired_dirs)
        close_all(live_dirs)


if __name__ == "__main__":
    expired_root, live_root, relative = json.load(sys.stdin)
    try:
        print(restore(expired_root, live_root, relative))
    except Untrusted:
        print("untrusted")
    except FileNotFoundError:
        print("gone")
    except AttributeError:
        print("unavailable")
    except OSError as error:
        if error.errno in (errno.ENOTDIR, errno.ELOOP):
            print("untrusted")
        elif error.errno in (errno.ENOSYS, errno.ENOTSUP):
            print("unavailable")
        elif error.errno == errno.EEXIST:
            print("changed")
        else:
            print("failed: " + (error.strerror or type(error).__name__))
