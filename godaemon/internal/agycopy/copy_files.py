import os
import re
import shutil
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


def vacuum_name_ok(name):
    return re.fullmatch(r"[a-zA-Z0-9-]{1,64}\.db-vacuum-[0-9a-f]{16}", name) is not None


def prepare_vacuum(conv, id):
    if conv is None:
        raise OSError("conversations directory is missing")
    name = id + ".db-vacuum-" + os.urandom(8).hex()
    fd = os.open(name, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600, dir_fd=conv)
    try:
        info = os.fstat(fd)
    finally:
        os.close(fd)
    current = entry(conv, name)
    if current is None or identity(current) != identity(info):
        raise OSError("vacuum target changed")
    os.unlink(name, dir_fd=conv)
    return name


def vacuum_sql(path, tmp):
    if not vacuum_name_ok(tmp):
        raise OSError("invalid vacuum target")
    return "'" + (path + "/conversations/" + tmp).replace("'", "''") + "'"


def install_db(conv, id, tmp, expected):
    if not vacuum_name_ok(tmp):
        raise OSError("invalid vacuum target")
    db_name = conversation_files(id)[0]
    db_info = entry(conv, db_name)
    if db_info is None or not stat.S_ISREG(db_info.st_mode) or owned(conv, db_info) != expected:
        raise OSError("conversation destination changed")
    tmp_info = entry(conv, tmp)
    if tmp_info is None or not stat.S_ISREG(tmp_info.st_mode):
        raise OSError("vacuum output is missing")
    os.rename(tmp, db_name, src_dir_fd=conv, dst_dir_fd=conv)
    installed = entry(conv, db_name)
    if installed is None or not stat.S_ISREG(installed.st_mode) or identity(installed) != identity(tmp_info):
        raise OSError("conversation destination changed during install")
    return owned(conv, installed)


def checked_directory(stack, parent, name, expected):
    fd = open_directory(stack, name, parent)
    if fd is None or identity(os.fstat(fd)) != identity(expected):
        raise OSError("brain directory changed")
    return fd


def remove_created(parent, name, expected, children):
    try:
        if identity(entry(parent, name)) != identity(expected):
            return
        if children is None:
            unlink(parent, name)
        else:
            with ExitStack() as stack:
                fd = checked_directory(stack, parent, name, expected)
                for child, (info, nested) in children.items():
                    remove_created(fd, child, info, nested)
                if identity(entry(parent, name)) == identity(expected):
                    os.rmdir(name, dir_fd=parent)
    except OSError as error:
        print("agy brain rollback refused: {}".format(error), file=sys.stderr)


def new_brain_directory(stack, parent, name):
    os.mkdir(name, 0o700, dir_fd=parent)
    return checked_directory(stack, parent, name, entry(parent, name))


def copy_brain_entries(source, dest, created):
    for name in os.listdir(source):
        info = entry(source, name)
        if info is None:
            raise OSError("brain source entry disappeared")
        if stat.S_ISDIR(info.st_mode):
            with ExitStack() as dirs:
                sub = checked_directory(dirs, source, name, info)
                target = new_brain_directory(dirs, dest, name)
                target_info = os.fstat(target)
                nested = {}
                created[name] = (target_info, nested)
                copy_brain_entries(sub, target, nested)
                if identity(entry(source, name)) != identity(info) or identity(entry(dest, name)) != identity(target_info):
                    raise OSError("brain directory changed during copy")
        elif stat.S_ISREG(info.st_mode):
            with os.fdopen(os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=source), "rb") as reader:
                actual = os.fstat(reader.fileno())
                if not stat.S_ISREG(actual.st_mode) or identity(actual) != identity(info):
                    raise OSError("brain source file changed")
                flags = os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW
                with os.fdopen(os.open(name, flags, stat.S_IMODE(actual.st_mode) & 0o777, dir_fd=dest), "wb") as writer:
                    created[name] = (os.fstat(writer.fileno()), None)
                    shutil.copyfileobj(reader, writer)
        else:
            raise OSError("unsupported brain source entry")


def clone_brain(path, fds, src, dest):
    _, _, brain = fds
    source_info = entry(brain, src)
    if source_info is None:
        return
    with ExitStack() as opened:
        source = checked_directory(opened, brain, src, source_info)
        target = new_brain_directory(opened, brain, dest)
        target_info = os.fstat(target)
        created = {}
        try:
            copy_brain_entries(source, target, created)
            with directories(path) as current:
                current_brain = current[2]
                if (directory_ids(current) != directory_ids(fds)
                        or identity(entry(current_brain, src)) != identity(source_info)
                        or identity(entry(current_brain, dest)) != identity(target_info)):
                    raise OSError("brain directory changed during copy")
        except BaseException:
            for name, (info, nested) in created.items():
                remove_created(target, name, info, nested)
            remove_created(brain, dest, target_info, {})
            raise


def rollback(conv, id, db_owner, tmp=""):
    if tmp:
        if not vacuum_name_ok(tmp):
            raise OSError("invalid vacuum target")
        info = entry(conv, tmp)
        if info is not None and stat.S_ISREG(info.st_mode):
            unlink(conv, tmp)
    db_name = conversation_files(id)[0]
    info = entry(conv, db_name)
    if info is not None and db_owner:
        if not stat.S_ISREG(info.st_mode) or owned(conv, info) != db_owner:
            raise OSError("conversation destination changed")
        unlink(conv, db_name)


def main(mode, path, *args):
    if not path or not hasattr(os, "O_NOFOLLOW") or not hasattr(os, "O_DIRECTORY") or not (
        {os.open, os.rename, os.stat, os.unlink, os.rmdir, os.mkdir} <= os.supports_dir_fd
        and os.stat in os.supports_follow_symlinks
        and os.listdir in os.supports_fd
    ):
        raise OSError("safe file operations are unavailable")
    path = path.rstrip("/") or "/"
    ids = args if mode in ("remove", "clone-brain") else () if mode == "vacuum-sql" else args[:1]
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
        elif mode == "prepare-vacuum":
            print(prepare_vacuum(conv, args[0]))
        elif mode == "vacuum-sql":
            print(vacuum_sql(path, args[0]))
        elif mode == "install-db":
            print(install_db(conv, *args))
        elif mode == "clone-brain":
            clone_brain(path, fds, *args)
        elif mode == "rollback":
            rollback(conv, args[0], args[1], args[2] if len(args) > 2 else "")


try:
    main(*sys.argv[1:])
except (OSError, NotImplementedError, RecursionError) as error:
    print("agy copy file operation refused: {}".format(error), file=sys.stderr)
    sys.exit(1)
