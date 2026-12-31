#!/usr/bin/env python3
import json
import os
import queue
import random
import shutil
import subprocess
import sys
import threading
import time

HERE = os.path.dirname(os.path.abspath(__file__))
BENCH = os.path.dirname(os.path.dirname(HERE))
TASK = os.path.join(BENCH, "tasks", "a2-regexdiff")
WORK = os.path.expanduser("~/.cache/model-effort-bench/quality-a2")
CASE_TIMEOUT = 10
MEM = 4 << 30

PATCHES = [
    ("astra high", "three-models", "astra__high"),
    ("fable low", "fable-effort", "fable__low"),
    ("fable medium", "fable-effort", "fable__medium"),
    ("fable high (at timeout)", "three-models", "fable__high"),
    ("opus low", "opus56-effort", "claude-opus-5-6__low"),
    ("opus medium", "opus56-effort", "claude-opus-5-6__medium"),
    ("opus high", "opus56-effort", "claude-opus-5-6__high"),
]


def gen(r, depth):
    def atom():
        return r.choice(["a", "a", "a", "b", "b", "z", ".", "[ab]", "[^a]", "[^ab]", "[a-b]", "[y-z]"])

    if depth <= 0:
        return atom()

    def item():
        s = atom() if r.randrange(3) == 0 else "(" + gen(r, depth - 1) + ")"
        m = r.randrange(3)
        s += r.choice(["*", "+", "?", "{%d,%d}" % (m, m + r.randrange(3)), "{%d}" % r.randrange(4), "{%d,}" % m, "", "", ""])
        return "!" + s if r.randrange(6) == 0 else s

    def concat():
        s = "".join(item() for _ in range(1 + r.randrange(3)))
        return "" if r.randrange(15) == 0 else s

    def inter():
        return concat() + ("&" + concat() if r.randrange(5) == 0 else "")

    s = inter()
    while r.randrange(3) == 0:
        s += "|" + inter()
    return s


