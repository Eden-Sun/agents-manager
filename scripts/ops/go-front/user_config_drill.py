#!/usr/bin/env python3
import base64, hashlib, json, os, re, shutil, sys, urllib.error, urllib.request
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import shim_drill as sd

PROVIDERS = ("claude", "codex", "grok", "agy", "muse")
BOTS = {"c1": "claude", "x1": "codex", "g1": "grok", "a1": "agy", "m1": "muse"}
USER_JSON_CLAUDE = """{
    "theme": "dark",
    "hooks": {
        "Stop": [{"hooks": [{"type": "command", "command": "/usr/local/bin/user-stop.sh"}]}],
        "SessionStart": [{"hooks": [{"type": "command", "command": "/home/u/.agents-manager-old/hook.sh session"}]}]
    },
    "statusLine": {"type": "command", "command": "/usr/local/bin/user-statusline.sh"},
    "enabledPlugins": {"formatter@tools": true}
}
"""
USER_JSON_CODEX = "{\n\t\"hooks\": {\n\t\t\"Stop\": [\n\t\t\t{\"hooks\": [{\"type\": \"command\", \"command\": \"/usr/local/bin/user-codex-stop.sh\", \"timeout\": 9}]}\n\t\t]\n\t}\n}\n"
USER_TOML_CODEX = "# my codex config\nmodel = \"gpt-user\"\n\n[hooks.state]\n\"user-key\" = { trusted_hash = \"sha256:user\" }\n"
USER_JSON_GROK = "{\"hooks\":{\"PreToolUse\":[{\"hooks\":[{\"type\":\"command\",\"command\":\"/opt/user-grok-guard.sh\"}]}]}}\n"
USER_JSON_AGY = "{\n  \"hooks\": {\n    \"Stop\": [{\"hooks\": [{\"type\": \"command\", \"command\": \"/opt/user-agy-stop.sh\"}]}]\n  }\n}\n"
BROKEN_JSON_AGY_SETTINGS = "{\"theme\": \"dark\",}\n"
USER_MUSE = "[ui]\ncolor = \"green\"\n"


def write(path: Path, text: str, mode: int = 0o644) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text)
    path.chmod(mode)


USER_CHECKS = {
    "claude": (".claude/settings.json", ["/usr/local/bin/user-stop.sh", "/usr/local/bin/user-statusline.sh", "formatter@tools"], False),
    "codex-hooks": (".codex/hooks.json", ["/usr/local/bin/user-codex-stop.sh"], False),
    "codex-config-symlink": (".codex/config.toml", ["# my codex config", "gpt-user", "user-key"], False),
    "grok-readonly": (".grok/hooks/user.json", ["/opt/user-grok-guard.sh"], True),
    "agy-hooks": (".gemini/config/hooks.json", ["/opt/user-agy-stop.sh"], False),
    "agy-broken-json": (".gemini/antigravity-cli/settings.json", [], True),
    "muse": (".config/muse/config.toml", ['color = "green"'], True),
}


USER_PATHS = [v[0] for v in USER_CHECKS.values()] + [".gemini/antigravity-cli/settings.json", ".config/muse/config.toml", ".grok/hooks/user.json", "dotfiles/codex-config.toml"]


def prepare_user_files(home: Path) -> dict:
    write(home / ".claude/settings.json", USER_JSON_CLAUDE)
    write(home / ".codex/hooks.json", USER_JSON_CODEX)
    write(home / "dotfiles/codex-config.toml", USER_TOML_CODEX)
    (home / ".codex").mkdir(parents=True, exist_ok=True)
    os.symlink("../dotfiles/codex-config.toml", home / ".codex/config.toml")
    write(home / ".grok/hooks/user.json", USER_JSON_GROK, 0o444)
    write(home / ".gemini/config/hooks.json", USER_JSON_AGY)
    write(home / ".gemini/antigravity-cli/settings.json", BROKEN_JSON_AGY_SETTINGS)
    write(home / ".config/muse/config.toml", USER_MUSE)
    return {"original": {rel: (home / rel).read_bytes() for rel in ["dotfiles/codex-config.toml", ".grok/hooks/user.json", ".gemini/antigravity-cli/settings.json", ".config/muse/config.toml"]}}


