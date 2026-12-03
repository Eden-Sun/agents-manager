//! agy 主對話閒置、背景工作還在跑時的證據時效（#2266，SPEC §12a.14）。
//!
//! statusLine 只在狀態改變時才來，所以「很久沒更新」有兩種：真的在等一個長計時器，或最後那一筆沒送到。
//! 分辨的方法是三件事同時停著：證據太久、畫面上沒有任何背景工作或 spinner 而且內容一直沒變、對話紀錄沒有再寫。
//! 任何一件讀不到就當成還在忙。

use super::*;
use std::collections::HashMap;
use std::hash::{Hash, Hasher};
use std::sync::{Mutex, OnceLock};

struct Seen {
    hash: u64,
    since: i64,
}

fn seen() -> &'static Mutex<HashMap<String, Seen>> {
    static S: OnceLock<Mutex<HashMap<String, Seen>>> = OnceLock::new();
    S.get_or_init(Default::default)
}

pub fn retain_runs(active: &[String]) {
    seen().lock().unwrap_or_else(|e| e.into_inner()).retain(|id, _| active.contains(id));
}

/// 只有前景狀態（`working` 這類）的忙碌證據過十分鐘算舊；說過背景還有工作的（計數或 `fullyIdle:false`）要滿一小時（跟「可能卡住」同一個門檻）。
pub fn stale_after_secs(had_background: bool) -> i64 {
    if had_background { crate::background_jobs::STUCK_AFTER_SECS } else { super::agy_busy::STALE_AFTER_SECS }
}

/// 這份畫面從什麼時候起一直沒變（第一次看到＝現在）。
fn unchanged_since(run_id: &str, screen: &str, now: i64) -> i64 {
    let mut h = std::collections::hash_map::DefaultHasher::new();
    super::agy_busy::plain(screen).lines().map(str::trim_end).filter(|l| !l.is_empty()).for_each(|l| l.hash(&mut h));
    let hash = h.finish();
    let mut m = seen().lock().unwrap_or_else(|e| e.into_inner());
    let entry = m.entry(run_id.to_string()).or_insert(Seen { hash, since: now });
    if entry.hash != hash {
        *entry = Seen { hash, since: now };
    }
    entry.since
}

/// 畫面停在空的輸入框，沒有對話框、spinner、背景工作列，底部也沒有背景計數。
fn screen_at_rest(screen: &str) -> bool {
    super::delivery::box_state("agy", screen) == super::delivery::BoxState::Empty
        && !am_base::agy_screen::is_busy(screen)
        && !am_base::agy_screen::foreground_busy(screen)
        && super::agy_busy::tasks_on_screen(screen) == 0
}

/// 忙碌證據已經過時：作廢並回 `true`。`screen` 由呼叫端這一刻讀到（[`super::delivery::read_composer`] 的範圍，連續幾輪才比得起來）。
pub fn release_if_stale<'a>(
    app: &'a (impl crate::capabilities::Db + crate::hosts::HostsAccess + crate::lifecycle::s6_ports::IdentityAccess),
    run: &'a db::Run,
    screen: &'a str,
) -> impl std::future::Future<Output = bool> + 'a {
    Box::pin(release_if_stale_at(app, run, screen, chrono::Utc::now()))
}

/// 沒有進行中的回合、只剩忙碌證據擋著佇列時用：證據夠舊才去讀畫面，讀不到就當還在忙。
pub(super) fn release_old_evidence<'a, C: super::s6_ports::QueueContext>(app: &'a C, run: &'a db::Run) -> impl std::future::Future<Output = bool> + 'a {
    Box::pin(async move {
        let now = chrono::Utc::now().timestamp_millis();
        if !super::agy_busy::busy_evidence(&run.id).is_some_and(|(at, had_background)| now - at >= stale_after_secs(had_background) * 1000) {
            return false;
        }
        let Some(pane) = run.pane_id.as_deref() else { return false };
        let Ok(client) = client_for_run(app, run).await else { return false };
        let Ok(screen) = super::delivery::read_composer(&client, pane).await else { return false };
        release_if_stale(app, run, &screen).await
    })
}

pub async fn release_if_stale_at(
    app: &(impl crate::capabilities::Db + crate::hosts::HostsAccess + crate::lifecycle::s6_ports::IdentityAccess),
    run: &db::Run,
    screen: &str,
    now: chrono::DateTime<chrono::Utc>,
) -> bool {
    super::agy_busy::hydrate(run);
    let now_ms = now.timestamp_millis();
    let still_since = unchanged_since(&run.id, screen, now_ms);
    let Some((at, had_background)) = super::agy_busy::busy_evidence(&run.id) else { return false };
    let limit = stale_after_secs(had_background) * 1000;
    if now_ms - at < limit || now_ms - still_since < limit || !screen_at_rest(screen) {
        return false;
    }
    let Ok(host) = db::bot_host(app.db(), &run.bot_id).await else { return false };
    let quiet = match super::agy_session::last_write(app, run, &host).await {
        Ok(Some(t)) => now_ms - chrono::DateTime::<chrono::Utc>::from(t).timestamp_millis() >= limit,
        Ok(None) => true,
        Err(error) => {
            tracing::debug!(run = %run.id, %error, "agy transcript time unknown; keeping the busy evidence");
            false
        }
    };
    if quiet {
        tracing::info!(run = %run.id, evidence_age_s = (now_ms - at) / 1000, had_background, "agy busy evidence is stale and nothing moved since; released");
        if let Err(error) = super::agy_busy::clear_stored(app.db(), &run.id).await {
            tracing::warn!(run = %run.id, %error, "released agy busy evidence is still stored; a daemon restart would pick it up again");
        }
    }
    quiet
}
