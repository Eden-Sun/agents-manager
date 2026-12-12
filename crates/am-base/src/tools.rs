pub mod identity_alias;
//! Per-host CLI detection, per-identity login state and `ccN` alias discovery (see SPEC §16).
//! Executables are looked up through the user's *login* shell: the daemon / non-interactive ssh has a bare PATH.
//! Login is asked per host under the identity's env — the credential may live in the Keychain, not a file.

use crate::config::LOCAL_HOST;
use crate::hosts::sh_quote;
use anyhow::Result;
use serde::Serialize;
use std::collections::BTreeMap;
use std::sync::Arc;
use std::time::Duration;

#[derive(Debug, Clone, Serialize, PartialEq)]
#[derive(Default)]
pub struct ToolInfo {
    pub installed: bool,
    pub path: Option<String>,
    pub version: Option<String>,
    /// `None` = could not tell.
    pub logged_in: Option<bool>,
}

/// 偵測（`detect*`）、身份登入驗證、alias 輪詢需要從 `App` 拿的外部事實（`App` 在 `app_ports_p3` 實作）：
/// 主機表／連線事件（[`HostHooks`]）、偵測結果快取、config 身份表、登入提示與額度的連動，以及寫完偵測結果後的後續動作。
pub trait ToolsEnv: crate::host_baseline::BaselineEnv + crate::hosts::HostHooks + crate::capabilities::BgTasks + crate::capabilities::Shutdown {
    /// 每台主機的偵測結果（`app.tools`）。
    fn tools_cache(&self) -> &tokio::sync::Mutex<std::collections::HashMap<String, HostTools>>;
    /// config 的 `[[identities]]`（讀當下的設定）。
    fn config_identities(&self) -> impl std::future::Future<Output = Vec<crate::config::IdentityCfg>> + Send;
    /// 這個身份登入成功了：清掉「請登入」提示。
    fn clear_login_prompt(&self, host: &str, name: &str);
    /// 同上，並把清掉之後的狀態推出去（`login_prompt::clear_and_push`）。
    fn clear_login_prompt_and_push(app: &Arc<Self>, host: &str, name: &str) -> impl std::future::Future<Output = ()> + Send;
    /// 驗證完登入的 claude 身份重新可用：解除它因為撞限／未登入而被停放的狀態。
    fn unpark_claude_identity(&self, host: &str, name: &str, env: &std::collections::BTreeMap<String, String>);
    /// 關掉為了登入／登出開的 shell pane。
    fn close_login_shell(app: &Arc<Self>, host: &str, pane_id: &str) -> impl std::future::Future<Output = ()> + Send;
    /// 登入 pane 的每拍輔助（agy：選登入方式、登入成功後離開 TUI）；預設什麼都不做。
    fn login_pane_assist(_app: &Arc<Self>, _host: &str, _pane_id: &str, _kind: &str, _logged_in: bool) -> impl std::future::Future<Output = ()> + Send {
        async {}
    }
    /// 偵測結果剛寫進快取之後一定要跟著做的事：清 kind 不符的身份、回補 quota 限制、排著的 prompt 撞限。
    fn host_tools_installed(app: &Arc<Self>, host: &str) -> impl std::future::Future<Output = ()> + Send;
    /// 身份的登入狀態剛由未登入／未知翻成已登入（重驗、登入 pane 收尾、對話框重新檢查都會走到）：立刻重新探額度。
    fn identity_logged_in(app: &Arc<Self>, host: &str, name: &str, fence: &crate::hosts::HostFence) -> impl std::future::Future<Output = ()> + Send;
}

/// One identity as seen *from one host*.
#[derive(Debug, Clone, Serialize, PartialEq)]
pub struct IdentityInfo {
    pub name: String,
    pub kind: String,
    /// `None` = could not tell (CLI missing, probe failed, output not understood).
    pub logged_in: Option<bool>,
    /// Explicit so a failed probe cannot look like a successful (or empty) status in the UI.
    pub reason: Option<String>,
    /// 這個身份最後一次被問到的時間（`db::now()`）；沒問過＝None。沿用上次結果時保留當時的時間。
    #[serde(skip_serializing_if = "Option::is_none")]
    pub checked_at: Option<String>,
    /// 判定依據（人話）：為什麼是這個狀態。`logged_in` 有值時也寫（例如「auth status 回報未登入」）。
    #[serde(skip_serializing_if = "Option::is_none")]
    pub basis: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub account: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub plan: Option<String>,
    /// claude 登入到期時間（毫秒，UTC）：`auth status --json` 的 `loginExpiresAt`。只有已登入且 CLI 有給才有值；沒有＝None。
    #[serde(skip_serializing_if = "Option::is_none")]
    pub login_expires_at: Option<i64>,
    /// `config` | `shell` (`ccN` alias); only a config one can be edited or deleted.
    pub source: &'static str,
    /// Display only — the real env goes through [`identities_for_host`].
    #[serde(skip_serializing_if = "Option::is_none")]
    pub config_dir: Option<String>,
}

pub const SOURCE_CONFIG: &str = "config";
pub const SOURCE_SHELL: &str = "shell";

impl IdentityInfo {
    pub fn shell(name: &str, kind: &str, config_dir: Option<String>) -> Self {
        Self::unknown(name, kind, SOURCE_SHELL, config_dir)
    }

    pub fn unknown(name: &str, kind: &str, source: &'static str, config_dir: Option<String>) -> Self {
        Self {
            name: name.to_string(),
            kind: kind.to_string(),
            logged_in: None,
            reason: None,
            account: None,
            plan: None,
            login_expires_at: None,
            source,
            config_dir,
            checked_at: None,
            basis: None,
        }
    }
}

#[derive(Debug, Clone, Serialize)]
pub struct HostTools {
    pub tools: BTreeMap<String, ToolInfo>,
    pub identities: BTreeMap<String, IdentityInfo>,
    /// Re-read on every detection and never written back to `config.toml`.
    pub shell_identities: Vec<crate::config::IdentityCfg>,
    #[serde(skip)]
    pub unsyncable_aliases: Vec<String>,
    /// 那台主機當下的 UTC 偏移（秒，`date +%z`）；codex 撞限橫幅印的是那台的當地時間（#239）。讀不到就是 None，不猜。
    pub utc_offset_secs: Option<i32>,
    /// 那台 `herdr --version` 的原文（CLI 版本；server 版本看 ping，見 `herdr_version`）。讀不到＝None。
    pub herdr_cli: Option<String>,
    pub checked_at: String,
}

