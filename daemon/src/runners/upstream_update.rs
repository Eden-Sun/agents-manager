use std::sync::{Arc, OnceLock};
use std::time::Duration;

use anyhow::{anyhow, Result};
use axum::extract::State;
use axum::routing::get;
use axum::{Json, Router};
use futures::future::BoxFuture;
use serde_json::{json, Value};
use tokio::sync::Mutex as AsyncMutex;

use crate::changelog;
use crate::state::App;
use crate::upstream_update::{
    codex_latest, grok_latest, herdr_latest, item_json, last_path, npm_latest, tick,
    Sources, GROK_STABLE_URL, HERDR_RELEASES_API, NPM_CLAUDE_LATEST, SWEEP,
};

const ATTEMPTS_FILE: &str = "auto-update-attempts.json";

pub fn attempts_path(data_dir: &std::path::Path) -> std::path::PathBuf {
    data_dir.join(ATTEMPTS_FILE)
}

pub fn load_attempts(path: &std::path::Path) -> std::collections::HashMap<String, String> {
    std::fs::read_to_string(path)
        .ok()
        .and_then(|s| serde_json::from_str(&s).ok())
        .unwrap_or_default()
}

fn save_attempts(path: &std::path::Path, attempts: &std::collections::HashMap<String, String>) -> Result<()> {
    let tmp = path.with_extension("json.tmp");
    std::fs::write(&tmp, serde_json::to_vec_pretty(attempts)?)?;
    std::fs::rename(&tmp, path)?;
    Ok(())
}

pub fn has_attempted(path: &std::path::Path, host: &str, kind: &str, target: &str) -> bool {
    let map = load_attempts(path);
    map.get(&format!("{host}:{kind}")).map(String::as_str) == Some(target)
}

pub fn record_attempt(path: &std::path::Path, host: &str, kind: &str, target: &str) {
    let mut map = load_attempts(path);
    map.insert(format!("{host}:{kind}"), target.to_string());
    if let Err(e) = save_attempts(path, &map) {
        tracing::warn!(host, kind, target, error = %e, "auto_update: 寫不進 auto-update-attempts.json");
    }
}

pub fn clear_attempt(path: &std::path::Path, host: &str, kind: &str) {
    let mut map = load_attempts(path);
    if map.remove(&format!("{host}:{kind}")).is_some() {
        let _ = save_attempts(path, &map);
    }
}

pub async fn send_auto_update_failure(app: &Arc<App>, host: &str, kind: &str, reason: &str) {
    tracing::warn!(host, kind, reason, "auto_update: 自動安裝失敗");
    let text = format!("{host} 的 {kind} 自動安裝失敗：{reason}");
    let ev = json!({
        "kind": kind,
        "host": host,
        "has_update": true,
        "notify": "error",
        "error_kind": "auto_update",
        "text": text,
        "auto_update": true,
    });
    app.emit("upstream_update", ev).await;
}

/// 在那台跑 `grok update`（官方升級指令，不代裝）；自動更新與登入前更新共用。
pub(crate) async fn grok_update(app: &Arc<App>, host: &str) -> Result<(), String> {
    let fence = app.hosts.fence(host).await.ok_or_else(|| "主機不存在或連線中斷".to_string())?;
    let timeout = Duration::from_secs(300);
    let exec_res = if fence.conn().is_local() {
        let wrapped = "exec 2>&1\ngrok update";
        match crate::hosts::sh_local(wrapped, timeout).await {
            Ok(Some(out)) if out.status.success() => Ok(()),
            Ok(Some(out)) => Err(format!("exit {}：{}", out.status, String::from_utf8_lossy(&out.stderr).trim())),
            Ok(None) => Err("超過 300 秒逾時".to_string()),
            Err(e) => Err(format!("{e:#}")),
        }
    } else {
        fence.conn().ssh_exec_path_timeout("grok update", timeout).await.map(|_| ()).map_err(|e| format!("{e:#}"))
    };
    exec_res
}

async fn detect_version(app: &Arc<App>, host: &str, kind: &str) -> Option<String> {
    let ht = crate::tools::detect(app, host).await.ok()?;
    ht.tools.get(kind).and_then(|t| t.version.clone())
}

