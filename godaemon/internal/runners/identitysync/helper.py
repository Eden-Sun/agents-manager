import json, os, re, shutil, subprocess, sys, tempfile, uuid
def out(obj):
    print(json.dumps(obj))
    sys.exit(0)
home = os.environ.get("HOME", "")
if not os.path.isabs(home):
    out({"error": "no_home"})
shell = os.path.basename(os.environ.get("SHELL", ""))
if shell not in ("zsh", "bash"):
    out({"error": "unknown_shell"})
rc = os.path.join(home, ".zshrc" if shell == "zsh" else ".bashrc")
if os.path.islink(rc):
    out({"error": "symlink"})
existed = os.path.exists(rc)
text = ""
if existed:
    if not os.path.isfile(rc):
        out({"error": "not_a_file"})
    with open(rc, encoding="utf-8") as f:
        text = f.read()
req = json.loads(sys.stdin.read())
results = []
to_add = []
for it in req.get("items", []):
    name = it["name"]
    created = []
    if it.get("alias_line"):
        if re.search(r"^\s*(alias\s+)?" + re.escape(name) + r"=", text, re.M):
            results.append({"name": name, "status": "skipped", "reason": "already_exists", "created_dirs": []})
            continue
        to_add.append(it["alias_line"])
    for d in it.get("dirs", []):
        if not d.startswith("$HOME/"):
            out({"error": "bad_dir"})
        rel = d[len("$HOME/"):]
        parts = [seg for seg in rel.split("/") if seg]
        if not parts or any(seg in (".", "..") for seg in parts):
            out({"error": "bad_dir"})
        p = os.path.abspath(os.path.join(home, *parts))
        if os.path.commonpath([os.path.abspath(home), p]) != os.path.abspath(home) or p == os.path.abspath(home):
            out({"error": "bad_dir"})
        if os.path.islink(p):
            out({"error": "symlink"})
        if not os.path.isdir(p):
            os.makedirs(p, mode=0o700)
            created.append(d)
    results.append({"name": name, "status": "created", "reason": None, "created_dirs": created})
backup = None
if to_add:
    if existed:
        bdir = os.path.join(home, ".config", "agents-manager", "shell-alias-backups")
        os.makedirs(bdir, mode=0o700, exist_ok=True)
        backup = os.path.join(bdir, shell + "rc-" + uuid.uuid4().hex + ".bak")
        fd = os.open(backup, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        with os.fdopen(fd, "w", encoding="utf-8") as f:
            f.write(text)
    mode = (os.stat(rc).st_mode & 0o777) if existed else 0o600
    new = text + ("" if text == "" or text.endswith("\n") else "\n") + "".join(l + "\n" for l in to_add)
    checker = shutil.which(shell)
    if checker is None:
        out({"error": "syntax_check_unavailable"})
    fd, tmp = tempfile.mkstemp(dir=home, prefix=".am-rc-")
    with os.fdopen(fd, "w", encoding="utf-8") as f:
        f.write(new)
    os.chmod(tmp, mode)
    if subprocess.run([checker, "-n", tmp], capture_output=True).returncode != 0:
        os.unlink(tmp)
        out({"error": "syntax_check_failed"})
    os.replace(tmp, rc)
out({"backup_path": backup, "results": results})
