//! Which processes make up the herdr RAM number, and killing the ones that are nobody's bot (SPEC §15.4).
//!
//! Ownership comes from each process's inherited environment (`AM_BOT_ID`, `HERDR_PANE_ID`),
//! not our bookkeeping, so it stays true for processes started before this daemon booted.

use std::collections::{HashMap, HashSet};

use base64::{engine::general_purpose::STANDARD, Engine as _};
use serde::Serialize;
use serde_json::{json, Value};

use crate::memstat::{child_index, exe_name, herdr_roots, is_herdr, parse_ps, Proc};
use crate::hosts::HostsAccess;
use crate::memstat::MemEnv;

/// Tree and environments in one round trip. macOS has `ps -E`; Linux needs `/proc/<pid>/environ`
/// (same-user only, which is exactly the scope we want).
const MARKER: &str = "---AM-ENV---";
const LINUX_ENV_MARKER: &str = "---AM-LINUX-ENV---";
/// #526：送訊號那一趟要確認「這個 pid 還是剛才篩過的那一顆」，靠的是起始時間。獨立一段是因為
/// `lstart` 本身含空白（`Wed Sep 24 10:11:12 2026`），混進主表會把 `parse_ps` 的 argv 欄切壞。
const START_MARKER: &str = "---AM-START---";
const PS_TREE_ENV: &str = r#"ps -Awwo pid=,ppid=,rss=,args= 2>/dev/null
echo '---AM-START---'
ps -Awwo pid=,lstart= 2>/dev/null
echo '---AM-ENV---'
if [ "$(uname -s)" = Linux ]; then
  printf '%s\n' '---AM-LINUX-ENV---'
  if command -v python3 >/dev/null 2>&1; then
    python3 -c '
import glob, base64
for p in glob.glob("/proc/[0-9]*/environ"):
    try:
        with open(p, "rb") as f:
            b = f.read()
        if b:
            print(p[6:-8] + " NUL:" + base64.b64encode(b).decode("ascii"))
    except Exception:
        pass
'
  else
    for f in /proc/[0-9]*/environ; do
      [ -r "$f" ] || continue
      p=${f%/environ}; p=${p#/proc/}
      b=$(base64 "$f" 2>/dev/null) || continue
      e=$(printf '%s' "$b" | tr -d '\n') || continue
      [ -n "$e" ] || continue
      printf '%s NUL:%s\n' "$p" "$e"
    done
  fi
else
  # 環境段是選配的（讀不到＝判不出是不是 bot 的行程，screen_kill 會拒絕送訊號，見 `env_unreadable`）：macOS 的 `ps -E` 遇到讀不到環境的行程
  # 會以 1 結束（#1964：夜間 macos-latest 上 `/api/mem/processes` 回 502 `ps exited exit status: 1`），不能讓整支腳本跟著失敗。
  # 一定要 `-A`：沒有選取條件時 macOS 的 ps 只列「同使用者同 tty」的行程，daemon（launchd 起的、沒有 tty）什麼都選不到、回 1，
  # 環境段整段是空的（#1964 夜間 macOS 實測 `ps -Ewwo pid=,args=` exit 1，`-p <pid>` 則正常）。
  ps -AEwwo pid=,args= 2>/dev/null || true
fi"#;

/// Everything else stays folded into its parent's `subtree_bytes` instead of turning the list
/// into a process explorer.
const LISTED: &[&str] = &["claude", "codex", "grok", "agy", "node", "bash", "zsh", "sh", "fish"];

/// Below this a row is noise; its bytes still count towards the parent's subtree.
const MIN_SUBTREE: u64 = 8 * 1024 * 1024;

/// 這支二進位自己的名字（package 名＝執行檔名；lib 裡拿不到 `CARGO_BIN_NAME`）。
const DAEMON_EXE: &str = env!("CARGO_PKG_NAME");

#[derive(Debug, Clone, Serialize, PartialEq)]
pub struct MemProcess {
    pub pid: i32,
    pub ppid: i32,
    pub rss_bytes: u64,
    pub exe: String,
    pub argv: String,
    pub pane_id: Option<String>,
    /// Pane ids are per herdr session; the user's own panes usually live in `default`, not ours.
    pub socket_path: Option<String>,
    pub bot_id: Option<String>,
    pub bot_name: Option<String>,
    pub project_id: Option<String>,
    /// `bot` | `pane` | `herdr` | `daemon` | `unknown` — see [`owner_of`].
    pub owner: String,
    /// This process plus every descendant: "killing this frees roughly that much".
    pub subtree_bytes: u64,
    pub children: u32,
}

struct Raw {
    p_index: usize,
    pane_id: Option<String>,
    socket_path: Option<String>,
    bot_id: Option<String>,
    owner: &'static str,
    subtree_bytes: u64,
    children: u32,
}

/// `AM_BOT_ID` wins over `HERDR_PANE_ID`: a bot always runs inside a pane, the pane is not its owner.
///
/// `daemon` 壓過其他所有判斷（#529）：daemon 自己（與它開的 ssh master、remote-cargo helper…）是
/// 從某顆 pane 起來的，環境裡帶著 `HERDR_PANE_ID`，甚至 `AM_BOT_ID`。以前它被 init 收養之後就掉出
/// herdr 樹、怎麼樣都殺不到；孤兒也收進來之後不擋就會變成「用釋放記憶體的端點把 daemon 自己關掉」。
fn owner_of(
    is_daemon: bool,
    is_herdr_proc: bool,
    bot_id: Option<&str>,
    pane_id: Option<&str>,
) -> &'static str {
    if is_daemon {
        "daemon"
    } else if is_herdr_proc {
        "herdr"
    } else if bot_id.is_some() {
        "bot"
    } else if pane_id.is_some() {
        "pane"
    } else {
        "unknown"
    }
}

#[derive(Debug, Clone)]
enum ProcessEnv {
    NulDelimited(HashMap<String, String>),
    PsText(String),
}

fn env_value(env: &ProcessEnv, key: &str) -> Option<String> {
    let want = format!("{key}=");
    match env {
        ProcessEnv::NulDelimited(values) => values.get(key).filter(|v| !v.is_empty()).cloned(),
        ProcessEnv::PsText(blob) => blob
            .split_whitespace()
            .find_map(|t| t.strip_prefix(want.as_str()))
            .filter(|v| !v.is_empty())
            .map(str::to_string),
    }
}

/// Decode one Linux /proc environ payload. Invalid data leaves this pid without a readable env.
fn parse_linux_environ(encoded: &str) -> Option<ProcessEnv> {
    if encoded.is_empty() {
        return None;
    }
    let bytes = STANDARD.decode(encoded).ok()?;
    if bytes.is_empty() || bytes.last() != Some(&0) {
        return None;
    }

    let mut values = HashMap::new();
    let entries = &bytes[..bytes.len() - 1];
    if !entries.is_empty() {
        for entry in entries.split(|byte| *byte == 0) {
            if entry.is_empty() {
                return None;
            }
            let separator = entry.iter().position(|byte| *byte == b'=')?;
            if separator == 0 {
                return None;
            }
            let entry_key = &entry[..separator];
            let key = if entry_key == b"AM_BOT_ID" {
                "AM_BOT_ID"
            } else if entry_key == b"AM_PROJECT_ID" {
                "AM_PROJECT_ID"
            } else if entry_key == b"HERDR_PANE_ID" {
                "HERDR_PANE_ID"
            } else if entry_key == b"HERDR_SOCKET_PATH" {
                "HERDR_SOCKET_PATH"
            } else if entry_key == b"HERDR_SESSION" {
                "HERDR_SESSION"
            } else {
                continue;
            };
            let value = std::str::from_utf8(&entry[separator + 1..])
                .ok()?
                .to_string();
            if values.insert(key.to_string(), value).is_some() {
                return None;
            }
        }
    }
    Some(ProcessEnv::NulDelimited(values))
}

fn parse_linux_env(section: &str) -> HashMap<i32, ProcessEnv> {
    let mut m = HashMap::new();
    let mut seen = HashSet::new();
    for line in section.lines() {
        let line = line.trim_start();
        let Some((pid, rest)) = line.split_once(char::is_whitespace) else {
            continue;
        };
        let Ok(pid) = pid.parse::<i32>() else {
            continue;
        };
        if !seen.insert(pid) {
            m.remove(&pid);
            continue;
        }
        let Some(encoded) = rest.trim_start().strip_prefix("NUL:") else {
            continue;
        };
        if let Some(env) = parse_linux_environ(encoded) {
            m.insert(pid, env);
        }
    }
    m
}