/// Separate so the poller can re-run just the alias part without a CLI round trip (SPEC §16.5).
macro_rules! alias_sh {
    () => {
        concat!(r#"
if al=$( "${SHELL:-/bin/sh}" -lic 'alias' 2>/dev/null </dev/null ); then
    am_alias_policy=$(cat <<'AM_ALIAS_POLICY'
"#, include_str!("tools/identity_alias.py"), r#"AM_ALIAS_POLICY
)
    printf '%s\n' "$al" | LC_ALL=C python3 -B -I -c "$am_alias_policy" aliases 2>/dev/null
fi
"#)
    };
}
pub const ALIAS_SH: &str = alias_sh!();

/// Lines are `AM_<WHAT> <kind> <value>`. `security` without `-w` needs no unlock but a
/// non-interactive session can still be refused — reported as unknown, not "not logged in".
pub const PROBE_SH: &str = concat!(r#"
# Login-shell `command -v` prints `alias claude=...` when the rc defines one. That string is
# non-empty, so the fallback was skipped and the case wiped it — the tool looked missing (#666).
# Only an absolute path counts; anything else is cleared before the non-interactive fallback.
am_abs() {
  _p=$( "${SHELL:-/bin/sh}" -lic "command -v $1" 2>/dev/null | tail -1 )
  case "$_p" in /*) ;; *) _p="" ;; esac
  [ -n "$_p" ] || _p=$(command -v "$1" 2>/dev/null)
  case "$_p" in /*) ;; *) _p="" ;; esac
  printf '%s' "$_p"
}
for k in claude codex grok agy muse; do
  p=$(am_abs "$k")
  printf 'AM_PATH %s %s\n' "$k" "$p"
  if [ -n "$p" ]; then
    v=$( MUSE_NO_AUTO_UPDATE=1 "$p" --version 2>/dev/null </dev/null | head -1 | tr -d '\r' )
    printf 'AM_VER %s %s\n' "$k" "$v"
  fi
done
CD="${CLAUDE_CONFIG_DIR:-$HOME/.claude}"
if [ -f "$CD/.credentials.json" ]; then
  printf 'AM_LOGIN claude 1\n'
elif command -v security >/dev/null 2>&1; then
  out=$(security find-generic-password -s "Claude Code-credentials" 2>&1); rc=$?
  if [ $rc -eq 0 ]; then printf 'AM_LOGIN claude 1\n'
  elif printf '%s' "$out" | grep -qi "could not be found"; then printf 'AM_LOGIN claude 0\n'
  else printf 'AM_LOGIN claude ?\n'; fi
else
  printf 'AM_LOGIN claude 0\n'
fi
if [ -f "${CODEX_HOME:-$HOME/.codex}/auth.json" ]; then printf 'AM_LOGIN codex 1\n'; else printf 'AM_LOGIN codex 0\n'; fi
printf 'AM_TZ %s\n' "$(date +%z 2>/dev/null)"
hp=$(am_abs herdr)
case "$hp" in /*) printf 'AM_HERDR %s\n' "$( "$hp" --version 2>/dev/null </dev/null | head -1 | tr -d '\r' )" ;; esac
GH="${GROK_HOME:-$HOME/.grok}"
if [ -s "$GH/auth.json" ] && grep -Eq '"[^"]+"[[:space:]]*:[[:space:]]*("[^"]+"|\{)' "$GH/auth.json" 2>/dev/null; then printf 'AM_LOGIN grok 1\n'; else printf 'AM_LOGIN grok 0\n'; fi
# agy 的憑證：Linux 是 600 的檔案；macOS 放 login Keychain（service `gemini`、account `antigravity`），沒有那個檔。
if [ -s "$HOME/.gemini/antigravity-cli/antigravity-oauth-token" ] || { command -v security >/dev/null 2>&1 && security find-generic-password -s gemini -a antigravity >/dev/null 2>&1; }; then printf 'AM_LOGIN agy 1\n'; else printf 'AM_LOGIN agy 0\n'; fi
if [ -s "${XDG_CONFIG_HOME:-$HOME/.config}/muse/auth.json" ]; then printf 'AM_LOGIN muse 1\n'; else printf 'AM_LOGIN muse 0\n'; fi
"#, alias_sh!());

/// `AM_TZ +0800` → 28800。不是 `±HHMM` 就是 None。
pub fn parse_utc_offset(out: &str) -> Option<i32> {
    let v = out.lines().find_map(|l| l.trim().strip_prefix("AM_TZ "))?.trim();
    let (sign, d) = match v.as_bytes().first()? {
        b'+' => (1, &v[1..]),
        b'-' => (-1, &v[1..]),
        _ => return None,
    };
    if d.len() != 4 || !d.bytes().all(|b| b.is_ascii_digit()) {
        return None;
    }
    let (h, m): (i32, i32) = (d[..2].parse().ok()?, d[2..].parse().ok()?);
    (h < 24 && m < 60).then_some(sign * (h * 3600 + m * 60))
}

/// 只問 `herdr --version`（比整套 [`PROBE_SH`] 便宜，定期重探用，#254）。
pub const HERDR_CLI_SH: &str = r#"hp=$( "${SHELL:-/bin/sh}" -lic "command -v herdr" 2>/dev/null | tail -1 )
case "$hp" in /*) ;; *) hp="" ;; esac
[ -n "$hp" ] || hp=$(command -v herdr 2>/dev/null)
case "$hp" in /*) ;; *) hp="" ;; esac
case "$hp" in /*) printf 'AM_HERDR %s\n' "$( "$hp" --version 2>/dev/null </dev/null | head -1 | tr -d '\r' )" ;; esac
"#;

/// `command -v` through a login shell, then the current PATH. An alias line is not a path (#666).
pub fn login_abs_sh(name: &str) -> String {
    let name = if name.chars().all(|c| c.is_ascii_alphanumeric() || c == '-' || c == '_' || c == '.') {
        name
    } else {
        ""
    };
    format!(
        "p=$( \"${{SHELL:-/bin/sh}}\" -lic \"command -v {name}\" 2>/dev/null | tail -1 ); case \"$p\" in /*) ;; *) p=\"\" ;; esac; [ -n \"$p\" ] || p=$(command -v \"{name}\" 2>/dev/null); case \"$p\" in /*) ;; *) p=\"\" ;; esac"
    )
}

/// 重探那台的 herdr CLI 版本；連不上或讀不到＝None（不沿用舊值）。
pub async fn probe_herdr_cli<H: ToolsEnv>(app: &Arc<H>, host: &str) -> Option<String> {
    let out = if host == LOCAL_HOST {
        #[cfg(windows)]
        return crate::windows_env::version_of(&crate::windows_env::find("herdr")?).await;
        #[cfg(unix)]
        run_local(HERDR_CLI_SH, PROBE_TIMEOUT).await.ok()?
    } else {
        let conn = app.hosts().get(host).await?;
        if !conn.connected.load(std::sync::atomic::Ordering::Relaxed) {
            return None;
        }
        conn.ssh_exec_path(HERDR_CLI_SH).await.ok()?
    };
    parse_herdr_cli(&out)
}

/// `AM_HERDR herdr 0.9.1` → `herdr 0.9.1`。沒這行或空的＝None。
pub fn parse_herdr_cli(out: &str) -> Option<String> {
    let v = out.lines().find_map(|l| l.trim().strip_prefix("AM_HERDR "))?.trim();
    (!v.is_empty()).then(|| v.to_string())
}

pub fn parse_probe(out: &str) -> BTreeMap<String, ToolInfo> {
    let mut m: BTreeMap<String, ToolInfo> = crate::config::KINDS.iter().map(|k| (k.to_string(), ToolInfo::default())).collect();
    for line in out.lines() {
        let mut it = line.trim_end().splitn(3, ' ');
        let (Some(tag), Some(kind)) = (it.next(), it.next()) else { continue };
        let val = it.next().unwrap_or("").trim();
        let Some(t) = m.get_mut(kind) else { continue };
        match tag {
            "AM_PATH" => {
                if !val.is_empty() {
                    t.installed = true;
                    t.path = Some(val.to_string());
                }
            }
            "AM_VER" => {
                if !val.is_empty() {
                    t.version = Some(val.to_string());
                }
            }
            "AM_LOGIN" => {
                t.logged_in = match val {
                    "1" => Some(true),
                    "0" => Some(false),
                    _ => None,
                }
            }
            _ => {}
        }
    }
    for t in m.values_mut() {
        if !t.installed && t.logged_in == Some(false) {
            t.logged_in = None;
        }
    }
    m
}

pub const SHELL_IDENTITY_NAMES: [&str; 7] = ["cc0", "cc1", "cc2", "cc3", "cc4", "cc5", "cc6"];

fn alias_snapshot(out: &str) -> (Vec<crate::config::IdentityCfg>, Vec<String>) {
    let mut found = BTreeMap::new();
    let mut blocked = std::collections::BTreeSet::new();
    for line in out.lines().filter(|line| line.starts_with("AM_ALIAS ") || line.starts_with("AM_ALIAS_BLOCKED ")) {
        let Some((name, cmd)) = identity_alias::parse(line) else { continue };
        if blocked.contains(&name) { continue }
        match cmd {
            Some(mut cmd) if SHELL_IDENTITY_NAMES.contains(&name.as_str()) => {
                cmd.env.retain(|key, _| key == "CLAUDE_CONFIG_DIR");
                found.insert(name.clone(), crate::config::IdentityCfg {
                    name, kind: "claude".into(), host: None, env: cmd.env, args: vec![],
                });
            }
            Some(_) => {}
            None => {
                found.remove(&name);
                blocked.insert(name);
            }
        }
    }
    (found.into_values().collect(), blocked.into_iter().collect())
}

pub fn parse_shell_identities(out: &str) -> Vec<crate::config::IdentityCfg> {
    alias_snapshot(out).0
}

/// 一台主機看得到哪些身份，照優先序合併（SPEC §16.2）。**只有這一份規則**：啟動 bot 的
/// [`identities_for_host`] 與偵測登入狀態的 `detect_identities` 都走它。`shell` 是那台讀到的 `ccN`，`None`＝還沒偵測過。
///
/// 1. config 裡**明寫這一台**的。
/// 2. 本機：沒寫 host 的 config 身份——現行 config.toml 在本機的行為一個字都沒變。
/// 3. 那台自己的 shell `ccN`。
/// 4. 遠端：沒寫 host 的 config 身份，**讓位給**那台同名的身份。名字是 `ccN` 時還要等那台的 alias 讀過才給：
///    偵測前不知道那台有沒有自己的 `cc1`，先給就是注入一個那台不存在的設定目錄（26a14c2 要擋的遮蔽）。
///
/// 以前第 4 條不存在（沒寫 host＝只適用本機）：codex／grok 身份只可能寫在 config 裡，升級後遠端 bot 一啟動就 409
/// `identity is not known on this host`（review 2026-09-16 M6）。
pub fn merge_identities(
    config: &[crate::config::IdentityCfg],
    host: &str,
    shell: Option<&[crate::config::IdentityCfg]>,
) -> Vec<(crate::config::IdentityCfg, &'static str)> {
    let host = if host.is_empty() { LOCAL_HOST } else { host };
    let mut out: Vec<(crate::config::IdentityCfg, &'static str)> = Vec::new();
    let push = |out: &mut Vec<(crate::config::IdentityCfg, &'static str)>, i: &crate::config::IdentityCfg, src: &'static str| {
        if !out.iter().any(|(x, _)| x.name == i.name) {
            out.push((i.clone(), src));
        }
    };
    for i in config.iter().filter(|i| !i.is_hostless() && i.host_or_local() == host) {
        push(&mut out, i, SOURCE_CONFIG);
    }
    if host == LOCAL_HOST {
        for i in config.iter().filter(|i| i.is_hostless()) {
            push(&mut out, i, SOURCE_CONFIG);
        }
    }
    for i in shell.unwrap_or_default() {
        push(&mut out, i, SOURCE_SHELL);
    }
    if host != LOCAL_HOST {
        for i in config.iter().filter(|i| i.is_hostless()) {
            if shell.is_none() && SHELL_IDENTITY_NAMES.contains(&i.name.as_str()) {
                continue;
            }
            push(&mut out, i, SOURCE_CONFIG);
        }
    }
    out
}

/// Hand-written `[[identities]]` win over a colliding `ccN` alias on the host they are written for
/// (see [`merge_identities`]).
pub async fn identities_for_host<H: ToolsEnv>(app: &Arc<H>, host: &str) -> Vec<crate::config::IdentityCfg> {
    identities_for_host_ref(app.as_ref(), host).await
}

/// Borrowed variant for adapters that implement ToolsEnv directly on their composition root.
pub async fn identities_for_host_ref<H: ToolsEnv>(app: &H, host: &str) -> Vec<crate::config::IdentityCfg> {
    let identities = app.config_identities().await;
    let tools = app.tools_cache().lock().await;
    let shell = tools.get(host).map(|t| t.shell_identities.as_slice());
    with_builtin_identities(merge_identities(&identities, host, shell).into_iter().map(|(i, _)| i).collect())
}

/// agy 預設帳號（不換 `HOME`）的名字：比照 claude 的 `cc0`、codex 的 `co0`，讓它跟身份 `ag1` 一樣叫得出來
/// （使用者 2026-11-20）。沒有 env，所以啟動、額度 key（裸 `agy`）、模型清單都等同「不指定身份」。
pub const AGY_DEFAULT_IDENTITY: &str = "ag0";

/// 內建身份：每台主機都有、不寫在 config 也不是 shell alias。目前只有 agy 的 [`AGY_DEFAULT_IDENTITY`]。
pub fn builtin_identities() -> Vec<crate::config::IdentityCfg> {
    vec![crate::config::IdentityCfg { name: AGY_DEFAULT_IDENTITY.into(), kind: "agy".into(), host: None, env: BTreeMap::new(), args: vec![] }]
}

/// 這個名字對這個 kind 是不是「內建的預設帳號」。舊資料把 agy 預設帳號記成 kind 名 `agy` 的也算。
pub fn is_builtin_default_identity(kind: &str, name: &str) -> bool {
    kind == "agy" && matches!(name.trim(), AGY_DEFAULT_IDENTITY | "agy")
}

/// 把內建身份補在清單最後；使用者自己（config／shell）已有同名的就以使用者的為準，不覆蓋。
pub fn with_builtin_identities(mut list: Vec<crate::config::IdentityCfg>) -> Vec<crate::config::IdentityCfg> {
    for b in builtin_identities() {
        if !list.iter().any(|i| i.name == b.name) {
            list.push(b);
        }
    }
    list
}

pub async fn identity_for_host<H: ToolsEnv>(app: &Arc<H>, host: &str, name: &str) -> Option<crate::config::IdentityCfg> {
    identity_for_host_ref(app.as_ref(), host, name).await
}

/// Borrowed variant for callers whose ports do not need to retain the App allocation.
pub async fn identity_for_host_ref<H: ToolsEnv>(app: &H, host: &str, name: &str) -> Option<crate::config::IdentityCfg> {
    let list = identities_for_host_ref(app, host).await;
    if let Some(found) = list.iter().find(|i| i.name == name) {
        return Some(found.clone());
    }
    (name.trim() == "agy").then(|| crate::config::IdentityCfg { name: name.to_string(), kind: "agy".into(), host: None, env: BTreeMap::new(), args: vec![] })
}

/// Deliberately *not* a file check: a claude account can live in the Keychain with no `.credentials.json`.
/// claude is **remote-only excluded**: over non-login ssh it can't read the Keychain and says
/// `loggedIn: false`, so remote claude is still asked in a pane ([`crate::quota_claude`] →
/// [`record_identity_login`]); locally `auth status --json` is authoritative and per config dir.
/// grok has no `status` subcommand, so `models` is used.
pub fn login_status_args(kind: &str) -> Option<&'static [&'static str]> {
    match kind {
        "codex" => Some(&["login", "status"]),
        "grok" => Some(&["models"]),
        "agy" => Some(&["models"]),
        "muse" => Some(crate::muse_identity::LOGIN_STATUS_ARGS),
        _ => None,
    }
}

/// 登入狀態探測要怎麼處理 stderr：agy 把「Please sign in」印在 stderr（未登入時 stdout 是空的），要併進來才讀得到。
pub fn login_probe_stderr(kind: &str) -> &'static str {
    if matches!(kind, "agy" | "muse") {
        "2>&1"
    } else {
        "2>/dev/null"
    }
}

/// What the periodic pass may ask on this host. claude only locally (see [`login_status_args`]).
pub fn login_probe_args(kind: &str, host: &str) -> Option<&'static [&'static str]> {
    if kind == "claude" {
        return (host == LOCAL_HOST).then_some(CLAUDE_LOGIN_ARGS);
    }
    login_status_args(kind)
}

pub const CLAUDE_LOGIN_ARGS: &[&str] = &["auth", "status", "--json"];

/// Sent to a temporary host shell so the device code / URL stays terminal output visible only to
/// the UI. Identity env is quoted as shell data; never logged or persisted by this path.
/// claude 用 `auth login` 子命令（2.1.281：開瀏覽器、印網址、等貼 code，登完就結束），不用 `claude /login`：
/// 那會起一整個 REPL、登完也不退出，[`spawn_identity_login_watch`] 等不到 CLI 結束，pane 要掛滿 15 分鐘。
pub fn identity_login_command(kind: &str, env: &BTreeMap<String, String>) -> Option<String> {
    let login = match kind {
        "claude" => "claude auth login",
        "codex" => "codex login --device-auth",
        "grok" => "grok login",
        "agy" => "agy",
        "muse" => crate::muse_identity::LOGIN_COMMAND,
        _ => return None,
    };
    Some(with_identity_env(login, env))
}

/// 登出，跟 [`identity_login_command`] 對稱：三家都用自己的子命令（claude `auth logout`）。帳號的認證資料在那個身份的設定目錄裡，
/// 所以環境變數前綴跟登入完全一樣——少帶一個就會去登出**別的**帳號。
pub fn identity_logout_command(kind: &str, env: &BTreeMap<String, String>) -> Option<String> {
    let logout = match kind {
        "claude" => "claude auth logout",
        "codex" => "codex logout",
        "grok" => "grok logout",
        "agy" => "sh -c 'rm -f \"$HOME/.gemini/antigravity-cli/antigravity-oauth-token\"'",
        "muse" => crate::muse_identity::LOGOUT_COMMAND,
        _ => return None,
    };
    Some(with_identity_env(logout, env))
}

fn with_identity_env(cmd: &str, env: &BTreeMap<String, String>) -> String {
    let prefix = env
        .iter()
        .filter(|(k, _)| valid_env_name(k))
        .map(|(k, v)| format!("{k}={}", sh_quote(v)))
        .collect::<Vec<_>>();
    if prefix.is_empty() {
        cmd.to_string()
    } else {
        format!("env {} {cmd}", prefix.join(" "))
    }
}

/// Returns whether anything changed, so the caller only pushes `host_changed` when needed.
/// The authority must be captured before the observation that produced these values (#347).
pub async fn record_identity_login_fenced<H: ToolsEnv>(
    app: &Arc<H>,
    host: &str,
    name: &str,
    fence: &crate::hosts::HostFence,
    logged_in: Option<bool>,
    account: Option<String>,
    plan: Option<String>,
) -> bool {
    let mut all = app.tools_cache().lock().await;
    if !app.hosts().is_current(fence).await {
        return false;
    }
    let Some(ht) = all.get_mut(host) else { return false };
    let Some(info) = ht.identities.get_mut(name) else { return false };
    if logged_in.is_none() && account.is_none() && plan.is_none() {
        return false;
    }
    let before = (info.logged_in, info.account.clone(), info.plan.clone());
    if logged_in.is_some() {
        info.logged_in = logged_in;
        info.checked_at = Some(crate::db::now());
        info.basis = Some("登入後重新驗證".into());
    }
    if account.is_some() {
        info.account = account;
    }
    if plan.is_some() {
        info.plan = plan;
    }
    let changed = before != (info.logged_in, info.account.clone(), info.plan.clone());
    if info.logged_in == Some(true) && before.0 != Some(true) {
        app.clear_login_prompt(host, name);
    }
    changed
}

/// 重新登入後新的到期時間蓋掉舊的（`expires`＝`None` 清掉）。權威換過就不寫。
pub async fn record_identity_login_expiry_fenced<H: ToolsEnv>(
    app: &Arc<H>,
    host: &str,
    name: &str,
    fence: &crate::hosts::HostFence,
    expires: Option<Option<i64>>,
) -> bool {
    let Some(expires) = expires else { return false };
    let mut all = app.tools_cache().lock().await;
    if !app.hosts().is_current(fence).await {
        return false;
    }
    let Some(info) = all.get_mut(host).and_then(|ht| ht.identities.get_mut(name)) else { return false };
    let changed = info.login_expires_at != expires;
    info.login_expires_at = expires;
    changed
}

/// 這次重驗的答案要不要寫回快取。遠端讀到「未登入」只有 **claude** 不可信（ssh 沒有 GUI session、
/// 讀不到 Keychain）；codex／grok 的 `login status` 在遠端照樣準——一律丟掉的話，在遠端主機按「登出」
/// 之後列上還是「已登入」、登出鈕也還在，要等手動重新偵測或 daemon 重啟（review3 c5 L3）。
pub fn login_answer_to_cache(local: bool, kind: &str, logged_in: bool) -> Option<bool> {
    if !local && !logged_in && kind == "claude" {
        return None;
    }
    Some(logged_in)
}

/// 登出的 pane 收尾時要往快取寫什麼：重驗說還登著就照實（登出沒成功），問不出來就記未登入——
/// 剛剛才親手下過登出指令，寧可顯示未登入也不要留一個按不完的登出鈕（review3 c5 L3）。
pub fn logout_result(recheck: Option<bool>) -> Option<bool> {
    match recheck {
        Some(true) => Some(true),
        _ => Some(false),
    }
}

/// 記下「這個身份已登出」：`account`／`plan` 一起清掉，否則列上會是「未登入」配著上一個帳號。
async fn record_identity_logged_out<H: ToolsEnv>(app: &Arc<H>, host: &str, name: &str, reason: &str, fence: &crate::hosts::HostFence) -> bool {
    let mut all = app.tools_cache().lock().await;
    if !app.hosts().is_current(fence).await {
        return false;
    }
    let Some(ht) = all.get_mut(host) else { return false };
    let Some(info) = ht.identities.get_mut(name) else { return false };
    let before = (info.logged_in, info.account.clone(), info.plan.clone());
    info.logged_in = Some(false);
    info.account = None;
    info.plan = None;
    info.reason = Some(reason.to_string());
    info.checked_at = Some(crate::db::now());
    info.basis = Some(reason.to_string());
    before != (info.logged_in, info.account.clone(), info.plan.clone())
}

/// The poller parks a logged-out identity for 30 min, so after a login the cache stays stale;
/// `start_bot` rechecks before warning.
pub async fn recheck_identity_login<H: ToolsEnv>(app: &Arc<H>, host: &str, name: &str) -> Option<bool> {
    let fence = app.hosts().fence(host).await?;
    recheck_identity_login_fenced(app, host, name, &fence).await
}

/// The same host authority is used for the probe and its cache write (#347).
pub async fn recheck_identity_login_fenced<H: ToolsEnv>(app: &Arc<H>, host: &str, name: &str, fence: &crate::hosts::HostFence) -> Option<bool> {
    if !app.hosts().is_current(fence).await {
        return None;
    }
    let idn = identity_for_host(app, host, name).await?;
    if !app.hosts().is_current(fence).await {
        return None;
    }
    let args: Vec<&str> = match idn.kind.as_str() {
        "claude" => CLAUDE_LOGIN_ARGS.to_vec(),
        k => login_status_args(k)?.to_vec(),
    };
    let bin = cached_path(app, host, &idn.kind).await.unwrap_or_else(|| idn.kind.clone());
    let home = match crate::hosts::home_for_fence(fence).await {
        Ok(home) => home,
        Err(e) => {
            tracing::warn!(host, identity = name, error = %e, "skipping identity login recheck because the host HOME is unreadable");
            return None;
        }
    };
    if !app.hosts().is_current(fence).await {
        return None;
    }
    let mut script = String::new();
    for (k, v) in &idn.env {
        if valid_env_name(k) {
            script.push_str(&format!("export {k}={}\n", sh_quote(&crate::config::expand_home(v, &home))));
        }
    }
    script.push_str(&format!("{} {} {} {} </dev/null", crate::muse_identity::VERSION_ENV_PREFIX, sh_quote(&bin), args.iter().map(|a| sh_quote(a)).collect::<Vec<_>>().join(" "), login_probe_stderr(&idn.kind)));
    let out = if host == LOCAL_HOST {
        run_local(&script, Duration::from_secs(20)).await.ok()?
    } else {
        fence.conn().ssh_exec_path(&script).await.ok()?
    };
    let (logged_in, account, plan) = read_login_answer(&idn.kind, &out);
    let logged_in = logged_in?;
    let to_cache = login_answer_to_cache(host == LOCAL_HOST, &idn.kind, logged_in)?;
    let expires = read_login_expires_at(&idn.kind, &out);
    let mut changed = record_identity_login_fenced(app, host, name, fence, Some(to_cache), account, plan).await;
    changed |= record_identity_login_expiry_fenced(app, host, name, fence, Some(expires.filter(|_| logged_in))).await;
    if changed {
        H::host_changed(app, fence).await;
        if logged_in {
            H::identity_logged_in(app, host, name, fence).await;
        }
    }
    if !app.hosts().is_current(fence).await {
        return None;
    }
    if logged_in && idn.kind == "claude" {
        app.unpark_claude_identity(host, name, &idn.env);
    }
    Some(logged_in)
}

/// Never copies the login pane's terminal output anywhere else.
///
/// `logout`＝這個 pane 下的是登出指令：CLI 跑完之後重驗問不出來（遠端 claude 一律問不出來）就直接記未登入，
/// 不然列上會一直顯示「已登入」、登出鈕也還按得下去（review3 c5 L3）。
///
/// `fence` 是開 pane 之前記下的主機權威（#347）：watcher 最多活 15 分鐘、每一輪都用主機**名字**重新解析，
/// 途中同名主機重連或改指到另一台，就不能再看新機器上同 id 的 pane、把答案記到新機器的身份、或關掉新機器的 pane——
/// 一發現權威換了就整個放手（舊機器上的 pane 留著，連線已經不是它的了）。
pub fn spawn_identity_login_watch<H: ToolsEnv>(
    app: Arc<H>,
    host: String,
    pane_id: String,
    name: String,
    kind: String,
    logout: bool,
    fence: crate::hosts::HostFence,
) {
    tokio::spawn(async move {
        let deadline = tokio::time::Instant::now() + Duration::from_secs(15 * 60);
        let startup_deadline = tokio::time::Instant::now() + Duration::from_secs(12);
        let mut saw_cli = false;
        let mut agy_logged_in_seen = false;
        let mut next_agy_check = tokio::time::Instant::now() + AGY_LOGIN_RECHECK_EVERY;
        loop {
            tokio::time::sleep(Duration::from_secs(1)).await;
            if !app.hosts().is_current(&fence).await {
                tracing::info!(%host, %pane_id, identity = %name, "host was reconnected/reconfigured; login watcher gives up on the old connection");
                return;
            }
            let client = fence.conn().client.clone();
            let now = tokio::time::Instant::now();
            let cli_active = match client.pane_process_info(&pane_id).await {
                Ok(processes) => processes.iter().any(|p| {
                    p.argv.iter().chain(p.argv0.iter()).any(|arg| {
                        std::path::Path::new(arg).file_name().and_then(|v| v.to_str()) == Some(kind.as_str())
                    })
                }),
                Err(_) => saw_cli,
            };
            saw_cli |= cli_active;
            let ended = (saw_cli && !cli_active) || (!saw_cli && now >= startup_deadline);
            if ended || now >= deadline {
                finish_identity_login_pane(&app, &host, &name, &fence, &pane_id, logout).await;
                return;
            }
            if kind == "agy" && !logout && cli_active {
                H::login_pane_assist(&app, &host, &pane_id, &kind, agy_logged_in_seen).await;
            }
            if agy_login_recheck_due(&kind, logout, agy_logged_in_seen, cli_active, now, next_agy_check) {
                next_agy_check = now + AGY_LOGIN_RECHECK_EVERY;
                if recheck_identity_login_fenced(&app, &host, &name, &fence).await == Some(true) {
                    agy_logged_in_seen = true;
                    H::clear_login_prompt_and_push(&app, &host, &name).await;
                }
            }
        }
    });
}

/// agy 登入中重驗的間隔（每次是一支 `agy models`，本機約 2 秒）。
const AGY_LOGIN_RECHECK_EVERY: Duration = Duration::from_secs(10);

/// 這一拍要不要在 CLI 還開著時重驗（只有 agy 登入、還沒問到已登入、到了間隔）。
pub fn agy_login_recheck_due(kind: &str, logout: bool, already_logged_in: bool, cli_active: bool, now: tokio::time::Instant, next: tokio::time::Instant) -> bool {
    kind == "agy" && !logout && !already_logged_in && cli_active && now >= next
}

/// 登入／登出 pane 收尾：重驗一次（登出問不出來時照未登入算），寫回快取，然後關掉 pane（仍是這條連線才關）。
async fn finish_identity_login_pane<H: ToolsEnv>(
    app: &Arc<H>,
    host: &str,
    name: &str,
    fence: &crate::hosts::HostFence,
    pane_id: &str,
    logout: bool,
) {
    let after = recheck_identity_login_fenced(app, host, name, fence).await;
    if !logout && after == Some(true) {
        H::clear_login_prompt_and_push(app, host, name).await;
    }
    if logout && logout_result(after) == Some(false) {
        let changed = record_identity_logged_out(app, host, name, "剛剛在這台主機登出（重驗問不出來時照登出算）", fence).await;
        if changed {
            H::host_changed(app, fence).await;
        }
    }
    if app.hosts().is_current(fence).await {
        H::close_login_shell(app, host, pane_id).await;
    }
}

/// Headless `claude auth login` never marks onboarding done, so interactive `claude` opens on
/// 「Select login method」 despite being logged in (cc2, 2026-09-08). Local host only.
pub fn ensure_claude_onboarded(config_dir: &std::path::Path) -> bool {
    let path = config_dir.join(".claude.json");
    crate::trust::update_file(&path, |existing| {
        let Ok(mut v) = serde_json::from_str::<serde_json::Value>(existing) else { return Ok(None) };
        let Some(obj) = v.as_object_mut() else { return Ok(None) };
        if obj.get("hasCompletedOnboarding").and_then(|x| x.as_bool()) == Some(true) {
            return Ok(None);
        }
        if !obj.get("oauthAccount").is_some_and(|a| a.is_object()) {
            return Ok(None);
        }
        obj.insert("hasCompletedOnboarding".into(), serde_json::Value::Bool(true));
        Ok(Some(serde_json::to_string_pretty(&v)?))
    })
    .unwrap_or(false)
}

#[derive(Debug, Clone)]
pub struct IdentityProbe {
    pub name: String,
    pub kind: String,
    /// Absolute path: the probe runs in a bare PATH.
    pub bin: String,
    /// `$HOME` expanded against *this* host's home.
    pub env: BTreeMap<String, String>,
    /// What to ask this CLI; `None` = this kind's default ([`login_status_args`]).
    pub args: Option<Vec<&'static str>>,
}

/// Config is user-written and `export`ed into a script, so invalid names are dropped, not quoted.
pub fn valid_env_name(k: &str) -> bool {
    !k.is_empty()
        && !k.starts_with(|c: char| c.is_ascii_digit())
        && k.chars().all(|c| c.is_ascii_alphanumeric() || c == '_')
}

/// Each call in its own subshell (env never leaks to the next) with stdin closed (no TTY wait).
pub fn identity_probe_sh(items: &[IdentityProbe]) -> String {
    let mut s = String::new();
    for it in items {
        let Some(args) = it.args.clone().or_else(|| login_status_args(&it.kind).map(<[&str]>::to_vec)) else { continue };
        let args = args.as_slice();
        s.push_str(&format!("printf 'AM_IDENT_BEGIN %s\\n' {}\n", sh_quote(&it.name)));
        s.push('(');
        for (k, v) in it.env.iter().filter(|(k, _)| valid_env_name(k)) {
            s.push_str(&format!(" {k}={}; export {k};", sh_quote(v)));
        }
        s.push_str(" __AM_IDENT_BODY=$( ");
        s.push_str(&format!(" {} {}", crate::muse_identity::VERSION_ENV_PREFIX, sh_quote(&it.bin)));
        for a in args {
            s.push(' ');
            s.push_str(&sh_quote(a));
        }
        s.push_str(&format!(" {} </dev/null ); __AM_IDENT_RC=$?;", login_probe_stderr(&it.kind)));
        s.push_str(" printf '%s\\n' \"$__AM_IDENT_BODY\" | sed 's/^/AM_IDENT_OUT /'; printf '\\nAM_IDENT_RC %s %s\\n' ");
        s.push_str(&format!("{} \"$__AM_IDENT_RC\" )\n", sh_quote(&it.name)));
        s.push_str(&format!("printf '\\nAM_IDENT_END %s\\n' {}\n", sh_quote(&it.name)));
    }
    s
}

/// claude `auth status --json` 的 `loginExpiresAt`（ISO 8601）→ 毫秒。沒有、讀不懂就是 None，不猜。
pub fn read_login_expires_at(kind: &str, body: &str) -> Option<i64> {
    if kind != "claude" {
        return None;
    }
    let text = body.trim();
    let (i, j) = (text.find('{')?, text.rfind('}')?);
    if j < i {
        return None;
    }
    let v: serde_json::Value = serde_json::from_str(&text[i..=j]).ok()?;
    let raw = v.get("loginExpiresAt")?.as_str()?;
    chrono::DateTime::parse_from_rfc3339(raw).ok().map(|dt| dt.timestamp_millis())
}

/// claude 的方案短標籤（#2500）：`planTier` 優先（`max_5x`→`Max 5x`），讀不懂就原字串；沒有 `planTier` 才看 `subscriptionType`。
pub fn claude_plan_label(subscription: Option<&str>, tier: Option<&str>) -> Option<String> {
    let known = |raw: &str| -> Option<&'static str> {
        let low = raw.to_ascii_lowercase();
        let low = low.trim_start_matches("default_").trim_start_matches("claude_");
        Some(match low {
            l if l.contains("ultra") => "Ultra",
            l if l.contains("20x") => "Max 20x",
            l if l.contains("5x") => "Max 5x",
            "max" => "Max",
            "pro" => "Pro",
            "team" => "Team",
            "team_premium" | "premium" => "Team Premium",
            "enterprise" => "Enterprise",
            "free" => "Free",
            _ => return None,
        })
    };
    let tier = tier.filter(|t| !t.trim().is_empty() && !t.trim().eq_ignore_ascii_case("other"));
    match (tier, subscription) {
        (Some(t), _) => Some(known(t).map_or_else(|| t.to_string(), str::to_string)),
        (None, Some(s)) => Some(known(s).map_or_else(|| s.to_string(), str::to_string)),
        (None, None) => None,
    }
}

/// Anything unrecognised stays `None` ("could not tell"), never `Some(false)`.
pub fn read_login_answer(kind: &str, body: &str) -> (Option<bool>, Option<String>, Option<String>) {
    let text = body.trim();
    if text.is_empty() {
        return (None, None, None);
    }
    match kind {
        "claude" => {
            let (Some(i), Some(j)) = (text.find('{'), text.rfind('}')) else { return (None, None, None) };
            if j < i {
                return (None, None, None);
            }
            let Ok(v) = serde_json::from_str::<serde_json::Value>(&text[i..=j]) else { return (None, None, None) };
            let li = v.get("loggedIn").or_else(|| v.get("logged_in")).and_then(|x| x.as_bool());
            let account = v.get("email").and_then(|x| x.as_str()).map(str::to_string);
            let str_of = |k: &str| v.get(k).and_then(|x| x.as_str()).map(str::trim).filter(|s| !s.is_empty());
            let plan = claude_plan_label(str_of("subscriptionType"), str_of("planTier"));
            (li, account, plan)
        }
        "codex" => {
            let low = text.to_ascii_lowercase();
            if low.contains("not logged in") {
                return (Some(false), None, None);
            }
            if let Some(line) = text.lines().find(|l| l.to_ascii_lowercase().contains("logged in")) {
                let account = line.split_once(" using ").map(|(_, r)| r.trim().trim_end_matches('.').to_string());
                return (Some(true), account.filter(|s| !s.is_empty()), None);
            }
            (None, None, None)
        }
        "grok" => {
            let low = text.to_ascii_lowercase();
            if low.contains("not authenticated") || low.contains("not logged in") {
                return (Some(false), None, None);
            }
            if let Some(line) = text.lines().find(|l| l.to_ascii_lowercase().contains("logged in")) {
                let account = line.split_once(" with ").map(|(_, r)| r.trim().trim_end_matches('.').to_string());
                return (Some(true), account.filter(|s| !s.is_empty()), None);
            }
            (None, None, None)
        }
        "agy" => {
            let low = text.to_ascii_lowercase();
            if low.contains("please sign in") || low.contains("sign in to") {
                return (Some(false), None, None);
            }
            if text.lines().any(|l| l.contains('\t')) {
                return (Some(true), None, None);
            }
            (None, None, None)
        }
        "muse" => (crate::muse_identity::read_login_answer(text), None, None),
        _ => (None, None, None),
    }
}

/// 身份 env 裡 agy 的家目錄（`HOME`）；沒有就是這顆身份沒指到別的目錄（等於預設帳號）。
pub fn agy_identity_home(env: &BTreeMap<String, String>) -> Option<&str> {
    env.get("HOME").map(String::as_str).map(str::trim).filter(|s| !s.is_empty())
}

/// 建立／補齊 agy 身份的「影子家目錄」`dir`：agy 只認 `$HOME/.gemini`（與 `$HOME/.config/antigravity`），沒有環境變數可換，
/// 所以身份＝換一個 `HOME`。為了不讓 git／ssh／npm／cargo／PATH 一起跟著壞，影子家目錄裡除了 `.gemini` 與
/// `.config/antigravity`（各身份獨立、一開始是空的＝未登入）之外，真家目錄的每一項都用 symlink 指回去。
/// 可重複執行（只補沒有的連結，不動已存在的檔案）；`dir` 等於真家目錄時什麼都不做。
pub fn agy_shadow_home_sh(dir: &str, real_home: &str) -> String {
    format!(
        r#"real={real}; dir={dir}
[ -n "$real" ] && [ -n "$dir" ] && [ "$dir" != "$real" ] || exit 0
mkdir -p "$dir/.gemini" "$dir/.config" || exit 1
dirp=$(cd "$dir" 2>/dev/null && pwd -P)
for p in "$real"/.[!.]* "$real"/..?* "$real"/*; do
  [ -e "$p" ] || [ -L "$p" ] || continue
  [ "$p" != "$dir" ] || continue
  # 指回這個影子家目錄的連結（目錄改名後留下的舊名相容連結，例 `~/.agy-` → `.agy-ag1`）不連進來：連了就是自己繞回自己。
  if [ -L "$p" ] && [ -d "$p" ] && [ -n "$dirp" ] && [ "$(cd "$p" 2>/dev/null && pwd -P)" = "$dirp" ]; then continue; fi
  n=${{p##*/}}
  case "$n" in .gemini|.config) continue ;; esac
  if [ "$n" = Library ] && [ -d "$p" ]; then
    # macOS：login Keychain 的位置是 `$HOME/Library/Keychains`，整個 Library 連回去＝身份照樣讀到預設帳號的 token。
    # 所以 Library 自己建成真目錄，裡面的每一項連回真的 Library，唯獨 Keychains 不連（只移掉舊的整包連結，不碰目標）。
    [ -L "$dir/Library" ] && rm -f "$dir/Library"
    mkdir -p "$dir/Library" || exit 1
    for c in "$p"/.[!.]* "$p"/..?* "$p"/*; do
      [ -e "$c" ] || [ -L "$c" ] || continue
      cn=${{c##*/}}
      case "$cn" in Keychains) continue ;; esac
      [ -e "$dir/Library/$cn" ] || [ -L "$dir/Library/$cn" ] || ln -s "$c" "$dir/Library/$cn"
    done
    continue
  fi
  [ -e "$dir/$n" ] || [ -L "$dir/$n" ] || ln -s "$p" "$dir/$n"
