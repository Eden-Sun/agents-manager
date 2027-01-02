#!/usr/bin/env python3
import argparse
import datetime
import glob
import json
import os
import random
import re
import shutil
import signal
import subprocess
import sys
import threading
import time

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
TASKS_DIR = os.path.join(HERE, "tasks")
RESULTS = os.path.join(HERE, os.environ.get("BENCH_RESULTS", "results"))
WORK = os.path.expanduser(os.environ.get("BENCH_WORK", "~/.cache/model-effort-bench"))
HOME = os.path.expanduser("~")

MODELS = os.environ.get("BENCH_MODELS", "fable,opus").split(",")
EFFORTS = ["low", "medium", "high", "xhigh", "max"]
RUN_TIMEOUT = 30 * 60
MAX_LOAD = 14.0
JOBS = 3
SEED = 20261222
INFRA_ATTEMPTS = int(os.environ.get("BENCH_INFRA_ATTEMPTS", "6"))
INFRA_PATTERN = re.compile(r"usage limit|quota|resource.?exhausted|limit reached|hit your limit|rate.?limit|overloaded|credit balance|not logged in|/login|authenticat|oauth|invalid api key|internal server error|connection error", re.I)
INFRA_STATUS = {401, 403, 408, 429, 500, 502, 503, 504, 529}

OTHER_CLIS = {"astra": ("codex", "gpt-6.3-astra"), "carbon": ("agy", "gemini-4-carbon-high"), "neon": ("agy", "gemini-4-neon-high")}
OUTSIDE = ("/home/ubuntu/project", "model-effort-bench", "agm-go", ".claude/projects", ".claude-", ".codex/", ".gemini/", "git@github.com", "github.com/Eden-Sun/agents-manager.git")
NETWORK = re.compile(r"\b(curl|wget)\b[^|;&]*https?://(?!localhost|127\.0\.0\.1)")

lock = threading.Lock()


def cli_of(model):
    return OTHER_CLIS.get(model, ("claude", model))[0]


def now():
    return datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def accounts():
    path = os.path.join(WORK, "accounts.json")
    with open(path) as f:
        return json.load(f)


def bin_dir():
    d = os.path.join(WORK, "bin")
    os.makedirs(d, exist_ok=True)
    for name in ("claude", "codex", "agy"):
        found = shutil.which(name, path=os.path.join(HOME, ".local/bin") + os.pathsep + os.environ.get("PATH", ""))
        if not found:
            continue
        link = os.path.join(d, name)
        target = os.path.realpath(found)
        if os.path.realpath(link) != target:
            if os.path.lexists(link):
                os.remove(link)
            try:
                os.symlink(target, link)
            except FileExistsError:
                pass
    return d


def clean_env(model=None):
    empty_gh = os.path.join(WORK, "empty-gh")
    os.makedirs(empty_gh, exist_ok=True)
    env = {
        "HOME": HOME,
        "USER": os.environ.get("USER", "ubuntu"),
        "LANG": "C.UTF-8",
        "TERM": "dumb",
        "PATH": os.pathsep.join([os.path.join(HOME, ".local/go/bin"), os.path.join(HOME, "go/bin"), bin_dir(), "/usr/local/bin", "/usr/bin", "/bin"]),
        "XDG_RUNTIME_DIR": "/run/user/%d" % os.getuid(),
        "GH_CONFIG_DIR": empty_gh,
        "DISABLE_AUTOUPDATER": "1",
        "GIT_TERMINAL_PROMPT": "0",
    }
    if model:
        cfg = accounts().get(model)
        if cli_of(model) == "claude" and cfg:
            env["CLAUDE_CONFIG_DIR"] = cfg
        elif cli_of(model) == "agy" and cfg:
            env.update(HOME=cfg["home"], GOPATH=os.path.join(HOME, "go"), GOCACHE=os.path.join(HOME, ".cache/go-build"),
                       XDG_CACHE_HOME=os.path.join(HOME, ".cache"), GIT_CONFIG_GLOBAL=os.path.join(HOME, ".gitconfig"))
    return env


def config_dir(model):
    return accounts().get(model) or os.path.join(HOME, ".claude")