fn parse_env(section: &str) -> HashMap<i32, ProcessEnv> {
    let mut lines = section.splitn(2, '\n');
    let first = lines.next().unwrap_or_default().trim_end_matches('\r');
    if first == LINUX_ENV_MARKER {
        return parse_linux_env(lines.next().unwrap_or_default());
    }

    let mut m = HashMap::new();
    for line in section.lines() {
        let line = line.trim_start();
        let Some((pid, rest)) = line.split_once(char::is_whitespace) else {
            continue;
        };
        let Ok(pid) = pid.parse::<i32>() else {
            continue;
        };
        m.insert(pid, ProcessEnv::PsText(rest.to_string()));
    }
    m
}

/// Match the marker as a whole line: an argv can contain the marker text, but never a newline.
fn split_at<'a>(out: &'a str, marker: &str) -> (&'a str, &'a str) {
    let mut at = 0usize;
    for line in out.split_inclusive('\n') {
        if line.trim_end_matches(['\r', '\n']) == marker {
            return (&out[..at], &out[at + line.len()..]);
        }
        at += line.len();
    }
    (out, "")
}

/// `(行程表, 環境段)`。先切環境段再切起始時間段，所以沒有 `---AM-START---` 的舊輸出
/// （測試夾具、手工餵的 dump）照樣解得出前兩段。
fn split_sections(out: &str) -> (&str, &str) {
    let (head, env) = split_at(out, MARKER);
    let (tree, _) = split_at(head, START_MARKER);
    (tree, env)
}

fn start_section(out: &str) -> &str {
    let (head, _) = split_at(out, MARKER);
    split_at(head, START_MARKER).1
}

/// `pid` → 起始時間（空白收斂成一個，前後修掉）。比對用，不解析內容——格式是那台機器的 `ps` 給的，
/// 送訊號那趟也用同一支 `ps` 產生，兩邊一致就夠了。
fn parse_start(section: &str) -> HashMap<i32, String> {
    let mut m = HashMap::new();
    for line in section.lines() {
        let line = line.trim();
        let Some((pid, rest)) = line.split_once(char::is_whitespace) else {
            continue;
        };
        let Ok(pid) = pid.parse::<i32>() else {
            continue;
        };
        let started = rest.split_whitespace().collect::<Vec<_>>().join(" ");
        if !started.is_empty() {
            m.insert(pid, started);
        }
    }
    m
}

fn scan(out: &str) -> (Vec<Proc>, Vec<Raw>) {
    let (tree, env_section) = split_sections(out);
    let procs = parse_ps(tree);
    let envs = parse_env(env_section);
    let by_pid: HashMap<i32, &Proc> = procs.iter().map(|p| (p.pid, p)).collect();
    let index: HashMap<i32, usize> = procs.iter().enumerate().map(|(i, p)| (p.pid, i)).collect();
    let children = child_index(&procs);

    let mut in_tree: Vec<i32> = Vec::new();
    let mut seen: HashSet<i32> = HashSet::new();
    for root in herdr_roots(&procs, &by_pid) {
        let mut stack = vec![root];
        while let Some(pid) = stack.pop() {
            if !seen.insert(pid) {
                continue;
            }
            in_tree.push(pid);
            if let Some(kids) = children.get(&pid) {
                stack.extend(kids.iter().copied());
            }
        }
    }
    for p in &procs {
        if seen.contains(&p.pid) {
            continue;
        }
        let Some(blob) = envs.get(&p.pid) else {
            continue;
        };
        if env_value(blob, "HERDR_PANE_ID").is_none() && env_value(blob, "AM_BOT_ID").is_none() {
            continue;
        }
        seen.insert(p.pid);
        in_tree.push(p.pid);
    }
    let daemons = daemon_pids(&procs, &children);

    let mut raws = Vec::new();
    for pid in in_tree {
        let Some(&i) = index.get(&pid) else { continue };
        let p = &procs[i];
        let (mut bytes, mut kids) = (p.rss_kib * 1024, 0u32);
        let mut stack: Vec<i32> = children.get(&pid).cloned().unwrap_or_default();
        let mut walked: HashSet<i32> = HashSet::new();
        while let Some(c) = stack.pop() {
            if c == pid || !walked.insert(c) {
                continue;
            }
            if let Some(cp) = by_pid.get(&c) {
                bytes += cp.rss_kib * 1024;
                kids += 1;
            }
            if let Some(gs) = children.get(&c) {
                stack.extend(gs.iter().copied());
            }
        }
        let blob = envs.get(&pid);
        let bot_id = blob.and_then(|b| env_value(b, "AM_BOT_ID"));
        let pane_id = blob.and_then(|b| env_value(b, "HERDR_PANE_ID"));
        let socket_path = blob.and_then(|b| env_value(b, "HERDR_SOCKET_PATH"));
        let owner = owner_of(
            daemons.contains(&pid),
            is_herdr(p),
            bot_id.as_deref(),
            pane_id.as_deref(),
        );
        raws.push(Raw {
            p_index: i,
            pane_id,
            socket_path,
            bot_id,
            owner,
            subtree_bytes: bytes,
            children: kids,
        });
    }
    (procs, raws)
}

/// AG Man 自己那一支與它底下的全部（ssh master、remote-cargo helper、`sh -c` …）。
/// 認的是執行檔名而不是 pid：遠端主機上的 daemon、隔離實例的 daemon 都算，這台的 `std::process::id()`
/// 只在本機成立，而這支函式同一份碼要用在每一台。
fn daemon_pids(procs: &[Proc], children: &HashMap<i32, Vec<i32>>) -> HashSet<i32> {
    let mut out: HashSet<i32> = HashSet::new();
    let mut stack: Vec<i32> = procs
        .iter()
        .filter(|p| exe_name(&p.argv) == DAEMON_EXE)
        .map(|p| p.pid)
        .collect();
    while let Some(pid) = stack.pop() {
        if !out.insert(pid) {
            continue;
        }
        if let Some(kids) = children.get(&pid) {
            stack.extend(kids.iter().copied());
        }
    }
    out
}

fn listed(procs: &[Proc], raws: &[Raw]) -> Vec<MemProcess> {
    let mut rows: Vec<MemProcess> = raws
        .iter()
        .filter(|r| {
            let exe = exe_name(&procs[r.p_index].argv);
            LISTED.contains(&exe) && r.subtree_bytes >= MIN_SUBTREE
        })
        .map(|r| {
            let p = &procs[r.p_index];
            MemProcess {
                pid: p.pid,
                ppid: p.ppid,
                rss_bytes: p.rss_kib * 1024,
                exe: exe_name(&p.argv).to_string(),
                argv: p.argv.clone(),
                pane_id: r.pane_id.clone(),
                socket_path: r.socket_path.clone(),
                bot_id: r.bot_id.clone(),
                bot_name: None,
                project_id: None,
                owner: r.owner.to_string(),
                subtree_bytes: r.subtree_bytes,
                children: r.children,
            }
        })
        .collect();
    rows.sort_by(|a, b| {
        b.subtree_bytes
            .cmp(&a.subtree_bytes)
            .then(a.pid.cmp(&b.pid))
    });
    rows
}

/// 一個 pane 現在到底在跑什麼（§6.5e 的 shell／service 分類用）。
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct PaneFacts {
    /// pane 行程樹裡看到的 `AM_BOT_ID`（通常只有一個；多個代表這個 pane 被不同 bot 用過）。
    pub bot_ids: Vec<String>,
    /// pane 行程樹裡看到的 `AM_PROJECT_ID`：開 pane 當下綁的專案，bot 被刪也還在（§6.5e）。
    pub project_ids: Vec<String>,
    /// 這個 pane 底下所有行程的 pid（shell 自己在最前面），用來對 listen port。
    pub pids: Vec<i32>,
    /// `pids` 去掉 agent CLI 自己（agy／claude／codex／grok）：拿去對 listen port 的那一份。agent CLI 會在 127.0.0.1 開自己的
    /// port（agy 的登入 TUI 就開兩個），那不是 dev server；算進去，使用者在 shell 裡跑 agy 登入就被判成唯讀、打不了字（2026-10-05）。
    pub listen_pids: Vec<i32>,
    /// 最有代表性的前景程式（shell 以外最上層的那個）；只有 shell 時是 `None`。
    pub foreground: Option<String>,
    /// 行程樹只有 shell 自己：沒有前景程式、沒有被 Ctrl-Z 丟到背景的 job、也沒有巢狀 shell。
    pub shell_only: bool,
    /// 樹裡至少有一個行程讀得到**這顆 pane** 的環境。`false` 時 `bot_ids`／`project_ids` 是空的不代表
    /// 「沒人開的」：macOS 讀不到 `-zsh` 本身的環境，閒著的 shell 永遠是這樣。
    pub env_seen: bool,
}

const SHELLS: &[&str] = &[
    "bash", "zsh", "sh", "fish", "dash", "ksh", "login", "-zsh", "-bash",
];

