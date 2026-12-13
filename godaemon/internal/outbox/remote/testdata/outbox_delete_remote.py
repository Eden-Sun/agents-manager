import ctypes
import errno
import json
import os
import stat
import sys
import uuid

DIR = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW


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


def regular(info):
    return stat.S_ISREG(info.st_mode) and info.st_nlink == 1


def capture(parent, name, original):
    holding = ".am-outbox-delete-" + uuid.uuid4().hex
    os.mkdir(holding, 0o700, dir_fd=parent)
    place = os.open(holding, DIR, dir_fd=parent)
    try:
        rename_exclusive(parent, name, place, "file")
        try:
            moved = os.stat("file", dir_fd=place, follow_symlinks=False)
            if not regular(moved) or identity(moved) != identity(original):
                rename_exclusive(place, "file", parent, name)
                return "changed"
            os.unlink("file", dir_fd=place)
        except OSError:
            try:
                rename_exclusive(place, "file", parent, name)
            except OSError:
                pass
            raise
    finally:
        remove_empty(parent, holding, place)
        os.close(place)
    return "deleted"


def delete(root, relative):
    parts = relative.split("/")
    if not os.path.isabs(root) or any(not part or part.startswith(".") for part in parts):
        return "untrusted"
    directories = [os.open("/", DIR)]
    try:
        for part in root.split("/")[1:]:
            if not part or part in (".", ".."):
                return "untrusted"
            directories.append(os.open(part, DIR, dir_fd=directories[-1]))
        first = len(directories) - 1
        if os.fstat(directories[first]).st_uid != os.geteuid():
            return "untrusted"
        for part in parts[:-1]:
            directories.append(os.open(part, DIR, dir_fd=directories[-1]))
            if os.fstat(directories[-1]).st_uid != os.geteuid():
                return "untrusted"
        parent, name = directories[-1], parts[-1]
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
            result = capture(parent, name, info)
        finally:
            os.close(fd)
        if result == "deleted":
            for offset in reversed(range(len(parts) - 1)):
                if not remove_empty(directories[first + offset], parts[offset], directories[first + offset + 1]):
                    break
        return result
    finally:
        for fd in reversed(directories):
            os.close(fd)


if __name__ == "__main__":
    root, relative = json.load(sys.stdin)
    try:
        print(delete(root, relative))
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
