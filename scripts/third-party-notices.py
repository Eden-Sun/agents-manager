#!/usr/bin/env python3
import argparse
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
NOTICES = ROOT / "THIRD_PARTY_NOTICES.md"
TARGETS = [("linux", "amd64"), ("linux", "arm64"), ("darwin", "arm64"), ("windows", "amd64")]
LICENCE_NAME = re.compile(r"licen[cs]e|copying|notice|patents|authors", re.I)
CODE_SUFFIX = {".go", ".js", ".ts", ".mjs", ".cjs", ".json", ".png", ".svg"}
FENCE = "~~~~"
LEADING_COMMENTS = re.compile(r"""\ufeff?(?:#![^\n]*\n)?(?:\s*(?:(?:"use strict"|'use strict');)?\s*(?:/\*.*?\*/|//[^\n]*))+""", re.S)
LEGAL = re.compile(r"copyright|licen[cs]e|\(c\)", re.I)
BUILD_TOOLS = {"vite", "rolldown"}
BUILD_TOOL_CUT = "# Licenses of bundled dependencies"


def run(cmd, cwd, env=None):
    done = subprocess.run(cmd, cwd=cwd, env=env, capture_output=True, text=True)
    if done.returncode != 0:
        sys.exit(f"{' '.join(cmd)} failed:\n{done.stdout}{done.stderr}")
    return done.stdout


def licence_files(directory):
    return sorted(
        p for p in Path(directory).iterdir()
        if p.is_file() and LICENCE_NAME.search(p.name) and p.suffix.lower() not in CODE_SUFFIX
    )


def texts(root, directories):
    found = []
    for directory in sorted(directories):
        for path in licence_files(directory):
            found.append((path.relative_to(root).as_posix(), path.read_text(errors="replace")))
    return found


def legal_header(source):
    found = LEADING_COMMENTS.match(source)
    if not found or not LEGAL.search(found[0]):
        return ""
    return found[0].lstrip("\ufeff").strip("\n")


def plain(text):
    return " ".join(re.sub(r"^\s*(?:/\*+|\*+/|\*|//)|\*+/", " ", text, flags=re.M).split()).lower()


def headers(root, paths, licences):
    known = [plain(body) for _, body in licences]
    found = {}
    for path in sorted(paths):
        header = legal_header(path.read_text(encoding="utf-8", errors="replace"))
        if header and not any(plain(header) in body for body in known):
            found.setdefault(header, []).append(path.relative_to(root).as_posix())
    return [(f"Header of {', '.join(names)}", header) for header, names in found.items()]


def go_dependencies():
    modules = {}
    cwd = ROOT / "godaemon"
    for goos, goarch in TARGETS:
        env = dict(os.environ, GOOS=goos, GOARCH=goarch, CGO_ENABLED="0")
        out = run(
            ["go", "list", "-deps", "-f",
             "{{with .Module}}{{if not .Main}}{{.Path}}\t{{.Version}}\t{{.Dir}}{{end}}{{end}}\t{{.Dir}}",
             "./cmd/agents-managerd-go"],
            cwd, env,
        )
        for line in out.splitlines():
            fields = line.split("\t")
            if len(fields) != 4:
                continue
            name, version, root, package = fields
            entry = modules.setdefault((name, version), {"root": Path(root), "dirs": {Path(root)}})
            directory = Path(package)
            while directory != entry["root"] and entry["root"] in directory.parents:
                entry["dirs"].add(directory)
                directory = directory.parent
    return modules


def go_toolchain_version():
    found = re.search(r"^go (\S+)$", (ROOT / "godaemon" / "go.mod").read_text(), re.M)
    return found.group(1)