/// 已知的 agent CLI 行程名；它們自己開的 port 不算伺服器 pane 的 port（見 [`PaneFacts::listen_pids`]）。
const AGENT_CLIS: &[&str] = &["claude", "codex", "grok", "agy", "muse"];
/// agent CLI 有些是 node／bun 腳本：`node /…/bin/claude` 的行程名是 `node`，要看第一個非旗標的參數。
const SCRIPT_RUNNERS: &[&str] = &["node", "bun", "deno"];

/// muse 的執行檔名帶版本：`muse-bin-1.4.28-R10562.1`。
const MUSE_BIN_PREFIX: &str = "muse-bin-";

fn is_agent_cli_name(name: &str) -> bool {
    AGENT_CLIS.contains(&name) || name.starts_with(MUSE_BIN_PREFIX)
}

/// 這個行程是不是 agent CLI 本身（看行程名，不看 argv 子字串）。`node next dev`、`python -m http.server` 這類 dev server 不是。
pub(crate) fn is_agent_cli(argv: &str) -> bool {
    agent_cli_name(argv).is_some()
}

fn agent_cli_name(argv: &str) -> Option<String> {
    let name = |s: &str| {
        let base = s.rsplit('/').next().unwrap_or(s);
        base.strip_suffix(".js").or_else(|| base.strip_suffix(".mjs")).unwrap_or(base).to_string()
    };
    let exe = name(exe_name(argv));
    if is_agent_cli_name(&exe) {
        return Some(exe);
    }
    if !SCRIPT_RUNNERS.contains(&exe.as_str()) {
        return None;
    }
    argv.split_whitespace().skip(1).find(|a| !a.starts_with('-')).map(name).filter(|n| is_agent_cli_name(n))
}

/// 這些行程（argv）裡的 muse 跑的是哪一版（`x.y.z`）。沒有 muse、版本讀不懂、或同時有不同版本都回 `None`，不猜。
pub fn muse_version_of<'a>(argvs: impl IntoIterator<Item = &'a str>) -> Option<String> {
    let mut versions = argvs
        .into_iter()
        .filter_map(agent_cli_name)
        .filter_map(|n| n.strip_prefix(MUSE_BIN_PREFIX).map(crate::muse_identity::core_version));
    let first = versions.next()??;
    versions.all(|v| v.as_deref() == Some(first.as_str())).then_some(first)
}

/// `shell_pid` 底下那顆 muse 正在跑的背景指令數：直接掛在 muse 底下的 shell（hook 自己的那一個不算；MCP server 是 `node`，不算）。
/// `None`＝樹裡找不到這顆 shell 或底下沒有 muse，證明不了有沒有背景工作。
pub fn muse_background_shells(out: &str, shell_pid: i32) -> Option<u32> {
    let procs = parse_ps(split_sections(out).0);
    let by_pid: HashMap<i32, &Proc> = procs.iter().map(|p| (p.pid, p)).collect();
    let children = child_index(&procs);
    let mut order = vec![shell_pid];
    let mut seen: HashSet<i32> = HashSet::from([shell_pid]);
    let mut at = 0;
    while at < order.len() {
        let pid = order[at];
        at += 1;
        let kids = children.get(&pid).map(Vec::as_slice).unwrap_or_default();
        let is_muse = by_pid.get(&pid).and_then(|p| agent_cli_name(&p.argv)).is_some_and(|n| n.starts_with(MUSE_BIN_PREFIX));
        if is_muse {
            let shells = kids
                .iter()
                .filter_map(|k| by_pid.get(k))
                .filter(|p| SHELLS.contains(&exe_name(&p.argv)) && !["hook muse ", "hook.sh"].iter().any(|h| p.argv.contains(h)))
                .count();
            return u32::try_from(shells).ok();
        }
        order.extend(kids.iter().copied().filter(|k| seen.insert(*k)));
    }
    None
}

/// 以 herdr 報的 shell pid 為根，沿 `ps -A` 的 ppid 樹把**全部子孫**算進這顆 pane（§6.5e 的 GC 守門）。
///
/// 不靠子孫自己的環境歸屬：`sudo`（euid root）與它底下的 `vim`、`env -i` 起的東西、macOS 上連 `-zsh`
/// 本身都讀不到環境，以前這些行程在事實裡根本不存在，卡在密碼提示的 pane 於是被當成「只有 shell」關掉。
/// 子孫裡只要有任何行程（含巢狀 shell、讀不到環境的、非本人的）就不是 `shell_only`。
///
/// `AM_*` 只從**這顆 pane** 的行程讀：環境裡的 `HERDR_PANE_ID` 是別的 pane 的（別的 herdr session
/// 剛好同號，或從別的 pane 繼承下來）就不算。回 `None`＝樹裡找不到這個 pid，呼叫端一律當「判不出來」。
pub fn pane_facts_for_shell(out: &str, pane_id: &str, shell_pid: i32) -> Option<PaneFacts> {
    let (tree, env_section) = split_sections(out);
    let procs = parse_ps(tree);
    let envs = parse_env(env_section);
    let by_pid: HashMap<i32, &Proc> = procs.iter().map(|p| (p.pid, p)).collect();
    let root = by_pid.get(&shell_pid)?;
    let children = child_index(&procs);

    let mut order = vec![shell_pid];
    let mut seen: HashSet<i32> = HashSet::from([shell_pid]);
    let mut at = 0;
    while at < order.len() {
        if let Some(kids) = children.get(&order[at]) {
            let mut kids = kids.clone();
            kids.sort_unstable();
            order.extend(kids.into_iter().filter(|k| seen.insert(*k)));
        }
        at += 1;
    }

    let mut f = PaneFacts::default();
    let root_is_shell = SHELLS.contains(&exe_name(&root.argv));
    for pid in &order {
        let Some(p) = by_pid.get(pid) else { continue };
        f.pids.push(*pid);
        if !is_agent_cli(&p.argv) {
            f.listen_pids.push(*pid);
        }
        let is_shell = SHELLS.contains(&exe_name(&p.argv));
        if f.foreground.is_none() && !is_herdr(p) && !is_shell {
            f.foreground = Some(p.argv.clone());
        }
        let Some(blob) = envs.get(pid) else { continue };
        if env_value(blob, "HERDR_PANE_ID").as_deref() != Some(pane_id) {
            continue;
        }
        f.env_seen = true;
        for (key, into) in [
            ("AM_BOT_ID", &mut f.bot_ids),
            ("AM_PROJECT_ID", &mut f.project_ids),
        ] {
            if let Some(v) = env_value(blob, key) {
                if !into.contains(&v) {
                    into.push(v);
                }
            }
        }
    }
    f.shell_only = root_is_shell && f.pids.len() == 1;
    Some(f)
}

/// 環境裡 `HERDR_PANE_ID` 是這顆 pane 的行程（grok 子 agent 的 session 對 pane，`lifecycle::grok_transcript`）。
/// pane id 只在一個 herdr session 內唯一：環境有 `HERDR_SESSION` 而且跟 `herdr_session` 不同的不算；沒有這個變數的照 pane id 認。
pub fn pids_in_pane(out: &str, pane_id: &str, herdr_session: Option<&str>) -> Vec<i32> {
    let (_, env_section) = split_sections(out);
    let mut pids: Vec<i32> = parse_env(env_section)
        .into_iter()
        .filter(|(_, env)| env_value(env, "HERDR_PANE_ID").as_deref() == Some(pane_id))
        .filter(|(_, env)| match (env_value(env, "HERDR_SESSION"), herdr_session) {
            (Some(have), Some(want)) => have == want,
            _ => true,
        })
        .map(|(pid, _)| pid)
        .collect();
    pids.sort_unstable();
    pids
}

/// Resident memory by bot, from one dump: every process in the herdr tree that carries `AM_BOT_ID`
/// counts once (its own RSS, not its subtree — children inherit the variable and count themselves),
/// with the panes those processes run in. Bot ids only; the caller maps them to projects.
pub fn bot_totals_from_dump(out: &str) -> HashMap<String, (u64, HashSet<String>)> {
    let (procs, raws) = scan(out);
    let mut by_bot: HashMap<String, (u64, HashSet<String>)> = HashMap::new();
    for r in &raws {
        let Some(bot) = r.bot_id.clone() else {
            continue;
        };
        if r.owner != "bot" {
            continue;
        }
        let e = by_bot.entry(bot).or_default();
        e.0 += procs[r.p_index].rss_kib * 1024;
        if let Some(pane) = &r.pane_id {
            e.1.insert(format!("{}|{pane}", r.socket_path.as_deref().unwrap_or("")));
        }
    }
    by_bot
}

/// Split out from the ssh/`sh` plumbing so ownership and subtree rules are testable.
pub fn processes_from_dump(out: &str) -> Vec<MemProcess> {
    let (procs, raws) = scan(out);
    listed(&procs, &raws)
}