async fn auto_install_one(app: &Arc<App>, host: &str, kind: &str, target: &str) {
    match kind {
        "claude" | "codex" | "muse" => {
            let res = crate::cli_update::start(
                app,
                &axum::http::HeaderMap::new(),
                host,
                Some(kind),
                Some(target),
                Arc::new(crate::cli_update::Real),
            )
            .await;
            match res {
                Ok(_) => {
                    tracing::info!(host, kind, target, "auto_update: cli_update started");
                }
                Err(crate::lifecycle::LcError::Conflict(_)) => {
                    tracing::info!(host, kind, target, "auto_update: cli_update conflict, skipping");
                }
                Err(e) => {
                    send_auto_update_failure(app, host, kind, &format!("{e:?}")).await;
                }
            }
        }
        "agy" => {
            match crate::agy_install::install(app, host).await {
                Ok(done) => {
                    tracing::info!(host, to = %done.to, "auto_update: agy installed successfully");
                    crate::upstream_update::note_installed(app.as_ref(), "agy", host, &done.to).await;
                }
                Err(crate::agy_install::InstallError::Busy(_)) => {
                    tracing::info!(host, "auto_update: agy install busy, skipping");
                }
                Err(e) => {
                    send_auto_update_failure(app, host, "agy", &format!("{e:?}")).await;
                }
            }
        }
        "grok" => match grok_update(app, host).await {
            Ok(()) => {
                tracing::info!(host, "auto_update: grok update succeeded");
                if let Some(v) = detect_version(app, host, "grok").await {
                    crate::upstream_update::note_installed(app.as_ref(), "grok", host, &v).await;
                }
            }
            Err(err) => send_auto_update_failure(app, host, "grok", &err).await,
        },
        _ => {}
    }
}

pub async fn tick_and_auto_install(app: &Arc<App>) -> Vec<Value> {
    let src = Live(app.clone());
    let path = last_path(app.as_ref());
    let auto_cfg = app.cfg.updates_fresh().await;
    let evs = tick(app.as_ref(), &app.upstream_watch, &src, &path, &auto_cfg.auto).await;
    for ev in &evs {
        crate::changelog_translate::kick_detected(app, ev);
    }
    run_auto_installs(app, &auto_cfg).await;
    evs
}

async fn run_auto_installs(app: &Arc<App>, auto_cfg: &am_config::UpdatesCfg) {
    let snapshot = app.upstream_watch.snapshot().await;
    let attempts_file = attempts_path(&app.data_dir);

    for status in snapshot {
        let kind = &status.kind;
        if !auto_cfg.is_auto(kind) {
            continue;
        }
        if !status.has_update {
            continue;
        }
        let Some(target) = status.target_version.as_deref().or(status.latest_version.as_deref()) else {
            continue;
        };

        for host_disk in &status.hosts {
            if !host_disk.behind || !host_disk.in_use {
                continue;
            }
            let host = &host_disk.host;

            if crate::identity_prefs::kind_disabled(&app.db, host, kind).await {
                continue;
            }

            if has_attempted(&attempts_file, host, kind, target) {
                continue;
            }

            record_attempt(&attempts_file, host, kind, target);

            auto_install_one(app, host, kind, target).await;
        }
    }
}

/// Shared authoritative release discovery for the watcher and scheduled triage CLI.
/// Changelog publication can lag behind these sources.
pub async fn fetch_latest(kind: &str) -> Result<String> {
    if kind == "agy" {
        return crate::agy_install::latest_version(&crate::agy_install::Real).await
            .map_err(|e| anyhow!("讀不到官方 manifest：{e}"));
    }
    let url = match kind {
        "claude" => NPM_CLAUDE_LATEST,
        "codex" => changelog::feed_url("codex").expect("codex Releases source").0,
        "herdr" => HERDR_RELEASES_API,
        "grok" => GROK_STABLE_URL,
        "muse" => crate::muse_identity::CHANNEL_URL,
        _ => return Err(anyhow!("{kind} 沒有上游版本來源")),
    };
    let client = reqwest::Client::builder().user_agent("agents-manager")
        .connect_timeout(Duration::from_secs(10)).timeout(Duration::from_secs(20))
        .build().map_err(|e| anyhow!("http client: {e}"))?;
    let response = changelog::send_get_with_retry(&client, url, &format!("{kind} 上游版本"), &changelog::HTTP_RETRY_DELAYS).await?;
    if !response.status().is_success() { return Err(anyhow!("{kind} 上游版本回 HTTP {}", response.status())); }
    let raw = response.text().await.map_err(|e| anyhow!("讀 {kind} 上游版本回應失敗：{e}"))?;
    match kind {
        "claude" => npm_latest(&raw),
        "grok" => grok_latest(&raw),
        "muse" => crate::muse_identity::latest(&raw),
        _ => herdr_latest(&raw),
    }
}

pub struct Live(pub Arc<App>);

impl Sources for Live {
    fn upstream<'a>(&'a self, kind: &'a str) -> BoxFuture<'a, Result<String>> {
        Box::pin(async move {
            if kind == "codex" {
                return codex_latest(&changelog::fetch_changelog(&self.0, "codex").await?);
            }
            fetch_latest(kind).await
        })
    }