done
for p in "$real"/.config/* "$real"/.config/.[!.]*; do
  [ -e "$p" ] || [ -L "$p" ] || continue
  n=${{p##*/}}
  [ "$n" != antigravity ] || continue
  [ -e "$dir/.config/$n" ] || [ -L "$dir/.config/$n" ] || ln -s "$p" "$dir/.config/$n"
done
# 首次啟動精靈（agy 1.5.9 實測：色彩頁→Terms 頁）的完成旗標在 `.gemini/antigravity-cli/cache/onboarding.json`；
# 影子家目錄是空的所以每個身份第一次都會卡在精靈（AG Man 不代按）。真家目錄已完成的話把旗標檔**複製**過去
# （複製不連結：agy 會改寫它，各身份各一份；同意頁的選擇**不存在本機**（實測只有 onboarding.json 變 true），所以複製旗標不代任何人同意；不動憑證 antigravity-oauth-token 與 credential-user-scope，也沒有 Keychain）。
# 影子那份已經完成就不動；還沒完成（或沒有）才補，所以既有的影子家目錄下次啟動也會補上。
src="$real/.gemini/antigravity-cli/cache"; dst="$dir/.gemini/antigravity-cli/cache"
if grep -q '"onboardingComplete": *true' "$src/onboarding.json" 2>/dev/null \
   && ! grep -q '"onboardingComplete": *true' "$dst/onboarding.json" 2>/dev/null; then
  mkdir -p "$dst" && cp "$src/onboarding.json" "$dst/onboarding.json"
  [ -f "$src/nux_state.json" ] && [ ! -e "$dst/nux_state.json" ] && cp "$src/nux_state.json" "$dst/nux_state.json"