pub async fn dump(app: &impl HostsAccess, host: &str) -> anyhow::Result<String> {
    let conn = app
        .hosts()
        .get(host)
        .await
        .ok_or_else(|| anyhow::anyhow!("unknown host `{host}`"))?;
    if conn.is_local() {
        let o = crate::local_sh::output(PS_TREE_ENV).await?;
        if !o.status.success() {
            anyhow::bail!("ps exited {}", o.status);
        }
        return Ok(String::from_utf8_lossy(&o.stdout).into_owned());
    }
    if !conn.is_connected() {
        anyhow::bail!("未連線");
    }
    conn.ssh_exec_path(PS_TREE_ENV).await
}

/// 打字前複查用的「一棵子樹」dump（本機 Linux）：只為 `shell_pid` 底下的行程組出與 [`PS_TREE_ENV`] 同格式的文字，
/// 所以 [`pane_facts_for_shell`] 原封不動吃得下。不跑 `sh`／`ps`，也不讀全機的 environ——全機那一趟要 60 多 ms，
/// 而 facts 只看 `shell_pid` 往下的行程（樹、環境、listen pid 都是）。環境只讀子樹裡的，`HERDR_PANE_ID` 歸屬規則不變。
/// `None`＝讀不到（pid 不在、`/proc` 不可讀）。
#[cfg(target_os = "linux")]
pub fn linux_subtree_dump(shell_pid: i32) -> Option<String> {
    use std::fmt::Write as _;
    let parent = all_parents();
    if !parent.contains_key(&shell_pid) {
        return None;
    }
    let members = subtree_from_parents(&parent, shell_pid);
    let mut tree = String::new();
    let mut env = String::new();
    for &pid in &members {
        let Some((ppid, comm, rss_kib)) = read_stat(pid) else { continue };
        let cmdline = std::fs::read(format!("/proc/{pid}/cmdline")).unwrap_or_default();
        let argv: String = cmdline.split(|b| *b == 0).filter(|a| !a.is_empty()).map(|a| String::from_utf8_lossy(a).into_owned()).collect::<Vec<_>>().join(" ");
        let argv = if argv.is_empty() { format!("[{comm}]") } else { argv.replace(['\n', '\r'], " ") };
        let _ = writeln!(tree, "{pid} {ppid} {rss_kib} {argv}");
        if let Ok(raw) = std::fs::read(format!("/proc/{pid}/environ")) {
            if !raw.is_empty() {
                let _ = writeln!(env, "{pid} NUL:{}", STANDARD.encode(&raw));
            }
        }
    }
    let mut out = tree;
    out.push_str("---AM-START---\n---AM-ENV---\n");
    out.push_str(LINUX_ENV_MARKER);
    out.push('\n');
    out.push_str(&env);
    Some(out)
}

/// 掃全機 `/proc/*/stat` 建 `pid → ppid`。
#[cfg(target_os = "linux")]
fn all_parents() -> HashMap<i32, i32> {
    let mut parent = HashMap::new();
    let Ok(dir) = std::fs::read_dir("/proc") else { return parent };
    for ent in dir.flatten() {
        let Some(pid) = ent.file_name().to_str().and_then(|n| n.parse::<i32>().ok()) else { continue };
        if let Some((ppid, _, _)) = read_stat(pid) {
            parent.insert(pid, ppid);
        }
    }
    parent
}

#[cfg(target_os = "linux")]
fn subtree_from_parents(parent: &HashMap<i32, i32>, root: i32) -> Vec<i32> {
    let mut members = vec![root];
    let mut at = 0;
    while at < members.len() {
        let cur = members[at];
        let mut kids: Vec<i32> = parent.iter().filter(|(_, pp)| **pp == cur).map(|(p, _)| *p).filter(|p| !members.contains(p)).collect();
        kids.sort_unstable();
        members.extend(kids);
        at += 1;
    }
    members
}

/// `/proc/<pid>/stat` → `(ppid, comm, rss KiB)`。`comm` 可含空白與括號：以第一個 `(` 與最後一個 `)` 切開。
#[cfg(target_os = "linux")]
fn read_stat(pid: i32) -> Option<(i32, String, u64)> {
    let stat = std::fs::read_to_string(format!("/proc/{pid}/stat")).ok()?;
    let (open, close) = (stat.find('(')?, stat.rfind(')')?);
    let fields: Vec<&str> = stat[close + 1..].split_whitespace().collect();
    let ppid = fields.get(1)?.parse::<i32>().ok()?;
    let rss_pages = fields.get(21)?.parse::<u64>().ok()?;
    Some((ppid, stat[open + 1..close].to_string(), rss_pages.saturating_mul(4)))
}

/// `GET /api/mem/processes?host=…`
pub async fn processes(app: &impl MemEnv, host: &str) -> anyhow::Result<Value> {
    let out = dump(app, host).await?;
    let mut rows = processes_from_dump(&out);
    for r in &mut rows {
        let Some(id) = r.bot_id.clone() else { continue };
        if let Some(b) = app.bot_ref(&id).await {
            r.bot_name = Some(b.name);
            r.project_id = Some(b.project_id);
        }
    }
    Ok(json!({
        "host": host,
        "sampled_at": crate::db::now(),
        "processes": rows,
    }))
}

/// `Bot` is a 409, not a 400: the request is fine, the better door is `POST /bots/{id}/stop`.
#[derive(Debug)]
pub enum KillDenied {
    NotInTree,
    Herdr,
    /// AG Man 自己（或它開的 ssh master、helper）。#529。
    Daemon,
    Bot(String),
    /// #526：篩選完到送訊號之間這個 pid 已經不是同一顆行程了（退出、pid 被回收）。什麼都沒送。
    PidChanged,
}

/// `screen_kill` 放行時帶回來的東西：訊號要送給哪些 pid、回報要說釋放多少、以及送之前要比對的起始時間。
#[derive(Debug)]
struct Target {
    /// 要確認身份的那一顆（使用者按的那一列）。
    pid: i32,
    exe: String,
    freed: u64,
    /// 目標自己與它的子孫（pid、取樣時的起始時間），**深的在前**：`kill -TERM` 只送給那一個 pid，子孫不會跟著死（#529）。
    /// 送訊號前每個成員各自比對起始時間，pid 被回收成別的行程的就不送（#891）；讀不到起始時間的子孫不在這裡。
    set: Vec<(i32, String)>,
    started: String,
}

/// 送訊號前的篩選（純函式，好測）：不在樹裡、herdr、bot 都擋。
/// **讀不到這個 pid 的環境＝判不出是不是 bot 的行程**（`ps -E` 壞了、環境段整段空、Linux 的 `/proc/<pid>/environ` 讀不了），
/// 這時 owner 會退成 `unknown`、被當成沒主人的行程放行，等於 bot 的 claude 就能被砍——所以直接不送。
fn screen_kill(out: &str, pid: i32) -> anyhow::Result<Result<Target, KillDenied>> {
    let (procs, raws) = scan(out);
    let by_pid: HashMap<i32, usize> = procs.iter().enumerate().map(|(i, p)| (p.pid, i)).collect();
    let owner_of_pid: HashMap<i32, &Raw> = raws.iter().map(|r| (procs[r.p_index].pid, r)).collect();
    let Some(raw) = owner_of_pid.get(&pid).copied() else {
        return Ok(Err(KillDenied::NotInTree));
    };
    let children = crate::memstat::child_index(&procs);
    let mut set: Vec<i32> = Vec::new();
    let mut stack = vec![pid];
    let mut seen: HashSet<i32> = HashSet::new();
    while let Some(cur) = stack.pop() {
        if !seen.insert(cur) {
            continue;
        }
        if by_pid.contains_key(&cur) {
            set.push(cur);
        }
        if let Some(kids) = children.get(&cur) {
            stack.extend(kids.iter().copied());
        }
    }
    for member in &set {
        let Some(r) = owner_of_pid.get(member) else {
            continue;
        };
        match r.owner {
            "herdr" => return Ok(Err(KillDenied::Herdr)),
            "daemon" => return Ok(Err(KillDenied::Daemon)),
            "bot" => return Ok(Err(KillDenied::Bot(r.bot_id.clone().unwrap_or_default()))),
            _ => {}
        }
    }
    if !parse_env(split_sections(out).1).contains_key(&pid) {
        anyhow::bail!("讀不到 pid {pid} 的環境變數，判不出它是不是 bot 的行程，不送訊號");
    }
    let starts = parse_start(start_section(out));
    let Some(started) = starts.get(&pid).cloned() else {
        anyhow::bail!("讀不到 pid {pid} 的起始時間，確認不了送訊號時還是同一顆行程，不送");
    };
    let mut set: Vec<(i32, String)> = set.into_iter().filter_map(|m| starts.get(&m).map(|st| (m, st.clone()))).collect();
    set.reverse();
    Ok(Ok(Target {
        pid,
        exe: exe_name(&procs[raw.p_index].argv).to_string(),
        freed: raw.subtree_bytes,
        set,
        started,
    }))
}

