//! AGY 7d 額度重置後自動開窗＋通知（#2332）。
//!
//! 每個啟用中的 agy 身份，7d 週池的 `resets_at` 到點＋15 秒就主動 `/usage` 確認真的重置（新的 `resets_at` 比舊的晚）；
//! 有因撞限排著的工作就只叫醒那些 bot 的 queue flush，沒有才在拋棄式目錄跑一次最輕的 flash 請求開窗，再刷一次 `/usage` 取下次重置時間。
//! 去重靠 `agy_kickstarts`（`(quota_key, resets_at)` 一列）：搶到列才做，`done`／`failed` 永不再做、不再推。

use crate::config::IdentityCfg;
use crate::hosts::HostFence;
use crate::quota::{Quota, Window};
use crate::quota_agy::*;
use crate::quota_claude::MarkedRun;
use crate::runners::quota_agy::{identity_env, identity_probe};
use crate::state::App;
use chrono::{DateTime, Duration as CDuration, FixedOffset, SecondsFormat, Utc};
use serde_json::{json, Value};
use sqlx::SqlitePool;
use std::collections::{BTreeMap, HashMap};
use std::sync::{Arc, Mutex, OnceLock};
use std::time::Duration;

const TICK: Duration = Duration::from_secs(60);
const KICK_TIMEOUT: Duration = Duration::from_secs(90);
const GRACE: CDuration = CDuration::seconds(15);
const RETRY_GAP: CDuration = CDuration::minutes(10);
const MAX_ATTEMPTS: i64 = 3;
const KEEP: CDuration = CDuration::days(30);

pub async fn migrate(pool: &SqlitePool) -> anyhow::Result<()> {
    sqlx::query(
        "CREATE TABLE IF NOT EXISTS agy_kickstarts (
        quota_key TEXT NOT NULL,
        resets_at TEXT NOT NULL,
        state TEXT NOT NULL CHECK (state IN ('pending','done','failed')),
        attempts INTEGER NOT NULL DEFAULT 0,
        last_error TEXT,
        updated_at TEXT NOT NULL,
        PRIMARY KEY (quota_key, resets_at)
    )",
    )
    .execute(pool)
    .await?;
    Ok(())
}

#[derive(Debug, Clone, PartialEq)]
pub(crate) struct Mark {
    pub raw: String,
    pub at: DateTime<Utc>,
}

impl Mark {
    pub(crate) fn parse(raw: &str) -> Option<Self> {
        let at = DateTime::parse_from_rfc3339(raw).ok()?.with_timezone(&Utc);
        Some(Self { raw: raw.to_string(), at })
    }
}

fn mark_of(seven: Option<&Window>) -> Option<Mark> {
    seven.and_then(|w| w.resets_at.as_deref()).and_then(Mark::parse)
}