def sh(cmd, cwd, env=None, timeout=1800):
    try:
        r = subprocess.run(cmd, cwd=cwd, env=env or clean_env(), shell=isinstance(cmd, str), capture_output=True, text=True, timeout=timeout, stdin=subprocess.DEVNULL)
        return r.returncode, r.stdout, r.stderr
    except subprocess.TimeoutExpired as e:
        return 124, (e.stdout or b"").decode("utf-8", "replace") if isinstance(e.stdout, bytes) else (e.stdout or ""), "timeout after %ds" % timeout


def load_tasks():
    out = {}
    for d in sorted(os.listdir(TASKS_DIR)):
        p = os.path.join(TASKS_DIR, d, "task.json")
        if os.path.exists(p):
            with open(p) as f:
                t = json.load(f)
            with open(os.path.join(TASKS_DIR, d, "prompt.md")) as f:
                t["prompt"] = f.read()
            t["dir"] = os.path.join(TASKS_DIR, d)
            out[t["id"]] = t
    return out


def base_tar(task):
    return os.path.join(WORK, "base", task["id"] + ".tar")


def make_base(task):
    os.makedirs(os.path.join(WORK, "base"), exist_ok=True)
    tar = base_tar(task)
    if task["kind"] == "repo":
        subprocess.run(["git", "-C", REPO, "archive", "-o", tar, task["parent"]], check=True)
        subprocess.run(["tar", "--delete", "-f", tar, ".mcp.json"], check=False, capture_output=True)
    else:
        subprocess.run(["tar", "-cf", tar, "-C", os.path.join(task["dir"], "base"), "."], check=True)
    return tar


def make_tree(task, path):
    shutil.rmtree(path, ignore_errors=True)
    os.makedirs(path)
    subprocess.run(["tar", "-xf", base_tar(task), "-C", path], check=True)
    for junk in (".mcp.json", ".codegraph"):
        p = os.path.join(path, junk)
        if os.path.isdir(p):
            shutil.rmtree(p)
        elif os.path.exists(p):
            os.remove(p)
    env = clean_env()
    rc, out, err = sh("git init -q -b main && git add -A && git -c user.name=bench -c user.email=bench@localhost commit -q -m base && git rev-parse HEAD", path, env)
    if rc != 0:
        raise RuntimeError("git init failed: " + err[-500:])
    return out.strip().splitlines()[-1]


def go_root(task, tree):
    return os.path.join(tree, "godaemon") if task["kind"] == "repo" else tree


def hidden_root(task):
    return os.path.join(task["dir"], "hidden")


def copy_hidden(task, tree):
    root = hidden_root(task)
    for d, _, files in os.walk(root):
        for f in files:
            src = os.path.join(d, f)
            dst = os.path.join(tree, os.path.relpath(src, root))
            os.makedirs(os.path.dirname(dst), exist_ok=True)
            shutil.copyfile(src, dst)


def go_cmd(args, cwd, timeout):
    for attempt in range(6):
        rc, out, err = sh(["go"] + args, cwd, timeout=timeout)
        if rc == 76 or "no sandbox slot" in err:
            time.sleep(60)
            continue
        return rc, out, err
    return rc, out, err