/// 確認與送訊號放進**同一趟**指令（#526）：兩趟之間 pid 被回收的話，訊號會打在別人身上，
/// 而回報還是被篩選那一顆的 exe 與大小。目標對不上就什麼都不送；子孫（#891）逐一比對起始時間，
/// 對不上的那一顆跳過、其他照送，`AM_KILLED` 後面列出真的送到的 pid。
fn kill_script(target: &Target, sig: &str) -> String {
    let pid = target.pid;
    let checks: String = target
        .set
        .iter()
        .map(|(p, st)| format!("chk {p} {}\n", crate::hosts::sh_quote(st)))
        .collect();
    format!(
        "s=$(ps -o lstart= -p {pid} 2>/dev/null | tr -s ' ' | sed -e 's/^ *//' -e 's/ *$//')\n\
         [ \"$s\" = {started} ] || {{ printf 'AM_PID_CHANGED\\n'; exit 0; }}\n\
         ok=\n\
         chk() {{ s=$(ps -o lstart= -p \"$1\" 2>/dev/null | tr -s ' ' | sed -e 's/^ *//' -e 's/ *$//'); [ \"$s\" = \"$2\" ] && ok=\"$ok $1\"; }}\n\
         {checks}\
         if [ -n \"$ok\" ]; then\n\
         kill -STOP $ok 2>/dev/null\n\
         kill -{sig} $ok 2>/dev/null\n\
         kill -CONT $ok 2>/dev/null\n\
         fi\n\
         printf 'AM_KILLED%s\\n' \"$ok\"\n\
         exit 0\n",
        started = crate::hosts::sh_quote(&target.started),
    )
}

/// Re-samples instead of trusting the caller's list: pids are recycled, and a stale row must
/// never let a `kill` escape the herdr trees.
pub async fn kill(
    app: &impl MemEnv,
    host: &str,
    pid: i32,
    signal: &str,
) -> anyhow::Result<Result<Value, KillDenied>> {
    let out = dump(app, host).await?;
    let target = match screen_kill(&out, pid)? {
        Ok(t) => t,
        Err(d) => return Ok(Err(d)),
    };
    let sig = if signal.eq_ignore_ascii_case("KILL") {
        "KILL"
    } else {
        "TERM"
    };
    let cmd = kill_script(&target, sig);
    let conn = app
        .hosts()
        .get(host)
        .await
        .ok_or_else(|| anyhow::anyhow!("unknown host `{host}`"))?;
    let stdout = if conn.is_local() {
        let o = crate::local_sh::output(&cmd).await?;
        if !o.status.success() {
            anyhow::bail!(
                "kill exited {}: {}",
                o.status,
                String::from_utf8_lossy(&o.stderr).trim()
            );
        }
        String::from_utf8_lossy(&o.stdout).into_owned()
    } else {
        conn.ssh_exec_path(&cmd).await?
    };
    let (exe, freed) = (target.exe, target.freed);
    if stdout.lines().any(|l| l.trim() == "AM_PID_CHANGED") {
        return Ok(Err(KillDenied::PidChanged));
    }
    let Some(killed_line) = stdout.lines().map(str::trim).find(|l| l.starts_with("AM_KILLED")) else {
        anyhow::bail!("kill 沒有回報結果，不確定送出去沒有：{}", stdout.trim());
    };
    let killed: Vec<i32> = killed_line["AM_KILLED".len()..].split_whitespace().filter_map(|p| p.parse().ok()).collect();
    if !killed.contains(&pid) {
        return Ok(Err(KillDenied::PidChanged));
    }
    let skipped: Vec<i32> = target.set.iter().map(|(p, _)| *p).filter(|p| !killed.contains(p)).collect();

    let snap = crate::memstat::sample(app).await;
    app.emit_mem_updated(json!(snap)).await;
    Ok(Ok(
        json!({"host": host, "pid": pid, "signal": sig, "exe": exe, "freed_bytes": freed, "skipped_pids": skipped}),
    ))
}

/// 測試用：跑一段 sh 並回 stdout。放在這裡是因為 `kill_script` 的驗證要真的執行腳本。
#[cfg(any(test, feature = "test-hooks"))]
fn run_sh(script: &str) -> String {
    let out = std::process::Command::new("/bin/sh")
        .arg("-c")
        .arg(script)
        .output()
        .expect("sh");
    String::from_utf8_lossy(&out.stdout).into_owned()
}

#[cfg(test)]
mod tests {
    use super::*;
    use base64::engine::general_purpose::STANDARD;

    const DUMP: &str = "\
  400     1  48000 /opt/homebrew/bin/herdr --session agents-manager
  401   400  30000 /bin/zsh -l
  402   401 820000 claude --dangerously-skip-permissions
  403   402  40000 node /x/worker.js
  404   400  20000 /bin/zsh -l
  405   404 640000 codex --yolo
  406   400  10000 /bin/zsh -l
  407   406 300000 claude --resume
  500     1  90000 claude --not-under-herdr
---AM-START---
  400 Wed Sep 24 10:00:00 2026
  401 Wed Sep 24 10:00:01 2026
  402 Wed Sep 24 10:00:02 2026
  403 Wed Sep 24 10:00:03 2026
  404 Wed Sep 24 10:00:04 2026
  405 Wed Sep 24 10:00:05 2026
  406 Wed Sep 24 10:00:06 2026
  407 Wed Sep 24 10:00:07 2026
  500 Wed Sep 24 10:00:08 2026
---AM-ENV---
  401 /bin/zsh -l HERDR_PANE_ID=w1:p1 AM_BOT_ID=b1
  402 claude HERDR_PANE_ID=w1:p1 AM_BOT_ID=b1
  403 node HERDR_PANE_ID=w1:p1 AM_BOT_ID=b1
  404 /bin/zsh -l HERDR_PANE_ID=w2:p1
  405 codex HERDR_PANE_ID=w2:p1
  406 /bin/zsh -l
  407 claude
";

    fn row(rows: &[MemProcess], pid: i32) -> &MemProcess {
        rows.iter().find(|r| r.pid == pid).expect("row present")
    }

    fn linux_env_dump(record: &str) -> String {
        let (tree, _) = DUMP.split_once("---AM-ENV---\n").unwrap();
        format!("{tree}---AM-ENV---\n---AM-LINUX-ENV---\n{record}\n")
    }

    /// grok 子 agent 對 session 用：同一個 pane id 在別的 herdr session 不算，沒有 `HERDR_SESSION` 的照 pane id 認。
    #[test]
    fn pids_in_pane_respects_the_herdr_session() {
        let rec = |pid: i32, env: &[u8]| format!("  {pid} NUL:{}", STANDARD.encode(env));
        let dump = linux_env_dump(&[
            rec(402, b"HERDR_PANE_ID=wX:p1B\0HERDR_SESSION=agents-manager\0"),
            rec(403, b"HERDR_PANE_ID=wX:p1B\0HERDR_SESSION=other\0"),
            rec(404, b"HERDR_PANE_ID=wX:p1B\0"),
            rec(405, b"HERDR_PANE_ID=wX:p1C\0HERDR_SESSION=agents-manager\0"),
        ]
        .join("\n"));
        assert_eq!(pids_in_pane(&dump, "wX:p1B", Some("agents-manager")), vec![402, 404]);
        assert_eq!(pids_in_pane(&dump, "wX:p1B", None), vec![402, 403, 404]);
        assert_eq!(pids_in_pane(DUMP, "w2:p1", None), vec![404, 405]);
    }

    #[test]
    fn linux_environ_newlines_do_not_hide_bot_identity_or_allow_kill() {
        let environ =
            b"BASH_FUNC_x%%=() {\n  500 AM_BOT_ID=spoof\n}\0HERDR_PANE_ID=w1:p1\0AM_BOT_ID=b1\0";
        let record = format!("  402 NUL:{}", STANDARD.encode(environ));
        let dump = linux_env_dump(&record);
        assert!(
            !parse_env(split_sections(&dump).1).contains_key(&500),
            "embedded numeric line is not a pid record"
        );

        let rows = processes_from_dump(&dump);
        assert_eq!(row(&rows, 402).owner, "bot");
        assert_eq!(row(&rows, 402).bot_id.as_deref(), Some("b1"));
        let totals = bot_totals_from_dump(&dump);
        assert!(
            totals.contains_key("b1"),
            "the bot's process remains accounted"
        );
        assert!(
            !totals.contains_key("spoof"),
            "a numeric line in a value is not a pid record"
        );
        match screen_kill(&dump, 402).unwrap() {
            Err(KillDenied::Bot(id)) => assert_eq!(id, "b1"),
            other => panic!("the process belongs to bot b1 and must not be killable: {other:?}"),
        }
    }

