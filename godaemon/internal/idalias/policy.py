import re
import sys

space = " \t\r\n\v\f"
specs = {"cc": ("claude", "CLAUDE_CONFIG_DIR"), "co": ("codex", "CODEX_HOME"),
         "gk": ("grok", "GROK_HOME"), "ag": ("agy", "HOME")}

def literal(value):
    if len(value) >= 2 and value[0] in "'\"" and value[-1] == value[0]:
        return value[1:-1]
    return value

def path_ok(value):
    if value in ("$HOME", "~"):
        return True
    for root in ("$HOME/", "~/", "/"):
        if value.startswith(root):
            value = value[len(root):]
            return bool(re.fullmatch(r"[A-Za-z0-9._/-]+", value)) and not any(
                part in ("", ".", "..") for part in value.split("/"))
    return False

def definition(line):
    line = re.sub(r"^alias[ \t]+", "", line.strip(space))
    head, eq, body = line.partition("=")
    head = head.strip(space)
    name = (head[:-1] if head.endswith("+") else head).replace("'", "").replace('"', "")
    if not eq or not re.fullmatch(r"(cc|co|gk|ag)[0-6]", name) or name == "ag0":
        return None, None
    if head != name or literal(body) == body:
        return name, None
    kind, key = specs[name[:2]]
    words = re.split(r"[ \t\r\n\v\f]+", literal(body).strip(space))
    parts = []
    seen = set()
    while words and "=" in words[0]:
        var, value = words.pop(0).split("=", 1)
        value = literal(value)
        if var in seen or not (
            var == key and path_ok(value) or kind == "claude" and
            var == "CLAUDE_CODE_MAX_OUTPUT_TOKENS" and re.fullmatch(r"[0-9]+", value)
        ):
            return name, None
        seen.add(var)
        parts.append(var + "=" + value)
    if not words:
        return name, None
    cmd = words.pop(0)
    if cmd != kind and not (cmd.startswith("/") and path_ok(cmd) and cmd.rsplit("/", 1)[-1] == kind):
        return name, None
    parts.append(cmd)
    while words:
        flag, eq, value = words.pop(0).partition("=")
        if not eq and (kind == "claude" and flag == "--dangerously-skip-permissions" or
                       kind == "codex" and flag in ("--full-auto", "--dangerously-bypass-approvals-and-sandbox")):
            parts.append(flag)
            continue
        if kind != "claude" or flag not in ("--settings", "--max-tokens", "--permission-mode"):
            return name, None
        if not eq:
            if not words:
                return name, None
            value = words.pop(0)
        value = literal(value)
        if not (flag == "--settings" and path_ok(value) or
                flag == "--max-tokens" and re.fullmatch(r"[0-9]+", value) or
                flag == "--permission-mode" and value in ("default", "acceptEdits", "plan", "dontAsk", "bypassPermissions")):
            return name, None
        parts.extend([flag + "=" + value] if eq else [flag, value])
    return name, "alias " + name + "='" + " ".join(parts) + "'"

def emit_aliases(lines):
    entries = {}
    for line in lines:
        name, result = definition(line)
        if name is not None and (name not in entries or entries[name] is not None):
            entries[name] = result
    for name, result in sorted(entries.items()):
        print("AM_ALIAS " + result if result else "AM_ALIAS_BLOCKED " + name)

if __name__ == "__main__" and sys.argv[1:2] == ["aliases"]:
    emit_aliases(sys.stdin.read().split("\n"))
    print("AM_ALIAS_END")
