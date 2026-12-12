use std::collections::BTreeMap;

pub const PYTHON: &str = include_str!("identity_alias.py");
pub const BLOCKED: &str = "alias_contains_credentials";
pub const NOTE: &str = "身份定義含不安全設定，請改用登入";

pub fn space(c: char) -> bool {
    matches!(c, ' ' | '\t' | '\r' | '\n' | '\u{b}' | '\u{c}')
}

pub fn spec(name: &str) -> Option<(&'static str, &'static str)> {
    let [a, b, b'0'..=b'6'] = name.as_bytes() else { return None };
    match (*a, *b) {
        (b'c', b'c') => Some(("claude", "CLAUDE_CONFIG_DIR")),
        (b'c', b'o') => Some(("codex", "CODEX_HOME")),
        (b'g', b'k') => Some(("grok", "GROK_HOME")),
        (b'a', b'g') if name != "ag0" => Some(("agy", "HOME")),
        _ => None,
    }
}

fn key_for(kind: &str) -> Option<&'static str> {
    match kind {
        "claude" => Some("CLAUDE_CONFIG_DIR"),
        "codex" => Some("CODEX_HOME"),
        "grok" => Some("GROK_HOME"),
        "agy" => Some("HOME"),
        _ => None,
    }
}

pub fn path_ok(value: &str) -> bool {
    if matches!(value, "$HOME" | "~") {
        return true;
    }
    let Some(tail) = ["$HOME/", "~/", "/"].iter().find_map(|prefix| value.strip_prefix(*prefix)) else { return false };
    tail.split('/').all(|part| {
        !matches!(part, "" | "." | "..") &&
            part.bytes().all(|b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'_' | b'-'))
    })
}

fn digits(value: &str) -> bool {
    !value.is_empty() && value.bytes().all(|b| b.is_ascii_digit())
}

fn env_ok(kind: &str, key: &str, value: &str) -> bool {
    if key == "CLAUDE_CODE_MAX_OUTPUT_TOKENS" {
        return kind == "claude" && digits(value);
    }
    key_for(kind) == Some(key) && path_ok(value)
}

fn literal(value: &str) -> &str {
    let bytes = value.as_bytes();
    if bytes.len() >= 2 && matches!(bytes[0], b'\'' | b'"') && bytes.first() == bytes.last() {
        &value[1..value.len()-1]
    } else {
        value
    }
}

fn flags<'a>(args: impl IntoIterator<Item = &'a str>, shell: bool, kind: &str) -> Option<Vec<String>> {
    let mut args = args.into_iter();
    let mut out = Vec::new();
    while let Some(arg) = args.next() {
        let joined = arg.split_once('=');
        let name = joined.map_or(arg, |(k, _)| k);
        if joined.is_none() && (kind == "claude" && name == "--dangerously-skip-permissions" ||
           kind == "codex" && matches!(name, "--full-auto" | "--dangerously-bypass-approvals-and-sandbox")) {
            out.push(name.into());
            continue;
        }
        if kind != "claude" {
            return None;
        }
        let value = match joined { Some((_, v)) => v, None => args.next()? };
        let value = if shell { literal(value) } else { value };
        let valid = match name {
            "--settings" => path_ok(value),
            "--max-tokens" => digits(value),
            "--permission-mode" => matches!(value, "default" | "acceptEdits" | "plan" | "dontAsk" | "bypassPermissions"),
            _ => false,
        };
        if !valid {
            return None;
        }
        if joined.is_some() {
            out.push(format!("{name}={value}"));
        } else {
            out.extend([name.into(), value.into()]);
        }
    }
    Some(out)
}

pub fn config_ok(kind: &str, env: &BTreeMap<String, String>, args: &[String]) -> bool {
    key_for(kind).is_some() && env.iter().all(|(k, v)| env_ok(kind, k, v)) &&
        flags(args.iter().map(String::as_str), false, kind).is_some()
}

pub struct Command {
    pub env: BTreeMap<String, String>,
    pub parts: Vec<String>,
}

fn command(kind: &str, body: &str) -> Option<Command> {
    let inside = literal(body);
    if inside == body {
        return None;
    }
    let mut words = inside.split(space).filter(|w| !w.is_empty()).peekable();
    let mut env = BTreeMap::new();
    let mut parts = Vec::new();
    while let Some((key, value)) = words.peek().and_then(|w| w.split_once('=')) {
        let value = literal(value);
        if !env_ok(kind, key, value) || env.insert(key.into(), value.into()).is_some() {
            return None;
        }
        parts.push(format!("{key}={value}"));
        words.next();
    }
    let bin = words.next()?;
    if bin != kind && !(bin.starts_with('/') && path_ok(bin) && bin.rsplit('/').next() == Some(kind)) {
        return None;
    }
    parts.push(bin.into());
    parts.extend(flags(words, true, kind)?);
    Some(Command { env, parts })
}

pub fn parse(line: &str) -> Option<(String, Option<Command>)> {
    let line = line.trim_matches(space);
    if let Some(name) = line.strip_prefix("AM_ALIAS_BLOCKED ") {
        spec(name)?;
        return Some((name.into(), None));
    }
    let line = line.strip_prefix("AM_ALIAS ").unwrap_or(line);
    let line = line.strip_prefix("alias ").or_else(|| line.strip_prefix("alias\t")).unwrap_or(line).trim_matches(space);
    let (head, body) = line.split_once('=')?;
    let head = head.trim_matches(space);
    let name = head.strip_suffix('+').unwrap_or(head).replace(['\'', '"'], "");
    let (kind, _) = spec(&name)?;
    let parsed = if head == name { command(kind, body) } else { None };
    Some((name, parsed))
}