fi
# 首次精靈（色彩主題、資料蒐集同意、進專案的信任框）：agy 走完精靈時寫 `cache/onboarding.json`（2026-11-15 實測：精靈期間
# 只動 credential-user-scope、settings.json 與這個檔，帳號端的同意設定在伺服器）。新的影子家目錄預先寫好完成旗標＝不跳精靈。
# 不替使用者同意：沒有走資料蒐集同意頁，就沒有送出任何同意（預設勾選的「Yes, I agree…」不會被按下）。
cfg="$dir/.gemini/antigravity-cli"
mkdir -p "$cfg/cache" "$dir/.gemini/config" || exit 1
ob="$cfg/cache/onboarding.json"
[ -e "$ob" ] || (umask 077; printf '{{\n  "consumerOnboardingComplete": true,\n  "enterpriseOnboardingComplete": false,\n  "onboardingComplete": true\n}}\n' > "$ob")
# settings.json：**複製**（不連結：agy 寫它是原子取代，連結會被換成一般檔）。帶著 AG Man 的 statusLine（狀態讀取）與 trustedWorkspaces。
st="$cfg/settings.json"
[ -e "$st" ] || [ ! -f "$real/.gemini/antigravity-cli/settings.json" ] || cp "$real/.gemini/antigravity-cli/settings.json" "$st"
# AG Man 的狀態 hook（hooks.json 與 hooks/）：缺了的話 AG Man 讀不到這個身份的 agy 狀態（精靈畫面也因此被判 idle）。
for n in hooks.json hooks; do
  src="$real/.gemini/config/$n"
  [ -e "$src" ] || [ -L "$src" ] || continue
  [ -e "$dir/.gemini/config/$n" ] || [ -L "$dir/.gemini/config/$n" ] || ln -s "$src" "$dir/.gemini/config/$n"