    #[test]
    fn malformed_linux_environ_is_treated_as_unreadable_for_kill() {
        let invalid_rows = [
            "  402 NUL:not-base64!".to_string(),
            format!("  402 NUL:{}", STANDARD.encode(b"not-an-assignment\0")),
            format!("  402 NUL:{}", STANDARD.encode(b"AM_BOT_ID=b1")),
        ];
        for row in invalid_rows {
            let dump = linux_env_dump(&row);
            let err = screen_kill(&dump, 402).unwrap_err().to_string();
            assert!(err.contains("環境"), "{row}: {err}");
        }
    }

    /// #1964：macOS 的 `ps -E` 讀不到環境時以 1 結束；行程樹照樣要回，腳本整體 exit 0（以前 `/api/mem/processes` 因此回 502）。
    #[test]
    fn ps_tree_env_survives_a_failing_macos_env_ps() {
        use std::os::unix::fs::PermissionsExt;
        let dir = std::env::temp_dir().join(format!("am-psenv-{}", &crate::db::ulid()[16..])); // scratch-guard: allow 測試結尾自己刪
        std::fs::create_dir_all(&dir).unwrap();
        let write = |name: &str, body: &str| {
            let p = dir.join(name);
            std::fs::write(&p, body).unwrap();
            std::fs::set_permissions(&p, std::fs::Permissions::from_mode(0o755)).unwrap();
        };
        write("uname", "#!/bin/sh\necho Darwin\n");
        write("ps", "#!/bin/sh\ncase \"$1\" in -*E*) exit 1 ;; esac\necho '  1     0  1000 /sbin/launchd'\n");
        let out = std::process::Command::new("sh")
            .arg("-c")
            .arg(PS_TREE_ENV)
            .env("PATH", format!("{}:/usr/bin:/bin", dir.display()))
            .output()
            .unwrap();
        let _ = std::fs::remove_dir_all(&dir);
        assert!(out.status.success(), "{:?}", out.status);
        assert!(String::from_utf8_lossy(&out.stdout).contains("/sbin/launchd"));
        assert!(PS_TREE_ENV.contains("ps -AEwwo pid=,args="), "macOS 環境段要用 -A");
    }

    #[test]
    fn ps_tree_env_linux_uses_single_python_process_when_available() {
        assert!(PS_TREE_ENV.contains("command -v python3"));
        assert!(PS_TREE_ENV.contains("import glob, base64"));
        assert!(PS_TREE_ENV.contains("---AM-LINUX-ENV---"));
    }

    #[test]
    fn owner_comes_from_the_environment() {
        let rows = processes_from_dump(DUMP);
        assert_eq!(row(&rows, 402).owner, "bot");
        assert_eq!(row(&rows, 402).bot_id.as_deref(), Some("b1"));
        assert_eq!(row(&rows, 405).owner, "pane");
        assert_eq!(row(&rows, 405).pane_id.as_deref(), Some("w2:p1"));
        assert_eq!(row(&rows, 405).bot_id, None);
        assert_eq!(row(&rows, 407).owner, "unknown");
    }

    /// 專案標籤的底：每顆 bot 的程序各算自己的 RSS（不重複算子樹），pane 以 socket+pane id 去重；沒有 AM_BOT_ID 的不歸任何 bot。
    #[test]
    fn bot_totals_count_each_process_once_with_its_panes() {
        let dump = DUMP.replace("---AM-START---\n", "  408   400  50000 /bin/zsh -l\n  409   408 200000 claude\n---AM-START---\n")
            + "  408 /bin/zsh HERDR_PANE_ID=w1:p2 AM_BOT_ID=b1\n  409 claude HERDR_PANE_ID=w1:p2 AM_BOT_ID=b1\n";
        let totals = bot_totals_from_dump(&dump);
        assert_eq!(totals.len(), 1, "只有 b1 帶 AM_BOT_ID");
        let (bytes, panes) = &totals["b1"];
        assert_eq!(
            *bytes,
            (30_000 + 820_000 + 40_000 + 50_000 + 200_000) * 1024
        );
        assert_eq!(panes.len(), 2);
    }

    #[test]
    fn subtree_folds_children_in() {
        let rows = processes_from_dump(DUMP);
        assert_eq!(
            row(&rows, 401).subtree_bytes,
            (30_000 + 820_000 + 40_000) * 1024
        );
        assert_eq!(row(&rows, 401).children, 2);
        assert_eq!(row(&rows, 402).subtree_bytes, (820_000 + 40_000) * 1024);
        assert_eq!(row(&rows, 402).children, 1);
    }

    #[test]
    fn only_herdr_trees_and_only_big_enough_rows() {
        let rows = processes_from_dump(DUMP);
        assert!(rows.iter().all(|r| r.pid != 500));
        assert!(rows.iter().all(|r| r.exe != "herdr"));
        let small =
            processes_from_dump("  400     1  48000 herdr\n  401   400   100 /bin/zsh -l\n");
        assert!(small.is_empty());
    }

    #[test]
    fn an_argv_containing_the_marker_does_not_split_the_dump_early() {
        let dump = "\
  400     1  48000 herdr
  401   400  30000 /bin/zsh -c echo ---AM-ENV--- here
  402   401 820000 claude
---AM-ENV---
  401 /bin/zsh HERDR_PANE_ID=w9:p1
  402 claude HERDR_PANE_ID=w9:p1
";
        let rows = processes_from_dump(dump);
        assert_eq!(row(&rows, 402).owner, "pane");
        assert_eq!(row(&rows, 402).pane_id.as_deref(), Some("w9:p1"));
    }

    #[test]
    fn sorted_by_what_killing_it_would_free() {
        let rows = processes_from_dump(DUMP);
        let sizes: Vec<u64> = rows.iter().map(|r| r.subtree_bytes).collect();
        assert!(sizes.windows(2).all(|w| w[0] >= w[1]), "{sizes:?}");
    }

    /// §6.5e GC 守門：子孫一律算進來，不管讀不讀得到它的環境、是不是 shell。
    #[test]
    fn every_descendant_of_the_pane_shell_counts_whatever_its_env() {
        let dump = "\
  400     1  48000 /opt/homebrew/bin/herdr --session agents-manager
  401   400  30000 -zsh
  402   401  20000 bash deploy.sh
  403   400  30000 -zsh
  404   403  20000 env -i /usr/bin/python3 -m http.server
  405   400  30000 -zsh
  406   405  20000 node dev.js
---AM-ENV---
  402 bash deploy.sh HERDR_PANE_ID=w1:p1 AM_BOT_ID=b1 AM_PROJECT_ID=p1
  406 node dev.js HERDR_PANE_ID=w9:p9 AM_BOT_ID=someone-else
";
        let nested = pane_facts_for_shell(dump, "w1:p1", 401).unwrap();
        assert!(!nested.shell_only);
        assert_eq!(nested.foreground, None, "巢狀 shell 不算前景程式");
        assert_eq!(nested.pids, vec![401, 402]);
        assert_eq!(
            (nested.bot_ids.as_slice(), nested.project_ids.as_slice()),
            (&["b1".to_string()][..], &["p1".to_string()][..])
        );

        let no_env = pane_facts_for_shell(dump, "w1:p2", 403).unwrap();
        assert!(!no_env.shell_only);
        assert!(no_env
            .foreground
            .as_deref()
            .unwrap()
            .contains("http.server"));

        let foreign = pane_facts_for_shell(dump, "w1:p3", 405).unwrap();
        assert!(!foreign.shell_only);
        assert!(foreign.bot_ids.is_empty(), "{foreign:?}");

        assert_eq!(
            pane_facts_for_shell(dump, "w1:p4", 999),
            None,
            "不在樹裡就判不出來"
        );
    }

    /// 2026-10-05：agent CLI 自己開的 port 不算伺服器 pane——`listen_pids` 去掉它，dev server 的行程留著。
    #[test]
    fn listen_pids_leave_out_agent_clis_but_keep_dev_servers() {
        let dump = "\
  400     1  48000 /opt/homebrew/bin/herdr --session agents-manager
  401   400  30000 -zsh
  402   401  20000 /home/u/.local/bin/agy
  403   401  20000 node /usr/lib/node_modules/@anthropic-ai/claude-code/bin/claude.js --resume
  404   401  20000 node next dev --port 3010
  405   401  20000 python3 -m http.server 8000
  406   401  20000 codex exec
---AM-ENV---
";
        let f = pane_facts_for_shell(dump, "w1:p1", 401).unwrap();
        assert_eq!(f.pids, vec![401, 402, 403, 404, 405, 406]);
        assert_eq!(f.listen_pids, vec![401, 404, 405]);
    }