fn first_mark(rows: &[(&'static str, Quota)]) -> Option<Mark> {
    rows.first().and_then(|(_, q)| mark_of(q.seven_day.as_ref()))
}

#[derive(Debug, Clone, PartialEq)]
pub(crate) struct KickRow {
    pub state: String,
    pub attempts: i64,
    pub updated_at: DateTime<Utc>,
}

#[derive(Debug, Clone, PartialEq)]
pub(crate) enum Step {
    Idle,
    Arm(Mark),
    Attempt { old: Mark, attempt: i64 },
}

/// 這一拍該不該做：`armed`＝上一次看到、還在等的重置點（讀數被 poller 先刷成新窗也不丟），`reading`＝現在的讀數。
pub(crate) fn step(enabled: bool, reading: Option<&Mark>, armed: Option<&Mark>, now: DateTime<Utc>, row: Option<&KickRow>) -> Step {
    if !enabled {
        return Step::Idle;
    }
    let base = match (armed, reading) {
        (Some(a), _) => a,
        (None, None) => return Step::Idle,
        (None, Some(r)) if r.at > now => return Step::Arm(r.clone()),
        (None, Some(r)) => r,
    };
    if now < base.at + GRACE {
        return Step::Idle;
    }
    match row {
        None => Step::Attempt { old: base.clone(), attempt: 1 },
        Some(r) if r.state == "pending" => {
            if r.attempts < MAX_ATTEMPTS && now >= r.updated_at + RETRY_GAP {
                Step::Attempt { old: base.clone(), attempt: r.attempts + 1 }
            } else {
                Step::Idle
            }
        }
        Some(_) => match reading {
            Some(r) if r.at > base.at => Step::Arm(r.clone()),
            _ => Step::Idle,
        },
    }
}

/// 確認真的重置：新的 `resets_at` 必須比舊的晚（重刷後沒變＝沒重置）。
pub(crate) fn confirmed(old: &Mark, new: Option<&Mark>) -> bool {
    new.is_some_and(|n| n.at > old.at)
}

/// 確認重置之後：有排著的工作就叫醒、不發請求；沒有才開窗。
pub(crate) fn after_confirm(holds: usize) -> &'static str {
    if holds > 0 {
        "released"
    } else {
        "kick"
    }
}

/// 最輕的 flash 模型：有 `-low` 的先挑，沒有就第一個 flash；快取沒有就不帶 `--model`。
pub(crate) fn lightest_flash(snapshot: &Value) -> Option<String> {
    let ids: Vec<&str> = snapshot
        .get("models")?
        .as_array()?
        .iter()
        .filter_map(|m| m.get("id")?.as_str())
        .filter(|id| id.contains("flash"))
        .collect();
    ids.iter().find(|id| id.ends_with("-low")).or(ids.first()).map(|id| id.to_string())
}

#[derive(Debug, Clone, PartialEq)]
pub(crate) enum Miss {
    Auth,
    NotReset,
    Failed(String),
}

impl Miss {
    fn describe(&self) -> (bool, String) {
        match self {
            Miss::Auth => (true, "agy 未登入，需要重新登入".to_string()),
            Miss::NotReset => (false, "重刷後的 7d 重置時間沒有變".to_string()),
            Miss::Failed(m) => (false, m.clone()),
        }
    }
}

impl From<ProbeFail> for Miss {
    fn from(fail: ProbeFail) -> Self {
        match fail {
            ProbeFail::AuthRequired => Miss::Auth,
            ProbeFail::Other { message, .. } => Miss::Failed(message),
        }
    }
}

#[derive(Debug, Clone, PartialEq)]
pub(crate) enum Done {
    Kicked { next: Option<Mark> },
    Released { next: Mark },
}

static ARMED: OnceLock<Mutex<HashMap<String, Mark>>> = OnceLock::new();

fn armed() -> &'static Mutex<HashMap<String, Mark>> {
    ARMED.get_or_init(Default::default)
}

fn armed_get(key: &str) -> Option<Mark> {
    armed().lock().unwrap().get(key).cloned()
}

fn armed_set(key: &str, mark: Mark) {
    armed().lock().unwrap().insert(key.to_string(), mark);
}

fn armed_remove(key: &str) {
    armed().lock().unwrap().remove(key);
}

fn ts(t: DateTime<Utc>) -> String {
    t.to_rfc3339_opts(SecondsFormat::Millis, true)
}

fn parse_ts(s: &str) -> Option<DateTime<Utc>> {
    DateTime::parse_from_rfc3339(s).ok().map(|d| d.with_timezone(&Utc))
}

async fn load_row(pool: &SqlitePool, key: &str, resets_at: &str) -> anyhow::Result<Option<KickRow>> {
    let row: Option<(String, i64, String)> = sqlx::query_as("SELECT state, attempts, updated_at FROM agy_kickstarts WHERE quota_key = ? AND resets_at = ?")
        .bind(key)
        .bind(resets_at)
        .fetch_optional(pool)
        .await?;
    Ok(row.and_then(|(state, attempts, updated)| parse_ts(&updated).map(|updated_at| KickRow { state, attempts, updated_at })))
}

