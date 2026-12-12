//! codex 額度重置券的「使用」：只在使用者按下按鈕時呼叫 codex app-server 的
//! `account/rateLimitResetCredit/consume`（schema 見 `codex app-server generate-json-schema`，
//! `ConsumeAccountRateLimitResetCreditParams { creditId?, idempotencyKey }`）。
//! 花券是使用者的決定，所以這條路徑只給 User 呼叫（api.rs 的 `BOT_ROUTE_POLICIES` 擋 bot／AGM）。

use std::collections::{BTreeMap, HashMap, HashSet};
use std::future::Future;
use std::sync::{Arc, Mutex, OnceLock};
use std::time::{Duration, Instant};

use anyhow::{anyhow, Result};
use serde_json::{json, Value};

use crate::db;
use crate::quota::{quota_base_for_host, quota_key, ResetCredit, ResetCredits};
use crate::state::App;

/// codex app-server 的兌換方法名（2026-11-08 查 `generate-json-schema` 確認）。
pub const CONSUME_METHOD: &str = "account/rateLimitResetCredit/consume";

/// 撞限停工的 codex bot 收到的續作提示（走正常 prompt 佇列）。
pub const RESUME_TEXT: &str = "額度已重置，請繼續剛才的工作。";

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Outcome {
    Reset,
    NothingToReset,
    NoCredit,
    AlreadyRedeemed,
}

impl Outcome {
    pub fn as_str(self) -> &'static str {
        match self {
            Outcome::Reset => "reset",
            Outcome::NothingToReset => "nothingToReset",
            Outcome::NoCredit => "noCredit",
            Outcome::AlreadyRedeemed => "alreadyRedeemed",
        }
    }
}

#[derive(Debug)]
pub enum RedeemError {
    /// 這個帳號目前沒有可用的券（daemon 讀到的 `available` 是 0，或帳號沒有額度讀數）。不呼叫 app-server。
    NoCredit,
    /// 指定的 `credit_id` 不在這個帳號可用的券裡。
    UnknownCredit,
    InProgress,
    /// app-server 呼叫失敗或回了不認得的 outcome。
    Rpc(anyhow::Error),
}

pub struct Redeemed {
    pub outcome: Outcome,
    pub key: String,
    /// 這次重置後收到續作提示的 bot id。
    pub resumed: Vec<String>,
}

pub fn parse_outcome(v: &Value) -> Result<Outcome> {
    match v.get("outcome").and_then(Value::as_str) {
        Some("reset") => Ok(Outcome::Reset),
        Some("nothingToReset") => Ok(Outcome::NothingToReset),
        Some("noCredit") => Ok(Outcome::NoCredit),
        Some("alreadyRedeemed") => Ok(Outcome::AlreadyRedeemed),
        other => Err(anyhow!("unexpected reset-credit outcome {other:?}: {v}")),
    }
}

/// 指定 id 就必須是可用的那張；沒指定就挑最早到期的可用券（沒到期日排最後）。
pub fn pick_credit<'a>(rc: &'a ResetCredits, wanted: Option<&str>) -> Option<&'a ResetCredit> {
    let available = rc.credits.iter().filter(|c| c.status == "available");
    match wanted {
        Some(id) => available.into_iter().find(|c| c.id == id),
        None => available.min_by_key(|c| {
            c.expires_at
                .as_deref()
                .and_then(crate::quota::parse_utc)
                .map_or(i64::MAX, |t| t.timestamp())
        }),
    }
}

/// 同一次嘗試用同一把 key（app-server 以此去重）。128 位隨機值，格式同 UUID 的 hex 形狀即可。
fn new_idempotency_key() -> String {
    format!("{:032x}", rand::random::<u128>())
}

#[derive(Clone)]
enum Pending {
    Id(String),
    Count(i64, Instant),
}

#[derive(Default)]
struct ResetState {
    keys: HashSet<String>,
    credits: HashSet<String>,
    pending: HashMap<String, Pending>,
}

static RESET_STATE: OnceLock<Mutex<ResetState>> = OnceLock::new();

fn reset_state() -> &'static Mutex<ResetState> {
    RESET_STATE.get_or_init(|| Mutex::new(ResetState::default()))
}

struct Reservation {
    key: String,
    credit: Option<String>,
}

impl Reservation {
    fn acquire(key: String) -> Result<Self, RedeemError> {
        let mut state = reset_state().lock().unwrap_or_else(|e| e.into_inner());
        if !state.keys.insert(key.clone()) {
            return Err(RedeemError::InProgress);
        }
        Ok(Self { key, credit: None })
    }