done
# AG Man 的狀態 hook（`.gemini/config/hooks.json`＋`hooks/`）與 `settings.json` 的 statusLine／trustedWorkspaces 只裝在真家目錄；
# 影子的 `.gemini` 是空的，AG Man 就讀不到 agy 的狀態（精靈畫面被判 idle 的原因之一）。hooks 連結回去（AG Man 換版會跟著更新）；
# settings.json 是 agy 會原子改寫的檔（symlink 會被換成一般檔），所以只在影子沒有（或只有空物件）時**複製**真的當種子。
# 這也讓真家目錄已信任的工作資料夾不再跳「Do you trust」框；之後新的信任由 trust.rs 寫進影子自己的檔。
mkdir -p "$dir/.gemini/config" || exit 1
for f in hooks.json hooks; do
  [ -e "$real/.gemini/config/$f" ] || continue
  [ -e "$dir/.gemini/config/$f" ] || [ -L "$dir/.gemini/config/$f" ] || ln -s "$real/.gemini/config/$f" "$dir/.gemini/config/$f"
done
rs="$real/.gemini/antigravity-cli/settings.json"; ds="$dir/.gemini/antigravity-cli/settings.json"
if [ -s "$rs" ] && {{ [ ! -e "$ds" ] || [ "$(tr -d ' \n\t' < "$ds" 2>/dev/null)" = "{{}}" ]; }}; then
  mkdir -p "$dir/.gemini/antigravity-cli" && [ ! -L "$ds" ] && cp "$rs" "$ds"