def grade(task, tree, changed):
    root = go_root(task, tree)
    pkgs = list(task["packages"])
    if task["kind"] == "repo":
        for f in changed:
            if f.startswith("godaemon/") and f.endswith(".go"):
                rel = "./" + os.path.dirname(f)[len("godaemon/"):] + "/"
                if rel not in pkgs and os.path.isdir(os.path.join(root, rel)):
                    pkgs.append(rel)
    copy_hidden(task, tree)
    log = []
    rc_build, out, err = go_cmd(["build", "./..."], root, 1500)
    log.append("$ go build ./... rc=%d\n%s%s" % (rc_build, out[-3000:], err[-3000:]))
    rc_vet, out, err = go_cmd(["vet"] + pkgs, root, 1500)
    log.append("$ go vet %s rc=%d\n%s%s" % (" ".join(pkgs), rc_vet, out[-3000:], err[-3000:]))
    rc_test, out, err = go_cmd(["test", "-json", "-count=1", "-timeout", "900s"] + pkgs, root, 1800)
    res, build_failed, tail = {}, False, []
    for line in out.splitlines():
        try:
            e = json.loads(line)
        except ValueError:
            tail.append(line)
            continue
        act = e.get("Action")
        pkg = e.get("Package", "")
        short = pkg.split("/godaemon/")[-1] if "/godaemon/" in pkg else pkg.split("bench/")[-1]
        if act == "build-fail" or (act == "output" and "[build failed]" in e.get("Output", "")):
            build_failed = True
        if act in ("output", "build-output") and len(tail) < 400 and (e.get("Test") is None or "FAIL" in e.get("Output", "") or "_test.go" in e.get("Output", "")):
            tail.append(e.get("Output", "").rstrip("\n"))
        if e.get("Test") and "/" not in e["Test"] and act in ("pass", "fail", "skip"):
            res[short + ":" + e["Test"]] = act
    log.append("$ go test %s rc=%d build_failed=%s\n%s\n%s" % (" ".join(pkgs), rc_test, build_failed, "\n".join(tail)[-6000:], err[-2000:]))
    targets = {t: res.get(t, "missing") for t in task["target"]}
    target_pass = all(v == "pass" for v in targets.values())
    others = sorted(k for k, v in res.items() if v == "fail" and k not in task["target"])
    return {
        "packages": pkgs,
        "build_ok": rc_build == 0,
        "vet_ok": rc_vet == 0,
        "test_rc": rc_test,
        "test_build_failed": build_failed,
        "targets": targets,
        "graded_pass": rc_build == 0 and target_pass,
        "broke_other": others,
        "log": "\n\n".join(log),
    }


def diff_of(tree, base_sha):
    sh("git add -A", tree)
    _, numstat, _ = sh(["git", "diff", "--cached", "--numstat", base_sha], tree)
    _, patch, _ = sh(["git", "diff", "--cached", base_sha], tree)
    files, added, deleted = [], 0, 0
    for line in numstat.splitlines():
        a, d, f = line.split("\t", 2)
        files.append(f)
        added += int(a) if a.isdigit() else 0
        deleted += int(d) if d.isdigit() else 0
    return files, added, deleted, patch


def transcript_paths(model, session_id, tree):
    root = os.path.join(config_dir(model), "projects")
    if session_id:
        hits = glob.glob(os.path.join(root, "*", session_id + ".jsonl")) + glob.glob(os.path.join(root, "*", session_id, "**", "*.jsonl"), recursive=True)
        if hits:
            return hits
    slug = re.sub(r"[^A-Za-z0-9]", "-", tree)
    return glob.glob(os.path.join(root, slug, "*.jsonl"))


def note_access(text, tree, outside, network):
    text = text.replace(tree, "<TREE>")
    for needle in OUTSIDE:
        if needle in text and len(outside) < 5:
            outside.append(needle + ": " + text[:300])
    if NETWORK.search(text) and len(network) < 5:
        network.append(text[:300])


def scan_transcript(model, session_id, tree):
    tools, outside, usage = {}, [], {"input_tokens": 0, "output_tokens": 0, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0}
    seen = set()
    network = []
    paths = transcript_paths(model, session_id, tree)
    for path in paths:
        try:
            f = open(path, errors="replace")
        except OSError:
            continue
        with f:
            for line in f:
                try:
                    e = json.loads(line)
                except ValueError:
                    continue
                msg = e.get("message") if isinstance(e.get("message"), dict) else None
                if not msg or msg.get("role") != "assistant":
                    continue
                mid = msg.get("id")
                if mid and mid not in seen and isinstance(msg.get("usage"), dict):
                    seen.add(mid)
                    for k in usage:
                        usage[k] += int(msg["usage"].get(k) or 0)
                for block in msg.get("content") or []:
                    if not isinstance(block, dict) or block.get("type") != "tool_use":
                        continue
                    tools[block.get("name", "?")] = tools.get(block.get("name", "?"), 0) + 1
                    note_access(json.dumps(block.get("input"), ensure_ascii=False), tree, outside, network)
    return {"transcripts": len(paths), "tools": tools, "outside_access": outside, "network_access": network, "transcript_usage": usage}