    fn hosts<'a>(&'a self, kind: &'a str) -> BoxFuture<'a, Vec<String>> {
        Box::pin(async move {
            let conns = self.0.hosts.list().await;
            let mut disabled_hosts = std::collections::HashSet::new();
            if kind != "herdr" {
                for c in &conns {
                    if crate::identity_prefs::kind_disabled(&self.0.db, &c.name, kind).await {
                        disabled_hosts.insert(c.name.clone());
                    }
                }
            }
            let tools = self.0.tools.lock().await;
            let mut out = Vec::new();
            for c in conns {
                if disabled_hosts.contains(&c.name) {
                    continue;
                }
                let installed = match tools.get(&c.name) {
                    Some(t) if kind == "herdr" => t.herdr_cli.is_some(),
                    Some(t) => t.tools.get(kind).is_some_and(|t| t.installed),
                    None => false,
                };
                if installed {
                    out.push(c.name.clone());
                }
            }
            out
        })
    }

    fn in_use<'a>(&'a self, host: &'a str, kind: &'a str) -> BoxFuture<'a, bool> {
        Box::pin(async move { kind_in_use(&self.0, host, kind).await })
    }

    fn installed<'a>(&'a self, host: &'a str, kind: &'a str) -> BoxFuture<'a, Result<String>> {
        if kind == "herdr" {
            return Box::pin(async move {
                let cli = self.0.tools.lock().await.get(host).and_then(|t| t.herdr_cli.clone()).ok_or_else(|| anyhow!("讀不到 `herdr --version`"))?;
                let server = match self.0.hosts.get(host).await {
                    Some(conn) => {
                        let connected = if conn.is_local() { self.0.connected.load(std::sync::atomic::Ordering::SeqCst) } else { conn.is_connected() };
                        connected.then(|| conn.client.last_pong()).flatten().map(|p| p.version)
                    }
                    None => None,
                };
                Ok(older_herdr_version(cli, server.as_deref()))
            });
        }
        Box::pin(changelog::installed_version(&self.0, host, kind))
    }
}

/// server 與 CLI 版本不同時取較舊的那份；讀不到 server 或看不懂版本就用 CLI 的。
fn older_herdr_version(cli: String, server: Option<&str>) -> String {
    let cli_v = changelog::cli_version_string(&cli).and_then(|v| changelog::parse_version(&v));
    let server_v = server.and_then(changelog::cli_version_string).and_then(|v| changelog::parse_version(&v));
    match (cli_v, server_v) {
        (Some(c), Some(sv)) if sv < c => server.map(str::to_string).unwrap_or(cli),
        _ => cli,
    }
}

#[cfg(test)]
mod herdr_installed_tests {
    use super::older_herdr_version;

    /// #1752：server 0.9.4／CLI 0.9.3 與反過來，都以較舊的那份為「磁碟版本」，畫面才會繼續提示更新。
    #[test]
    fn the_older_of_server_and_cli_is_the_installed_version() {
        assert_eq!(older_herdr_version("herdr 0.9.3".into(), Some("0.9.4")), "herdr 0.9.3");
        assert_eq!(older_herdr_version("herdr 0.9.4".into(), Some("0.9.3")), "0.9.3");
        assert_eq!(older_herdr_version("herdr 0.9.4".into(), Some("herdr 0.9.4")), "herdr 0.9.4");
        assert_eq!(older_herdr_version("herdr 0.9.4".into(), None), "herdr 0.9.4");
        assert_eq!(older_herdr_version("herdr 0.9.4".into(), Some("garbage")), "herdr 0.9.4");
    }
}

static TICK_MUTEX: OnceLock<AsyncMutex<()>> = OnceLock::new();

pub(crate) fn tick_mutex() -> &'static AsyncMutex<()> {
    TICK_MUTEX.get_or_init(|| AsyncMutex::new(()))
}

/// 重算快照用的來源：沿用 Watch 既有的快取上游版本，避免重新抓取網路。
pub struct CachedLive(pub Live);

impl Sources for CachedLive {
    fn upstream<'a>(&'a self, kind: &'a str) -> BoxFuture<'a, Result<String>> {
        Box::pin(async move {
            if let Some((_, v, _)) = self.0.0.upstream_watch.upstream.lock().await.get(kind) {
                return Ok(v.clone());
            }
            if let Some(status) = self.0.0.upstream_watch.snapshot().await.into_iter().find(|s| s.kind == kind) {
                if let Some(latest) = status.latest_version {
                    return Ok(latest);
                }
            }
            Err(anyhow!("{kind} 尚未快取上游版本"))
        })
    }

    fn hosts<'a>(&'a self, kind: &'a str) -> BoxFuture<'a, Vec<String>> {
        self.0.hosts(kind)
    }

    fn installed<'a>(&'a self, host: &'a str, kind: &'a str) -> BoxFuture<'a, Result<String>> {
        self.0.installed(host, kind)
    }

    fn in_use<'a>(&'a self, host: &'a str, kind: &'a str) -> BoxFuture<'a, bool> {
        self.0.in_use(host, kind)
    }
}