def web_dependencies():
    web = ROOT / "web"
    if not (web / "node_modules").is_dir():
        run(["bun", "install", "--frozen-lockfile"], web)
    with tempfile.TemporaryDirectory() as tmp:
        listing = Path(tmp) / "bundle.json"
        env = dict(os.environ, AM_BUNDLE_LIST=str(listing))
        run(["bun", "node_modules/vite/bin/vite.js", "build", "--outDir", str(Path(tmp) / "dist")], web, env)
        bundled = json.loads(listing.read_text())
    packages = {}
    for raw in bundled["dirs"]:
        directory = Path(raw) if Path(raw).is_absolute() else web / raw
        meta = json.loads((directory / "package.json").read_text())
        files = [Path(f) for f in bundled["files"] if Path(f).is_relative_to(directory) and Path(f).is_file()]
        packages[(meta["name"], meta["version"])] = {"root": directory, "meta": meta, "files": files}
    return packages


def heading(name, version):
    return f"{name} {version}"


def required(go, web):
    names = {heading("Go standard library and runtime", go_toolchain_version())}
    names.update(heading(*key) for key in go)
    names.update(heading(*key) for key in web)
    return names


def entries(document):
    found, fenced = set(), False
    for line in document.splitlines():
        if line == FENCE:
            fenced = not fenced
        elif not fenced and line.startswith("### "):
            found.add(line[4:].strip())
    return found


def missing(document, names):
    return sorted(set(names) - entries(document))


def block(title, facts, files):
    out = [f"### {title}", ""]
    out.extend(f"- {fact}" for fact in facts)
    out.append("")
    for name, body in files:
        out.extend([f"{name}:" if name.startswith("Header of ") else f"`{name}`:", "", FENCE, body.rstrip("\n"), FENCE, ""])
    return out


def source_url(meta):
    repo = meta.get("repository")
    url = repo.get("url", "") if isinstance(repo, dict) else (repo or "")
    url = re.sub(r"^git\+|\.git$", "", url)
    url = re.sub(r"^git://|^ssh://git@", "https://", url)
    if url and "://" not in url:
        url = "https://github.com/" + url.removeprefix("github:")
    return url or meta.get("homepage", "")


HEIC_FACTS = [
    "Built into the web bundle as a separate JavaScript chunk (`assets/heic-to-*.js`) that the page loads only when the browser cannot decode a HEIC photo itself. The chunk is embedded in the AG Man executable.",
    "The chunk contains libheif 1.23.7 and libde265 1.0.16 compiled to JavaScript with Emscripten (stated in the header of `src/lib/libheif.js` in the package; the package README says libheif 1.23.6).",
    "Sources: https://github.com/hoppergee/heic-to (npm https://www.npmjs.com/package/heic-to/v/1.6.7), https://github.com/strukturag/libheif, https://github.com/strukturag/libde265.",
    "The package ships only its own licence file (`LICENSE` below, LGPL-3.0). The other files below were added from their projects, unmodified.",
]
HEIC_EXTRA = [
    ("gpl-3.0.txt", "GNU GPL 3.0, which LGPL-3.0 refers to", "https://www.gnu.org/licenses/gpl-3.0.txt"),
    ("libheif-v1.23.7-COPYING", "`COPYING` of libheif, tag v1.23.7", "https://github.com/strukturag/libheif/blob/v1.23.7/COPYING"),
    ("libde265-v1.0.16-COPYING", "`COPYING` of libde265, tag v1.0.16", "https://github.com/strukturag/libde265/blob/v1.0.16/COPYING"),
    ("emscripten-LICENSE", "`LICENSE` of Emscripten; the package does not say which Emscripten version built the chunk, so this is the file at one commit of its main branch",
     "https://github.com/emscripten-core/emscripten/blob/3619a4ccc0caf429721179071c1f2c52c47e961c/LICENSE"),
]