    #[test]
    fn agent_cli_is_recognised_by_executable_name_not_substring() {
        for yes in ["agy", "/usr/bin/claude --resume", "node /x/bin/claude.js", "bun /x/codex", "/opt/grok"] {
            assert!(is_agent_cli(yes), "{yes}");
        }
        for no in ["node next dev", "python3 -m http.server", "vim agy.txt", "node server.js --name claude", "-zsh", "/usr/bin/agyd", "node"] {
            assert!(!is_agent_cli(no), "{no}");
        }
    }

    #[test]
    fn muse_bin_versioned_executable_is_recognised_as_agent_cli() {
        for yes in [
            "muse",
            "muse-bin-1.4.28-R10562.1",
            "/home/u/.local/bin/muse-bin-1.4.28-R10562.1",
            "node /x/bin/muse-bin-1.4.28-R10562.1",
        ] {
            assert!(is_agent_cli(yes), "{yes}");
        }
        for no in ["muse-bin", "muse-binfoo", "xmuse-bin-1.4.28", "claude-bin-1.4.28", "codex-bin-1.4.28", "node muse-bin"] {
            assert!(!is_agent_cli(no), "{no}");
        }
    }

    #[test]
    fn the_running_muse_version_is_read_from_the_executable_name_or_not_at_all() {
        let of = |argvs: &[&str]| muse_version_of(argvs.iter().copied());
        assert_eq!(of(&["/home/u/.local/bin/muse-bin-1.4.28-R10562.1 -c a=b"]).as_deref(), Some("1.4.28"));
        assert_eq!(of(&["-zsh", "node /x/bin/muse-bin-1.5.0-R1"]).as_deref(), Some("1.5.0"));
        assert_eq!(of(&["muse-bin-1.4.28-R1", "muse-bin-1.4.28-R1"]).as_deref(), Some("1.4.28"));
        assert_eq!(of(&["muse-bin-1.4.28-R1", "muse-bin-1.5.0-R1"]), None, "兩個版本：不猜");
        assert_eq!(of(&["muse-bin-1.4.28-R1", "muse-bin-nightly"]), None);
        for unknown in ["muse", "muse-bin-nightly", "muse-bin-1.4-R1", "/bin/bash /home/u/.local/bin/muse", "claude", "vim muse-bin-1.4.28-R1"] {
            assert_eq!(of(&[unknown]), None, "{unknown}");
        }
        assert_eq!(of(&[]), None);
    }

    #[test]
    fn muse_background_work_is_the_shells_directly_under_it() {
        let tree = |rows: &str| format!("10 1 1 -zsh\n11 10 1 /h/muse-bin-1.4.28-R1 -c x\n12 11 1 node /h/codegraph serve --mcp\n{rows}---AM-ENV---\n");
        assert_eq!(muse_background_shells(&tree(""), 10), Some(0), "MCP server 不算");
        assert_eq!(muse_background_shells(&tree("13 11 1 /bin/bash -c scripts/check.sh\n14 13 1 bash scripts/wait.sh\n"), 10), Some(1), "巢狀的不重複算");
        assert_eq!(muse_background_shells(&tree("13 11 1 sh -c /x/agents-managerd hook muse --bot b\n"), 10), Some(0), "hook 自己不算");
        assert_eq!(muse_background_shells(&tree("13 11 1 sh /home/u/.agents-manager/hook.sh muse b -\n"), 10), Some(0), "遠端的 hook 也不算");
        assert_eq!(muse_background_shells("10 1 1 -zsh\n---AM-ENV---\n", 10), None, "沒有 muse");
        assert_eq!(muse_background_shells(&tree(""), 99), None, "不在樹裡");
    }

    #[test]
    fn kill_targets_are_screened_before_the_signal() {
        let (procs, raws) = scan(DUMP);
        let find = |pid: i32| raws.iter().find(|r| procs[r.p_index].pid == pid);
        assert!(find(1).is_none());
        assert!(find(500).is_none());
        assert_eq!(find(402).unwrap().owner, "bot");
        assert_eq!(find(400).unwrap().owner, "herdr");
        assert_eq!(find(405).unwrap().owner, "pane");
    }

    /// #526 那顆的行為版：`set` 空著跑真的腳本，兩條路都走一遍——一個訊號都不會送出去
    /// （硬規則：測試不對真實行程送訊號）。身份用的是**本測試行程自己**的 pid 與起始時間，只讀。
    #[test]
    fn the_kill_script_stops_at_the_check_when_the_pid_changed() {
        let me = std::process::id() as i32;
        let started = super::run_sh(&format!(
            "ps -o lstart= -p {me} 2>/dev/null | tr -s ' ' | sed -e 's/^ *//' -e 's/ *$//'"
        ));
        let started = started.trim().to_string();
        assert!(
            !started.is_empty(),
            "這台機器的 ps 讀不到自己的 lstart，測不了"
        );

        let same = Target {
            pid: me,
            exe: "x".into(),
            freed: 1,
            set: vec![],
            started: started.clone(),
        };
        let out = super::run_sh(&kill_script(&same, "TERM"));
        assert!(out.contains("AM_KILLED"), "{out:?}");
        assert!(!out.contains("AM_PID_CHANGED"), "{out:?}");

        let other = Target {
            pid: me,
            exe: "x".into(),
            freed: 1,
            set: vec![],
            started: "Wed Sep 24 10:00:05 2026".into(),
        };
        let out = super::run_sh(&kill_script(&other, "TERM"));
        assert!(out.contains("AM_PID_CHANGED"), "{out:?}");
        assert!(!out.contains("AM_KILLED"), "{out:?}");
    }

    /// 腳本長相的部分（不執行）：比對一定在任何 `kill` 之前，而且送的是整個集合、深的在前。
    #[test]
    fn the_kill_script_signals_the_whole_subtree_after_the_check() {
        let t = match screen_kill(DUMP, 404).unwrap() {
            Ok(t) => t,
            Err(d) => panic!("404 是 pane 的 shell，應該放行：{d:?}"),
        };
        assert_eq!(
            t.set.iter().map(|(p, _)| *p).collect::<Vec<_>>(),
            vec![405, 404],
            "深的先收：父先死的話子孫會被 init 收養"
        );
        assert_eq!(t.set[0].1, "Wed Sep 24 10:00:05 2026", "每個成員帶自己的起始時間");
        let script = kill_script(&t, "TERM");
        let check = script.find("AM_PID_CHANGED").expect("要有比對那一段");
        let first_kill = script.find("kill -").expect("要有送訊號那一段");
        assert!(check < first_kill, "比對必須在送訊號之前：{script}");
        let (c405, c404) = (script.find("chk 405 ").expect("子孫各自比對"), script.find("chk 404 ").expect("目標也比對"));
        assert!(c405 < c404, "深的在前：{script}");
        let stop = script.find("kill -STOP $ok").expect("先凍住整批，不然它還會 fork");
        assert!(c404 < stop, "逐一比對完才送：{script}");
        assert!(script.contains("kill -TERM $ok"), "{script}");
        assert!(
            script.contains("kill -CONT $ok"),
            "凍住之後要放開才收得了尾：{script}"
        );
    }

    /// #891：子孫也各自比對起始時間。A 對得上、B（pid 被回收成別的行程）對不上：只有 A 收到訊號，B 還活著。
    /// 兩顆都是本測試自己起的 `sleep`，不碰別人的行程。
    #[test]
    fn a_descendant_whose_start_time_changed_is_not_signalled() {
        let alive = |pid: u32| {
            std::process::Command::new("/bin/sh")
                .args(["-c", &format!("kill -0 {pid} 2>/dev/null")])
                .status()
                .map(|s| s.success())
                .unwrap_or(false)
        };
        let mut a = std::process::Command::new("sleep").arg("30").spawn().unwrap();
        let mut b = std::process::Command::new("sleep").arg("30").spawn().unwrap();
        let (pa, pb) = (a.id(), b.id());
        let real = super::run_sh(&format!(
            "ps -o lstart= -p {pa} 2>/dev/null | tr -s ' ' | sed -e 's/^ *//' -e 's/ *$//'"
        ))
        .trim()
        .to_string();
        assert!(!real.is_empty(), "這台機器的 ps 讀不到 lstart，測不了");
        let target = Target {
            pid: pa as i32,
            exe: "sleep".into(),
            freed: 1,
            set: vec![
                (pa as i32, real.clone()),
                (pb as i32, "Wed Sep 24 10:00:05 1999".into()),
            ],
            started: real,
        };
        let out = super::run_sh(&kill_script(&target, "TERM"));
        a.wait().unwrap();
        let b_alive = alive(pb);
        let _ = b.kill();
        let _ = b.wait();
        assert!(out.contains("AM_KILLED"), "{out:?}");
        assert!(out.contains(&pa.to_string()), "A 收到訊號：{out:?}");
        assert!(!out.contains(&pb.to_string()), "B 起始時間對不上，不送：{out:?}");
        assert!(b_alive, "B 還活著");
    }