/// 這台這個 kind 在不在用（#2316）。純判斷：沒在用＝預設帳號確定未登入、沒有命名身份是登入或狀態不明的、那台沒有這個 kind 正在跑的 run。
/// `ht` 是 None（還沒讀到工具清單）算在用；herdr 不適用，呼叫端直接當在用。
pub(crate) fn in_use_from(ht: Option<&crate::tools::HostTools>, kind: &str, running: i64) -> bool {
    let Some(ht) = ht else { return true };
    let default_out = ht.tools.get(kind).and_then(|t| t.logged_in) == Some(false);
    let identity_live = ht.identities.values().any(|i| i.kind == kind && i.logged_in != Some(false));
    !(default_out && !identity_live && running == 0)
}

pub async fn kind_in_use(app: &Arc<App>, host: &str, kind: &str) -> bool {
    if kind == "herdr" {
        return true;
    }
    let running = match sqlx::query_scalar::<_, i64>(
        "SELECT COUNT(*) FROM runs r JOIN bots b ON b.id = r.bot_id JOIN projects p ON p.id = b.project_id \
         WHERE b.kind = ? AND p.host = ? AND r.state IN ('starting','running','stopping')",
    )
    .bind(kind)
    .bind(host)
    .fetch_one(&app.db)
    .await
    {
        Ok(n) => n,
        Err(e) => {
            tracing::warn!(host, kind, error = %e, "upstream_update: 查不到 run，當作在用");
            return true;
        }
    };
    let tools = app.tools.lock().await;
    in_use_from(tools.get(host), kind, running)
}

pub fn spawn(app: Arc<App>) {
    crate::background_loop::spawn_periodic(&app, "upstream update watcher", SWEEP, Duration::from_secs(60), |app| async move {
        tick_and_auto_install(&app).await;
    });
}

/// 停用／啟用 kind 後手動重算一次 upstream update 快照並廣播。
pub async fn refresh_now(app: &Arc<App>) {
    let _guard = tick_mutex().lock().await;
    let auto_cfg = app.cfg.updates_fresh().await;
    let src = CachedLive(Live(app.clone()));
    let path = last_path(app.as_ref());
    for ev in tick(app.as_ref(), &app.upstream_watch, &src, &path, &auto_cfg.auto).await {
        crate::changelog_translate::kick_detected(app, &ev);
    }
}

/// 登入前更新的結果（#2316）。`reason` 是給畫面看的一句話；不論結果如何，登入都照常開。
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PreloginResult {
    pub state: &'static str,
    pub from: Option<String>,
    pub to: Option<String>,
    pub reason: String,
}

const PRELOGIN_KINDS: [&str; 5] = ["claude", "codex", "grok", "agy", "muse"];
const PRELOGIN_TIMEOUT: Duration = Duration::from_secs(300);
const CLI_POLL: Duration = Duration::from_secs(2);

type PreloginSlot = tokio::sync::watch::Receiver<Option<PreloginResult>>;
type InstallFuture = BoxFuture<'static, Result<Option<String>, LoginInstallError>>;

static PRELOGIN_JOBS: OnceLock<std::sync::Mutex<std::collections::HashMap<String, PreloginSlot>>> = OnceLock::new();

fn prelogin_jobs() -> &'static std::sync::Mutex<std::collections::HashMap<String, PreloginSlot>> {
    PRELOGIN_JOBS.get_or_init(|| std::sync::Mutex::new(std::collections::HashMap::new()))
}

pub(crate) enum LoginInstallError {
    Busy(String),
    Failed(String),
}

fn result(state: &'static str, from: Option<String>, to: Option<String>, reason: impl Into<String>) -> PreloginResult {
    PreloginResult { state, from, to, reason: reason.into() }
}

#[derive(Debug, PartialEq, Eq)]
pub(crate) enum PreloginPlan {
    Done(PreloginResult),
    Install { from: Option<String>, target: String },
}

/// 登入前要不要更新：純判斷，輸入（是否在用、快照）都由呼叫端先取好。
pub(crate) fn plan_prelogin(supported: bool, in_use: bool, status: Option<&crate::upstream_update::UpstreamStatus>, host: &str, kind: &str) -> PreloginPlan {
    if !supported {
        return PreloginPlan::Done(result("skipped", None, None, format!("{kind} 沒有需要登入前更新的來源")));
    }
    if in_use {
        return PreloginPlan::Done(result("in_use", None, None, format!("這台的 {kind} 正在用，先登入、不更新")));
    }
    let Some(status) = status else {
        return PreloginPlan::Done(result("current", None, None, "還沒有上游快照，直接登入"));
    };
    let Some(disk) = status.hosts.iter().find(|h| h.host == host) else {
        return PreloginPlan::Done(result("current", None, None, "這台沒有安裝這個 CLI，直接登入"));
    };
    let from = disk.installed_version.clone();
    let Some(target) = status.target_version.clone().or_else(|| status.latest_version.clone()) else {
        return PreloginPlan::Done(result("current", from, None, "查不到上游最新版，直接登入"));
    };
    if !disk.behind {
        return PreloginPlan::Done(result("current", from, Some(target), "已是最新，直接登入"));
    }
    PreloginPlan::Install { from, target }
}