fi
exit 0
"#,
        real = sh_quote(real_home),
        dir = sh_quote(dir),
    )
}

/// agy 身份的影子家目錄補齊（本機直接跑，遠端走 ssh）。身份沒帶 `HOME`、或 `HOME` 就是真家目錄＝什麼都不做。
/// 失敗只回錯誤給呼叫端記 log：目錄沒建好的話 agy 自己會建出空的 `.gemini`（＝未登入），不會用到別人的登入資料。
pub async fn ensure_agy_shadow_home(fence: &crate::hosts::HostFence, env: &BTreeMap<String, String>, real_home: &str) -> Result<()> {
    let Some(raw) = agy_identity_home(env) else { return Ok(()) };
    let dir = crate::config::expand_home(raw, real_home);
    if dir == real_home {
        return Ok(());
    }
    let script = agy_shadow_home_sh(&dir, real_home);
    let conn = fence.conn();
    if conn.is_local() {
        run_local(&script, Duration::from_secs(20)).await.map(|_| ())
    } else {
        conn.ssh_exec(&script).await.map(|_| ())
    }
}

pub fn parse_identity_probe(out: &str, kinds: &BTreeMap<String, String>) -> BTreeMap<String, IdentityInfo> {
    let mut m = BTreeMap::new();
    let mut cur: Option<(String, String, Option<i32>)> = None;
    for line in out.lines() {
        let l = line.trim_end();
        if let Some(name) = l.strip_prefix("AM_IDENT_BEGIN ") {
            cur = Some((name.trim().to_string(), String::new(), None));
            continue;
        }
        if let Some(name) = l.strip_prefix("AM_IDENT_END ") {
            let Some((open, body, rc)) = cur.take() else { continue };
            if open != name.trim() {
                continue;
            }
            let Some(kind) = kinds.get(&open) else { continue };
            let (logged_in, account, plan) = read_login_answer(kind, &body);
            let login_expires_at = if logged_in == Some(true) { read_login_expires_at(kind, &body) } else { None };
            let reason = if rc.is_some_and(|code| code != 0) {
                Some(format!("auth status 指令失敗（exit code {}）", rc.unwrap_or_default()))
            } else if rc.is_none() {
                Some("auth status probe 沒有完成".into())
            } else if logged_in.is_none() {
                Some("auth status 輸出無法解析".into())
            } else {
                None
            };
            let basis = match (&reason, logged_in) {
                (Some(r), _) => Some(r.clone()),
                (None, Some(true)) => Some("auth status 回報已登入".into()),
                (None, Some(false)) => Some("auth status 回報未登入".into()),
                (None, None) => None,
            };
            m.insert(
                open.clone(),
                IdentityInfo {
                    name: open,
                    kind: kind.clone(),
                    logged_in,
                    reason,
                    account,
                    plan,
                    login_expires_at,
                    source: SOURCE_CONFIG,
                    config_dir: None,
                    checked_at: Some(crate::db::now()),
                    basis,
                },
            );
            continue;
        }
        if let Some(rest) = l.strip_prefix("AM_IDENT_RC ") {
            if let Some((open, _, rc)) = cur.as_mut() {
                let mut fields = rest.split_whitespace();
                if fields.next() == Some(open.as_str()) {
                    *rc = fields.next().and_then(|v| v.parse::<i32>().ok());
                }
            }
            continue;
        }
        if let Some(answer_line) = l.strip_prefix("AM_IDENT_OUT ") {
            if let Some((_, body, _)) = cur.as_mut() {
                body.push_str(answer_line);
                body.push('\n');
            }
            continue;
        }
        if cur.is_some() {
            continue;
        }
    }
    m
}

