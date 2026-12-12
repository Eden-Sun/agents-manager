//! Remote (and local) `gh` login for hosts whose issue list needs it.
//!
//! See `docs/goals/remote-gh-auth-2026-09-07.md`. Token bytes never go on argv, into
//! tracing, or into API JSON. Device-flow `device_code` stays in memory only.

use crate::config::LOCAL_HOST;
use crate::github::PATH_FIX;
use crate::hosts::sh_quote;
use crate::lifecycle::LcError;
use crate::state::App;
use anyhow::{anyhow, Result};
use serde::Deserialize;
use serde_json::{json, Value};
use std::future::Future;
use std::pin::Pin;
use std::sync::Arc;
use std::sync::atomic::{AtomicU64, Ordering};
use std::time::Duration;
use tokio::process::Command;
use tokio::task::JoinHandle;
use tokio::time::Instant;

static DEVICE_SEQUENCE: AtomicU64 = AtomicU64::new(1);

const GH_TIMEOUT: Duration = Duration::from_secs(40);
const LOGIN_TIMEOUT: Duration = Duration::from_secs(60);
const TOKEN_TIMEOUT: Duration = Duration::from_secs(15);
const DEVICE_TRANSIENT_MAX_BACKOFF: Duration = Duration::from_secs(30);

/// Public GitHub CLI OAuth app (`cli/cli` `internal/authflow/flow.go`). The secret is
/// documented there as safe to embed — we only use it so the resulting token is one `gh`
/// will accept via `--with-token`.
const GH_OAUTH_CLIENT_ID: &str = "178c6fc778ccc68e1d6a";
const GH_OAUTH_CLIENT_SECRET: &str = "34ddeff2b558a23d38fba8a6de74f086ede1cc0b";
const GH_OAUTH_SCOPES: &str = "repo read:org gist";

pub struct DeviceSession {
    pub user_code: String,
    pub verification_uri: String,
    pub verification_uri_complete: Option<String>,
    pub expires_at: Instant,
    pub error: Option<String>,
    device_code: String,
    sequence: u64,
    poll: Option<JoinHandle<()>>,
}

