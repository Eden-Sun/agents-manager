import errno
import os
import stat

class Refused(Exception):
    pass

def open_dir(parent, part, create=False):
    try:
        return os.open(part, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=parent), False
    except FileNotFoundError:
        if not create:
            raise
        try:
            os.mkdir(part, 0o700, dir_fd=parent)
            created = True
        except FileExistsError:
            created = False
        return os.open(part, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=parent), created

def descend(root, parts, create=False):
    parent = os.dup(root)
    created = False
    try:
        for part in parts:
            child, created = open_dir(parent, part, create)
            os.close(parent)
            parent = child
        return parent, created
    except BaseException:
        os.close(parent)
        raise

def open_home():
    home = os.environ.get("HOME", "")
    if not home.startswith("/") or not path_ok(home):
        raise Refused("no_home")
    root = os.open("/", os.O_RDONLY | os.O_DIRECTORY)
    try:
        fd, _ = descend(root, home[1:].split("/"))
        return home, fd
    finally:
        os.close(root)

def file_identity(info):
    return (info.st_dev, info.st_ino, info.st_mode, info.st_size, info.st_mtime_ns, info.st_ctime_ns)

def read_rc(directory, rc):
    try:
        fd = os.open(rc, os.O_RDONLY | os.O_NONBLOCK | os.O_NOFOLLOW, dir_fd=directory)
    except FileNotFoundError:
        return None, b""
    with os.fdopen(fd, "rb") as source:
        before = os.fstat(source.fileno())
        if not stat.S_ISREG(before.st_mode):
            raise Refused("not_a_file")
        data = source.read()
        identity = file_identity(before)
        if identity != file_identity(os.fstat(source.fileno())):
            raise Refused("rc_changed")
        return identity, data