pub(crate) async fn host_home<H: ToolsEnv>(app: &Arc<H>, host: &str) -> Result<String> {
    let fence = app.hosts().fence(host).await.ok_or_else(|| anyhow::anyhow!("unknown host `{host}`"))?;
    crate::hosts::home_for_fence(&fence).await
}

/// Never fails: a missing CLI or failed probe is reported as unknown.
pub async fn detect_identities<H: ToolsEnv>(
    app: &Arc<H>,
    host: &str,
    fence: &crate::hosts::HostFence,
    tools: &BTreeMap<String, ToolInfo>,
    shell: &[crate::config::IdentityCfg],
) -> BTreeMap<String, IdentityInfo> {
    let identities = app.config_identities().await;
    let all = merge_identities(&identities, host, Some(shell));
    if all.is_empty() {
        return BTreeMap::new();
    }
    let home = match crate::hosts::home_for_fence(fence).await {
        Ok(home) => home,
        Err(e) => {
            let reason = format!("host HOME 讀取失敗：{e}");
            tracing::warn!(host, error = %e, "identity detection skipped because the host HOME is unreadable");
            let known = app.tools_cache().lock().await.get(host).map(|t| t.identities.clone()).unwrap_or_default();
            let mut out: BTreeMap<String, IdentityInfo> = all
                .iter()
                .map(|(i, src)| (i.name.clone(), IdentityInfo::unknown(&i.name, &i.kind, src, None)))
                .collect();
            for (name, info) in &mut out {
                carry_over(info, known.get(name));
                info.reason = Some(reason.clone());
            }
            return out;
        }
    };
    if !app.hosts().is_current(fence).await {
        return BTreeMap::new();
    }
    let dir_of = |i: &crate::config::IdentityCfg| {
        i.env.get("CLAUDE_CONFIG_DIR").map(|v| crate::config::expand_home(v, &home))
    };
    let mut out: BTreeMap<String, IdentityInfo> = all
        .iter()
        .map(|(i, src)| {
            let mut info = IdentityInfo::unknown(&i.name, &i.kind, src, dir_of(i));
            info.reason = Some(match tools.get(&i.kind).and_then(|t| t.path.as_ref()) {
                Some(_) if login_probe_args(&i.kind, host).is_some() => "auth status 尚未取得結果".into(),
                Some(_) if i.kind == "claude" => "遠端 claude 的登入狀態要等 pane 探測".into(),
                Some(_) => "這個 kind 沒有可用的 auth status 探測".into(),
                None => format!("{} CLI 不在 PATH", i.kind),
            });
            (i.name.clone(), info)
        })
        .collect();
    if out.is_empty() {
        return out;
    }
    let mut items = Vec::new();
    for (i, _) in &all {
        let Some(args) = login_probe_args(&i.kind, host) else { continue };
        let Some(bin) = tools.get(&i.kind).and_then(|t| t.path.clone()) else { continue };
        let env = i
            .env
            .iter()
            .filter(|(k, _)| valid_env_name(k))
            .map(|(k, v)| (k.clone(), crate::config::expand_home(v, &home)))
            .collect();
        items.push(IdentityProbe { name: i.name.clone(), kind: i.kind.clone(), bin, env, args: Some(args.to_vec()) });
    }
    if items.is_empty() {
        return out;
    }
    let kinds: BTreeMap<String, String> = items.iter().map(|i| (i.name.clone(), i.kind.clone())).collect();
    let script = identity_probe_sh(&items);
    let res = if host == LOCAL_HOST {
        run_local(&script, IDENTITY_PROBE_TIMEOUT).await
    } else {
        fence.conn().ssh_exec_path_timeout(&script, IDENTITY_PROBE_TIMEOUT).await
    };
    let known = app.tools_cache().lock().await.get(host).map(|t| t.identities.clone()).unwrap_or_default();
    match res {
        Ok(o) => {
            for (name, mut info) in parse_identity_probe(&o, &kinds) {
                if let Some(prev) = out.get(&name) {
                    info.source = prev.source;
                    info.config_dir = prev.config_dir.clone();
                }
                carry_over(&mut info, known.get(&name));
                out.insert(name, info);
            }
        }
        Err(e) => {
            let reason = format!("auth status 探測失敗：{e}");
            for info in out.values_mut() {
                info.reason = Some(reason.clone());
            }
            tracing::warn!(host, error = %e, "identity login detection failed")
        }
    }
    for (name, info) in out.iter_mut() {
        carry_over(info, known.get(name));
    }
    out
}

/// Keep the last known answer when this pass could not tell. A fresh `Some(false)` still wins —
/// that is a real logout; only "問不到" falls back.
pub fn carry_over(info: &mut IdentityInfo, prev: Option<&IdentityInfo>) {
    let Some(prev) = prev else { return };
    if info.logged_in.is_none() && prev.logged_in.is_some() {
        let now_basis = info.reason.clone().unwrap_or_else(|| "本次檢查沒有結果".into());
        info.logged_in = prev.logged_in;
        info.login_expires_at = prev.login_expires_at;
        info.reason = prev.reason.clone().or_else(|| info.reason.clone());
        let when = prev.checked_at.clone().unwrap_or_else(|| "時間不明".into());
        info.checked_at = prev.checked_at.clone();
        info.basis = Some(format!("沿用 {when} 的結果；本次：{now_basis}"));
    }
    if info.account.is_none() {
        info.account = prev.account.clone();
    }
    if info.plan.is_none() {
        info.plan = prev.plan.clone();
    }
}

const PROBE_TIMEOUT: Duration = Duration::from_secs(40);
const IDENTITY_PROBE_TIMEOUT: Duration = Duration::from_secs(90);

#[cfg(unix)]
async fn probe_local(script: &str) -> Result<String> {
    run_local(script, PROBE_TIMEOUT).await
}

#[cfg(windows)]
async fn probe_local(_script: &str) -> Result<String> {
    Ok(crate::windows_env::probe().await)
}

async fn run_local(script: &str, budget: Duration) -> Result<String> {
    let o = crate::hosts::sh_local(script, budget).await?.ok_or_else(|| anyhow::anyhow!("local probe timed out"))?;
    Ok(String::from_utf8_lossy(&o.stdout).to_string())
}

/// On error the cache is left untouched; the identity pass never fails the whole detection.
///
/// 偵測要花幾十秒，這中間同名主機可能已重連或改指到另一台（#347）：開頭先記下 [`crate::hosts::HostFence`]，
/// 寫進 `app.tools` 前確認它還是這台主機的權威，不是就整個丟掉（[`Superseded`]）——舊機器的事實不能覆寫新機器的。
pub async fn detect<H: ToolsEnv>(app: &Arc<H>, host: &str) -> Result<HostTools> {
    let fence = app.hosts().fence(host).await.ok_or_else(|| anyhow::anyhow!("unknown host `{host}`"))?;
    detect_with_fence(app, host, &fence).await
}

/// Run detection and retain the authority token so its caller can publish the matching snapshot.
pub async fn detect_with_fence<H: ToolsEnv>(app: &Arc<H>, host: &str, fence: &crate::hosts::HostFence) -> Result<HostTools> {
    detect_with_fence_checked(app, host, fence).await.map(|(ht, _)| ht)
}

async fn detect_with_fence_checked<H: ToolsEnv>(app: &Arc<H>, host: &str, fence: &crate::hosts::HostFence) -> Result<(HostTools, String)> {
    if fence.conn().name != host {
        anyhow::bail!("host fence for `{}` cannot detect `{host}`", fence.conn().name);
    }
    let script = format!("{PROBE_SH}\n{}", crate::host_baseline::baseline_sh());
    let probed = if host == LOCAL_HOST { probe_local(&script).await } else { fence.conn().ssh_exec_path(&script).await };
    let out = match probed {
        Ok(out) => out,
        Err(_) => {
            let error = anyhow::anyhow!("tool probe failed");
            if app.hosts().is_current(fence).await {
                crate::host_baseline::note_failure(&**app, host, &error).await;
            }
            H::host_changed(app, fence).await;
            return Err(error);
        }
    };
    let baseline = crate::host_baseline::BaselineReport {
        os: crate::host_baseline::os_of(&out),
        issues: crate::host_baseline::evaluate(&out).map(|mut v| {
            if host != LOCAL_HOST {
                v.retain(|i| i.id != "agy.rtk_rewrite");
            }
            v
        }),
        checked_at: crate::db::now(),
        failed_at: None,
        error: None,
        stale: false,
    };
    let tools = parse_probe(&out);
    let (mut shell_identities, mut unsyncable_aliases) = alias_snapshot(&out);
    if !out.lines().any(|line| line == "AM_ALIAS_END") {
        if let Some(previous) = app.tools_cache().lock().await.get(host) {
            shell_identities = previous.shell_identities.clone();
            unsyncable_aliases.extend(previous.unsyncable_aliases.iter().cloned());
            unsyncable_aliases.sort();
            unsyncable_aliases.dedup();
            shell_identities.retain(|i| !unsyncable_aliases.contains(&i.name));
        }
    }
    let identities = detect_identities(app, host, fence, &tools, &shell_identities).await;
    let utc_offset_secs = parse_utc_offset(&out);
    let herdr_cli = parse_herdr_cli(&out);
    let ht = HostTools { tools, identities, shell_identities, unsyncable_aliases, utc_offset_secs, herdr_cli, checked_at: crate::db::now() };
    if !install_host_tools_fenced(app, host, ht.clone(), fence).await {
        return Err(anyhow::Error::new(Superseded { host: host.to_string() }));
    }
    app.baseline_cache().lock().await.insert(host.to_string(), baseline.clone());
    crate::host_baseline::notify(&**app, host, &baseline).await;
    tracing::info!(
        host,
        tools = ?ht.tools.iter().map(|(k, t)| (k.clone(), t.installed, t.logged_in)).collect::<Vec<_>>(),
        identities = ?ht.identities.values().map(|i| (i.name.clone(), i.source, i.logged_in)).collect::<Vec<_>>(),
        "tools detected"
    );
    Ok((ht, baseline.checked_at))
}