    /// #891：取樣裡讀不到起始時間的子孫，不進要送訊號的集合（目標自己讀不到仍是拒絕）。
    #[test]
    fn a_descendant_without_a_start_time_is_left_out_of_the_set() {
        let no_start = DUMP.replace("  405 Wed Sep 24 10:00:05 2026\n", "");
        let t = match screen_kill(&no_start, 404).unwrap() {
            Ok(t) => t,
            Err(d) => panic!("404 應該放行：{d:?}"),
        };
        assert_eq!(t.set.iter().map(|(p, _)| *p).collect::<Vec<_>>(), vec![404]);
    }

    /// 沒有起始時間（那台的 `ps` 不吃 `lstart`、或輸出被截斷）＝確認不了同一顆行程，寧可不送。
    #[test]
    fn a_target_without_a_start_time_is_refused() {
        let no_start = DUMP.replace("  405 Wed Sep 24 10:00:05 2026\n", "");
        let err = screen_kill(&no_start, 405).unwrap_err().to_string();
        assert!(err.contains("起始時間"), "{err}");
    }

    /// #529：子孫一起收訊號，所以從側門砍到 bot 的路也要堵——以前只看目標那一顆。
    #[test]
    fn a_subtree_that_contains_a_bot_is_refused_as_a_bot() {
        let dump =
            DUMP.replace(
                "---AM-START---\n",
                "  410   404 300000 claude --resume\n---AM-START---\n",
            )
            .replace(
                "---AM-ENV---\n",
                "  410 Wed Sep 24 10:00:09 2026\n---AM-ENV---\n",
            ) + "  410 claude HERDR_PANE_ID=w2:p1 AM_BOT_ID=b9\n";
        match screen_kill(&dump, 404).unwrap() {
            Err(KillDenied::Bot(id)) => assert_eq!(id, "b9"),
            other => panic!("子孫裡有 bot 就不能放行：{other:?}"),
        }
    }

    /// #529：父行程被砍掉之後，子孫被 init 收養、ppid 接不回 herdr 樹。它們照樣佔著 RAM，
    /// 所以要靠繼承來的環境認回來——不然這個端點看不到也殺不掉，RAM 一點都沒少。
    #[test]
    fn an_orphan_is_adopted_back_by_the_environment_it_inherited() {
        let dump = "\
  400     1  48000 /opt/homebrew/bin/herdr --session agents-manager
  401   400  30000 /bin/zsh -l
  900     1 512000 node /x/server.js
  901   900  64000 node /x/worker.js
  910     1 128000 claude --resume
---AM-START---
  400 Wed Sep 24 10:00:00 2026
  401 Wed Sep 24 10:00:01 2026
  900 Wed Sep 24 10:00:02 2026
  901 Wed Sep 24 10:00:03 2026
  910 Wed Sep 24 10:00:04 2026
---AM-ENV---
  401 /bin/zsh -l HERDR_PANE_ID=w1:p1
  900 node /x/server.js HERDR_PANE_ID=w1:p1
  901 node /x/worker.js HERDR_PANE_ID=w1:p1
  910 claude --resume
";
        let rows = processes_from_dump(dump);
        let orphan = rows
            .iter()
            .find(|r| r.pid == 900)
            .expect("被收養的孤兒要回到清單上");
        assert_eq!(orphan.owner, "pane");
        assert_eq!(
            orphan.subtree_bytes,
            (512_000 + 64_000) * 1024,
            "它自己的子樹照算"
        );
        assert!(
            rows.iter().all(|r| r.pid != 910),
            "沒有 AM_*／HERDR_* 的不收進來"
        );
        assert!(
            matches!(screen_kill(dump, 900), Ok(Ok(_))),
            "認回來了就殺得掉"
        );
        assert!(matches!(
            screen_kill(dump, 910),
            Ok(Err(KillDenied::NotInTree))
        ));
    }

    /// #529：daemon 自己（與它開的 ssh master、helper）也是從某顆 pane 起來的，環境裡帶著
    /// `HERDR_PANE_ID`；孤兒認領之後不擋，就會變成「用釋放記憶體的端點把 AG Man 自己關掉」。
    #[test]
    fn the_daemon_and_everything_it_started_are_never_killable() {
        let dump = format!(
            "\
  400     1  48000 /opt/homebrew/bin/herdr --session agents-manager
  800     1 180000 ./target/release/{exe} serve
  801   800  12000 ssh -N -M -S /tmp/x.ctl mac_builder@host
  802   800  20000 /bin/sh -c ps -Awwo pid=
---AM-START---
  400 Wed Sep 24 10:00:00 2026
  800 Wed Sep 24 10:00:01 2026
  801 Wed Sep 24 10:00:02 2026
  802 Wed Sep 24 10:00:03 2026
---AM-ENV---
  800 {exe} serve HERDR_PANE_ID=w1:p1 AM_BOT_ID=b1
  801 ssh -N -M HERDR_PANE_ID=w1:p1 AM_BOT_ID=b1
  802 sh -c ps HERDR_PANE_ID=w1:p1 AM_BOT_ID=b1
",
            exe = DAEMON_EXE
        );
        for pid in [800, 801, 802] {
            match screen_kill(&dump, pid).unwrap() {
                Err(KillDenied::Daemon) => {}
                other => panic!("{pid} 是 daemon 自己那一支底下的，不能砍：{other:?}"),
            }
        }
        let rows = processes_from_dump(&dump);
        assert!(rows.iter().all(|r| r.owner != "bot"), "{rows:?}");
    }

    /// 環境段讀不到（`ps -E` 壞了、Linux 的 environ 讀不了）：bot 的行程會被誤當成沒主人，所以不能送訊號。
    #[test]
    fn kill_refuses_when_the_target_env_was_not_read() {
        let (tree, _) = DUMP.split_once("---AM-ENV---\n").unwrap();
        let no_env_at_all = format!("{tree}---AM-ENV---\n");
        let err = screen_kill(&no_env_at_all, 402).unwrap_err().to_string();
        assert!(err.contains("環境"), "{err}");
        let missing_one = DUMP.replace("  405 codex HERDR_PANE_ID=w2:p1\n", "");
        let err = screen_kill(&missing_one, 405).unwrap_err().to_string();
        assert!(err.contains("環境"), "{err}");
        assert!(matches!(screen_kill(DUMP, 407), Ok(Ok(_))));
        assert!(matches!(
            screen_kill(DUMP, 402),
            Ok(Err(KillDenied::Bot(_)))
        ));
    }
}

#[cfg(all(test, target_os = "linux"))]
mod subtree_tests {
    use super::*;

    /// 原生子樹 dump 與真的 `ps` 全機 dump，對同一棵子樹給出的 facts 要一樣：子行程的 pid 與 bot 歸屬。
    /// 測試行程自己 spawn 一顆帶 `HERDR_PANE_ID`／`AM_BOT_ID` 的 `sleep` 當固定的子行程，不靠整棵樹的內容
    /// （同一個測試行程裡其他測試也會起子行程，那些是會變的）。
    #[test]
    fn the_native_subtree_dump_gives_the_same_facts_as_the_ps_dump() {
        let me = std::process::id() as i32;
        let mut kid = std::process::Command::new("sleep")
            .arg("30")
            .env("HERDR_PANE_ID", "pane-x")
            .env("AM_BOT_ID", "bot-z")
            .spawn()
            .expect("spawn sleep");
        let kid_pid = kid.id() as i32;
        std::thread::scope(|s| {
            for _ in 0..8 {
                s.spawn(|| {
                    for _ in 0..20 {
                        if let Ok(mut c) = std::process::Command::new("true").spawn() {
                            let _ = c.wait();
                        }
                    }
                });
            }
            let started = std::time::Instant::now();
            let native = linux_subtree_dump(me).expect("自己的 pid 在 /proc 裡");
            eprintln!("linux_subtree_dump took {:?}", started.elapsed());
            let full = {
                let o = std::process::Command::new("/bin/sh").arg("-c").arg(PS_TREE_ENV).output().unwrap();
                String::from_utf8_lossy(&o.stdout).into_owned()
            };
            let a = pane_facts_for_shell(&native, "pane-x", me).expect("native facts");
            let b = pane_facts_for_shell(&full, "pane-x", me).expect("ps facts");
            let _ = kid.kill();
            let _ = kid.wait();
            assert_eq!(a.bot_ids, vec!["bot-z".to_string()], "原生版要認得子行程環境裡的 AM_BOT_ID");
            assert_eq!(a.bot_ids, b.bot_ids, "和 ps 版歸屬一致");
            assert!(a.pids.contains(&kid_pid) && b.pids.contains(&kid_pid), "子行程兩邊都在樹裡");
            assert_eq!(a.pids.first(), Some(&me), "根就是 shell 自己");
        });
        assert!(linux_subtree_dump(i32::MAX).is_none(), "不存在的 pid 回 None");
    }
}