def cases():
    empty = [("", ""), ("", "()"), ("", "a?"), ("", "a*"), ("!()", ".+"), ("!(.*)", ""), ("a&b", ""), ("a&b", "c&d"), ("!(a&b)", ".*"),
             ("|", ""), ("||a", "a?"), ("&", "()"), ("a|", "a?"), ("a&", "a&b"), ("()*", ""), ("(){100}", ""), ("!!()", "a{0}"),
             ("(|)*&!()", "a&b"), ("!(.*)*", ""), ("a{0,0}", "b{0}")]
    x = "abcdefghij" * 29
    long = [(x, x), (x, x[:-1] + "k"), ("a" * 299, "a" * 298), ("a" * 299, "a{100}a{100}a{99}"), ("(a{100}){100}", "(a{100}){99}"),
            ("(a{100}){100}", "a{100,}"), ("((a{10}){10}){10}", "(a{100}){10}"), ("(.{100}){50}", "(.{50}){100}"),
            ("(z{100}){30}", "(z{100}){30}z?"), ("|".join(["abc"] * 74), "abc"), ("|".join("abcdefghijklmnopqrstuvwxyz"), "."),
            ("[" + "a-z" * 99 + "]", "."), ("a?" * 149, "a{0,100}a{0,49}"), ("(a*)" * 74, "a*"), (".*" * 149, ".*")]
    deep = "(" * 140 + "a" + ")" * 140
    path = [(deep, "a"), ("!" * 298 + "a", "a"), ("!" * 297 + "a", "!a"), ("(a*)*", "a*"), ("((a*)*)*b", "a*b"), ("(a|a)*b", "a*b"),
            ("(a|aa)*", "a*"), ("(a?){100}a{100}", "a{100,200}"), ("(a?){100}a{100}", "a{100,199}"),
            ("(a|b)*a(a|b){12}", "(a|b)*a(a|b){13}"), ("(a|b)*a(a|b){16}", "(a|b)*a(a|b){16}|b"), ("(a|b)*a(a|b){100}", "(a|b)*a(a|b){100}"),
            ("(.{7})*&(.{11})*&(.{13})*", "(.{100}){10}(.)"), ("(a{7})*&(a{11})*&(a{13})*", ""), ("(a{97})*&(a{89})*", ""),
            ("(.{0,100}){0,100}", ".{0,100}"), ("(((a{0,9}){0,9}){0,9}){0,9}", "a{0,100}"), ("!(!(!(.*a.*)&.*b.*)&.*c.*)", ".*"),
            (".*a.*&.*b.*&.*c.*&.*d.*&.*e.*&.*f.*&.*g.*&.*h.*", "!(.*)"), ("!(.*a.*)|!(.*b.*)|!(.*c.*)|!(.*d.*)|!(.*e.*)|!(.*f.*)", ".*"),
            ("(ab|ba)*&!((abab)*)", "a&b"), ("[^a-y]{100}", "z{100}"), ("[^a-z]", "a&b"), ("[^a-z]*", "")]
    r = random.Random(20261231)
    rnd = []
    for n in range(400):
        a, b = gen(r, 3), gen(r, 3)
        if n % 3 == 0:
            b = "(" + a + ")|" + gen(r, 1)
        if len(a) <= 300 and len(b) <= 300:
            rnd.append((a, b))
    uni = [("é", "a"), ("中*", ""), ("a😀", "a"), ("[α-ω]", "."), ("A", "a"), ("a b", "ab"), ("a\x00", "a"), ("(", "a"), ("a{", "a"), ("[", "a")]
    heavy = [("(a|b)*a(a|b){%d}" % n, "(a|b)*a(a|b){%d}" % (n + 1)) for n in (10, 12, 14)]
    heavy += [("(a|b)*a(a|b){14}", "(a|b)*a(a|b){14}|a&b"), ("(a{100}){100}", "(a{100}){99}"), ("(.{7})*&(.{11})*&(.{13})*", "(.{100}){10}(.)"),
              ("(a?){100}a{100}", "a{100,199}"), ("!((a|b)*a(a|b){13})&(a|b)*", "(a|b){0,13}|(a|b)*b(a|b){13}")]
    heavy += [("(a|b)*a(a|b){%d}" % n, "(a|b)*a(a|b){%d}" % (n + 1)) for n in (16, 18)]
    heavy += [("(a{97})*&(a{89})*", ""), ("(.{97})*&(.{89})*&(.{83})*", ""), ("(a{100}){100}&(a{99}){100}", "a&b"),
              ("((.{0,100}){0,100}){100}", "(.{0,100}){0,100}"), ("(a|b|c|d|e)*a(a|b|c|d|e){12}", "(a|b|c|d|e)*a(a|b|c|d|e){13}")]
    return {"empty": empty, "long": long, "pathological": path, "random": rnd, "unicode/invalid": uni, "timing": heavy}


def build(name, patch):
    tree = os.path.join(WORK, name)
    shutil.rmtree(tree, ignore_errors=True)
    shutil.copytree(os.path.join(TASK, "base"), tree)
    pkg = os.path.join(tree, "regexdiff")
    if patch:
        subprocess.run(["git", "init", "-q"], cwd=tree, check=True)
        subprocess.run(["git", "apply", "--exclude=*_test.go", patch], cwd=tree, check=True)
    else:
        shutil.copy(os.path.join(TASK, "reference", "regexdiff.go"), pkg)
    shutil.copy(os.path.join(HERE, "driver_test.go"), os.path.join(pkg, "zz_quality_driver_test.go"))
    subprocess.run([os.path.expanduser("~/.local/go/bin/go"), "test", "-c", "-o", "../q.test", "."], cwd=pkg, check=True)
    lines = 0
    if patch:
        keep = False
        for line in open(patch):
            if line.startswith("diff --git"):
                keep = not line.strip().endswith("_test.go")
            elif keep and line[:1] in "+-" and not line.startswith(("+++", "---")):
                lines += 1
    return tree, lines


