import json
import shutil
import subprocess
import uuid

def write_new(directory, name, content, mode):
    fd = os.open(name, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600, dir_fd=directory)
    try:
        with os.fdopen(fd, "wb") as dest:
            dest.write(content)
            dest.flush()
            os.fchmod(dest.fileno(), mode)
            os.fsync(dest.fileno())
    except BaseException:
        os.unlink(name, dir_fd=directory)
        raise

def verify_rc(directory, rc, original, data):
    if read_rc(directory, rc) != (original, data):
        raise Refused("rc_changed")

def commit(home, directory, shell, req):
    rc = ".zshrc" if shell == "zsh" else ".bashrc"
    original, data = read_rc(directory, rc)
    existing = {}
    for text in data.decode("utf-8", "surrogateescape").split("\n"):
        name, line = definition(text)
        if name is not None and (name not in existing or existing[name] is not None):
            existing[name] = line
    results = []
    additions = []
    dirs = []
    for item in req["items"]:
        name = item["name"]
        row = {"name": name, "status": "created", "reason": None, "created_dirs": []}
        results.append(row)
        if name in existing:
            row["status"] = "skipped"
            row["reason"] = "alias_contains_credentials" if existing[name] is None else "already_exists"
            continue
        if item.get("alias_line"):
            parsed, line = definition(item["alias_line"])
            if parsed != name or line is None:
                raise Refused("syntax_check_failed")
            additions.append(line)
        for value in item["dirs"]:
            if not value.startswith("$HOME/") or not path_ok(value):
                raise Refused("bad_dir")
            dirs.append((row, value))
    new_data = None
    if additions:
        checker = shutil.which(shell)
        if checker is None:
            raise Refused("syntax_check_unavailable")
        newline = b"\n"
        new_data = data + (newline if data and not data.endswith(b"\n") else b"")
        new_data += b"".join(line.encode("ascii") + newline for line in additions)
        if subprocess.run([checker, "-n"], input=new_data, stdout=subprocess.DEVNULL,
                          stderr=subprocess.DEVNULL).returncode != 0:
            raise Refused("syntax_check_failed")
    verify_rc(directory, rc, original, data)
    for row, value in dirs:
        fd, created = descend(directory, value[len("$HOME/"):].split("/"), create=True)
        os.close(fd)
        if created:
            row["created_dirs"].append(value)
    backup = None
    if new_data is not None:
        tmp = ".am-rc-" + uuid.uuid4().hex
        mode = stat.S_IMODE(original[2]) if original is not None else 0o600
        write_new(directory, tmp, new_data, mode)
        try:
            if original is not None:
                backup_dir = [".config", "agents-manager", "shell-alias-backups"]
                backup_fd, _ = descend(directory, backup_dir, create=True)
                try:
                    backup_name = shell + "rc-" + uuid.uuid4().hex + ".bak"
                    backup_tmp = ".am-backup-" + uuid.uuid4().hex
                    write_new(backup_fd, backup_tmp, data, 0o600)
                    try:
                        os.link(backup_tmp, backup_name, src_dir_fd=backup_fd,
                                dst_dir_fd=backup_fd, follow_symlinks=False)
                    finally:
                        os.unlink(backup_tmp, dir_fd=backup_fd)
                    os.fsync(backup_fd)
                    backup = os.path.join(home, *backup_dir, backup_name)
                finally:
                    os.close(backup_fd)
            verify_rc(directory, rc, original, data)
            if original is None:
                try:
                    os.link(tmp, rc, src_dir_fd=directory, dst_dir_fd=directory, follow_symlinks=False)
                except FileExistsError:
                    raise Refused("rc_changed") from None
            else:
                os.replace(tmp, rc, src_dir_fd=directory, dst_dir_fd=directory)
            os.fsync(directory)
        finally:
            try:
                os.unlink(tmp, dir_fd=directory)
            except FileNotFoundError:
                pass
    else:
        verify_rc(directory, rc, original, data)
    return {"backup_path": backup, "results": results}

def main():
    try:
        home, directory = open_home()
        try:
            shell = os.path.basename(os.environ.get("SHELL", ""))
            if shell not in ("zsh", "bash"):
                raise Refused("unknown_shell")
            doc = commit(home, directory, shell, json.load(sys.stdin))
        finally:
            os.close(directory)
    except Refused as exc:
        doc = {"error": exc.args[0]}
    except OSError as exc:
        doc = {"error": "symlink" if exc.errno in (errno.ELOOP, errno.ENOTDIR) else "io_error"}
    except (ValueError, KeyError, TypeError):
        doc = {"error": "bad_request"}
    print(json.dumps(doc))

main()
