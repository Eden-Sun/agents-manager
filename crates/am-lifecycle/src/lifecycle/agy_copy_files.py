import os
import re
import stat
import sys
from contextlib import ExitStack, contextmanager


def open_directory(stack, name, parent=None):
    try:
        fd = os.open(name, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=parent)
    except FileNotFoundError:
        return None
    stack.callback(os.close, fd)
    return fd


@contextmanager
def directories(path):
    with ExitStack() as stack:
        root = open_directory(stack, path)
        if root is None:
            yield (None, None, None)
        else:
            yield (root, open_directory(stack, "conversations", root), open_directory(stack, "brain", root))


def entry(fd, name):
    if fd is not None:
        try:
            return os.stat(name, dir_fd=fd, follow_symlinks=False)
        except FileNotFoundError:
            pass
    return None


def identity(info):
    return None if info is None else (info.st_dev, info.st_ino)


def directory_ids(fds):
    return tuple(None if fd is None else identity(os.fstat(fd)) for fd in fds)


def token(info):
    return "{}:{}".format(*identity(info))


def owned(parent, item):
    return token(os.fstat(parent)) + ":" + token(item)


def conversation_files(id):
    db = id + ".db"
    return (db, db + "-wal", db + "-shm")


def unlink(fd, name):
    try:
        os.unlink(name, dir_fd=fd)
    except FileNotFoundError:
        pass


def remove_tree(parent, name, expected):
    with ExitStack() as stack:
        fd = open_directory(stack, name, parent)
        if fd is None:
            return
        if identity(os.fstat(fd)) != identity(expected):
            raise OSError("directory changed during cleanup")
        for child in os.listdir(fd):
            info = entry(fd, child)
            if info is not None:
                if stat.S_ISDIR(info.st_mode):
                    remove_tree(fd, child, info)
                else:
                    unlink(fd, child)
        current = entry(parent, name)
        if current is not None:
            if identity(current) != identity(expected):
                raise OSError("directory changed during cleanup")
            os.rmdir(name, dir_fd=parent)


def remove_copy(path, fds, id):
    _, conv, brain = fds
    files = conversation_files(id)
    info = entry(conv, files[0])
    tree = entry(brain, id)
    if info is not None and stat.S_ISLNK(info.st_mode):
        raise OSError("conversation is a symbolic link")
    if tree is not None and not stat.S_ISDIR(tree.st_mode):
        raise OSError("brain entry is not a directory")
    for name in files:
        if conv is not None:
            unlink(conv, name)
    if tree is not None:
        remove_tree(brain, id, tree)

    with directories(path) as current:
        if directory_ids(current) != directory_ids(fds):
            raise OSError("parent directory changed during cleanup")
        _, conv, brain = current
        if any(entry(conv, name) is not None for name in files) or entry(brain, id) is not None:
            raise OSError("copy reappeared during cleanup")


def reserve_db(conv, brain, id):
    files = conversation_files(id)
    if conv is None:
        raise OSError("conversations directory is missing")
    if any(entry(conv, name) is not None for name in files[1:]) or entry(brain, id) is not None:
        raise OSError("copy destination already exists")
    fd = os.open(files[0], os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600, dir_fd=conv)
    try:
        return owned(conv, os.fstat(fd))
    finally:
        os.close(fd)


def reserve_brain(brain, id):
    if brain is None:
        raise OSError("brain directory is missing")
    os.mkdir(id, 0o700, dir_fd=brain)
    tree = entry(brain, id)
    if tree is None or not stat.S_ISDIR(tree.st_mode):
        raise OSError("brain destination changed")
    return owned(brain, tree)


def rollback(conv, brain, id, db_owner, brain_owner):
    db_name = conversation_files(id)[0]
    info = entry(conv, db_name)
    tree = entry(brain, id)
    if info is not None and db_owner:
        if not stat.S_ISREG(info.st_mode) or owned(conv, info) != db_owner:
            raise OSError("conversation destination changed")
    if tree is not None and brain_owner:
        if not stat.S_ISDIR(tree.st_mode) or owned(brain, tree) != brain_owner:
            raise OSError("brain destination changed")
    if info is not None and db_owner:
        unlink(conv, db_name)
    if tree is not None and brain_owner:
        remove_tree(brain, id, tree)


def main(mode, path, *args):
    if not path or not hasattr(os, "O_NOFOLLOW") or not hasattr(os, "O_DIRECTORY") or not (
        {os.open, os.stat, os.unlink, os.rmdir, os.mkdir} <= os.supports_dir_fd
        and os.stat in os.supports_follow_symlinks
        and os.listdir in os.supports_fd
    ):
        raise OSError("safe file operations are unavailable")
    path = path.rstrip("/") or "/"
    ids = args if mode == "remove" else args[:1]
    if not all(re.fullmatch(r"[a-zA-Z0-9-]{1,64}", id) for id in ids):
        raise OSError("invalid copy id")
    with directories(path) as fds:
        _, conv, brain = fds
        if mode == "remove":
            for id in ids:
                try:
                    remove_copy(path, fds, id)
                except OSError as error:
                    print("agy copy cleanup refused for {}: {}".format(id, error), file=sys.stderr)
                else:
                    print("AGY_GONE " + id)
        elif mode == "reserve-db":
            print(reserve_db(conv, brain, args[0]))
        elif mode == "reserve-brain":
            print(reserve_brain(brain, args[0]))
        elif mode == "rollback":
            rollback(conv, brain, *args)


try:
    main(*sys.argv[1:])
except (OSError, NotImplementedError, RecursionError) as error:
    print("agy copy file operation refused: {}".format(error), file=sys.stderr)
    sys.exit(1)