impl DeviceSession {
    fn pending_json(&self) -> Value {
        let expires_in = self.expires_at.saturating_duration_since(Instant::now()).as_secs() as i64;
        json!({
            "user_code": self.user_code,
            "verification_uri": self.verification_uri,
            "verification_uri_complete": self.verification_uri_complete,
            "expires_in": expires_in,
        })
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct GhAccount {
    pub login: String,
    pub active: bool,
    pub ok: bool,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct GhStatus {
    pub installed: bool,
    pub path: Option<String>,
    pub login_status: Option<bool>,
    pub accounts: Vec<GhAccount>,
}

impl GhStatus {
    pub fn logged_in(&self) -> bool {
        self.login_status == Some(true)
    }

    pub fn status_known(&self) -> bool {
        self.login_status.is_some()
    }

    pub fn account(&self) -> Option<&str> {
        self.accounts
            .iter()
            .find(|a| a.active)
            .map(|a| a.login.as_str())
            .or_else(|| self.accounts.first().map(|a| a.login.as_str()))
    }

    /// A valid account that is not active — `gh auth switch` can make gh usable without a new token.
    pub fn switchable(&self) -> Option<&str> {
        if self.logged_in() {
            return None;
        }
        self.accounts.iter().find(|a| a.ok && !a.active).map(|a| a.login.as_str())
    }

    fn to_json(&self, name: &str, mode: Option<&str>, pending: Option<Value>, error: Option<&str>) -> Value {
        json!({
            "name": name,
            "installed": self.installed,
            "path": self.path,
            "logged_in": self.login_status,
            "account": self.account(),
            "accounts": self.accounts.iter().map(|a| json!({
                "login": a.login,
                "active": a.active,
                "ok": a.ok,
            })).collect::<Vec<_>>(),
            "mode": mode,
            "pending": pending,
            "error": error,
        })
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum LoginMode {
    Auto,
    Copy,
    Device,
    Switch,
}

impl LoginMode {
    fn parse(s: Option<&str>) -> Result<Self, LcError> {
        match s.map(str::trim).filter(|s| !s.is_empty()).unwrap_or("auto") {
            "auto" => Ok(Self::Auto),
            "copy" => Ok(Self::Copy),
            "device" => Ok(Self::Device),
            "switch" => Ok(Self::Switch),
            other => Err(LcError::Bad(format!("mode must be auto, copy, device or switch (got {other})"))),
        }
    }
}

/// Wipe `ghp_` / `gho_` / `github_pat_` (etc.) payloads so they cannot leak into logs or 502 bodies.
pub fn redact_secrets(s: &str) -> String {
    redact_counting(s, |_| {})
}

/// 同 [`redact_secrets`]，但每次配置一段原文副本就回報它的位元組數（#1303：測試用計數點，不靠牆鐘）。
/// 直接掃原字串：每個位置只比對固定前綴（切片不配置記憶體），沒遮的原文成段輸出；整段沒有 token 時只搬一次。
fn redact_counting(s: &str, mut on_copy: impl FnMut(usize)) -> String {
    const PREFIXES: [&str; 6] = ["github_pat_", "ghp_", "gho_", "ghu_", "ghs_", "ghr_"];
    let bytes = s.as_bytes();
    let mut out = String::with_capacity(s.len());
    let mut copied = 0;
    let mut i = 0;
    while i < s.len() {
        if let Some(p) = PREFIXES.iter().copied().find(|p| s[i..].starts_with(p)) {
            if i > copied {
                on_copy(i - copied);
                out.push_str(&s[copied..i]);
            }
            out.push_str(p);
            out.push_str("***");
            i += p.len();
            while i < s.len() && (bytes[i].is_ascii_alphanumeric() || bytes[i] == b'_') {
                i += 1;
            }
            copied = i;
            continue;
        }
        i += s[i..].chars().next().map_or(1, char::len_utf8);
    }
    if s.len() > copied {
        on_copy(s.len() - copied);
        out.push_str(&s[copied..]);
    }
    out
}

fn up(e: impl std::fmt::Display) -> LcError {
    LcError::Upstream(redact_secrets(&e.to_string()))
}

fn lc_msg(e: &LcError) -> String {
    match e {
        LcError::Upstream(m) | LcError::Bad(m) => redact_secrets(m),
        LcError::NotFound(w) => format!("not found: {w}"),
        LcError::Conflict(v)
        | LcError::BadValue(v)
        | LcError::NotFoundValue(v)
        | LcError::Unprocessable(v)
        | LcError::Forbidden(v)
        | LcError::Unavailable(v)
        | LcError::Uncommitted(v) => redact_secrets(&v.to_string()),
    }
}

/// Pull `AM_PATH` / `AM_JSON_BEGIN…AM_JSON_END` out of the status script.
pub fn parse_probe(out: &str) -> GhStatus {
    let mut path = None;
    let mut json_buf = String::new();
    let mut api_login = None;
    let mut in_json = false;
    for line in out.lines() {
        if let Some(rest) = line.strip_prefix("AM_PATH ") {
            let p = rest.trim();
            if !p.is_empty() {
                path = Some(p.to_string());
            }
            continue;
        }
        if line.trim() == "AM_JSON_BEGIN" {
            in_json = true;
            json_buf.clear();
            continue;
        }
        if line.trim() == "AM_JSON_END" {
            in_json = false;
            continue;
        }
        if let Some(login) = line.strip_prefix("AM_API_LOGIN ") {
            let login = login.trim();
            if !login.is_empty() {
                api_login = Some(login.to_string());
            }
        }
        if in_json {
            json_buf.push_str(line);
            json_buf.push('\n');
        }
    }
    let (accounts, login_status) = match parse_accounts(&json_buf) {
        Some(accounts) => {
            let logged_in = accounts.iter().any(|a| a.active && a.ok);
            (accounts, Some(logged_in))
        }
        None => match api_login {
            Some(login) => (
                vec![GhAccount { login, active: true, ok: true }],
                Some(true),
            ),
            None => (Vec::new(), None),
        },
    };
    GhStatus { installed: path.is_some(), path, login_status, accounts }
}

pub fn parse_accounts(raw: &str) -> Option<Vec<GhAccount>> {
    let v: Value = serde_json::from_str(raw.trim()).ok()?;
    let hosts = v.get("hosts")?.as_object()?;
    let mut accounts = Vec::new();
    let list = match hosts.get("github.com").or_else(|| hosts.values().next()) {
        Some(v) => v.as_array()?.clone(),
        None => Vec::new(),
    };
    for a in list {
        let login = a.get("login").and_then(|x| x.as_str()).unwrap_or("").trim();
        if login.is_empty() {
            continue;
        }
        let state = a.get("state").and_then(|x| x.as_str()).unwrap_or("");
        let ok = state.eq_ignore_ascii_case("success");
        let active = a.get("active").and_then(|x| x.as_bool()).unwrap_or(false);
        accounts.push(GhAccount { login: login.to_string(), active, ok });
    }
    Some(accounts)
}

async fn run_script(app: &impl crate::hosts::HostsAccess, host: &str, script: &str, timeout: Duration) -> Result<String> {
    if host == LOCAL_HOST {
        let o = crate::hosts::sh_local(script, timeout).await?.ok_or_else(|| anyhow!("command timed out"))?;
        if !o.status.success() {
            let err = String::from_utf8_lossy(&o.stderr).trim().to_string();
            let out = String::from_utf8_lossy(&o.stdout).trim().to_string();
            anyhow::bail!("{}", if err.is_empty() { out } else { err });
        }
        return Ok(String::from_utf8_lossy(&o.stdout).to_string());
    }
    let conn = app.hosts().get(host).await.ok_or_else(|| anyhow!("unknown host `{host}`"))?;
    conn.ssh_exec_path_timeout(script, timeout).await
}

#[derive(Clone)]
struct LoginTarget {
    fence: crate::hosts::HostFence,
    ssh: String,
    port: u16,
    opts: Vec<String>,
}

async fn capture_login_target(app: &impl crate::hosts::HostsAccess, host: &str) -> Result<Option<LoginTarget>, LcError> {
    let fence = app.hosts().fence(host).await.ok_or_else(|| LcError::NotFound("host".into()))?;
    if host == LOCAL_HOST { return Ok(None); }
    let cfg = fence.conn().cfg.as_ref().ok_or_else(|| LcError::Upstream("主機已更換".into()))?;
    Ok(Some(LoginTarget { ssh: cfg.ssh.clone(), port: cfg.ssh_port, opts: cfg.ssh_opts.clone(), fence: fence.clone() }))
}

async fn login_fence(app: &impl crate::hosts::HostsAccess, host: &str, target: Option<&LoginTarget>) -> Result<crate::hosts::HostFence> {
    let target = target.ok_or_else(|| anyhow!("主機已更換"))?;
    let fence = app.hosts().fence(host).await.ok_or_else(|| anyhow!("主機已更換"))?;
    let cfg = fence.conn().cfg.as_ref().ok_or_else(|| anyhow!("主機已更換"))?;
    if cfg.ssh != target.ssh || cfg.ssh_port != target.port || cfg.ssh_opts != target.opts ||
        (!Arc::ptr_eq(fence.conn(), target.fence.conn()) && !target.fence.is_current_now()) {
        anyhow::bail!("主機已更換");
    }
    Ok(fence)
}

async fn run_login_script(app: &impl crate::hosts::HostsAccess, host: &str, script: &str, timeout: Duration, target: Option<&LoginTarget>) -> Result<String> {
    if host == LOCAL_HOST { return run_script(app, host, script, timeout).await; }
    let fence = login_fence(app, host, target).await?;
    app.hosts().run_if_current(&fence, fence.conn().ssh_exec_path_timeout(script, timeout)).await
        .ok_or_else(|| anyhow!("主機已更換"))?
}

async fn run_script_stdin(app: &impl crate::hosts::HostsAccess, host: &str, script: &str, data: &[u8], timeout: Duration, target: Option<&LoginTarget>) -> Result<String> {
    if host == LOCAL_HOST {
        let mut cmd = Command::new("/bin/sh");
        cmd.arg("-c").arg(script);
        cmd.stdin(std::process::Stdio::piped()).stdout(std::process::Stdio::piped()).stderr(std::process::Stdio::piped());
        cmd.kill_on_drop(true);
        let mut child = cmd.spawn()?;
        if let Some(mut sin) = child.stdin.take() {
            use tokio::io::AsyncWriteExt;
            sin.write_all(data).await.ok();
            sin.shutdown().await.ok();
        }
        let o = tokio::time::timeout(timeout, child.wait_with_output())
            .await
            .map_err(|_| anyhow!("command timed out"))??;
        if !o.status.success() {
            let err = String::from_utf8_lossy(&o.stderr).trim().to_string();
            anyhow::bail!("{}", if err.is_empty() { "gh auth login failed".into() } else { err });
        }
        return Ok(String::from_utf8_lossy(&o.stdout).to_string());
    }
    let fence = login_fence(app, host, target).await?;
    app.hosts().run_if_current(&fence, fence.conn().ssh_exec_path_stdin(script, data, timeout)).await
        .ok_or_else(|| anyhow!("主機已更換"))?
}

fn status_script() -> String {
    format!(
        "{PATH_FIX}\
         p=$(command -v gh 2>/dev/null)\n\
         printf 'AM_PATH %s\\n' \"$p\"\n\
         if [ -n \"$p\" ]; then\n\
           if out=$(gh auth status --hostname github.com --json hosts 2>/dev/null) && [ -n \"$out\" ]; then\n\
             printf 'AM_JSON_BEGIN\\n%s\\nAM_JSON_END\\n' \"$out\"\n\
           else\n\
             login=$(GH_HOST=github.com gh api user --jq .login 2>/dev/null) || login=\n\
             if [ -n \"$login\" ]; then printf 'AM_API_LOGIN %s\\n' \"$login\"; fi\n\
           fi\n\
         fi\n\
         exit 0\n"
    )
}

async fn read_status(app: &impl crate::hosts::HostsAccess, host: &str) -> Result<GhStatus, LcError> {
    let out = run_script(app, host, &status_script(), GH_TIMEOUT).await.map_err(up)?;
    Ok(parse_probe(&out))
}

async fn read_login_status(app: &impl crate::hosts::HostsAccess, host: &str, target: Option<&LoginTarget>) -> Result<GhStatus, LcError> {
    let out = run_login_script(app, host, &status_script(), GH_TIMEOUT, target).await.map_err(up)?;
    Ok(parse_probe(&out))
}

async fn switch_user(app: &impl crate::hosts::HostsAccess, host: &str, user: &str, target: Option<&LoginTarget>) -> Result<(), LcError> {
    let script = format!(
        "{PATH_FIX}gh auth switch --hostname github.com --user {}",
        sh_quote(user)
    );
    run_login_script(app, host, &script, GH_TIMEOUT, target).await.map_err(up)?;
    Ok(())
}

async fn logout_user(app: &impl crate::hosts::HostsAccess, host: &str, user: &str, target: Option<&LoginTarget>) -> Result<(), LcError> {
    let script = format!(
        "{PATH_FIX}gh auth logout --hostname github.com --user {}",
        sh_quote(user)
    );
    run_login_script(app, host, &script, GH_TIMEOUT, target).await.map_err(up)?;
    Ok(())
}

/// Keyring `default` vs `hosts.yml` on macOS: `gh auth switch` refuses, and the dead
/// active token keeps winning. Dropping only an *invalid* active account lets the
/// remaining valid one become active. Never logs out a working account.
fn propagate_host_change(result: Result<(), LcError>) -> Result<bool, LcError> {
    match result {
        Ok(()) => Ok(true),
        Err(LcError::Upstream(ref message)) if message == "主機已更換" => Err(LcError::Upstream(message.clone())),
        Err(_) => Ok(false),
    }
}

async fn drop_invalid_active(app: &impl crate::hosts::HostsAccess, host: &str, st: &GhStatus, target: Option<&LoginTarget>) -> Result<bool, LcError> {
    let bad = st.accounts.iter().find(|a| a.active && !a.ok).map(|a| a.login.clone());
    let good = st.accounts.iter().find(|a| a.ok).map(|a| a.login.clone());
    let (Some(bad), Some(good)) = (bad, good) else {
        return Ok(false);
    };
    logout_user(app, host, &bad, target).await?;
    propagate_host_change(switch_user(app, host, &good, target).await)?;
    Ok(true)
}

/// Feed a token to `gh auth login --with-token`. `data` is the only place the token exists
/// on the wire; the script does not interpolate it.
async fn apply_token(app: &impl crate::hosts::HostsAccess, host: &str, token: &str, target: Option<&LoginTarget>) -> Result<(), LcError> {
    let token = token.trim();
    if token.is_empty() {
        return Err(LcError::Bad("empty github token".into()));
    }
    let script = format!(
        "{PATH_FIX}gh auth login --hostname github.com --git-protocol ssh --with-token --insecure-storage --skip-ssh-key"
    );
    let mut payload = token.as_bytes().to_vec();
    if !payload.ends_with(&[b'\n']) {
        payload.push(b'\n');
    }
    run_script_stdin(app, host, &script, &payload, LOGIN_TIMEOUT, target).await.map_err(|e| up(e.to_string().replace(token, "[redacted]")))?;
    Ok(())
}

/// Local `gh auth token`. Stdout is the secret; callers must not log it.
async fn local_token(app: &impl crate::hosts::HostsAccess) -> Result<String, LcError> {
    let script = format!("{PATH_FIX}gh auth token --hostname github.com");
    let out = run_script(app, LOCAL_HOST, &script, TOKEN_TIMEOUT).await.map_err(|_| {
        LcError::Conflict(json!({
            "error": "conflict",
            "reason": "local_gh_not_logged_in",
            "message": "本機 gh 尚未登入，無法轉發 token；改用裝置碼",
        }))
    })?;
    let token = out.trim().to_string();
    if token.is_empty() || token.contains(' ') || token.contains('\n') {
        return Err(LcError::Conflict(json!({
            "error": "conflict",
            "reason": "local_gh_not_logged_in",
            "message": "本機 gh 尚未登入，無法轉發 token；改用裝置碼",
        })));
    }
    Ok(token)
}

async fn overlay_json(app: &impl crate::gh_auth::GhDevice, host: &str, st: &GhStatus, mode: Option<&str>) -> Value {
    let (pending, error) = {
        let g = app.gh_device().lock().await;
        match g.get(host) {
            Some(s) if s.error.is_some() => (None, s.error.clone()),
            Some(s) if Instant::now() < s.expires_at && !st.logged_in() => (Some(s.pending_json()), None),
            _ => (None, None),
        }
    };
    st.to_json(host, mode, pending, error.as_deref())
}

pub async fn status(app: &(impl crate::gh_auth::GhDevice + crate::hosts::HostsAccess), host: &str) -> Result<Value, LcError> {
    ensure_host(app, host).await?;
    let st = read_status(app, host).await?;
    if st.logged_in() {
        abort_device(app, host).await;
    }
    Ok(overlay_json(app, host, &st, None).await)
}

async fn ensure_host(app: &impl crate::hosts::HostsAccess, host: &str) -> Result<(), LcError> {
    if app.hosts().get(host).await.is_none() {
        return Err(LcError::NotFound("host".into()));
    }
    Ok(())
}

async fn abort_device(app: &impl crate::gh_auth::GhDevice, host: &str) {
    let mut g = app.gh_device().lock().await;
    if let Some(mut s) = g.remove(host) {
        if let Some(h) = s.poll.take() {
            h.abort();
        }
    }
}

pub(crate) async fn forget_host(app: &impl crate::gh_auth::GhDevice, host: &str) {
    abort_device(app, host).await;
}

pub async fn cancel(app: &(impl crate::gh_auth::GhDevice + crate::hosts::HostsAccess), host: &str) -> Result<Value, LcError> {
    ensure_host(app, host).await?;
    abort_device(app, host).await;
    let st = read_status(app, host).await?;
    Ok(st.to_json(host, Some("cancel"), None, None))
}

pub async fn login(app: &Arc<App>, host: &str, mode: Option<&str>, user: Option<&str>) -> Result<Value, LcError> {
    let mode = LoginMode::parse(mode)?;
    let target = capture_login_target(app, host).await?;
    match mode {
        LoginMode::Auto => login_auto(app, host, target).await,
        LoginMode::Copy => login_copy(app, host, target.as_ref()).await,
        LoginMode::Device => login_device(app, host, target).await,
        LoginMode::Switch => login_switch(app, host, user, target.as_ref()).await,
    }
}

async fn login_auto(app: &Arc<App>, host: &str, target: Option<LoginTarget>) -> Result<Value, LcError> {
    let st = read_login_status(app, host, target.as_ref()).await?;
    if !st.installed {
        return Err(LcError::Upstream("gh 未安裝（brew install gh）".into()));
    }
    if !st.status_known() {
        return login_device(app, host, target).await;
    }
    if st.logged_in() {
        abort_device(app, host).await;
        return Ok(st.to_json(host, Some("auto"), None, None));
    }
    if let Some(u) = st.switchable().map(str::to_string) {
        if propagate_host_change(switch_user(app, host, &u, target.as_ref()).await)? {
            let st = read_login_status(app, host, target.as_ref()).await?;
            if st.logged_in() {
                abort_device(app, host).await;
                return Ok(st.to_json(host, Some("switch"), None, None));
            }
        }
    }
    if drop_invalid_active(app, host, &st, target.as_ref()).await? {
        let st = read_login_status(app, host, target.as_ref()).await?;
        if st.logged_in() {
            abort_device(app, host).await;
            return Ok(st.to_json(host, Some("switch"), None, None));
        }
    }
    if host != LOCAL_HOST {
        if let Ok(local) = read_status(app, LOCAL_HOST).await {
            if should_auto_copy(host, st.status_known(), local.logged_in()) {
                return login_copy(app, host, target.as_ref()).await;
            }
        }
    }
    login_device(app, host, target).await
}

fn should_auto_copy(host: &str, remote_status_known: bool, local_logged_in: bool) -> bool {
    host != LOCAL_HOST && remote_status_known && local_logged_in
}

async fn login_switch(app: &(impl crate::gh_auth::GhDevice + crate::hosts::HostsAccess), host: &str, user: Option<&str>, target: Option<&LoginTarget>) -> Result<Value, LcError> {
    let st = read_login_status(app, host, target).await?;
    let user = match user.map(str::trim).filter(|s| !s.is_empty()) {
        Some(u) => u.to_string(),
        None => st
            .switchable()
            .map(str::to_string)
            .ok_or_else(|| LcError::Bad("沒有可切換的有效 gh 帳號".into()))?,
    };
    switch_user(app, host, &user, target).await?;
    let st = read_login_status(app, host, target).await?;
    if st.logged_in() {
        abort_device(app, host).await;
    }
    Ok(st.to_json(host, Some("switch"), None, None))
}

async fn login_copy(app: &(impl crate::gh_auth::GhDevice + crate::hosts::HostsAccess), host: &str, target: Option<&LoginTarget>) -> Result<Value, LcError> {
    if host == LOCAL_HOST {
        return Err(LcError::Bad("copy 只適用遠端主機（本機請用裝置碼）".into()));
    }
    let local = read_status(app, LOCAL_HOST).await?;
    if !local.logged_in() {
        return Err(LcError::Conflict(json!({
            "error": "conflict",
            "reason": "local_gh_not_logged_in",
            "message": "本機 gh 尚未登入，無法轉發 token；改用裝置碼",
        })));
    }
    let token = local_token(app).await?;
    let apply = apply_token(app, host, &token, target).await;
    drop(token);
    apply?;
    if let Some(acct) = local.account().map(str::to_string) {
        propagate_host_change(switch_user(app, host, &acct, target).await)?;
    }
    let mut st = read_login_status(app, host, target).await?;
    if !st.logged_in() {
        if let Err(e) = drop_invalid_active(app, host, &st, target).await {
            if let LcError::Upstream(ref message) = e {
                if message == "主機已更換" { return Err(e); }
            }
        }
        st = read_login_status(app, host, target).await?;
    }
    if st.logged_in() {
        abort_device(app, host).await;
    }
    if !st.logged_in() {
        return Err(LcError::Upstream("已把本機 token 寫入遠端，但 gh 作用中帳號仍無法使用".into()));
    }
    Ok(st.to_json(host, Some("copy"), None, None))
}

async fn login_device(app: &Arc<App>, host: &str, target: Option<LoginTarget>) -> Result<Value, LcError> {
    let st = read_login_status(app, host, target.as_ref()).await?;
    if !st.installed {
        return Err(LcError::Upstream("gh 未安裝（brew install gh）".into()));
    }
    abort_device(app, host).await;
    let started = start_device().await.map_err(up)?;
    let expires_at = Instant::now() + Duration::from_secs(started.expires_in.max(30));
    let sequence = DEVICE_SEQUENCE.fetch_add(1, Ordering::Relaxed);
    let session = DeviceSession {
        user_code: started.user_code.clone(),
        verification_uri: started.verification_uri.clone(),
        verification_uri_complete: started.verification_uri_complete.clone(),
        expires_at,
        error: None,
        device_code: started.device_code.clone(),
        sequence,
        poll: None,
    };
    let pending = session.pending_json();
    if host == LOCAL_HOST {
        app.gh_device.lock().await.insert(host.to_string(), session);
    } else {
        let fence = login_fence(app, host, target.as_ref()).await.map_err(up)?;
        app.hosts().run_if_current(&fence, async {
            app.gh_device.lock().await.insert(host.to_string(), session);
        }).await.ok_or_else(|| LcError::Upstream("主機已更換".into()))?;
    }
    let poll_app = Arc::clone(app);
    let poll_host = host.to_string();
    let device_code = started.device_code;
    let interval = Duration::from_secs(started.interval.max(5));
    let handle = tokio::spawn(async move {
        poll_device(poll_app, poll_host, device_code, expires_at, interval, target, sequence).await;
    });
    if let Some(s) = app.gh_device.lock().await.get_mut(host).filter(|s| s.sequence == sequence) {
        s.poll = Some(handle);
    } else {
        handle.abort();
    }
    Ok(st.to_json(host, Some("device"), Some(pending), None))
}

struct DeviceStart {
    device_code: String,
    user_code: String,
    verification_uri: String,
    verification_uri_complete: Option<String>,
    expires_in: u64,
    interval: u64,
}

#[derive(Deserialize)]
struct DeviceCodeResponse {
    device_code: Option<String>,
    user_code: Option<String>,
    verification_uri: Option<String>,
    verification_uri_complete: Option<String>,
    expires_in: Option<u64>,
    interval: Option<u64>,
    error: Option<String>,
    error_description: Option<String>,
}

fn http_client() -> Result<reqwest::Client> {
    reqwest::Client::builder()
        .user_agent("agents-manager")
        .connect_timeout(Duration::from_secs(10))
        .timeout(Duration::from_secs(20))
        .build()
        .map_err(|e| anyhow!("http client: {e}"))
}

async fn start_device() -> Result<DeviceStart> {
    let client = http_client()?;
    let resp = client
        .post("https://github.com/login/device/code")
        .header("Accept", "application/json")
        .header("Content-Type", "application/x-www-form-urlencoded")
        .body(format!("client_id={GH_OAUTH_CLIENT_ID}&scope={}", GH_OAUTH_SCOPES.replace(' ', "%20")))
        .send()
        .await
        .map_err(|e| anyhow!("github device code: {e}"))?;
    let status = resp.status();
    let text = resp.text().await.unwrap_or_default();
    let parsed: DeviceCodeResponse = serde_json::from_str(&text).unwrap_or(DeviceCodeResponse {
        device_code: None,
        user_code: None,
        verification_uri: None,
        verification_uri_complete: None,
        expires_in: None,
        interval: None,
        error: None,
        error_description: None,
    });
    if let Some(err) = parsed.error {
        anyhow::bail!("{}", parsed.error_description.unwrap_or(err));
    }
    let device_code = parsed.device_code.filter(|s| !s.is_empty()).ok_or_else(|| {
        anyhow!("github device code http {}: missing device_code", status.as_u16())
    })?;
    let user_code = parsed.user_code.filter(|s| !s.is_empty()).ok_or_else(|| anyhow!("github device code: missing user_code"))?;
    let verification_uri = parsed
        .verification_uri
        .filter(|s| !s.is_empty())
        .unwrap_or_else(|| "https://github.com/login/device".into());
    Ok(DeviceStart {
        device_code,
        user_code,
        verification_uri,
        verification_uri_complete: parsed.verification_uri_complete.filter(|s| !s.is_empty()),
        expires_in: parsed.expires_in.unwrap_or(900),
        interval: parsed.interval.unwrap_or(5),
    })
}

enum TokenPoll {
    Pending,
    SlowDown,
    Denied,
    Expired,
    OAuthError(String),
    Token(String),
}

#[derive(Deserialize)]
struct TokenResponse {
    access_token: Option<String>,
    error: Option<String>,
    error_description: Option<String>,
}

async fn exchange_token(device_code: &str) -> Result<TokenPoll> {
    let client = http_client()?;
    let body = format!(
        "client_id={GH_OAUTH_CLIENT_ID}&client_secret={GH_OAUTH_CLIENT_SECRET}&device_code={}&grant_type=urn%3Aietf%3Aparams%3Aoauth%3Agrant-type%3Adevice_code",
        url_encode(device_code)
    );
    let resp = client
        .post("https://github.com/login/oauth/access_token")
        .header("Accept", "application/json")
        .header("Content-Type", "application/x-www-form-urlencoded")
        .body(body)
        .send()
        .await
        .map_err(|e| anyhow!("github access_token: {e}"))?;
    let status = resp.status();
    let text = resp
        .text()
        .await
        .map_err(|e| anyhow!("github access_token response: {e}"))?;
    parse_token_response(status, &text)
}

fn parse_token_response(status: reqwest::StatusCode, text: &str) -> Result<TokenPoll> {
    let parsed = serde_json::from_str::<TokenResponse>(text).map_err(|_| {
        anyhow!(
            "github access_token: invalid response (HTTP {})",
            status.as_u16()
        )
    })?;
    match parsed.error.as_deref() {
        Some("authorization_pending") => Ok(TokenPoll::Pending),
        Some("slow_down") => Ok(TokenPoll::SlowDown),
        Some("access_denied") => Ok(TokenPoll::Denied),
        Some("expired_token") => Ok(TokenPoll::Expired),
        Some(other) => Ok(TokenPoll::OAuthError(
            parsed
                .error_description
                .unwrap_or_else(|| other.to_string()),
        )),
        None => {
            if status.is_server_error() {
                return Err(anyhow!(
                    "github access_token: temporary HTTP {}",
                    status.as_u16()
                ));
            }
            if status.is_success() {
                if let Some(token) = parsed.access_token.filter(|s| !s.is_empty()) {
                    return Ok(TokenPoll::Token(token));
                }
            }
            Err(anyhow!(
                "github access_token: empty response (HTTP {})",
                status.as_u16()
            ))
        }
    }
}

fn url_encode(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    for b in s.bytes() {
        match b {
            b'A'..=b'Z' | b'a'..=b'z' | b'0'..=b'9' | b'-' | b'_' | b'.' | b'~' => out.push(b as char),
            _ => out.push_str(&format!("%{b:02X}")),
        }
    }
    out
}

async fn set_device_error(app: &impl crate::gh_auth::GhDevice, host: &str, device_code: &str, sequence: u64, msg: String) {
    let mut g = app.gh_device().lock().await;
    if let Some(s) = g.get_mut(host) {
        if s.sequence == sequence && s.device_code == device_code {
            s.error = Some(redact_secrets(&msg));
            s.poll = None;
        }
    }
}

type ExchangeFuture = Pin<Box<dyn Future<Output = Result<TokenPoll>> + Send>>;

fn exchange_token_owned(device_code: String) -> ExchangeFuture {
    Box::pin(async move { exchange_token(&device_code).await })
}

async fn poll_device(
    app: Arc<impl crate::gh_auth::GhDevice + crate::hosts::HostsAccess + 'static>,
    host: String,
    device_code: String,
    expires_at: Instant,
    interval: Duration,
    target: Option<LoginTarget>,
    sequence: u64,
) {
    poll_device_with_exchange(
        app,
        host,
        device_code,
        expires_at,
        interval,
        target,
        sequence,
        exchange_token_owned,
    )
    .await;
}

async fn poll_device_with_exchange<F>(
    app: Arc<impl crate::gh_auth::GhDevice + crate::hosts::HostsAccess + 'static>,
    host: String,
    device_code: String,
    expires_at: Instant,
    mut interval: Duration,
    target: Option<LoginTarget>,
    sequence: u64,
    mut exchange: F,
) where
    F: FnMut(String) -> ExchangeFuture + Send,
{
    interval = interval.max(Duration::from_secs(1));
    let mut retry_interval = interval;
    loop {
        let remaining = expires_at.saturating_duration_since(Instant::now());
        if remaining.is_zero() {
            set_device_error(
                &app,
                &host,
                &device_code,
                sequence,
                "裝置碼已過期，請再點一次登入".into(),
            )
            .await;
            return;
        }
        tokio::time::sleep(retry_interval.min(remaining)).await;
        if Instant::now() >= expires_at {
            set_device_error(
                &app,
                &host,
                &device_code,
                sequence,
                "裝置碼已過期，請再點一次登入".into(),
            )
            .await;
            return;
        }
        {
            let g = app.gh_device().lock().await;
            match g.get(&host) {
                Some(s) if s.sequence == sequence && s.device_code == device_code && s.error.is_none() => {}
                _ => return,
            }
        }
        match exchange(device_code.clone()).await {
            Ok(TokenPoll::Pending) => retry_interval = interval,
            Ok(TokenPoll::SlowDown) => {
                interval = interval.saturating_add(Duration::from_secs(5));
                retry_interval = interval;
            }
            Ok(TokenPoll::Denied) => {
                set_device_error(&app, &host, &device_code, sequence, "GitHub 拒絕授權".into()).await;
                return;
            }
            Ok(TokenPoll::Expired) => {
                set_device_error(
                    &app,
                    &host,
                    &device_code,
                    sequence,
                    "裝置碼已過期，請再點一次登入".into(),
                )
                .await;
                return;
            }
            Ok(TokenPoll::Token(token)) => {
                {
                    let g = app.gh_device().lock().await;
                    if !g.get(&host).is_some_and(|s| s.sequence == sequence && s.error.is_none()) { return; }
                }
                let apply = apply_token(&app, &host, &token, target.as_ref()).await;
                drop(token);
                match apply {
                    Ok(()) => {
                        let mut g = app.gh_device().lock().await;
                        if g.get(&host).is_some_and(|s| s.sequence == sequence && s.device_code == device_code) {
                            g.remove(&host);
                        }
                    }
                    Err(e) => {
                        set_device_error(&app, &host, &device_code, sequence, lc_msg(&e)).await;
                    }
                }
                return;
            }
            Ok(TokenPoll::OAuthError(error)) => {
                set_device_error(&app, &host, &device_code, sequence, error).await;
                return;
            }
            Err(_) => {
                retry_interval = retry_interval
                    .saturating_mul(2)
                    .min(DEVICE_TRANSIENT_MAX_BACKOFF)
                    .max(interval)
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn redacts_github_tokens() {
        let s = "boom gho_abcDEF123 and ghp_zzz and github_pat_11AAAA extra";
        let r = redact_secrets(s);
        assert!(!r.contains("abcDEF123"), "{r}");
        assert!(!r.contains("zzz"), "{r}");
        assert!(!r.contains("11AAAA"), "{r}");
        assert!(r.contains("gho_***"), "{r}");
        assert!(r.contains("ghp_***"), "{r}");
        assert!(r.contains("github_pat_***"), "{r}");
        assert!(r.contains(" extra"), "{r}");
    }

    /// #1303：複雜度用「搬了多少原文」證明，不用牆鐘：每個輸入位元組只搬一次（以前每個字元都重組剩餘整段，搬的量是 Θ(n²)）。
    /// 4 KiB 與 8 KiB 都是毫秒級；斷言是確定性的，跟機器負載無關。
    #[test]
    fn redact_copies_each_input_byte_once() {
        for n in [4096usize, 8192] {
            let input = "stderr line without secrets\n".repeat(n / 28 + 1);
            let mut copies = Vec::new();
            let out = redact_counting(&input, |k| copies.push(k));
            assert_eq!(out, input);
            assert_eq!(copies.iter().sum::<usize>(), input.len(), "原文要整段搬一次（輸入 {} 位元組）", input.len());
        }
    }

    /// #1303：多位元組字元與 token 相鄰時，邊界要照字元切，不能切在 UTF-8 中間。
    #[test]
    fn redact_handles_unicode_around_tokens() {
        let r = redact_secrets("日本語 ghp_abc中文 gho_x 結尾");
        assert_eq!(r, "日本語 ghp_***中文 gho_*** 結尾");
    }

    /// #1303：token 前綴出現在字串最尾端（後面沒有任何字元）也要遮。
    #[test]
    fn redact_prefix_at_end_of_input() {
        assert_eq!(redact_secrets("error: ghp_"), "error: ghp_***");
        assert_eq!(redact_secrets("ghp"), "ghp");
    }

    #[test]
    fn parse_mac_builder_status_invalid_active_plus_valid_inactive() {
        let raw = r#"{
          "hosts": {
            "github.com": [
              {
                "state": "error",
                "error": "HTTP 401: Bad credentials",
                "active": true,
                "host": "github.com",
                "login": "eddysun-alt"
              },
              {
                "state": "success",
                "active": false,
                "host": "github.com",
                "login": "Eden-Sun"
              }
            ]
          }
        }"#;
        let probe = format!("AM_PATH /opt/homebrew/bin/gh\nAM_JSON_BEGIN\n{raw}\nAM_JSON_END\n");
        let st = parse_probe(&probe);
        assert!(st.installed);
        assert_eq!(st.path.as_deref(), Some("/opt/homebrew/bin/gh"));
        assert!(!st.logged_in(), "invalid active token is not logged in");
        assert_eq!(st.account(), Some("eddysun-alt"));
        assert_eq!(st.switchable(), Some("Eden-Sun"));
        assert_eq!(st.accounts.len(), 2);
        assert!(!st.accounts[0].ok && st.accounts[0].active);
        assert!(st.accounts[1].ok && !st.accounts[1].active);
    }

    #[test]
    fn parse_local_success() {
        let raw = r#"{"hosts":{"github.com":[{"state":"success","active":true,"login":"Eden-Sun"}]}}"#;
        let st = parse_probe(&format!("AM_PATH /opt/homebrew/bin/gh\nAM_JSON_BEGIN\n{raw}\nAM_JSON_END\n"));
        assert!(st.logged_in());
        assert_eq!(st.account(), Some("Eden-Sun"));
        assert!(st.switchable().is_none());
    }

    #[test]
    fn parse_legacy_api_user_fallback_as_active_account() {
        let st = parse_probe("AM_PATH /usr/bin/gh\nAM_API_LOGIN work-bot\n");
        assert!(st.logged_in(), "the old-gh fallback proves the active account works");
        assert_eq!(st.account(), Some("work-bot"));
    }

    #[test]
    fn malformed_status_is_unknown_instead_of_logged_out() {
        let st = parse_probe("AM_PATH /usr/bin/gh\nAM_JSON_BEGIN\n\nAM_JSON_END\n");
        assert_eq!(st.login_status, None);
        assert_eq!(st.to_json("mac_builder", None, None, None)["logged_in"], Value::Null);
    }

    #[test]
    fn valid_empty_status_is_known_logged_out() {
        let raw = r#"{"hosts":{"github.com":[]}}"#;
        let st = parse_probe(&format!("AM_PATH /usr/bin/gh\nAM_JSON_BEGIN\n{raw}\nAM_JSON_END\n"));
        assert_eq!(st.login_status, Some(false));
    }

    #[test]
    fn auto_copy_requires_a_known_remote_status() {
        assert!(!should_auto_copy("mac_builder", false, true));
        assert!(should_auto_copy("mac_builder", true, true));
        assert!(!should_auto_copy(LOCAL_HOST, true, true));
    }

    #[test]
    fn status_script_falls_back_to_api_user_when_json_status_fails() {
        let script = status_script();
        assert!(script.contains("GH_HOST=github.com gh api user --jq .login"));
        assert!(!script.contains("--json hosts 2>/dev/null || true"));
    }

    #[test]
    fn parse_missing_gh() {
        let st = parse_probe("AM_PATH \nAM_JSON_BEGIN\n\nAM_JSON_END\n");
        assert!(!st.installed);
        assert!(!st.logged_in());
        assert!(st.accounts.is_empty());
    }

    #[test]
    fn login_mode_parse() {
        assert_eq!(LoginMode::parse(None).unwrap(), LoginMode::Auto);
        assert_eq!(LoginMode::parse(Some(" copy ")).unwrap(), LoginMode::Copy);
        assert!(LoginMode::parse(Some("web")).is_err());
    }

    #[test]
    fn url_encode_device_code() {
        assert_eq!(url_encode("abc-XYZ_~."), "abc-XYZ_~.");
        assert_eq!(url_encode("a b"), "a%20b");
    }

    #[test]
    fn malformed_and_server_responses_are_transient_but_oauth_errors_are_explicit() {
        assert!(
            parse_token_response(reqwest::StatusCode::BAD_GATEWAY, "<html>bad gateway</html>")
                .is_err()
        );
        assert!(parse_token_response(reqwest::StatusCode::OK, "<html>not json</html>").is_err());
        assert!(matches!(
            parse_token_response(reqwest::StatusCode::OK, r#"{"error":"access_denied"}"#),
            Ok(TokenPoll::Denied)
        ));
        assert!(matches!(
            parse_token_response(reqwest::StatusCode::OK, r#"{"error":"expired_token"}"#),
            Ok(TokenPoll::Expired)
        ));
        assert!(matches!(
            parse_token_response(reqwest::StatusCode::OK, r#"{"error":"unsupported_grant_type"}"#),
            Ok(TokenPoll::OAuthError(error)) if error == "unsupported_grant_type"
        ));
        assert!(matches!(
            parse_token_response(reqwest::StatusCode::OK, r#"{"error":"server_error"}"#),
            Ok(TokenPoll::OAuthError(_))
        ));
        assert!(matches!(
            parse_token_response(
                reqwest::StatusCode::BAD_GATEWAY,
                r#"{"error":"server_error"}"#
            ),
            Ok(TokenPoll::OAuthError(_))
        ));
    }

    #[tokio::test]
    async fn a_changed_target_never_receives_the_fake_token() {
        use std::sync::atomic::{AtomicUsize, Ordering};
        let e = crate::testing::env().await;
        let app = e.app.clone();
        let host = "fake-ghauth-target";
        let mut cfg = crate::config::HostCfg { name: host.into(), ssh: "fake-first".into(), ..Default::default() };
        app.hosts.insert_remote_for_test(cfg.clone()).await;
        let target = capture_login_target(&app, host).await.unwrap();
        let calls = Arc::new(AtomicUsize::new(0));
        let observed = calls.clone();
        crate::hosts::set_ssh_fake_io(host, move |_script, _input| {
            observed.fetch_add(1, Ordering::SeqCst);
            Ok(Vec::new())
        });
        cfg.ssh = "fake-second".into();
        app.hosts.insert_remote_for_test(cfg.clone()).await;
        assert!(apply_token(&app, host, "fake-test-token", target.as_ref()).await.is_err());
        assert_eq!(calls.load(Ordering::SeqCst), 0);
        cfg.ssh = "fake-first".into();
        app.hosts.insert_remote_for_test(cfg).await;
        assert!(apply_token(&app, host, "fake-test-token", target.as_ref()).await.is_ok());
        assert_eq!(calls.load(Ordering::SeqCst), 1);
    }

    #[tokio::test]
    async fn changed_target_rejects_each_login_step() {
        use std::sync::atomic::{AtomicUsize, Ordering};
        let e = crate::testing::env().await;
        let app = e.app.clone();
        let host = "fake-target";
        let mut cfg = crate::config::HostCfg { name: host.into(), ssh: "fake-first".into(), ..Default::default() };
        app.hosts.insert_remote_for_test(cfg.clone()).await;
        let target = capture_login_target(&app, host).await.unwrap();
        let calls = Arc::new(AtomicUsize::new(0));
        let seen = calls.clone();
        crate::hosts::set_ssh_fake_io(host, move |_, _| { seen.fetch_add(1, Ordering::SeqCst); Ok(Vec::new()) });
        cfg.ssh = "fake-second".into();
        app.hosts.insert_remote_for_test(cfg).await;
        assert!(read_login_status(&app, host, target.as_ref()).await.is_err());
        assert!(switch_user(&app, host, "fake-user", target.as_ref()).await.is_err());
        assert!(logout_user(&app, host, "fake-user", target.as_ref()).await.is_err());
        assert!(apply_token(&app, host, "fake-test-token", target.as_ref()).await.is_err());
        assert_eq!(calls.load(Ordering::SeqCst), 0);
    }

    #[tokio::test]
    async fn replacement_after_write_rejects_following_login_steps() {
        use std::sync::atomic::{AtomicUsize, Ordering};
        let e = crate::testing::env().await;
        let app = e.app.clone();
        let host = "fake-post-write";
        let mut cfg = crate::config::HostCfg { name: host.into(), ssh: "fake-first".into(), ..Default::default() };
        app.hosts.insert_remote_for_test(cfg.clone()).await;
        let target = capture_login_target(&app, host).await.unwrap();
        let calls = Arc::new(AtomicUsize::new(0));
        let seen = calls.clone();
        crate::hosts::set_ssh_fake_io(host, move |_, _| { seen.fetch_add(1, Ordering::SeqCst); Ok(Vec::new()) });
        let seen = calls.clone();
        crate::hosts::set_ssh_fake(host, move |_| { seen.fetch_add(1, Ordering::SeqCst); Ok(String::new()) });
        apply_token(&app, host, "fake-test-token", target.as_ref()).await.unwrap();
        cfg.ssh = "fake-second".into();
        app.hosts.insert_remote_for_test(cfg).await;
        assert!(switch_user(&app, host, "fake-user", target.as_ref()).await.is_err());
        assert!(read_login_status(&app, host, target.as_ref()).await.is_err());
        assert!(logout_user(&app, host, "fake-user", target.as_ref()).await.is_err());
        assert_eq!(calls.load(Ordering::SeqCst), 1);
    }

    #[tokio::test]
    async fn sent_value_is_removed_from_remote_error() {
        let e = crate::testing::env().await;
        let app = e.app.clone();
        let host = "fake-redaction";
        let cfg = crate::config::HostCfg { name: host.into(), ssh: "fake-first".into(), ..Default::default() };
        app.hosts.insert_remote_for_test(cfg).await;
        let target = capture_login_target(&app, host).await.unwrap();
        crate::hosts::set_ssh_fake_io(host, |_, _| Err(anyhow!("failed: fake-test-value")));
        let error = apply_token(&app, host, "fake-test-value", target.as_ref()).await.err().unwrap();
        assert!(!lc_msg(&error).contains("fake-test-value"));
    }

    #[tokio::test]
    async fn forgetting_a_host_aborts_its_poll() {
        let e = crate::testing::env().await;
        let app = e.app.clone();
        let host = "fake-removed";
        let handle = tokio::spawn(std::future::pending::<()>());
        let abort = handle.abort_handle();
        app.gh_device.lock().await.insert(host.into(), DeviceSession {
            user_code: "FAKE-CODE".into(), verification_uri: "https://example.test".into(),
            verification_uri_complete: None, expires_at: Instant::now() + Duration::from_secs(60),
            error: None, device_code: "fake-code".into(), sequence: 1, poll: Some(handle),
        });
        forget_host(&app, host).await;
        tokio::task::yield_now().await;
        assert!(abort.is_finished());
        assert!(!app.gh_device.lock().await.contains_key(host));
    }

    #[tokio::test]
    async fn replacement_during_exchange_cannot_write_token() {
        use std::sync::atomic::{AtomicUsize, Ordering};
        let e = crate::testing::env().await;
        let app = e.app.clone();
        tokio::time::pause();
        let host = "fake-exchange".to_string();
        let cfg = crate::config::HostCfg { name: host.clone(), ssh: "fake-first".into(), ..Default::default() };
        app.hosts.insert_remote_for_test(cfg).await;
        let target = capture_login_target(&app, &host).await.unwrap();
        let calls = Arc::new(AtomicUsize::new(0));
        let observed = calls.clone();
        crate::hosts::set_ssh_fake_io(&host, move |_, _| { observed.fetch_add(1, Ordering::SeqCst); Ok(Vec::new()) });
        let expires = Instant::now() + Duration::from_secs(60);
        app.gh_device.lock().await.insert(host.clone(), DeviceSession {
            user_code: "FAKE-CODE".into(), verification_uri: "https://example.test".into(),
            verification_uri_complete: None, expires_at: expires, error: None,
            device_code: "fake-code".into(), sequence: 1, poll: None,
        });
        let exchange_app = app.clone();
        let exchange_host = host.clone();
        let exchange = move |_: String| {
            let app = exchange_app.clone();
            let host = exchange_host.clone();
            Box::pin(async move {
                app.gh_device.lock().await.get_mut(&host).unwrap().sequence = 2;
                Ok(TokenPoll::Token("fake-test-value".into()))
            }) as ExchangeFuture
        };
        poll_device_with_exchange(app.clone(), host.clone(), "fake-code".into(), expires, Duration::from_secs(1), target, 1, exchange).await;
        assert_eq!(calls.load(Ordering::SeqCst), 0);
        assert_eq!(app.gh_device.lock().await[&host].sequence, 2);
    }

    #[tokio::test]
    async fn old_sequence_does_not_mark_new_session() {
        let e = crate::testing::env().await;
        let app = e.app.clone();
        let host = "fake-target";
        app.gh_device.lock().await.insert(host.into(), DeviceSession {
            user_code: "FAKE-CODE".into(), verification_uri: "https://example.test".into(),
            verification_uri_complete: None, expires_at: Instant::now() + Duration::from_secs(60),
            error: None, device_code: "fake-code".into(), sequence: 2, poll: None,
        });
        set_device_error(&app, host, "fake-code", 1, "fake-error".into()).await;
        assert!(app.gh_device.lock().await[host].error.is_none());
    }

    #[tokio::test]
    async fn transient_device_poll_errors_retry_with_backoff_until_expiration() {
        let e = crate::testing::env().await;
        let app = e.app.clone();
        tokio::time::pause();
        let host = "github.com".to_string();
        let device_code = "test-device-code".to_string();
        let expires_at = Instant::now() + Duration::from_secs(20);
        app.gh_device.lock().await.insert(
            host.clone(),
            DeviceSession {
                user_code: "ABCD-EFGH".into(),
                verification_uri: "https://github.com/login/device".into(),
                verification_uri_complete: None,
                expires_at,
                error: None,
                device_code: device_code.clone(),
                sequence: 0,
                poll: None,
            },
        );

        let calls = Arc::new(std::sync::atomic::AtomicUsize::new(0));
        let observed_calls = Arc::clone(&calls);
        let exchange = move |_device_code: String| {
            let calls = Arc::clone(&observed_calls);
            Box::pin(async move {
                calls.fetch_add(1, std::sync::atomic::Ordering::SeqCst);
                Err(anyhow!("temporary network failure"))
            }) as ExchangeFuture
        };

        poll_device_with_exchange(
            app.clone(),
            host.clone(),
            device_code,
            expires_at,
            Duration::from_secs(1),
            None,
            0,
            exchange,
        )
        .await;

        assert_eq!(
            calls.load(std::sync::atomic::Ordering::SeqCst),
            4,
            "transient failures retry with backoff until expiry"
        );
        let devices = app.gh_device.lock().await;
        assert_eq!(
            devices[&host].error.as_deref(),
            Some("裝置碼已過期，請再點一次登入")
        );
    }

    #[tokio::test]
    async fn an_explicit_oauth_error_stops_device_polling() {
        let e = crate::testing::env().await;
        let app = e.app.clone();
        tokio::time::pause();
        let host = "github.com".to_string();
        let device_code = "test-device-code".to_string();
        let expires_at = Instant::now() + Duration::from_secs(60);
        app.gh_device.lock().await.insert(
            host.clone(),
            DeviceSession {
                user_code: "ABCD-EFGH".into(),
                verification_uri: "https://github.com/login/device".into(),
                verification_uri_complete: None,
                expires_at,
                error: None,
                device_code: device_code.clone(),
                sequence: 0,
                poll: None,
            },
        );

        let calls = Arc::new(std::sync::atomic::AtomicUsize::new(0));
        let observed_calls = Arc::clone(&calls);
        let exchange = move |_device_code: String| {
            let calls = Arc::clone(&observed_calls);
            Box::pin(async move {
                calls.fetch_add(1, std::sync::atomic::Ordering::SeqCst);
                Ok(TokenPoll::OAuthError("unsupported_grant_type".into()))
            }) as ExchangeFuture
        };

        poll_device_with_exchange(
            app.clone(),
            host.clone(),
            device_code,
            expires_at,
            Duration::from_secs(1),
            None,
            0,
            exchange,
        )
        .await;

        assert_eq!(calls.load(std::sync::atomic::Ordering::SeqCst), 1);
        let devices = app.gh_device.lock().await;
        assert_eq!(
            devices[&host].error.as_deref(),
            Some("unsupported_grant_type")
        );
    }
}

/// GitHub device flow 進行中的 session。（欄位在 `App`，由 composition 層 `app_ports_p0` 實作這個窄能力。）
pub trait GhDevice: Send + Sync {
    fn gh_device(&self) -> &tokio::sync::Mutex<std::collections::HashMap<String, crate::gh_auth::DeviceSession>>;
}