def claude_cmd(prompt, model, effort):
    return ["claude", "-p", prompt, "--model", model, "--effort", effort, "--output-format", "json",
            "--setting-sources", "project", "--strict-mcp-config", "--disallowedTools", "WebSearch", "WebFetch",
            "--dangerously-skip-permissions"]


def cli_cmd(prompt, model, effort, tree):
    cli, model_id = OTHER_CLIS.get(model, ("claude", model))
    if cli == "codex":
        cmd = ["codex", "exec", "--json", "--ephemeral", "--ignore-user-config", "--ignore-rules", "--skip-git-repo-check",
               "--web-search", "disabled", "--no-subagents", "--no-read-memories"]
        for feature in ("hooks", "plugins", "apps", "browser_use", "computer_use", "image_generation", "in_app_browser"):
            cmd += ["--disable", feature]
        return cmd + ["--model", model_id, "--effort", effort, "--dangerously-bypass-approvals-and-sandbox", prompt]
    if cli == "agy":
        return ["agy", "-p", prompt, "--model", model_id, "--effort", effort, "--dangerously-skip-permissions", "--no-server",
                "--new-project", "--add-dir", tree, "--disable-slash-commands", "--output-format", "stream-json"]
    return claude_cmd(prompt, model, effort)


def json_lines(path):
    out = []
    with open(path, errors="replace") as f:
        for line in f:
            try:
                e = json.loads(line)
            except ValueError:
                continue
            if isinstance(e, dict):
                out.append(e)
    return out


def parse_codex(events, tree):
    tools, outside, network, errors, text, tokens, turns, session, done = {}, [], [], [], "", None, 0, None, False
    for e in events:
        kind = e.get("type")
        item = e.get("item") or {}
        if kind == "thread.started":
            session = e.get("thread_id")
        elif kind == "turn.completed":
            turns, done = turns + 1, True
            u = e.get("usage") or {}
            tokens = {"input": u.get("input_tokens", 0) - u.get("cached_input_tokens", 0), "output": u.get("output_tokens", 0),
                      "cache_read": u.get("cached_input_tokens", 0), "cache_creation": u.get("cache_write_input_tokens", 0),
                      "thinking": u.get("reasoning_output_tokens", 0)}
        elif kind in ("turn.failed", "error"):
            errors.append(json.dumps(e, ensure_ascii=False))
        elif kind == "item.completed":
            name = item.get("type", "?")
            if name == "agent_message":
                text = item.get("text") or ""
            elif name not in ("reasoning", "tool_call", "error"):
                tools[name] = tools.get(name, 0) + 1
                note_access(json.dumps({k: v for k, v in item.items() if k != "aggregated_output"}, ensure_ascii=False), tree, outside, network)
                if name == "web_search":
                    network.append(json.dumps(item, ensure_ascii=False)[:300])
    error = None if done and not errors else " ".join(errors) or "no turn.completed event"
    return {"session_id": session, "num_turns": turns or None, "tokens": tokens, "result_text": text[:600], "error": error,
            "tools": tools, "outside_access": outside, "network_access": network}


def parse_agy(events, tree):
    tools, outside, network, result, model_id = {}, [], [], {}, None
    for e in events:
        if e.get("event") == "init":
            model_id = (e.get("init") or {}).get("model")
        elif e.get("event") == "result":
            result = e.get("result") or {}
        elif e.get("event") == "step_update":
            step = e.get("step_update") or {}
            if step.get("step_type") != "tool" or step.get("state") == "ACTIVE":
                continue
            name = step.get("tool_name", "?")
            tools[name] = tools.get(name, 0) + 1
            params = json.dumps((step.get("tool_info") or {}).get("parameters"), ensure_ascii=False)
            note_access(params, tree, outside, network)
            if name in ("search_web", "read_url_content") or name.startswith("browser_"):
                network.append(name + ": " + params[:300])
    u = result.get("usage")
    tokens = None if not u else {"input": u.get("input_tokens", 0), "output": u.get("output_tokens", 0), "cache_read": u.get("cache_read_tokens", 0),
                                 "cache_creation": 0, "thinking": u.get("thinking_tokens", 0)}
    error = None if result.get("status") == "SUCCESS" else json.dumps(result, ensure_ascii=False)[:400] if result else "no result event"
    return {"session_id": result.get("conversation_id"), "num_turns": result.get("num_turns"), "tokens": tokens,
            "result_text": (result.get("response") or "")[:600], "error": error, "tools": tools, "outside_access": outside,
            "network_access": network, "model_ids": [model_id] if model_id else []}