    fn choose(&mut self, rc: &ResetCredits, wanted: Option<&str>, now: Instant) -> Result<Option<String>, RedeemError> {
        let mut state = reset_state().lock().unwrap_or_else(|e| e.into_inner());
        let pending = state.pending.get(&self.key).cloned();
        if rc.credits.is_empty() {
            if let Some(Pending::Count(count, at)) = pending {
                if count == rc.available && now.saturating_duration_since(at) < Duration::from_secs(600) {
                    return Err(RedeemError::InProgress);
                }
            }
            return Ok(None);
        }
        let previous = match pending {
            Some(Pending::Id(id)) if pick_credit(rc, Some(&id)).is_some() => Some(id),
            Some(Pending::Id(_)) => { state.pending.remove(&self.key); None },
            _ => None,
        };
        let id = pick_credit(rc, wanted.or(previous.as_deref())).ok_or(RedeemError::UnknownCredit)?.id.clone();
        if !state.credits.insert(id.clone()) {
            return Err(RedeemError::InProgress);
        }
        self.credit = Some(id.clone());
        Ok(Some(id))
    }

    fn sent(&self, count: i64, now: Instant) {
        let mut state = reset_state().lock().unwrap_or_else(|e| e.into_inner());
        let pending = match &self.credit {
            Some(id) => Pending::Id(id.clone()),
            None => Pending::Count(count, now),
        };
        state.pending.insert(self.key.clone(), pending);
    }

    fn clear_pending(&self) {
        reset_state().lock().unwrap_or_else(|e| e.into_inner()).pending.remove(&self.key);
    }
}

impl Drop for Reservation {
    fn drop(&mut self) {
        let mut state = reset_state().lock().unwrap_or_else(|e| e.into_inner());
        state.keys.remove(&self.key);
        if let Some(id) = &self.credit { state.credits.remove(id); }
    }
}

async fn run_detached<F, T>(work: F) -> Result<T, tokio::task::JoinError>
where F: Future<Output = T> + Send + 'static, T: Send + 'static {
    tokio::spawn(work).await
}

pub async fn redeem(app: &Arc<App>, host: &str, identity: Option<&str>, credit_id: Option<&str>) -> Result<Redeemed, RedeemError> {
    let app = app.clone();
    let host = host.to_owned();
    let identity = identity.map(str::to_owned);
    let credit_id = credit_id.map(str::to_owned);
    run_detached(async move { redeem_inner(&app, &host, identity.as_deref(), credit_id.as_deref()).await })
        .await.map_err(|e| RedeemError::Rpc(anyhow!(e)))?
}

async fn redeem_inner(app: &Arc<App>, host: &str, identity: Option<&str>, credit_id: Option<&str>) -> Result<Redeemed, RedeemError> {
    let base = quota_base_for_host(&**app, host, "codex", identity).await;
    let key = quota_key(host, &base);
    let mut reservation = Reservation::acquire(key.clone())?;
    let current = app.quotas.lock().await.get(&key).cloned();
    let rc = current
        .and_then(|q| q.reset_credits)
        .filter(|rc| rc.available > 0)
        .ok_or(RedeemError::NoCredit)?;
    let wire_id = reservation.choose(&rc, credit_id, Instant::now())?;

    let home = match identity {
        Some(name) => crate::models::identity_home_dir(app, host, Some(name), "codex", "CODEX_HOME")
            .await
            .map_err(RedeemError::Rpc)?,
        None => None,
    };
    let params = json!({ "idempotencyKey": new_idempotency_key(), "creditId": wire_id });
    reservation.sent(rc.available, Instant::now());
    let r = crate::runners::models::codex_rpc_in(app, host, home.as_deref(), CONSUME_METHOD, params)
        .await
        .map_err(RedeemError::Rpc)?;
    let outcome = parse_outcome(&r).map_err(RedeemError::Rpc)?;
    if matches!(outcome, Outcome::NothingToReset | Outcome::NoCredit) {
        reservation.clear_pending();
    }

    if let Err(e) = crate::runners::quota::refresh_codex(app, host).await {
        tracing::warn!(host, error = %e, "reset credit used; quota refresh failed");
    }
    drop(reservation);
    let resumed = if outcome == Outcome::Reset {
        resume_held_bots(app, host, &base).await
    } else {
        Vec::new()
    };
    Ok(Redeemed { outcome, key, resumed })
}

