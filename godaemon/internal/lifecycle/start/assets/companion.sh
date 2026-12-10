STEM={stem}
if [ ! -e "$STEM" ] && [ ! -L "$STEM" ]; then
  C=$(mktemp -d .companion-stage-XXXXXX) || C=
  if [ -n "$C" ] && python3 - "$STEM" "$C" <<'AM_COMPANION_PY'
import errno, os, secrets, stat, sys
stem, temp = sys.argv[1:]
srcbase, dstbase = 5, 6
src = os.open(stem, os.O_RDONLY | getattr(os, "O_DIRECTORY", 0) | getattr(os, "O_NOFOLLOW", 0), dir_fd=srcbase)
dst = os.open(temp, os.O_RDONLY | getattr(os, "O_DIRECTORY", 0) | getattr(os, "O_NOFOLLOW", 0), dir_fd=dstbase)
def copy_dir(source, target):
    for name in os.listdir(source):
        try:
            before = os.stat(name, dir_fd=source, follow_symlinks=False)
        except OSError:
            continue
        if stat.S_ISDIR(before.st_mode):
            try:
                os.mkdir(name, 0o700, dir_fd=target)
                s = os.open(name, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=source)
                d = os.open(name, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=target)
            except OSError:
                continue
            opened = os.fstat(s)
            if (opened.st_dev, opened.st_ino) == (before.st_dev, before.st_ino):
                copy_dir(s, d)
            os.close(s); os.close(d)
        elif stat.S_ISREG(before.st_mode) and before.st_nlink == 1:
            try:
                s = os.open(name, os.O_RDONLY | os.O_NOFOLLOW, dir_fd=source)
            except OSError:
                continue
            opened = os.fstat(s)
            if not stat.S_ISREG(opened.st_mode) or opened.st_nlink != 1 or (opened.st_dev, opened.st_ino) != (before.st_dev, before.st_ino):
                os.close(s); continue
            temp_name = ".am-" + secrets.token_hex(16)
            try:
                out = os.open(temp_name, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600, dir_fd=target)
                while True:
                    data = os.read(s, 1024 * 1024)
                    if not data: break
                    view = memoryview(data)
                    while view:
                        n = os.write(out, view)
                        view = view[n:]
                os.fsync(out); os.close(out)
                try: os.link(temp_name, name, src_dir_fd=target, dst_dir_fd=target, follow_symlinks=False)
                except FileExistsError: pass
            finally:
                try: os.unlink(temp_name, dir_fd=target)
                except OSError: pass
                os.close(s)
copy_dir(src, dst)
os.fsync(dst)
os.close(src); os.close(dst)
AM_COMPANION_PY
  then
    if python3 - "$C" "$STEM" <<'AM_COMPANION_RENAME_PY'
import os, sys
temp, name = sys.argv[1:]
try: os.stat(name, dir_fd=6, follow_symlinks=False)
except FileNotFoundError: os.rename(temp, name, src_dir_fd=6, dst_dir_fd=6)
else: raise SystemExit(1)
AM_COMPANION_RENAME_PY
    then C=; fi
  fi
  [ -z "$C" ] || rm -rf "$C"
fi