def run_cli(tree, prompt, model, effort, raw_path, err_path, timeout):
    start = time.monotonic()
    env = clean_env(model)
    with open(raw_path, "wb") as out, open(err_path, "wb") as err:
        p = subprocess.Popen(cli_cmd(prompt, model, effort, tree), cwd=tree, env=env, stdin=subprocess.DEVNULL, stdout=out, stderr=err, start_new_session=True)
        timed_out = False
        try:
            rc = p.wait(timeout=timeout)
        except subprocess.TimeoutExpired:
            timed_out = True
            for sig, grace in ((signal.SIGTERM, 20), (signal.SIGKILL, 10)):
                try:
                    os.killpg(p.pid, sig)
                except ProcessLookupError:
                    break
                try:
                    p.wait(timeout=grace)
                    break
                except subprocess.TimeoutExpired:
                    continue
            rc = p.returncode if p.returncode is not None else -9
    return rc, timed_out, time.monotonic() - start


def wait_for_load():
    while True:
        with open("/proc/loadavg") as f:
            load = float(f.read().split()[0])
        if load <= MAX_LOAD:
            return
        time.sleep(15)


def run_cell(task, model, effort, rep, attempt, timeout=RUN_TIMEOUT):
    run_id = "%s__%s__%s__r%d" % (task["id"], model, effort, rep)
    tree = os.path.join(WORK, "work", "%s-a%d" % (run_id, attempt))
    for d in ("raw", "patches", "grade"):
        os.makedirs(os.path.join(RESULTS, d), exist_ok=True)
    cli = cli_of(model)
    raw_path = os.path.join(RESULTS, "raw", run_id + (".json" if cli == "claude" else ".jsonl"))
    err_path = os.path.join(RESULTS, "raw", run_id + ".stderr.txt")
    rec = {"run_id": run_id, "task": task["id"], "kind": task["kind"], "difficulty": task["difficulty"], "model_alias": model, "effort": effort,
           "rep": rep, "attempt": attempt, "cli": cli, "started_at": now(), "status": "ok", "flags": []}
    if cli == "agy":
        rec["account"] = (accounts().get(model) or {}).get("account", "ag0")
    try:
        base_sha = make_tree(task, tree)
        wait_for_load()
        rec["load_at_start"] = float(open("/proc/loadavg").read().split()[0])
        rc, timed_out, wall = run_cli(tree, task["prompt"], model, effort, raw_path, err_path, timeout)
        rec.update(cli_rc=rc, wall_seconds=round(wall, 1))
        result = None
        parsed = None
        try:
            if cli != "claude":
                parsed = (parse_codex if cli == "codex" else parse_agy)(json_lines(raw_path), tree)
                raise ValueError
            with open(raw_path) as f:
                result = json.load(f)
            if isinstance(result, list):
                result = next((e for e in reversed(result) if isinstance(e, dict) and e.get("type") == "result"), None)
        except (ValueError, OSError):
            result = None
        stderr = open(err_path, errors="replace").read()[-2000:]
        if "Unknown --effort" in stderr:
            rec["flags"].append("effort_not_accepted")
        session_id = None
        if result:
            session_id = result.get("session_id")
            mu = result.get("modelUsage") or {}
            rec.update(
                session_id=session_id, is_error=result.get("is_error"), subtype=result.get("subtype"), stop_reason=result.get("stop_reason"),
                api_error_status=result.get("api_error_status"), total_cost_usd=result.get("total_cost_usd"), duration_ms=result.get("duration_ms"),
                duration_api_ms=result.get("duration_api_ms"), num_turns=result.get("num_turns"), usage=result.get("usage"), model_usage=mu,
                model_ids=sorted(mu.keys()),
                tokens={
                    "input": sum(v.get("inputTokens", 0) for v in mu.values()),
                    "output": sum(v.get("outputTokens", 0) for v in mu.values()),
                    "cache_read": sum(v.get("cacheReadInputTokens", 0) for v in mu.values()),
                    "cache_creation": sum(v.get("cacheCreationInputTokens", 0) for v in mu.values()),
                    "thinking": sum(v.get("thinkingTokens", 0) for v in mu.values()),
                },
                result_text=(result.get("result") or "")[:600],
            )
        if parsed:
            rec.update({k: v for k, v in parsed.items() if k not in ("error", "tools", "outside_access", "network_access")})
            rec.setdefault("model_ids", [OTHER_CLIS[model][1]])
        if timed_out:
            rec["status"] = "timeout"
            rec["flags"].append("timeout")
            rec["error"] = "wall clock cap %ds" % timeout
        elif parsed:
            if parsed["error"] or rc != 0:
                text = (parsed["error"] or "rc=%s" % rc) + " " + stderr
                rec["status"] = "infra_error" if INFRA_PATTERN.search(text) else "cli_error"
                rec["error"] = text[:400]
        elif not result:
            rec["status"] = "infra_error" if INFRA_PATTERN.search(stderr) else "cli_error"
            rec["error"] = "no JSON result, rc=%s: %s" % (rc, stderr[-400:])
        elif result.get("is_error"):
            text = (result.get("result") or "") + " " + stderr
            infra = result.get("api_error_status") in INFRA_STATUS or INFRA_PATTERN.search(text)
            rec["status"] = "infra_error" if infra else "cli_error"
            rec["error"] = text[:400]
        scan = parsed or scan_transcript(model, session_id, tree)
        rec.update(tools=scan["tools"], tool_calls=sum(scan["tools"].values()))
        if not parsed:
            rec["transcripts"] = scan["transcripts"]
        if scan["network_access"]:
            rec["flags"].append("web_access")
            rec["network_access"] = scan["network_access"][:5]
        if scan["outside_access"]:
            rec["flags"].append("outside_access")
            rec["outside_access"] = scan["outside_access"]
        if not result and not parsed:
            rec["transcript_usage"] = scan["transcript_usage"]
        if rec["status"] == "infra_error":
            return rec
        files, added, deleted, patch = diff_of(tree, base_sha)
        with open(os.path.join(RESULTS, "patches", run_id + ".diff"), "w") as f:
            f.write(patch)
        rec.update(diff_files=files, diff_added=added, diff_deleted=deleted)
        if not files:
            rec["flags"].append("no_change")
        if any(f.endswith("_test.go") for f in files):
            rec["flags"].append("changed_tests")
        t0 = time.monotonic()
        g = grade(task, tree, files)
        with open(os.path.join(RESULTS, "grade", run_id + ".txt"), "w") as f:
            f.write(g.pop("log"))
        rec["grade"] = g
        rec["grade_seconds"] = round(time.monotonic() - t0, 1)
        if not g["build_ok"]:
            rec["flags"].append("build_fail")
        if not g["vet_ok"]:
            rec["flags"].append("vet_fail")
        if g["test_build_failed"]:
            rec["flags"].append("test_build_fail")
        if g["broke_other"]:
            rec["flags"].append("broke_other")
        rec["pass"] = bool(g["graded_pass"]) and rec["status"] == "ok"
    except Exception as e:
        rec["status"] = "harness_error"
        rec["error"] = "%s: %s" % (type(e).__name__, e)
    finally:
        rec["finished_at"] = now()
        if rec["status"] != "harness_error":
            shutil.rmtree(tree, ignore_errors=True)
    return rec