/// 搶這一輪：第一次插入；重試則把 `attempts` 從 `prev` 加一（`prev` 對不上代表別人已經搶到）。`done`／`failed` 永遠搶不到。
async fn claim(pool: &SqlitePool, key: &str, resets_at: &str, prev: i64, now: DateTime<Utc>) -> anyhow::Result<bool> {
    let res = sqlx::query(
        "INSERT INTO agy_kickstarts (quota_key, resets_at, state, attempts, last_error, updated_at) VALUES (?, ?, 'pending', 1, NULL, ?)
         ON CONFLICT(quota_key, resets_at) DO UPDATE SET attempts = agy_kickstarts.attempts + 1, updated_at = excluded.updated_at
         WHERE agy_kickstarts.state = 'pending' AND agy_kickstarts.attempts = ?",
    )
    .bind(key)
    .bind(resets_at)
    .bind(ts(now))
    .bind(prev)
    .execute(pool)
    .await?;
    Ok(res.rows_affected() == 1)
}

async fn settle(pool: &SqlitePool, key: &str, resets_at: &str, state: &str, error: Option<&str>, now: DateTime<Utc>) -> anyhow::Result<()> {
    sqlx::query("UPDATE agy_kickstarts SET state = ?, last_error = ?, updated_at = ? WHERE quota_key = ? AND resets_at = ?")
        .bind(state)
        .bind(error)
        .bind(ts(now))
        .bind(key)
        .bind(resets_at)
        .execute(pool)
        .await?;
    Ok(())
}

async fn prune(pool: &SqlitePool, now: DateTime<Utc>) -> anyhow::Result<()> {
    sqlx::query("DELETE FROM agy_kickstarts WHERE updated_at < ?").bind(ts(now - KEEP)).execute(pool).await?;
    Ok(())
}

pub fn spawn_agy_kickstart(app: Arc<App>) {
    crate::background_loop::spawn_periodic(&app, "agy 7d kickstart", TICK, TICK, |app| async move {
        if let Err(e) = prune(&app.db, Utc::now()).await {
            tracing::warn!(error = %e, "agy kickstart: pruning old rows failed");
        }
        for host in crate::quota::pollable_hosts(&app).await {
            tick_host(&app, &host).await;
        }
    });
}

async fn tick_host(app: &Arc<App>, host: &str) {
    let Some(fence) = app.hosts.fence(host).await else { return };
    if crate::identity_prefs::kind_disabled(&app.db, host, "agy").await {
        return;
    }
    let Some(exe) = crate::tools::cached_path(app, host, "agy").await else { return };
    let Ok(home) = crate::hosts::home_for_fence(&fence).await else { return };
    let off = crate::db::disabled_identities(&app.db, host, "agy").await.unwrap_or_default();
    let kick_off = crate::identity_prefs::agy_kickstart_disabled_identities(&app.db, host).await;
    let logins = app.tools.lock().await.get(host).map(|t| t.identities.clone()).unwrap_or_default();
    let identities = crate::tools::identities_for_host(app, host).await;
    for idn in identities.iter().filter(|i| i.kind == "agy") {
        if !app.hosts.is_current(&fence).await {
            return;
        }
        let shares = crate::quota::identity_shares_default("agy", &idn.env);
        let base = crate::quota::quota_base_default_aware("agy", Some(&idn.name), shares);
        let key = crate::quota::quota_key(host, &base);
        if logins.get(&idn.name).and_then(|i| i.logged_in) == Some(false) {
            armed_remove(&key);
            continue;
        }
        let enabled = !off.contains(&idn.name) && !(shares && off.iter().any(|n| n == crate::identity_prefs::DEFAULT_ACCOUNT)) && !kick_off.contains(&idn.name);
        let reading = mark_of(app.quotas.lock().await.get(&key).and_then(|q| q.seven_day.as_ref()));
        let armed_now = armed_get(&key);
        let candidate = armed_now.clone().or_else(|| reading.clone());
        let row = match candidate.as_ref() {
            Some(c) => match load_row(&app.db, &key, &c.raw).await {
                Ok(row) => row,
                Err(e) => {
                    tracing::warn!(host, identity = %idn.name, error = %e, "agy kickstart: reading the row failed; skipping this round");
                    continue;
                }
            },
            None => None,
        };
        match step(enabled, reading.as_ref(), armed_now.as_ref(), Utc::now(), row.as_ref()) {
            Step::Idle => {}
            Step::Arm(mark) => armed_set(&key, mark),
            Step::Attempt { old, attempt } => run_one(app, host, &fence, &exe, &home, idn, &base, &key, old, attempt).await,
        }
    }
}