/// 偵測開始後主機已重連／改設定／被移除，或有更新的偵測先寫了：結果作廢，沒有動任何狀態。
#[derive(Debug)]
pub struct Superseded {
    pub host: String,
}

impl std::fmt::Display for Superseded {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        write!(f, "host `{}` was reconnected/reconfigured during detection; stale result discarded", self.host)
    }
}

impl std::error::Error for Superseded {}

/// [`install_host_tools`]，但只在 `fence` 仍是這台主機的權威、且沒有更新的偵測已經寫過時才寫；
/// 檢查與寫入在同一把 `app.tools` 鎖裡，後續的身份清理／額度回填也只跟著成功的那次。回傳有沒有寫。
pub async fn install_host_tools_fenced<H: ToolsEnv>(app: &Arc<H>, host: &str, ht: HostTools, fence: &crate::hosts::HostFence) -> bool {
    {
        let mut tools = app.tools_cache().lock().await;
        if !app.hosts().is_current(fence).await || !fence.claim_publish() {
            return false;
        }
        tools.insert(host.to_string(), ht);
    }
    follow_up_host_tools(app, host).await;
    true
}

/// 偵測結果寫進 `app.tools`，以及寫完之後一定要跟著做的事（抽出來，測試不必真的跑 shell 探測）。
#[cfg(any(test, feature = "test-hooks"))]
pub async fn install_host_tools<H: ToolsEnv>(app: &Arc<H>, host: &str, ht: HostTools) {
    app.tools_cache().lock().await.insert(host.to_string(), ht);
    follow_up_host_tools(app, host).await;
}

async fn follow_up_host_tools<H: ToolsEnv>(app: &Arc<H>, host: &str) {
    H::host_tools_installed(app, host).await;
}

/// 一次性的偵測：掛在 `background_tasks` 下（關機時 `wait()` 等得到它），不重啟——失敗下一次連線／alias 變動會再跑。
pub fn spawn_detect<H: ToolsEnv>(app: Arc<H>, host: String) {
    if crate::capabilities::Shutdown::shutdown(&*app).is_cancelled() {
        return;
    }
    let tracker = crate::capabilities::BgTasks::background_tasks(&*app).clone();
    crate::background_loop::spawn_named(&tracker, "tools detect", async move {
        let Some(fence) = app.hosts().fence(&host).await else { return };
        match detect_with_fence_checked(&app, &host, &fence).await {
            Ok((_, checked_at)) => {
                H::host_changed(&app, &fence).await;
                H::baseline_detected(&app, &host, &fence, &checked_at).await;
            }
            Err(e) if e.is::<Superseded>() => tracing::info!(host, "{e}"),
            Err(e) => tracing::warn!(host, error = %e, "tool detection failed"),
        }
    });
}

/// Cheap (one login shell, no CLI), so a new alias shows up within a minute, not at restart.
const ALIAS_POLL_EVERY: Duration = Duration::from_secs(60);

async fn poll_aliases<H: ToolsEnv>(app: &Arc<H>, host: &str) -> Option<Vec<crate::config::IdentityCfg>> {
    let fence = app.hosts().fence(host).await?;
    let out = if host == LOCAL_HOST {
        match crate::hosts::sh_local(ALIAS_SH, PROBE_TIMEOUT).await.ok()? {
            Some(out) if out.status.success() => Ok(String::from_utf8_lossy(&out.stdout).to_string()),
            _ => return None,
        }
    } else {
        if !fence.conn().connected.load(std::sync::atomic::Ordering::Relaxed) {
            return None;
        }
        fence.conn().ssh_exec_path(ALIAS_SH).await
    };
    let Ok(out) = out else {
        tracing::debug!(host, "alias poll failed");
        return None;
    };
    if out.lines().last() != Some("AM_ALIAS_END") {
        return None;
    }
    let (identities, blocked) = alias_snapshot(&out);
    let mut cache = app.tools_cache().lock().await;
    if !app.hosts().is_current(&fence).await || !fence.claim_publish() {
        return None;
    }
    let snapshot = cache.get_mut(host)?;
    snapshot.shell_identities = identities.clone();
    snapshot.identities.retain(|name, info| info.source != SOURCE_SHELL || !blocked.contains(name));
    snapshot.unsyncable_aliases = blocked;
    Some(identities)
}

/// Full [`detect`] only when the alias set changed; uncached hosts wait for their on-connect detection.
pub fn spawn_alias_poller<H: ToolsEnv>(app: Arc<H>) {
    crate::background_loop::spawn_periodic(&app, "alias poller", ALIAS_POLL_EVERY, ALIAS_POLL_EVERY, |app| async move {
        for name in app.hosts().names().await {
            let Some(cached) = app.tools_cache().lock().await.get(&name).map(|t| t.shell_identities.clone()) else { continue };
            let Some(now) = poll_aliases(&app, &name).await else { continue };
            if now == cached {
                continue;
            }
            tracing::info!(host = %name, before = ?cached.iter().map(|i| &i.name).collect::<Vec<_>>(),
                after = ?now.iter().map(|i| &i.name).collect::<Vec<_>>(), "ccN aliases changed; re-detecting");
            spawn_detect(app.clone(), name);
        }
    });
}

pub async fn cached_path<H: ToolsEnv>(app: &Arc<H>, host: &str, kind: &str) -> Option<String> {
    app.tools_cache().lock().await.get(host).and_then(|h| h.tools.get(kind)).and_then(|t| t.path.clone())
}

/// 官方安裝指令（直接安裝的 pane 與借 bot 安裝的 prompt 共用同一份，issue #1931）。
/// 打進使用者的登入 shell（可能是 fish／zsh），所以需要分支的 codex 包成 `sh -c`。
/// 全新機器多半沒有 npm：codex 有 npm 用 npm、否則有 brew 用 brew，都沒有就印說明並 exit 1。
pub fn install_shell_command(kind: &str) -> Option<&'static str> {
    match kind {
        "claude" => Some("curl -fsSL https://claude.ai/install.sh | bash"),
        "codex" => Some(
            "sh -c 'if command -v npm >/dev/null 2>&1; then npm i -g @openai/codex; \
elif command -v brew >/dev/null 2>&1; then brew install codex; \
else echo \"codex needs npm or Homebrew: install Node.js (https://nodejs.org) or Homebrew (https://brew.sh) first\" >&2; exit 1; fi'",
        ),
        "grok" => Some("curl -fsSL https://x.ai/cli/install.sh | bash"),
        "muse" => Some("curl -fsSL https://dev.meta.ai/install.sh | bash"),
        _ => None,
    }
}

pub fn install_prompt(kind: &str) -> Option<String> {
    let command = install_shell_command(kind)?;
    let (name, note, login) = match kind {
        "claude" => ("Claude Code", "官方安裝腳本；若失敗可改用 npm i -g @anthropic-ai/claude-code", "claude   （首次啟動會進入登入流程）"),
        "codex" => (
            "OpenAI Codex CLI",
            "有 npm 用 `npm i -g @openai/codex`，否則有 brew 用 `brew install codex`，兩者都沒有就回報需要先安裝 Node.js 或 Homebrew，不要自行改裝別的東西",
            "codex login --device-auth",
        ),
        "grok" => ("xAI Grok CLI", "官方安裝腳本", "grok login"),
        "muse" => ("Meta Muse Code", "官方安裝腳本", "muse login"),
        _ => return None,
    };
    Some(format!(
        "請在這台機器上安裝並登入 {name}，步驟如下，逐步執行並回報每一步的輸出：\n\
         1. 安裝：執行 `{command}`（{note}）。\n\
         2. 確認安裝成功：執行 `{kind} --version` 並印出結果（若找不到指令，檢查安裝腳本輸出的安裝路徑並加入 PATH，例如 ~/.local/bin 或 ~/.{kind}/bin）。\n\
         3. 登入：執行 `{login}`。這是互動式流程，會顯示一個登入 URL（或裝置代碼）；請把該 URL 原封不動、完整地印出來給我，然後停在那裡等待我在瀏覽器完成登入，不要自行中斷或略過。\n\
         4. 登入完成後再執行一次 `{kind} --version` 確認，並回報「{kind} 已安裝並登入」。",
    ))
}

/// 每台主機的 CLI／身份偵測結果。（欄位在 `App`，由 composition 層 `app_ports_p0` 實作這個窄能力。）
pub trait ToolsTable: Send + Sync {
    fn tools(&self) -> &tokio::sync::Mutex<std::collections::HashMap<String, crate::tools::HostTools>>;
}
