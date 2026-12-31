#!/usr/bin/env python3
import json, os, shutil, subprocess, sys, tempfile

REPO = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
WORK = os.path.expanduser("~/.cache/model-effort-bench/verify")


def sh(cmd, cwd=None, timeout=1500):
    return subprocess.run(cmd, cwd=cwd, shell=True, capture_output=True, text=True, timeout=timeout)


def git(*a):
    return subprocess.run(["git", "-C", REPO, *a], capture_output=True, text=True, check=True).stdout


def tree(sha, name):
    d = os.path.join(WORK, name)
    shutil.rmtree(d, ignore_errors=True)
    os.makedirs(d)
    subprocess.run(f"git -C {REPO} archive {sha} | tar -x -C {d}", shell=True, check=True)
    sh("git init -q && git add -A && git -c user.name=bench -c user.email=bench@localhost commit -q -m base", cwd=d)
    return d


def run_tests(d, pkgs):
    r = sh("go test -json -count=1 " + " ".join(pkgs), cwd=os.path.join(d, "godaemon"))
    res, build_failed, elapsed = {}, False, {}
    for line in r.stdout.splitlines():
        try:
            e = json.loads(line)
        except ValueError:
            continue
        if e.get("Action") in ("build-fail",) or (e.get("Action") == "output" and "[build failed]" in e.get("Output", "")):
            build_failed = True
        if e.get("Test") and "/" not in e["Test"] and e.get("Action") in ("pass", "fail", "skip"):
            res[e["Package"].split("/godaemon/")[-1] + ":" + e["Test"]] = e["Action"]
        if not e.get("Test") and e.get("Action") in ("pass", "fail"):
            elapsed[e["Package"].split("/godaemon/")[-1]] = e.get("Elapsed")
    return {"rc": r.returncode, "build_failed": build_failed, "res": res, "elapsed": elapsed, "tail": (r.stdout[-1500:] if build_failed else "") + r.stderr[-800:]}


def main(sha):
    sha = git("rev-parse", sha).strip()
    files = [l.split("\t") for l in git("show", "--numstat", "--format=", sha).splitlines() if l]
    tests = [f[2] for f in files if f[2].endswith("_test.go")]
    src = [f[2] for f in files if f[2].endswith(".go") and not f[2].endswith("_test.go")]
    pkgs = sorted({"./" + os.path.dirname(t)[len("godaemon/"):] + "/" for t in tests} | {"./" + os.path.dirname(t)[len("godaemon/"):] + "/" for t in src})
    p = tree(sha + "^", sha[:10] + "-parent")
    base = run_tests(p, pkgs)
    for t in tests:
        os.makedirs(os.path.dirname(os.path.join(p, t)), exist_ok=True)
        with open(os.path.join(p, t), "w") as f:
            f.write(git("show", f"{sha}:{t}"))
    hidden = run_tests(p, pkgs)
    f = tree(sha, sha[:10] + "-fix")
    fixed = run_tests(f, pkgs)
    target = sorted(k for k, v in hidden["res"].items() if v == "fail" and fixed["res"].get(k) == "pass")
    out = {
        "sha": sha, "subject": git("log", "-1", "--format=%s", sha).strip(), "src": src, "tests": tests, "pkgs": pkgs,
        "parent_base_fail": sorted(k for k, v in base["res"].items() if v == "fail"), "parent_base_rc": base["rc"],
        "hidden_build_failed_at_parent": hidden["build_failed"], "hidden_fail_at_parent": sorted(k for k, v in hidden["res"].items() if v == "fail"),
        "fix_rc": fixed["rc"], "fix_fail": sorted(k for k, v in fixed["res"].items() if v == "fail"),
        "target": target, "elapsed_fix": fixed["elapsed"], "tail": hidden["tail"][-1200:] if hidden["build_failed"] else "",
    }
    shutil.rmtree(p, ignore_errors=True)
    shutil.rmtree(f, ignore_errors=True)
    print(json.dumps(out, ensure_ascii=False))


if __name__ == "__main__":
    main(sys.argv[1])