/// 使用者按登入時，先把那台那個 kind 更新到上游最新版（只在沒在用、而且落後的時候）。同一台同一個 kind 同時只跑一份；
/// 重複按會等同一份的結果，不會開兩次。安裝走既有的安裝路徑，逾時或失敗都只說明原因，登入照開。
pub async fn prelogin(app: &Arc<App>, host: &str, kind: &str) -> PreloginResult {
    let supported = PRELOGIN_KINDS.contains(&kind);
    let in_use = !supported || kind_in_use(app, host, kind).await;
    let snapshot = app.upstream_watch.snapshot().await;
    let status = snapshot.iter().find(|s| s.kind == kind);
    match plan_prelogin(supported, in_use, status, host, kind) {
        PreloginPlan::Done(r) => r,
        PreloginPlan::Install { from, target } => {
            let app = app.clone();
            prelogin_with(host, kind, &target, from, PRELOGIN_TIMEOUT, move |h, k, t| {
                let app = app.clone();
                Box::pin(async move { install_for_login(&app, &h, &k, &t).await })
            })
            .await
        }
    }
}

/// 同一台同一個 kind 只跑一份安裝；後來的呼叫等同一份的結果。逾時與失敗都回報，不丟錯。
pub(crate) async fn prelogin_with<I>(host: &str, kind: &str, target: &str, from: Option<String>, timeout: Duration, install: I) -> PreloginResult
where
    I: Fn(String, String, String) -> InstallFuture + Send + Sync + 'static,
{
    let key = format!("{host}:{kind}");
    let rx = {
        let mut jobs = prelogin_jobs().lock().unwrap_or_else(|e| e.into_inner());
        match jobs.get(&key) {
            Some(rx) => rx.clone(),
            None => {
                let (tx, rx) = tokio::sync::watch::channel(None);
                jobs.insert(key.clone(), rx.clone());
                let (host_s, kind_s, target_s, from_s) = (host.to_string(), kind.to_string(), target.to_string(), from.clone());
                tokio::spawn(async move {
                    let done = run_prelogin_job(install, host_s, kind_s, target_s, from_s, timeout).await;
                    tx.send_replace(Some(done));
                    prelogin_jobs().lock().unwrap_or_else(|e| e.into_inner()).remove(&key);
                });
                rx
            }
        }
    };
    let mut rx = rx;
    let got = match rx.wait_for(|v| v.is_some()).await {
        Ok(v) => (*v).clone(),
        Err(_) => None,
    };
    got.unwrap_or_else(|| result("failed", from, Some(target.to_string()), "更新工作中斷"))
}

async fn run_prelogin_job<I>(install: I, host: String, kind: String, target: String, from: Option<String>, timeout: Duration) -> PreloginResult
where
    I: Fn(String, String, String) -> InstallFuture,
{
    let outcome = tokio::time::timeout(timeout, install(host, kind, target.clone())).await;
    match outcome {
        Err(_) => result("timeout", from, Some(target), "超過時限仍未完成，安裝可能還在背景跑"),
        Ok(Err(LoginInstallError::Busy(m))) => result("busy", from, Some(target), m),
        Ok(Err(LoginInstallError::Failed(m))) => result("failed", from, Some(target), format!("更新失敗：{m}")),
        Ok(Ok(version)) => {
            let to = version.unwrap_or(target);
            result("updated", from, Some(to.clone()), format!("已更新到 {to}，開始登入"))
        }
    }
}

async fn install_for_login(app: &Arc<App>, host: &str, kind: &str, target: &str) -> Result<Option<String>, LoginInstallError> {
    let version = install_once(app, host, kind, target).await?;
    if let Some(v) = &version {
        crate::upstream_update::note_installed(app.as_ref(), kind, host, v).await;
    }
    Ok(version)
}