def other_parts():
    opencc = ROOT / "godaemon/internal/msgtranslate/zhconvert/data"
    out = ["## Data and code carried in this repository", ""]
    out += block(
        "OpenCC dictionaries",
        ["Embedded in the executable: STPhrases, STCharacters, TWPhrases and TWVariants, gzip-compressed, otherwise unmodified.",
         "Source: https://github.com/BYVoid/OpenCC, taken from the ferrous-opencc 0.4.0 crate. Licence: Apache-2.0."],
        [("NOTICE", (opencc / "NOTICE").read_text()), ("LICENSE", (opencc / "LICENSE").read_text())],
    )
    out += block(
        "Feather icon outlines",
        ["The phone and phone-off outlines in the voice call buttons match Feather's `phone` and `phone-off` path data; other inline icons resemble Feather or Lucide ones. The repository does not record where they were copied from.",
         "Source: https://github.com/feathericons/feather."],
        [("LICENSE", (ROOT / "scripts/third-party-licenses/feather-LICENSE").read_text())],
    )
    out += block(
        "Voice call ALSA plugin",
        ["`godaemon/internal/voicecall/alsaplugin/agm.c` is AG Man's own source; the compiled `.so` (Linux builds only) is embedded in the executable.",
         "Compiled with Zig 0.16.0 against the headers of alsa-lib 1.2.11 (https://www.alsa-project.org, LGPL-2.1-or-later). alsa-lib itself is not included: the plugin links to the `libasound.so.2` already on the computer."],
        [],
    )
    out += block(
        "Voice call Mac helper",
        ["`agm-call` is AG Man's own Swift source; the compiled Apple silicon binary is embedded in the executable.",
         "It uses frameworks and the Swift runtime that are part of macOS. BlackHole 2ch is not included; the user installs it separately."],
        [],
    )
    out += ["## Fonts", "", "No font files are included; the pages use fonts already on the device.", ""]
    return out


def render(go, web):
    out = [
        "# Third-party notices",
        "",
        "AG Man's own code is under the MIT licence in `LICENSE`. The released executable also contains the parts below.",
        "Generated by `python3 scripts/third-party-notices.py`; do not edit by hand.",
        "",
        "## Go",
        "",
    ]
    goroot = Path(run(["go", "env", "GOROOT"], ROOT / "godaemon").strip())
    out += block(
        heading("Go standard library and runtime", go_toolchain_version()),
        ["Source: https://go.dev/dl/"],
        texts(goroot, [goroot]),
    )
    for name, version in sorted(go):
        entry = go[(name, version)]
        files = texts(entry["root"], entry["dirs"])
        facts = [f"Source: https://pkg.go.dev/{name}@{version}"]
        if not files:
            facts.append("No licence file in the module.")
        out += block(heading(name, version), facts, files)
    out += ["## Web interface", ""]
    for name, version in sorted(web):
        entry = web[(name, version)]
        files = texts(entry["root"], [entry["root"]])
        meta = entry["meta"]
        facts = [f"Declared licence: {meta.get('license', 'none declared')}", f"Source: {source_url(meta) or 'not stated by the package'}"]
        if not files:
            facts.append("The package ships no licence file.")
        if name == "heic-to":
            facts += HEIC_FACTS
            facts += [f"`{file}`: {what}, from {url}" for file, what, url in HEIC_EXTRA]
            files += [(file, (ROOT / "scripts/third-party-licenses" / file).read_text(encoding="utf-8")) for file, _, _ in HEIC_EXTRA]
        if name in BUILD_TOOLS:
            facts.append("Build tool: only its small runtime helper code is in the bundle, so only its own licence is given here.")
            files = [(path, body.split(BUILD_TOOL_CUT)[0]) for path, body in files if path.startswith("LICENSE")]
        files += headers(entry["root"], entry["files"], files)
        out += block(heading(name, version), facts, files)
    out += other_parts()
    return "\n".join(out).rstrip("\n") + "\n"


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--check", action="store_true")
    args = parser.parse_args()
    if not shutil.which("go") or not shutil.which("bun"):
        sys.exit("third-party-notices: needs go and bun on PATH")
    go, web = go_dependencies(), web_dependencies()
    if not args.check:
        NOTICES.write_text(render(go, web), encoding="utf-8")
        return
    absent = missing(NOTICES.read_text(encoding="utf-8"), required(go, web))
    if absent:
        sys.exit("third-party-notices: bundled but not in THIRD_PARTY_NOTICES.md (rerun the script without --check):\n  " + "\n  ".join(absent))


if __name__ == "__main__":
    main()