def mask(rel: str, data: bytes) -> bytes:
    if rel.endswith("trusted_folders.toml"):
        return re.sub(rb"decided_at = \d+", b"decided_at = <epoch>", data)
    return data


def tree(home: Path) -> dict:
    out = {}
    for root, dirs, files in os.walk(home, followlinks=False):
        for name in dirs + files:
            p = Path(root) / name
            rel = str(p.relative_to(home))
            if p.is_symlink():
                out[rel] = {"link": os.readlink(p)}
            elif p.is_file():
                data = mask(rel, p.read_bytes())
                out[rel] = {"sha": hashlib.sha256(data).hexdigest(), "size": len(data), "mode": oct(p.stat().st_mode & 0o777)}
    return dict(sorted(out.items()))


def write_projection(root: Path, data: Path, port: int, project: Path) -> None:
    lines = [f"[server]\nlisten = \"127.0.0.1:{port}\"\ndata_dir = \"{data}\"\n",
             f"[[projects]]\nid = 'p1'\nlabel = 'drill project'\nhost = 'local'\npath = '{project}'\n"]
    for bid, kind in BOTS.items():
        lines.append(f"[[projects.bots]]\nid = '{bid}'\nname = 'bot-{kind}'\nkind = '{kind}'\n")
    (data / "config.toml").write_text("".join(lines))


def fake_providers(bin_dir: Path) -> None:
    for name in PROVIDERS:
        p = bin_dir / name
        p.write_text("#!/bin/sh\necho 1.0.0-fake\nexit 0\n")
        p.chmod(0o755)


def start_bots(binp: Path, kind: str, side: Path, procs: sd.Procs, project: Path) -> dict:
    data = side / "data"
    port = sd.free_port()
    write_projection(side, data, port, project)
    home = sd.Home(side)
    fake_providers(home.bin)
    sd.start_herdr(procs, f"herdr-{kind}-{side.name}", home)
    argv = [str(binp), "serve", "--config", str(data / "config.toml")] if kind == "rust" else [str(binp), "--live", "--port", str(port), "--data-dir", str(data)]
    proc = procs.start(f"{kind}-{side.name}", argv, home.env(), f"{kind}-{side.name}.log")
    sd.wait_health(port, proc)
    token = (data / "ui-token").read_text().strip()
    results = {}
    for bid in BOTS:
        req = urllib.request.Request(f"http://127.0.0.1:{port}/api/bots/{bid}/start", method="POST", headers={"X-AM-Token": token})
        try:
            with urllib.request.urlopen(req, timeout=120) as r:
                results[bid] = [r.status, r.read()[:200].decode(errors="replace")]
        except urllib.error.HTTPError as e:
            results[bid] = [e.code, e.read()[:200].decode(errors="replace")]
    procs.stop(f"{kind}-{side.name}")
    procs.stop(f"herdr-{kind}-{side.name}")
    return results


def rounds_run(name: str, sequence: list, work: Path, base: Path, binaries: dict, procs: sd.Procs, project: Path) -> dict:
    side = work / "live"
    if side.exists():
        shutil.rmtree(side)
    side.mkdir(parents=True)
    shutil.copytree(base / "home", side / "home", symlinks=True, ignore=shutil.ignore_patterns("*.sock"))
    shutil.copytree(base / "data", side / "data", symlinks=True, ignore=shutil.ignore_patterns("*.sock"))
    snaps, starts = [], []
    for i, kind in enumerate(sequence):
        starts.append({"kind": kind, "result": start_bots(binaries[kind], kind, side, procs, project)})
        snaps.append(tree(side / "home"))
    files = {}
    for rel in USER_PATHS:
        f = side / "home" / rel
        if f.is_file():
            files[rel] = base64.b64encode(mask(rel, f.read_bytes())).decode()
    return {"starts": starts, "snapshots": snaps, "files_final": files}