#[allow(clippy::too_many_arguments)]
async fn run_one(app: &Arc<App>, host: &str, fence: &HostFence, exe: &str, home: &str, idn: &IdentityCfg, base: &str, key: &str, old: Mark, attempt: i64) {
    match claim(&app.db, key, &old.raw, attempt - 1, Utc::now()).await {
        Ok(true) => {}
        Ok(false) => return,
        Err(e) => {
            tracing::warn!(host, identity = %idn.name, error = %e, "agy kickstart: claiming the reset point failed");
            return;
        }
    }
    let result = attempt_once(app, host, fence, exe, home, idn, base, &old).await;
    let now = Utc::now();
    match result {
        Ok(done) => {
            if let Err(e) = settle(&app.db, key, &old.raw, "done", None, now).await {
                tracing::warn!(error = %e, "agy kickstart: marking the reset point done failed");
            }
            armed_remove(key);
            announce_done(app, host, &idn.name, key, &old, done).await;
        }
        Err(miss) => {
            let (auth, message) = miss.describe();
            let failed = auth || attempt >= MAX_ATTEMPTS;
            let state = if failed { "failed" } else { "pending" };
            tracing::warn!(host, identity = %idn.name, attempt, failed, reason = %message, "agy 7d kickstart attempt failed");
            if let Err(e) = settle(&app.db, key, &old.raw, state, Some(&message), now).await {
                tracing::warn!(error = %e, "agy kickstart: recording the failed attempt failed");
            }
            if failed {
                announce_failed(app, host, &idn.name, key, &old, &message).await;
            }
        }
    }
}

#[allow(clippy::too_many_arguments)]
async fn attempt_once(app: &Arc<App>, host: &str, fence: &HostFence, exe: &str, home: &str, idn: &IdentityCfg, base: &str, old: &Mark) -> Result<Done, Miss> {
    let _guard = crate::quota::probe_lock(&format!("{host}#agy")).await;
    let rows = identity_probe(app, host, fence, exe, home, idn).await.map_err(Miss::from)?;
    store_reading(app, host, fence, base, &rows).await?;
    let new = first_mark(&rows).filter(|n| confirmed(old, Some(n))).ok_or(Miss::NotReset)?;
    let holds = held_bots(app, host, base).await;
    if after_confirm(holds.len()) == "released" {
        for bot in &holds {
            crate::lifecycle::schedule_flush_queued(app, bot);
        }
        return Ok(Done::Released { next: new });
    }
    let shares = crate::quota::identity_shares_default("agy", &idn.env);
    let model = pick_model(app, host, &idn.name, shares).await;
    let env = identity_env(idn, home);
    let kicked = if fence.conn().is_local() {
        local_kick(exe, &env, model.as_deref()).await
    } else {
        pane_kick(app, host, fence, exe, &env, model.as_deref()).await
    };
    kicked.map_err(Miss::from)?;
    let next = match identity_probe(app, host, fence, exe, home, idn).await {
        Ok(rows) => {
            store_reading(app, host, fence, base, &rows).await.ok();
            first_mark(&rows)
        }
        Err(_) => None,
    };
    Ok(Done::Kicked { next })
}