async fn install_once(app: &Arc<App>, host: &str, kind: &str, target: &str) -> Result<Option<String>, LoginInstallError> {
    match kind {
        "claude" | "codex" | "muse" => {
            let v = crate::cli_update::start(app, &axum::http::HeaderMap::new(), host, Some(kind), Some(target), Arc::new(crate::cli_update::Real))
                .await
                .map_err(|e| match e {
                    crate::lifecycle::LcError::Conflict(_) => LoginInstallError::Busy("這台的安裝正在進行中".into()),
                    e => LoginInstallError::Failed(format!("{e:?}")),
                })?;
            let id = v["update_id"].as_str().unwrap_or_default().to_string();
            loop {
                let row: Option<(String, String)> = sqlx::query_as("SELECT status, result FROM cli_updates WHERE id = ?")
                    .bind(&id)
                    .fetch_optional(&app.db)
                    .await
                    .map_err(|e| LoginInstallError::Failed(format!("讀安裝紀錄失敗：{e}")))?;
                match row {
                    Some((status, _)) if status == "running" => tokio::time::sleep(CLI_POLL).await,
                    Some((status, _)) if status == "done" => return Ok(detect_version(app, host, kind).await),
                    Some((_, res)) => return Err(LoginInstallError::Failed(res)),
                    None => return Err(LoginInstallError::Failed("安裝紀錄不見了".into())),
                }
            }
        }
        "agy" => match crate::agy_install::install(app, host).await {
            Ok(done) => Ok(Some(done.to)),
            Err(crate::agy_install::InstallError::Busy(m)) => Err(LoginInstallError::Busy(m)),
            Err(e) => Err(LoginInstallError::Failed(format!("{e:?}"))),
        },
        "grok" => {
            grok_update(app, host).await.map_err(LoginInstallError::Failed)?;
            Ok(detect_version(app, host, kind).await)
        }
        _ => Err(LoginInstallError::Failed(format!("{kind} 沒有安裝來源"))),
    }
}

pub fn routes() -> Router<Arc<App>> {
    Router::new().route("/upstream-updates", get(get_status))
}

/// `GET /api/upstream-updates`：最近一輪的快照，不觸發抓取。第一輪還沒跑完是空陣列。
async fn get_status(State(app): State<Arc<App>>) -> Json<Value> {
    let items: Vec<Value> = app.upstream_watch.snapshot().await.iter().map(item_json).collect();
    Json(json!({ "items": items }))
}

#[cfg(test)]
mod disabled_kind_tests {
    use super::*;

    /// 停用的 CLI（kind_prefs disabled）在 upstream_update 的 hosts 篩選排除，但 herdr 不受影響；啟用後重新列出。
    #[tokio::test]
    async fn disabled_kind_is_excluded_from_upstream_hosts() {
        let env = crate::testing::env().await;
        let mut tools = std::collections::BTreeMap::new();
        tools.insert("grok".to_string(), crate::tools::ToolInfo {
            installed: true,
            path: Some("/usr/bin/grok".into()),
            version: Some("1.0.77".into()),
            logged_in: Some(true),
        });
        let ht = crate::tools::HostTools {
            tools,
            identities: Default::default(),
            shell_identities: vec![],
            unsyncable_aliases: Vec::new(),
            utc_offset_secs: None,
            herdr_cli: Some("herdr 0.9.3".into()),
            checked_at: crate::db::now(),
        };
        env.app.tools.lock().await.insert("local".into(), ht);

        let live = Live(env.app.clone());

        let grok_hosts = live.hosts("grok").await;
        assert!(grok_hosts.contains(&"local".to_string()), "預設應含 local: {grok_hosts:?}");
        let herdr_hosts = live.hosts("herdr").await;
        assert!(herdr_hosts.contains(&"local".to_string()), "herdr 應含 local: {herdr_hosts:?}");

        crate::identity_prefs::put_kind_disabled(
            State(env.app.clone()),
            axum::extract::Path("grok".into()),
            Json(crate::identity_prefs::KindDisableIn {
                host: Some("local".into()),
                disabled: true,
            }),
        )
        .await
        .unwrap();

        let grok_hosts = live.hosts("grok").await;
        assert!(!grok_hosts.contains(&"local".to_string()), "停用後不應含 local: {grok_hosts:?}");
        let herdr_hosts = live.hosts("herdr").await;
        assert!(herdr_hosts.contains(&"local".to_string()), "herdr 不受影響: {herdr_hosts:?}");

        crate::identity_prefs::put_kind_disabled(
            State(env.app.clone()),
            axum::extract::Path("grok".into()),
            Json(crate::identity_prefs::KindDisableIn {
                host: Some("local".into()),
                disabled: false,
            }),
        )
        .await
        .unwrap();

        let grok_hosts = live.hosts("grok").await;
        assert!(grok_hosts.contains(&"local".to_string()), "啟用後重新含 local: {grok_hosts:?}");
    }

    /// CachedLive 沿用 Watch 快取的上游版本，避免重新抓取網路。
    #[tokio::test]
    async fn cached_live_sources_uses_watch_upstream_without_network() {
        let env = crate::testing::env().await;
        env.app.upstream_watch.upstream.lock().await.insert(
            "grok".into(),
            (std::time::Instant::now(), "1.0.88".into(), crate::db::now()),
        );
        let src = CachedLive(Live(env.app.clone()));
        let ver = src.upstream("grok").await.unwrap();
        assert_eq!(ver, "1.0.88");

        let status = crate::upstream_update::build_status("codex", &Ok("0.99.0".into()), &[], None);
        crate::upstream_update::set_snapshot_for_test(&env.app.upstream_watch, status).await;
        let ver2 = src.upstream("codex").await.unwrap();
        assert_eq!(ver2, "0.99.0");

        assert!(src.upstream("claude").await.is_err());
    }
}