/// 停工中的 codex bot（額度擋下了它排著的 prompt）。**持久化**：擋下時寫在排著那一列的 `turns.quota_hold`（DB），
/// daemon 重啟後仍讀得到；行程內剛被閘門擋下、還沒寫進 DB 的（`recently_held`）也算。
pub async fn held_codex_bots(app: &Arc<App>) -> Vec<db::Bot> {
    let held_ids: Vec<String> = match sqlx::query_scalar(
        "SELECT DISTINCT c.bot_id FROM turns t JOIN conversations c ON c.id = t.conversation_id
          WHERE t.status = 'queued' AND t.quota_hold IS NOT NULL",
    )
    .fetch_all(&app.db)
    .await
    {
        Ok(ids) => ids,
        Err(e) => {
            tracing::warn!(error = %e, "reset credit: cannot read the persisted quota holds");
            Vec::new()
        }
    };
    let bots: Vec<db::Bot> = sqlx::query_as("SELECT * FROM bots WHERE kind = 'codex' AND deleted_at IS NULL")
        .fetch_all(&app.db)
        .await
        .unwrap_or_default();
    bots.into_iter()
        .filter(|b| held_ids.contains(&b.id) || crate::lifecycle::quota_hold::recently_held(&b.id))
        .collect()
}

/// 額度列（`/api/quota` 回的 `kinds` map）上每個 codex 格補 `held_bots`：停工那幾顆的名稱。
/// 網頁的重置券提示靠它列出受影響的 bot。
pub async fn annotate_held_bots(app: &Arc<App>, snap: &mut Value) {
    let mut by_key: BTreeMap<String, Vec<String>> = BTreeMap::new();
    for bot in held_codex_bots(app).await {
        let Ok(host) = db::bot_host(&app.db, &bot.id).await else { continue };
        let base = quota_base_for_host(&**app, &host, "codex", bot.identity.as_deref()).await;
        by_key.entry(quota_key(&host, &base)).or_default().push(bot.name);
    }
    let Some(kinds) = snap.get_mut("kinds").and_then(Value::as_object_mut) else { return };
    for (key, names) in by_key {
        if let Some(cell) = kinds.get_mut(&key).and_then(Value::as_object_mut) {
            cell.insert("held_bots".into(), json!(names));
        }
    }
}