async fn store_reading(app: &Arc<App>, host: &str, fence: &HostFence, base: &str, rows: &[(&'static str, Quota)]) -> Result<(), Miss> {
    if let Some((_, q)) = rows.first() {
        crate::quota::set_fenced(app, host, base, q.clone(), fence).await.map_err(|e| Miss::Failed(format!("{e:#}")))?;
    }
    Ok(())
}

/// 排在這把 quota key 上的撞限工作（queued 且 `quota_hold` 非空、bot 在這台主機、身分對得上）。
async fn held_bots(app: &Arc<App>, host: &str, base: &str) -> Vec<String> {
    let rows: Vec<(String, String)> = match sqlx::query_as("SELECT c.bot_id, t.quota_hold FROM turns t JOIN conversations c ON c.id = t.conversation_id WHERE t.status = 'queued' AND t.quota_hold IS NOT NULL")
        .fetch_all(&app.db)
        .await
    {
        Ok(rows) => rows,
        Err(e) => {
            tracing::warn!(host, error = %e, "agy kickstart: reading the held prompts failed");
            return Vec::new();
        }
    };
    let mut out = Vec::new();
    for (bot_id, raw) in rows {
        let Ok(Some(bot)) = crate::db::bot(&app.db, &bot_id).await else { continue };
        if bot.kind != "agy" || crate::db::bot_host(&app.db, &bot.id).await.ok().as_deref() != Some(host) {
            continue;
        }
        let identity = serde_json::from_str::<Value>(&raw).ok().and_then(|v| v.get("identity").and_then(Value::as_str).map(str::to_string));
        if crate::quota::quota_base_for_host(app, host, "agy", identity.as_deref()).await == base {
            out.push(bot.id);
        }
    }
    out
}

async fn pick_model(app: &Arc<App>, host: &str, identity: &str, shares_default: bool) -> Option<String> {
    let cached = match crate::models::cached(app.as_ref(), host, "agy", Some(identity)).await {
        Some(v) => Some(v),
        None if shares_default => crate::models::cached(app.as_ref(), host, "agy", None).await,
        None => None,
    };
    cached.as_ref().and_then(lightest_flash)
}

async fn local_kick(exe: &str, env: &BTreeMap<String, String>, model: Option<&str>) -> Result<(), ProbeFail> {
    let run = crate::hosts::sh_local_capture(&kick_script_with_env(Some(exe), env, model), KICK_TIMEOUT)
        .await
        .map_err(|e| ProbeFail::other("timeout", format!("{e:#}")))?;
    let text = format!("{}{}", String::from_utf8_lossy(&run.stdout), String::from_utf8_lossy(&run.stderr));
    kick_outcome(run.timed_out, run.status.is_some_and(|s| s.success()), &text)
}

async fn pane_kick(app: &Arc<App>, host: &str, fence: &HostFence, exe: &str, env: &BTreeMap<String, String>, model: Option<&str>) -> Result<(), ProbeFail> {
    let client = crate::quota_claude::client_for_fence(host, fence).await.map_err(|e| ProbeFail::other("not_connected", format!("{e:#}")))?;
    let home = crate::hosts::home_for_fence(fence).await.map_err(|e| ProbeFail::other("pane", format!("{e:#}")))?;
    if !app.hosts.is_current(fence).await {
        return Err(ProbeFail::other("superseded", format!("host `{host}` changed before its agy 7d kick-start")));
    }
    let label = crate::quota_claude::tagged_probe_label(app, host, PROBE_LABEL_PREFIX.to_string()).await;
    let cmd = pane_kick_command(Some(exe), env, model);
    let run = crate::quota_claude::run_marked_pane(
        &client,
        &home,
        &label,
        json!({}),
        &cmd,
        KICK_TIMEOUT,
        PANE_BEGIN,
        is_probe_label,
        pane_done,
        |screen| auth_required(after_begin(screen)),
    )
    .await
    .map_err(|e| ProbeFail::other("pane", format!("could not run the agy 7d kick-start pane on {host}: {e:#}")))?;
    if !app.hosts.is_current(fence).await {
        return Err(ProbeFail::other("superseded", format!("host `{host}` was reconnected/reconfigured during the agy 7d kick-start")));
    }
    match run {
        MarkedRun::Done((rc, text)) => kick_outcome(false, rc == 0, &text),
        MarkedRun::Early(_) => Err(ProbeFail::AuthRequired),
        MarkedRun::TimedOut(_) => Err(ProbeFail::other("timeout", format!("agy 7d kick-start on {host} timed out"))),
    }
}

fn place(host: &str) -> &str {
    if host == crate::config::LOCAL_HOST {
        "本機"
    } else {
        host
    }
}

fn taipei(at: DateTime<Utc>) -> String {
    let offset = FixedOffset::east_opt(8 * 3600).expect("+08:00 is a valid offset");
    at.with_timezone(&offset).format("%m/%d %H:%M (+8)").to_string()
}

fn push_tag(key: &str, old: &Mark) -> String {
    format!("agy_kickstart:{key}:{}", old.raw)
}

async fn announce_done(app: &Arc<App>, host: &str, identity: &str, key: &str, old: &Mark, done: Done) {
    let (mode, next) = match done {
        Done::Kicked { next } => ("kicked", next),
        Done::Released { next } => ("released", Some(next)),
    };
    app.emit(
        "agy_kickstart",
        json!({"host": host, "identity": identity, "quota_key": key, "mode": mode, "next_reset": next.as_ref().map(|m| m.raw.clone())}),
    )
    .await;
    let action = if mode == "released" { "已叫醒排隊中的工作" } else { "已自動開始使用" };
    let when = next.as_ref().map(|m| format!("（下次重置 {}）", taipei(m.at))).unwrap_or_default();
    let body = format!("AGY（{identity}@{}）7d 額度已重置，{action}{when}", place(host));
    crate::webpush::spawn_agy_kickstart_push(app, "AGY 7d 額度已重置", &body, &push_tag(key, old));
}

async fn announce_failed(app: &Arc<App>, host: &str, identity: &str, key: &str, old: &Mark, message: &str) {
    app.emit("agy_kickstart", json!({"host": host, "identity": identity, "quota_key": key, "mode": "failed", "error": message})).await;
    let body = format!("AGY（{identity}@{}）7d 額度已重置，自動開窗失敗：{message}", place(host));
    crate::webpush::spawn_agy_kickstart_push(app, "AGY 7d 額度開窗失敗", &body, &push_tag(key, old));
}

#[cfg(test)]
mod tests {
    use super::*;

    fn at(s: &str) -> DateTime<Utc> {
        parse_ts(s).unwrap()
    }

    fn mark(s: &str) -> Mark {
        Mark::parse(s).unwrap()
    }

    fn row(state: &str, attempts: i64, updated: &str) -> KickRow {
        KickRow { state: state.into(), attempts, updated_at: at(updated) }
    }

    const RESET: &str = "2026-12-05T10:00:00.000Z";

    #[test]
    fn nothing_happens_before_the_reset_plus_grace() {
        let r = mark(RESET);
        assert_eq!(step(true, Some(&r), None, at("2026-12-05T09:59:59.000Z"), None), Step::Arm(r.clone()));
        assert_eq!(step(true, Some(&r), Some(&r), at("2026-12-05T10:00:14.999Z"), None), Step::Idle);
    }

    #[test]
    fn the_attempt_fires_at_reset_plus_fifteen_seconds() {
        let r = mark(RESET);
        assert_eq!(step(true, Some(&r), Some(&r), at("2026-12-05T10:00:15.000Z"), None), Step::Attempt { old: r.clone(), attempt: 1 });
    }

    #[test]
    fn a_future_reading_is_armed_not_attempted() {
        let r = mark("2026-12-05T11:00:00.000Z");
        assert_eq!(step(true, Some(&r), None, at("2026-12-05T10:00:00.000Z"), None), Step::Arm(r.clone()));
    }

    #[test]
    fn a_poller_that_already_saw_the_new_window_still_fires_for_the_armed_old_one() {
        let old = mark(RESET);
        let new = mark("2026-12-12T10:00:00.000Z");
        assert_eq!(step(true, Some(&new), Some(&old), at("2026-12-05T10:00:20.000Z"), None), Step::Attempt { old: old.clone(), attempt: 1 });
    }

    #[test]
    fn a_done_reset_point_never_fires_again_and_arms_the_next_window() {
        let old = mark(RESET);
        let done = row("done", 1, "2026-12-05T10:00:20.000Z");
        assert_eq!(step(true, Some(&old), Some(&old), at("2026-12-05T11:00:00.000Z"), Some(&done)), Step::Idle);
        let new = mark("2026-12-12T10:00:00.000Z");
        assert_eq!(step(true, Some(&new), Some(&old), at("2026-12-05T11:00:00.000Z"), Some(&done)), Step::Arm(new.clone()));
    }

    #[test]
    fn a_restart_reads_the_done_row_and_does_not_fire_again() {
        let r = mark(RESET);
        let done = row("done", 1, "2026-12-05T10:00:20.000Z");
        assert_eq!(step(true, Some(&r), None, at("2026-12-06T00:00:00.000Z"), Some(&done)), Step::Idle);
    }

    #[test]
    fn a_failed_row_is_terminal_too() {
        let r = mark(RESET);
        let failed = row("failed", 1, "2026-12-05T10:00:20.000Z");
        assert_eq!(step(true, Some(&r), Some(&r), at("2026-12-07T00:00:00.000Z"), Some(&failed)), Step::Idle);
    }

    #[test]
    fn a_pending_row_retries_only_after_ten_minutes_and_at_most_three_times() {
        let r = mark(RESET);
        let pending = row("pending", 1, "2026-12-05T10:00:20.000Z");
        assert_eq!(step(true, Some(&r), Some(&r), at("2026-12-05T10:09:59.000Z"), Some(&pending)), Step::Idle);
        assert_eq!(step(true, Some(&r), Some(&r), at("2026-12-05T10:10:20.000Z"), Some(&pending)), Step::Attempt { old: r.clone(), attempt: 2 });
        let third = row("pending", 3, "2026-12-05T10:20:20.000Z");
        assert_eq!(step(true, Some(&r), Some(&r), at("2026-12-05T11:00:00.000Z"), Some(&third)), Step::Idle);
    }

    #[test]
    fn a_disabled_identity_never_fires() {
        let r = mark(RESET);
        assert_eq!(step(false, Some(&r), Some(&r), at("2026-12-06T00:00:00.000Z"), None), Step::Idle);
    }

    #[test]
    fn a_re_probe_that_leaves_the_reset_unchanged_is_not_a_reset() {
        let old = mark(RESET);
        assert!(!confirmed(&old, Some(&old)));
        assert!(!confirmed(&old, None));
        assert!(confirmed(&old, Some(&mark("2026-12-12T10:00:00.000Z"))));
    }

    #[test]
    fn held_prompts_release_instead_of_sending_a_request() {
        assert_eq!(after_confirm(2), "released");
        assert_eq!(after_confirm(0), "kick");
    }

    #[test]
    fn lightest_flash_prefers_low_and_is_none_without_a_cache() {
        let snap = json!({"models": [
            {"id": "gemini-3.8-flash-medium"},
            {"id": "gemini-3.8-flash-low"},
            {"id": "gemini-4-argon-low"},
        ]});
        assert_eq!(lightest_flash(&snap).as_deref(), Some("gemini-3.8-flash-low"));
        assert_eq!(lightest_flash(&json!({"models": [{"id": "gemini-4-argon-low"}]})), None);
        assert_eq!(lightest_flash(&json!({})), None);
    }

    #[test]
    fn a_taipei_reset_is_shown_in_plus_eight() {
        assert_eq!(taipei(at(RESET)), "12/05 18:00 (+8)");
    }

    #[test]
    fn an_auth_failure_is_terminal_on_the_first_attempt() {
        let (auth, text) = Miss::Auth.describe();
        assert!(auth);
        assert!(text.contains("重新登入"));
        let (auth, _) = Miss::Failed("timeout".into()).describe();
        assert!(!auth);
    }

    #[tokio::test]
    async fn the_claim_is_taken_once_and_a_terminal_row_cannot_be_claimed_again() {
        let e = crate::testing::env().await;
        let pool = &e.app.db;
        let now = at("2026-12-05T10:00:20.000Z");
        let key = "kick-test-key";
        let resets = RESET;
        assert!(claim(pool, key, resets, 0, now).await.unwrap());
        assert!(!claim(pool, key, resets, 0, now).await.unwrap());
        assert!(claim(pool, key, resets, 1, now + RETRY_GAP).await.unwrap());
        settle(pool, key, resets, "done", None, now).await.unwrap();
        assert!(!claim(pool, key, resets, 2, now + RETRY_GAP * 2).await.unwrap());
        let stored = load_row(pool, key, resets).await.unwrap().unwrap();
        assert_eq!(stored.state, "done");
        assert_eq!(stored.attempts, 2);
    }
}