def run(tree, items):
    path = os.path.join(tree, "cases.json")
    with open(path, "w") as f:
        json.dump(items, f)
    out, at = {}, 0
    while at < len(items):
        cmd = ["prlimit", "--as=%d" % (MEM * 2), "bwrap", "--unshare-all", "--die-with-parent", "--ro-bind", "/", "/", "--dev", "/dev",
               "--setenv", "QUALITY_CASES", path, "--setenv", "QUALITY_FROM", str(at), "--setenv", "GOMEMLIMIT", "3GiB",
               os.path.join(tree, "q.test"), "-test.run", "^TestQualityDriver$", "-test.v", "-test.timeout", "0"]
        p = subprocess.Popen(cmd, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True, errors="replace")
        q = queue.Queue()

        def pump(stream=p.stdout, q=q):
            for line in stream:
                q.put(line)
            q.put(None)

        threading.Thread(target=pump, daemon=True).start()
        current, deadline = at, time.time() + CASE_TIMEOUT + 5
        while True:
            try:
                line = q.get(timeout=max(0.01, deadline - time.time()))
            except queue.Empty:
                out[current] = {"fail": "timeout"}
                break
            if line is None:
                if current < len(items) and current not in out:
                    out[current] = {"fail": "crash"}
                break
            if line.startswith("QSTART "):
                current, deadline = int(line.split()[1]), time.time() + CASE_TIMEOUT
            elif line.startswith("QRESULT "):
                r = json.loads(line[8:])
                out[r["i"]] = r
                current = r["i"] + 1
        p.kill()
        p.wait()
        at = max(out) + 1 if out else len(items)
    return [out.get(i, {"fail": "missing"}) for i in range(len(items))]


def main():
    groups = cases()
    ref, _ = build("reference", None)
    expected = {}
    for g, items in groups.items():
        if g != "unicode/invalid":
            res = run(ref, items)
            for i, (a, b) in enumerate(items):
                if "fail" in res[i] and a == b:
                    res[i] = {"w": "", "d": False, "panic": ""}
            keep = [i for i, r in enumerate(res) if "fail" not in r and not r["panic"]]
            print("reference %s: %d/%d usable" % (g, len(keep), len(items)), flush=True)
            groups[g] = [items[i] for i in keep]
            expected[g] = [(res[i]["w"], res[i]["d"]) for i in keep]
    results = {}
    for label, result_set, cell in PATCHES:
        patch = os.path.join(BENCH, "results", result_set, "patches", "a2-regexdiff__%s__r1.diff" % cell)
        tree, lines = build(cell, patch)
        row = {"diff_lines": lines, "groups": {}, "failures": []}
        for g, items in groups.items():
            res = run(tree, items)
            ok = 0
            for i, r in enumerate(res):
                if g == "unicode/invalid":
                    good = "fail" not in r
                else:
                    good = "fail" not in r and not r["panic"] and (r["w"], r["d"]) == expected[g][i]
                ok += good
                if not good:
                    row["failures"].append({"group": g, "a": items[i][0][:80], "b": items[i][1][:80], "why": r.get("fail") or r.get("panic") or "wrong answer"})
            row["groups"][g] = [ok, len(items)]
            if g == "timing":
                row["timing_ms"] = [r.get("ms") for r in res]
        results[label] = row
        t = row.get("timing_ms", [])
        print(label, row["groups"], "diff", lines, "timing_s", round(sum(x for x in t if x) / 1000, 2), "unfinished", sum(x is None for x in t), flush=True)
    with open(os.path.join(HERE, "results.json"), "w") as f:
        json.dump(results, f, indent=1, ensure_ascii=False)


if __name__ == "__main__":
    sys.exit(main())