#[cfg(test)]
mod auto_update_tests {
    use super::*;

    #[test]
    fn attempts_tracking_only_tries_once_until_new_target_or_cleared() {
        let dir = crate::testing::scratch_dir("auto-update-test");
        let path = attempts_path(&dir);

        assert!(!has_attempted(&path, "local", "codex", "0.158.0"));
        record_attempt(&path, "local", "codex", "0.158.0");
        assert!(has_attempted(&path, "local", "codex", "0.158.0"));

        assert!(!has_attempted(&path, "local", "codex", "0.159.0"));

        assert!(!has_attempted(&path, "remote1", "codex", "0.158.0"));
        assert!(!has_attempted(&path, "local", "claude", "0.158.0"));

        clear_attempt(&path, "local", "codex");
        assert!(!has_attempted(&path, "local", "codex", "0.158.0"));
    }
}

#[cfg(test)]
mod prelogin_tests {
    use super::*;
    use crate::tools::{HostTools, IdentityInfo, ToolInfo, SOURCE_CONFIG};
    use crate::upstream_update::build_status;
    use std::sync::atomic::{AtomicUsize, Ordering};

    fn ht(default: &[(&str, Option<bool>)], idents: &[(&str, &str, Option<bool>)]) -> HostTools {
        HostTools {
            tools: default
                .iter()
                .map(|(k, l)| (k.to_string(), ToolInfo { installed: true, logged_in: *l, ..Default::default() }))
                .collect(),
            identities: idents
                .iter()
                .map(|(n, k, l)| {
                    let mut i = IdentityInfo::unknown(n, k, SOURCE_CONFIG, None);
                    i.logged_in = *l;
                    (n.to_string(), i)
                })
                .collect(),
            shell_identities: vec![],
            unsyncable_aliases: Vec::new(),
            utc_offset_secs: None,
            herdr_cli: None,
            checked_at: String::new(),
        }
    }

    fn status(kind: &str, upstream: &str, host: &str, line: &str) -> crate::upstream_update::UpstreamStatus {
        build_status(kind, &Ok(upstream.to_string()), &[(host.to_string(), Ok(line.to_string()))], None)
    }