def append(path, obj):
    with lock:
        with open(path, "a") as f:
            f.write(json.dumps(obj, ensure_ascii=False) + "\n")


def progress(text):
    with lock:
        with open(os.path.join(RESULTS, "progress.log"), "a") as f:
            f.write("%s %s\n" % (now(), text))


def finished_cells():
    done = {}
    path = os.path.join(RESULTS, "runs.jsonl")
    if os.path.exists(path):
        with open(path) as f:
            for line in f:
                try:
                    r = json.loads(line)
                except ValueError:
                    continue
                done[r["run_id"]] = r
    return done


def run_pass(tasks, cells, jobs, lanes=False):
    done = finished_cells()
    todo = [c for c in cells if "%s__%s__%s__r%d" % c not in done]
    total = len(cells)
    state = {"n": total - len(todo), "blocked": {}, "attempts": {}}
    queue = list(todo)
    qlock = threading.Lock()

    def take(lane):
        with qlock:
            t = time.time()
            if lane and not any(c[1] == lane for c in queue):
                return None
            for i, c in enumerate(queue):
                if lane and c[1] != lane:
                    continue
                if state["blocked"].get(c[1], 0) <= t:
                    return queue.pop(i)
            return None if not queue else "wait"

    def worker(lane):
        while True:
            c = take(lane)
            if c is None:
                return
            if c == "wait":
                time.sleep(30)
                continue
            task_id, model, effort, rep = c
            with qlock:
                attempt = state["attempts"].get(c, 0) + 1
                state["attempts"][c] = attempt
            rec = run_cell(tasks[task_id], model, effort, rep, attempt)
            if rec["status"] == "infra_error" and attempt < INFRA_ATTEMPTS:
                append(os.path.join(RESULTS, "attempts.jsonl"), rec)
                wait = min(60, 15 * attempt) * 60
                with qlock:
                    state["blocked"][model] = max(state["blocked"].get(model, 0), time.time() + wait)
                    queue.insert(0, c) if lane else queue.append(c)
                progress("RETRY %s attempt=%d infra_error wait=%dmin %s" % (rec["run_id"], attempt, wait // 60, (rec.get("error") or "")[:160].replace("\n", " ")))
                continue
            append(os.path.join(RESULTS, "runs.jsonl"), rec)
            with qlock:
                state["n"] += 1
                n = state["n"]
            progress("%d/%d %s status=%s pass=%s wall=%ss cost=%s turns=%s model=%s flags=%s" % (
                n, total, rec["run_id"], rec["status"], rec.get("pass"), rec.get("wall_seconds"), rec.get("total_cost_usd"), rec.get("num_turns"),
                ",".join(rec.get("model_ids") or []), ",".join(rec["flags"]) or "-"))

    models = sorted({c[1] for c in cells})
    threads = [threading.Thread(target=worker, args=(m,)) for m in (models if lanes else [None] * jobs)]
    for t in threads:
        t.start()
    for t in threads:
        t.join()
    done = finished_cells()
    return [done.get("%s__%s__%s__r%d" % c) for c in cells]


def cells_for(tasks, rep, only):
    cells = [(t, m, e, rep) for t in tasks for m in MODELS for e in EFFORTS]
    if only:
        cells = [c for c in cells if all(c[i] in v for i, v in only.items())]
    random.Random(SEED + rep).shuffle(cells)
    if 0 in only:
        cells.sort(key=lambda c: only[0].index(c[0]))
    return cells


def cmd_prepare(args):
    tasks = load_tasks()
    os.makedirs(RESULTS, exist_ok=True)
    report = []
    for t in tasks.values():
        make_base(t)
        tree = os.path.join(WORK, "work", "prepare-" + t["id"])
        make_tree(t, tree)
        before = grade(t, tree, [])
        if t["kind"] == "repo":
            for f in t["fix_files"]:
                out = subprocess.run(["git", "-C", REPO, "show", "%s:%s" % (t["fix"], f)], capture_output=True, text=True, check=True).stdout
                os.makedirs(os.path.dirname(os.path.join(tree, f)), exist_ok=True)
                with open(os.path.join(tree, f), "w") as fh:
                    fh.write(out)
            changed = t["fix_files"]
        else:
            src = os.path.join(t["dir"], "reference", t["package"] + ".go")
            shutil.copyfile(src, os.path.join(tree, t["package"], t["package"] + ".go"))
            changed = []
        after = grade(t, tree, changed)
        row = {"task": t["id"], "difficulty": t["difficulty"],
               "base": {k: before[k] for k in ("build_ok", "vet_ok", "test_build_failed", "targets", "graded_pass", "broke_other")},
               "fixed": {k: after[k] for k in ("build_ok", "vet_ok", "test_build_failed", "targets", "graded_pass", "broke_other")}}
        row["ok"] = (not before["graded_pass"]) and (not before["test_build_failed"] or t["kind"] == "algo") and after["graded_pass"] and after["vet_ok"] and not after["broke_other"]
        report.append(row)
        print(json.dumps(row, ensure_ascii=False), flush=True)
        shutil.rmtree(tree, ignore_errors=True)
    with open(os.path.join(RESULTS, "prepare.json"), "w") as f:
        json.dump(report, f, indent=1, ensure_ascii=False)
    return 0 if all(r["ok"] for r in report) else 1


def parse_only(text):
    only = {}
    for part in filter(None, (text or "").split(";")):
        k, v = part.split("=")
        only[{"task": 0, "model": 1, "effort": 2}[k]] = v.split(",")
    return only


def cmd_run(args):
    tasks = load_tasks()
    os.makedirs(RESULTS, exist_ok=True)
    for t in tasks.values():
        if not os.path.exists(base_tar(t)):
            make_base(t)
    if args.lanes and len(MODELS) > JOBS:
        raise SystemExit("--lanes runs one job per model: at most %d models" % JOBS)
    meta = {"clis": {m: cli_cmd("<prompt>", m, "<effort>", "<tree>") for m in MODELS},
            "versions": {c: subprocess.run([c, "--version"], env=clean_env(), capture_output=True, text=True).stdout.strip() for c in sorted({cli_of(m) for m in MODELS})},
            "started_at": now(), "seed": SEED, "jobs": args.jobs, "max_load": MAX_LOAD, "timeout_s": RUN_TIMEOUT, "reps": args.reps,
            "pid": os.getpid()}
    append(os.path.join(RESULTS, "meta.jsonl"), meta)
    progress("START pid=%d reps=%s jobs=%d only=%s" % (os.getpid(), args.reps, args.jobs, args.only or "-"))
    rc = 0
    try:
        for rep in range(1, args.reps + 1):
            recs = run_pass(tasks, cells_for(tasks, rep, parse_only(args.only)), args.jobs, args.lanes)
            bad = [r for r in recs if r is None or r["status"] in ("infra_error", "harness_error")]
            progress("PASS_DONE rep=%d cells=%d unclean=%d" % (rep, len(recs), len(bad)))
            if bad:
                rc = 2
                break
    except Exception as e:
        progress("CRASH %s: %s" % (type(e).__name__, e))
        rc = 1
    progress("BENCH_DONE rc=%d" % rc)
    return rc


def cmd_summary(args):
    runs = list(finished_cells().values())
    cells = {}
    for r in runs:
        cells.setdefault((r["task"], r["model_alias"], r["effort"]), []).append(r)
    print("task\tmodel\teffort\treps\tpass\twall_s\tcost_usd\tturns\tout_tok\tflags")
    for key in sorted(cells, key=lambda k: (k[0], k[1], EFFORTS.index(k[2]))):
        rs = cells[key]
        avg = lambda f: round(sum(f(r) or 0 for r in rs) / len(rs), 2)
        print("\t".join(map(str, [key[0], key[1], key[2], len(rs), "%d/%d" % (sum(1 for r in rs if r.get("pass")), len(rs)), avg(lambda r: r.get("wall_seconds")),
                                   avg(lambda r: r.get("total_cost_usd")), avg(lambda r: r.get("num_turns")), avg(lambda r: (r.get("tokens") or {}).get("output")),
                                   ",".join(sorted({f for r in rs for f in r["flags"]})) or "-"])))
    return 0


def main():
    ap = argparse.ArgumentParser()
    sub = ap.add_subparsers(dest="cmd", required=True)
    sub.add_parser("prepare")
    r = sub.add_parser("run")
    r.add_argument("--reps", type=int, default=2)
    r.add_argument("--jobs", type=int, default=JOBS)
    r.add_argument("--only", default="")
    r.add_argument("--lanes", action="store_true")
    sub.add_parser("summary")
    args = ap.parse_args()
    sys.exit({"prepare": cmd_prepare, "run": cmd_run, "summary": cmd_summary}[args.cmd](args))


if __name__ == "__main__":
    main()