def main() -> int:
    import argparse
    ap = argparse.ArgumentParser()
    ap.add_argument("--work", required=True)
    ap.add_argument("--rust", required=True)
    ap.add_argument("--go", required=True)
    ap.add_argument("--repo", required=True)
    args = ap.parse_args()
    work = sd.guard(Path(args.work))
    if work.exists():
        shutil.rmtree(work)
    work.mkdir(parents=True)
    sd.PROJECT = work / "base" / "project"
    binaries = {"rust": Path(args.rust), "go": Path(args.go)}
    procs = sd.Procs(work)
    base = work / "base"
    try:
        base.mkdir(parents=True)
        (base / "project").mkdir()
        fixture_root = base
        fixture_home = sd.Home(fixture_root)
        fixture_data = base / "data"
        fixture_data.mkdir(parents=True)
        fport = sd.free_port()
        write_projection(base, fixture_data, fport, sd.PROJECT)
        fake_providers(fixture_home.bin)
        sd.start_herdr(procs, "herdr-fixture", fixture_home)
        proc = procs.start("fixture", [str(binaries["rust"]), "serve", "--config", str(fixture_data / "config.toml")], fixture_home.env(), "fixture.log")
        sd.wait_health(fport, proc)
        procs.stop("fixture")
        procs.stop("herdr-fixture")
        prepared = prepare_user_files(base / "home")
        report = {"runs": {}}
        plans = {"single-rust": ["rust"], "single-go": ["go"], "rotation-rgr": ["rust", "go", "rust"], "control-rrr": ["rust", "rust", "rust"]}
        for name, seq in plans.items():
            report["runs"][name] = rounds_run(name, seq, work, base, binaries, procs, sd.PROJECT)
        report["checks"] = check(report, prepared)
    finally:
        procs.stop_all()
    (work / "report.json").write_text(json.dumps(report, ensure_ascii=False, indent=2))
    print(json.dumps(report["checks"], ensure_ascii=False, indent=2))
    return 0 if all(v is True for v in report["checks"].values() if isinstance(v, bool)) else 1


def check(report: dict, prepared: dict) -> dict:
    runs = report["runs"]
    final = {k: v["snapshots"][-1] for k, v in runs.items()}
    checks = {}
    checks["single_rust_equals_single_go_bytes"] = final["single-rust"] == final["single-go"]
    checks["rotation_equals_control_bytes"] = final["rotation-rgr"] == final["control-rrr"]
    first, last = runs["control-rrr"]["snapshots"][0], runs["control-rrr"]["snapshots"][2]
    checks["control_rust_stable_no_growth"] = first == last
    first, last = runs["rotation-rgr"]["snapshots"][0], runs["rotation-rgr"]["snapshots"][2]
    checks["rotation_back_to_rust_no_growth_or_drift"] = first == last
    for label, (rel, must, unchanged) in USER_CHECKS.items():
        for run in ("single-rust", "single-go", "rotation-rgr", "control-rrr"):
            rec = final[run].get(rel)
            checks[f"{label}:{run}:present"] = rec is not None
            if rec is None:
                continue
            if "link" in rec:
                checks[f"{label}:{run}:symlink_kept"] = rec["link"] == "../dotfiles/codex-config.toml"
                continue
            data = base64.b64decode(runs[run]["files_final"][rel])
            if unchanged:
                checks[f"{label}:{run}:unchanged_bytes"] = data == prepared["original"][rel]
            for needle in must:
                checks[f"{label}:{run}:keeps:{needle[:24]}"] = needle.encode() in data
    return checks


if __name__ == "__main__":
    sys.exit(main())