    fn state_of(p: &PreloginPlan) -> Option<&'static str> {
        match p {
            PreloginPlan::Done(r) => Some(r.state),
            PreloginPlan::Install { .. } => None,
        }
    }

    #[test]
    fn a_kind_is_idle_only_when_default_is_logged_out_no_identity_is_live_and_nothing_runs() {
        assert!(in_use_from(None, "grok", 0), "還沒讀到工具清單＝在用");
        assert!(in_use_from(Some(&ht(&[("grok", None)], &[])), "grok", 0), "問不到＝在用");
        assert!(in_use_from(Some(&ht(&[("grok", Some(true))], &[])), "grok", 0), "已登入＝在用");
        assert!(!in_use_from(Some(&ht(&[("grok", Some(false))], &[])), "grok", 0), "未登入、無身份、無 run＝沒在用");
        assert!(in_use_from(Some(&ht(&[("grok", Some(false))], &[])), "grok", 1), "有 run＝在用");
        assert!(in_use_from(Some(&ht(&[("grok", Some(false))], &[("g2", "grok", None)])), "grok", 0), "命名身份狀態不明＝在用");
        assert!(!in_use_from(Some(&ht(&[("grok", Some(false))], &[("g2", "grok", Some(false))])), "grok", 0), "命名身份也未登入＝沒在用");
        assert!(in_use_from(Some(&ht(&[("claude", Some(false))], &[("c2", "claude", Some(true))])), "claude", 0), "預設未登入、別的身份還登入＝在用");
        assert!(!in_use_from(Some(&ht(&[("grok", Some(false))], &[("c2", "claude", Some(true))])), "grok", 0), "別 kind 的身份不算");
    }

    #[test]
    fn login_updates_only_an_idle_behind_host_and_never_blocks_otherwise() {
        let behind = status("grok", "1.0.104", "h-a", "grok 1.0.92");
        assert_eq!(state_of(&plan_prelogin(true, true, Some(&behind), "h-a", "grok")), Some("in_use"));
        match plan_prelogin(true, false, Some(&behind), "h-a", "grok") {
            PreloginPlan::Install { from, target } => {
                assert_eq!(from.as_deref(), Some("1.0.92"));
                assert_eq!(target, "1.0.104");
            }
            other => panic!("落後又沒在用應該要更新，實際：{other:?}"),
        }
        let current = status("grok", "1.0.92", "h-a", "grok 1.0.92");
        assert_eq!(state_of(&plan_prelogin(true, false, Some(&current), "h-a", "grok")), Some("current"));
        assert_eq!(state_of(&plan_prelogin(true, false, None, "h-a", "grok")), Some("current"), "沒快照直接登入");
        assert_eq!(state_of(&plan_prelogin(true, false, Some(&behind), "h-b", "grok")), Some("current"), "這台沒裝");
        assert_eq!(state_of(&plan_prelogin(false, false, Some(&behind), "h-a", "herdr")), Some("skipped"));
    }

    fn ok_install() -> impl Fn(String, String, String) -> InstallFuture + Send + Sync + 'static {
        |_h, _k, _t| Box::pin(async { Ok(Some("1.0.104".to_string())) })
    }

    #[tokio::test]
    async fn a_successful_install_reports_the_new_version_and_the_login_goes_on() {
        let r = prelogin_with("t-ok", "grok", "1.0.104", Some("1.0.92".into()), Duration::from_secs(5), ok_install()).await;
        assert_eq!(r.state, "updated");
        assert_eq!(r.from.as_deref(), Some("1.0.92"));
        assert_eq!(r.to.as_deref(), Some("1.0.104"));
    }

    #[tokio::test]
    async fn a_failed_install_still_lets_the_login_open() {
        let r = prelogin_with("t-fail", "grok", "1.0.104", None, Duration::from_secs(5), |_h, _k, _t| {
            Box::pin(async { Err(LoginInstallError::Failed("exit 1".into())) })
        })
        .await;
        assert_eq!(r.state, "failed");
        assert!(!r.reason.is_empty(), "{}", r.reason);
    }

    #[tokio::test]
    async fn a_busy_install_still_lets_the_login_open() {
        let r = prelogin_with("t-busy", "agy", "1.4.6", None, Duration::from_secs(5), |_h, _k, _t| {
            Box::pin(async { Err(LoginInstallError::Busy("agy 安裝正在進行中".into())) })
        })
        .await;
        assert_eq!(r.state, "busy");
    }

    #[tokio::test]
    async fn an_install_past_the_limit_times_out_and_the_login_still_opens() {
        let r = prelogin_with("t-slow", "grok", "1.0.104", None, Duration::from_millis(50), |_h, _k, _t| {
            Box::pin(async {
                tokio::time::sleep(Duration::from_secs(30)).await;
                Ok(Some("1.0.104".to_string()))
            })
        })
        .await;
        assert_eq!(r.state, "timeout");
        assert!(!r.reason.is_empty(), "{}", r.reason);
    }

    #[tokio::test]
    async fn a_second_press_while_the_first_install_runs_waits_for_it_and_installs_once() {
        let calls = std::sync::Arc::new(AtomicUsize::new(0));
        let make = |calls: std::sync::Arc<AtomicUsize>| {
            move |_h: String, _k: String, _t: String| {
                let calls = calls.clone();
                Box::pin(async move {
                    calls.fetch_add(1, Ordering::SeqCst);
                    tokio::time::sleep(Duration::from_millis(100)).await;
                    Ok(Some("1.0.104".to_string()))
                }) as InstallFuture
            }
        };
        let (a, b) = tokio::join!(
            prelogin_with("t-dup", "grok", "1.0.104", None, Duration::from_secs(5), make(calls.clone())),
            prelogin_with("t-dup", "grok", "1.0.104", None, Duration::from_secs(5), make(calls.clone())),
        );
        assert_eq!(a.state, "updated");
        assert_eq!(b.state, "updated");
        assert_eq!(calls.load(Ordering::SeqCst), 1, "重複按只裝一次");
        let again = prelogin_with("t-dup", "grok", "1.0.104", None, Duration::from_secs(5), make(calls.clone())).await;
        assert_eq!(again.state, "updated");
        assert_eq!(calls.load(Ordering::SeqCst), 2, "上一份結束後，下一次按要能再跑");
    }

    #[tokio::test]
    async fn kind_in_use_counts_running_runs_of_that_kind_on_that_host() {
        let e = crate::testing::env().await;
        e.app.tools.lock().await.insert("local".into(), ht(&[("grok", Some(false))], &[]));
        assert!(!kind_in_use(&e.app, "local", "grok").await, "未登入、無 run＝沒在用");
        sqlx::query(
            "INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, managed_by, created_at)
             VALUES ('b-grok-run', ?, 'grok-run', 'grok', '[]', 0, 1, 'tok', 'child', ?)",
        )
        .bind(&e.project_id)
        .bind(crate::db::now())
        .execute(&e.app.db)
        .await
        .unwrap();
        sqlx::query("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r-grok-run', 'b-grok-run', 'running', 'unknown', ?)")
            .bind(crate::db::now())
            .execute(&e.app.db)
            .await
            .unwrap();
        assert!(kind_in_use(&e.app, "local", "grok").await, "有 run＝在用");
        assert!(kind_in_use(&e.app, "local", "codex").await, "沒有工具資料的 kind＝在用");
    }
}