/// 這台、這個帳號上、因為撞限被擋住的 codex bot 收一則續作提示（同一個 prompt 佇列，不另開通道）。
async fn resume_held_bots(app: &Arc<App>, host: &str, base: &str) -> Vec<String> {
    let mut resumed = Vec::new();
    for bot in held_codex_bots(app).await {
        if db::bot_host(&app.db, &bot.id).await.ok().as_deref() != Some(host) {
            continue;
        }
        if quota_base_for_host(&**app, host, "codex", bot.identity.as_deref()).await != base {
            continue;
        }
        let client_request_id = format!("reset-credit-{}", new_idempotency_key());
        match crate::lifecycle::prompt_relayed(app, &bot.id, RESUME_TEXT, &client_request_id, &[], Some(crate::agent_relay::DAEMON_SENDER)).await {
            Ok(_) => resumed.push(bot.id),
            Err(e) => tracing::warn!(bot = %bot.id, error = ?e, "reset credit: resume prompt not queued"),
        }
    }
    resumed
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::quota::Quota;

    fn snapshot(rc: ResetCredits) -> Quota {
        Quota {
            five_hour: None,
            seven_day: None,
            fable: None,
            argon_weekly: None,
            claude_gpt_five_hour: None,
            claude_gpt_weekly: None,
            reset_credits: Some(rc),
            limit_hit: None,
            plan: None,
            updated_at: String::new(),
            source: "codex-app-server".into(),
            account: None,
            host: crate::config::LOCAL_HOST.into(),
        }
    }

    fn credit(id: &str, status: &str, expires: Option<&str>) -> ResetCredit {
        ResetCredit { id: id.into(), title: Some("Full reset".into()), status: status.into(), granted_at: None, expires_at: expires.map(String::from) }
    }

    fn listed(ids: &[&str]) -> ResetCredits {
        ResetCredits { available: ids.len() as i64, title: None, expires_at: None, credits: ids.iter().map(|id| credit(id, "available", None)).collect() }
    }

    #[test]
    fn reservation_rejects_same_key_and_same_credit_and_allows_other_credits() {
        let mut first = Reservation::acquire("test-a".into()).unwrap();
        assert_eq!(first.choose(&listed(&["credit-a"]), None, Instant::now()).unwrap().as_deref(), Some("credit-a"));
        assert!(matches!(Reservation::acquire("test-a".into()), Err(RedeemError::InProgress)));
        let mut other = Reservation::acquire("test-b".into()).unwrap();
        assert!(matches!(other.choose(&listed(&["credit-a"]), None, Instant::now()), Err(RedeemError::InProgress)));
        assert_eq!(other.choose(&listed(&["credit-b"]), None, Instant::now()).unwrap().as_deref(), Some("credit-b"));
        drop(first);
        assert!(Reservation::acquire("test-a".into()).is_ok());
    }

    #[test]
    fn pending_id_retries_until_gone_and_explicit_choice_wins() {
        let now = Instant::now();
        let mut first = Reservation::acquire("test-pending".into()).unwrap();
        assert_eq!(first.choose(&listed(&["old", "next"]), None, now).unwrap().as_deref(), Some("old"));
        first.sent(2, now);
        drop(first);
        let mut retry = Reservation::acquire("test-pending".into()).unwrap();
        assert_eq!(retry.choose(&listed(&["old", "next"]), None, now).unwrap().as_deref(), Some("old"));
        drop(retry);
        let mut explicit = Reservation::acquire("test-pending".into()).unwrap();
        assert_eq!(explicit.choose(&listed(&["old", "next"]), Some("next"), now).unwrap().as_deref(), Some("next"));
        drop(explicit);
        let mut refreshed = Reservation::acquire("test-pending".into()).unwrap();
        assert_eq!(refreshed.choose(&listed(&["next"]), None, now).unwrap().as_deref(), Some("next"));
        refreshed.clear_pending();
    }

    #[test]
    fn count_only_waits_for_change_or_ten_minutes_and_rejection_clears() {
        let now = Instant::now();
        let mut first = Reservation::acquire("test-count".into()).unwrap();
        let rc = ResetCredits { available: 2, title: None, expires_at: None, credits: vec![] };
        assert_eq!(first.choose(&rc, None, now).unwrap(), None);
        first.sent(2, now);
        drop(first);
        let mut next = Reservation::acquire("test-count".into()).unwrap();
        assert!(matches!(next.choose(&rc, None, now), Err(RedeemError::InProgress)));
        let changed = ResetCredits { available: 1, ..rc.clone() };
        assert_eq!(next.choose(&changed, None, now).unwrap(), None);
        assert_eq!(next.choose(&rc, None, now + Duration::from_secs(600)).unwrap(), None);
        next.clear_pending();
        assert_eq!(next.choose(&rc, None, now).unwrap(), None);
    }

    #[test]
    fn reservation_is_released_on_unwind() {
        let result = std::panic::catch_unwind(|| {
            let mut reservation = Reservation::acquire("test-panic".into()).unwrap();
            reservation.choose(&listed(&["panic-credit"]), None, Instant::now()).unwrap();
            panic!("fake failure");
        });
        assert!(result.is_err());
        let mut retry = Reservation::acquire("test-panic".into()).unwrap();
        assert_eq!(retry.choose(&listed(&["panic-credit"]), None, Instant::now()).unwrap().as_deref(), Some("panic-credit"));
    }

    #[tokio::test]
    async fn disconnected_caller_does_not_release_a_fake_inflight_rpc() {
        let (entered_tx, entered_rx) = tokio::sync::oneshot::channel();
        let (release_tx, release_rx) = tokio::sync::oneshot::channel();
        let (done_tx, done_rx) = tokio::sync::oneshot::channel();
        let caller = tokio::spawn(run_detached(async move {
            let reservation = Reservation::acquire("test-disconnect".into()).unwrap();
            let _ = entered_tx.send(());
            let _ = release_rx.await;
            drop(reservation);
            let _ = done_tx.send(());
        }));
        entered_rx.await.unwrap();
        caller.abort();
        assert!(matches!(Reservation::acquire("test-disconnect".into()), Err(RedeemError::InProgress)));
        release_tx.send(()).unwrap();
        done_rx.await.unwrap();
        assert!(Reservation::acquire("test-disconnect".into()).is_ok());
    }

    #[tokio::test]
    async fn reservation_is_held_through_fake_refresh_and_released_before_resume() {
        let (refresh_tx, refresh_rx) = tokio::sync::oneshot::channel();
        let (finish_tx, finish_rx) = tokio::sync::oneshot::channel();
        let (resuming_tx, resuming_rx) = tokio::sync::oneshot::channel();
        let (resume_tx, resume_rx) = tokio::sync::oneshot::channel();
        let worker = tokio::spawn(async move {
            let mut reservation = Reservation::acquire("test-refresh".into()).unwrap();
            reservation.choose(&listed(&["refresh-credit"]), None, Instant::now()).unwrap();
            reservation.sent(1, Instant::now());
            let _ = refresh_tx.send(());
            let _ = finish_rx.await;
            drop(reservation);
            let _ = resuming_tx.send(());
            let _ = resume_rx.await;
        });
        refresh_rx.await.unwrap();
        assert!(matches!(Reservation::acquire("test-refresh".into()), Err(RedeemError::InProgress)));
        finish_tx.send(()).unwrap();
        resuming_rx.await.unwrap();
        let next = Reservation::acquire("test-refresh".into()).unwrap();
        next.clear_pending();
        drop(next);
        resume_tx.send(()).unwrap();
        worker.await.unwrap();
    }

    #[cfg(unix)]
    #[tokio::test]
    async fn fake_rpc_retries_the_same_credit_after_refresh_or_rpc_failure() {
        use std::os::unix::fs::PermissionsExt;
        for rpc_fails in [false, true] {
            let env = crate::testing::env().await;
            let app = env.app.clone();
            let identity = format!("reset-test-{}", db::ulid());
            let key = format!("codex:{identity}");
            let path = env.dir.join("fake-codex");
            let log = env.dir.join("fake-rpc-calls");
            let answer = if rpc_fails {
                r#"{"id":2,"error":{"message":"fake unavailable"}}"#
            } else {
                r#"{"id":2,"result":{"outcome":"reset"}}"#
            };
            let script = format!(
                "#!/bin/sh\nIFS= read -r a\nIFS= read -r b\nIFS= read -r request\ncase \"$request\" in\n*account/rateLimitResetCredit/consume*) printf '%s\\n' \"$request\" >> {}; printf '%s\\n' {};;\n*) printf '%s\\n' '{{\"id\":2,\"error\":{{\"message\":\"fake refresh failure\"}}}}';;\nesac\n",
                crate::hosts::sh_quote(&log.to_string_lossy()), crate::hosts::sh_quote(answer)
            );
            std::fs::write(&path, script).unwrap();
            std::fs::set_permissions(&path, std::fs::Permissions::from_mode(0o700)).unwrap();
            let mut tools = BTreeMap::new();
            tools.insert("codex".into(), crate::tools::ToolInfo { installed: true, path: Some(path.to_string_lossy().into_owned()), ..Default::default() });
            app.tools.lock().await.insert(crate::config::LOCAL_HOST.into(), crate::tools::HostTools {
                tools, identities: Default::default(), shell_identities: vec![], utc_offset_secs: None, herdr_cli: None, checked_at: db::now(),
            });
            app.quotas.lock().await.insert(key.clone(), snapshot(listed(&["old", "next"])));
            let first = redeem(&app, crate::config::LOCAL_HOST, Some(&identity), None).await;
            assert!(if rpc_fails { matches!(first, Err(RedeemError::Rpc(_))) } else { matches!(first, Ok(Redeemed { outcome: Outcome::Reset, .. })) });
            app.quotas.lock().await.insert(key, snapshot(listed(&["next", "old"])));
            let second = redeem(&app, crate::config::LOCAL_HOST, Some(&identity), None).await;
            assert!(if rpc_fails { matches!(second, Err(RedeemError::Rpc(_))) } else { matches!(second, Ok(Redeemed { outcome: Outcome::Reset, .. })) });
            let raw = std::fs::read_to_string(&log).unwrap();
            let ids: Vec<Value> = raw.lines().map(|line| serde_json::from_str::<Value>(line).unwrap()["params"]["creditId"].clone()).collect();
            assert_eq!(ids, vec![json!("old"), json!("old")]);
        }
    }

    #[test]
    fn outcomes_are_read_by_name_and_unknown_ones_are_errors() {
        assert_eq!(parse_outcome(&json!({"outcome": "reset"})).unwrap(), Outcome::Reset);
        assert_eq!(parse_outcome(&json!({"outcome": "nothingToReset"})).unwrap(), Outcome::NothingToReset);
        assert_eq!(parse_outcome(&json!({"outcome": "noCredit"})).unwrap(), Outcome::NoCredit);
        assert_eq!(parse_outcome(&json!({"outcome": "alreadyRedeemed"})).unwrap(), Outcome::AlreadyRedeemed);
        assert!(parse_outcome(&json!({"outcome": "bogus"})).is_err());
        assert!(parse_outcome(&json!({})).is_err());
    }

    #[test]
    fn no_id_picks_the_soonest_available_credit_and_never_a_spent_one() {
        let rc = ResetCredits {
            available: 2,
            title: None,
            expires_at: None,
            credits: vec![
                credit("late", "available", Some("2026-11-30T00:00:00Z")),
                credit("spent", "redeemed", Some("2026-11-01T00:00:00Z")),
                credit("soon", "available", Some("2026-11-15T00:00:00Z")),
                credit("undated", "available", None),
            ],
        };
        assert_eq!(pick_credit(&rc, None).unwrap().id, "soon");
        assert_eq!(pick_credit(&rc, Some("late")).unwrap().id, "late");
        assert!(pick_credit(&rc, Some("spent")).is_none(), "已兌換的券不能再指定");
        assert!(pick_credit(&rc, Some("nope")).is_none());
    }

    #[test]
    fn idempotency_keys_differ_between_attempts() {
        assert_ne!(new_idempotency_key(), new_idempotency_key());
        assert_eq!(new_idempotency_key().len(), 32);
    }

    /// 停工名單寫在 DB：不靠行程內的記憶體也認得出來（重啟後的 `recently_held` 是空的）；`held_bots` 補在額度格上。
    #[tokio::test]
    async fn held_codex_bots_come_from_the_database_and_are_named_on_the_quota_cell() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let bot_id = db::ulid();
        sqlx::query(
            "INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, managed_by, created_at)
             VALUES (?,?,'codex-held','codex','[]',0,1,'tok','user',?)",
        )
        .bind(&bot_id)
        .bind(&env.project_id)
        .bind(db::now())
        .execute(&app.db)
        .await
        .unwrap();
        sqlx::query("INSERT INTO conversations (id, bot_id, created_at) VALUES (?,?,?)")
            .bind(format!("conv-{bot_id}"))
            .bind(&bot_id)
            .bind(db::now())
            .execute(&app.db)
            .await
            .unwrap();
        sqlx::query(
            "INSERT INTO turns (id, conversation_id, origin, status, delivery, prompt_text, created_at, quota_hold)
             VALUES (?,?,'web','queued','pending','派工',?,'{}')",
        )
        .bind(format!("turn-{bot_id}"))
        .bind(format!("conv-{bot_id}"))
        .bind(db::now())
        .execute(&app.db)
        .await
        .unwrap();
        assert!(!crate::lifecycle::quota_hold::recently_held(&bot_id), "行程內沒有記憶體，只能靠 DB");
        assert!(held_codex_bots(&app).await.iter().any(|b| b.id == bot_id));

        let mut snap = json!({"kinds": {"codex": {"five_hour": null}, "claude": {"five_hour": null}}});
        annotate_held_bots(&app, &mut snap).await;
        assert_eq!(snap["kinds"]["codex"]["held_bots"], json!(["codex-held"]), "{snap}");
        assert!(snap["kinds"]["claude"].get("held_bots").is_none());

        sqlx::query("UPDATE turns SET quota_hold = NULL WHERE id = ?").bind(format!("turn-{bot_id}")).execute(&app.db).await.unwrap();
        assert!(!held_codex_bots(&app).await.iter().any(|b| b.id == bot_id));
    }

    /// 沒有券（或沒有讀數）就不碰 app-server：直接 NoCredit。這是「有券才提示、沒券不能按」的後端那一半。
    #[tokio::test]
    async fn redeem_without_a_credit_never_calls_codex() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        assert!(matches!(redeem(&app, crate::config::LOCAL_HOST, Some("test-no-credit"), None).await, Err(RedeemError::NoCredit)));
        app.quotas.lock().await.insert("codex:test-no-credit".into(), snapshot(ResetCredits { available: 0, title: None, expires_at: None, credits: vec![] }));
        assert!(matches!(redeem(&app, crate::config::LOCAL_HOST, Some("test-no-credit"), None).await, Err(RedeemError::NoCredit)));
    }

    #[tokio::test]
    async fn redeem_with_an_unknown_credit_id_is_refused_before_codex() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let rc = ResetCredits { available: 1, title: None, expires_at: None, credits: vec![credit("real", "available", None)] };
        app.quotas.lock().await.insert("codex:test-unknown-credit".into(), snapshot(rc));
        assert!(matches!(
            redeem(&app, crate::config::LOCAL_HOST, Some("test-unknown-credit"), Some("fake")).await,
            Err(RedeemError::UnknownCredit)
        ));
    }
}
