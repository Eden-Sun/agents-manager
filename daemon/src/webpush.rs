//! 網頁推播（Web Push，RFC 8030／8291／8292）：先用在排程終態通知。
//!
//! 自行實作而不用 `web-push` crate：該 crate 的加密後端（`ece`）預設走 OpenSSL，會把系統 libssl 拉進建置；
//! 這裡用純 Rust 的 RustCrypto（`p256`、`hkdf`、`aes-gcm`）加既有的 `reqwest`，約百來行。
//! * VAPID 私鑰第一次需要時產生，存 `{data_dir}/vapid.json`（0600）；不進 config.toml、不進 log，API 只給公鑰。
//! * 訂閱存 `{data_dir}/push-subscriptions.json`（0600，原子寫入）；同 endpoint 去重；推送端回 404／410 就刪。
//! * 送出一律背景、有逾時，失敗只記 warn，不影響排程。

use std::path::{Path, PathBuf};
use std::sync::atomic::Ordering;
use std::sync::Arc;
use std::time::Duration;

use aes_gcm::aead::{Aead, KeyInit};
use aes_gcm::{Aes128Gcm, Nonce};
use axum::extract::{Query, State};
use axum::{Extension, Json};
use base64::engine::general_purpose::URL_SAFE_NO_PAD as B64;
use base64::Engine as _;
use hkdf::Hkdf;
use p256::ecdh::EphemeralSecret;
use p256::ecdsa::{signature::Signer, Signature, SigningKey};
use p256::{EncodedPoint, PublicKey};
use serde::{Deserialize, Serialize};
use serde_json::{json, Value};
use sha2::Sha256;

use crate::api::RequestPrincipal;
use crate::lifecycle::LcError;
use crate::state::App;

const SEND_TIMEOUT: Duration = Duration::from_secs(15);
const MAX_SUBSCRIPTIONS: usize = 50;
/// VAPID `sub` 的最後退路：Apple 會檢查 `sub` 是否為合法的 https／mailto，`.invalid` 網域會被拒（403 BadJwtToken）。
const FALLBACK_SUBJECT: &str = "mailto:noreply@example.com";
/// VAPID JWT 有效期：Apple 上限 24 小時，保守取 1 小時。
const VAPID_TTL_SECS: u64 = 3600;
/// 記進 log／回給網頁的推送服務拒絕原因長度上限。
const REASON_MAX: usize = 120;

#[derive(Clone, Debug, Serialize, Deserialize, PartialEq)]
pub struct Subscription {
    pub endpoint: String,
    pub p256dh: String,
    pub auth: String,
    #[serde(default)]
    pub created_at: String,
    /// 訂閱當下網頁的 https origin（VAPID `sub` 的預設來源）。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub origin: Option<String>,
}

/// 選 VAPID `sub`：config > 訂閱的 https origin > 內建 mailto。不合法的值（非 https／mailto、含 .invalid）一律略過。
pub(crate) fn pick_subject(configured: Option<&str>, origin: Option<&str>) -> String {
    let ok = |s: &str| {
        let s = s.trim();
        let valid = if let Some(rest) = s.strip_prefix("mailto:") {
            rest.contains('@') && !rest.contains(char::is_whitespace)
        } else {
            reqwest::Url::parse(s).map(|u| u.scheme() == "https" && u.host_str().is_some()).unwrap_or(false)
        };
        valid && !s.to_ascii_lowercase().contains(".invalid")
    };
    [configured, origin].into_iter().flatten().map(str::trim).find(|s| ok(s)).map(String::from).unwrap_or_else(|| FALLBACK_SUBJECT.to_string())
}

/// 把推送服務回應 body 濃縮成一段短原因（優先 JSON 的 `reason`）；不含 endpoint 或金鑰。
pub(crate) fn extract_reason(body: &str) -> String {
    let from_json = serde_json::from_str::<Value>(body).ok().and_then(|v| v.get("reason").and_then(|r| r.as_str()).map(String::from));
    let raw = from_json.unwrap_or_else(|| body.trim().to_string());
    raw.chars().filter(|c| !c.is_control()).take(REASON_MAX).collect()
}

fn user_only(principal: &RequestPrincipal) -> Result<(), LcError> {
    if *principal != RequestPrincipal::User {
        return Err(LcError::Forbidden(json!({"error": "forbidden", "reason": "user_only"})));
    }
    Ok(())
}

#[cfg(unix)]
pub(crate) fn write_private(path: &Path, bytes: &[u8]) -> std::io::Result<()> {
    use std::io::Write as _;
    use std::os::unix::fs::OpenOptionsExt as _;
    let tmp = path.with_extension(format!("tmp{}", std::process::id()));
    let res = (|| {
        let mut f = std::fs::OpenOptions::new().write(true).create(true).truncate(true).mode(0o600).open(&tmp)?;
        f.write_all(bytes)?;
        f.sync_all()?;
        std::fs::rename(&tmp, path)
    })();
    if res.is_err() {
        let _ = std::fs::remove_file(&tmp);
    }
    res
}

fn vapid_path(dir: &Path) -> PathBuf {
    dir.join("vapid.json")
}
fn subs_path(dir: &Path) -> PathBuf {
    dir.join("push-subscriptions.json")
}

/// 同一時間只有一個人讀改寫這兩個檔。
static FILE_LOCK: tokio::sync::Mutex<()> = tokio::sync::Mutex::const_new(());

fn load_or_create_key(dir: &Path) -> anyhow::Result<SigningKey> {
    let path = vapid_path(dir);
    if let Ok(text) = std::fs::read_to_string(&path) {
        if let Some(sk) = serde_json::from_str::<Value>(&text)
            .ok()
            .and_then(|v| v["private_key"].as_str().and_then(|s| B64.decode(s).ok()))
            .and_then(|b| SigningKey::from_slice(&b).ok())
        {
            return Ok(sk);
        }
    }
    let sk = SigningKey::random(&mut rand::rngs::OsRng);
    write_private(&path, json!({"private_key": B64.encode(sk.to_bytes())}).to_string().as_bytes())?;
    Ok(sk)
}

fn public_key_b64(sk: &SigningKey) -> String {
    B64.encode(sk.verifying_key().to_encoded_point(false).as_bytes())
}

fn load_subs(dir: &Path) -> Vec<Subscription> {
    std::fs::read_to_string(subs_path(dir)).ok().and_then(|t| serde_json::from_str(&t).ok()).unwrap_or_default()
}

pub(crate) fn save_subs(dir: &Path, subs: &[Subscription]) -> std::io::Result<()> {
    write_private(&subs_path(dir), serde_json::to_string(subs)?.as_bytes())
}

/// aes128gcm 單一 record 加密。`ua_public`＝訂閱的 p256dh（65 bytes）、`auth`＝16 bytes。
pub(crate) fn encrypt(ua_public: &[u8], auth: &[u8], plaintext: &[u8]) -> anyhow::Result<Vec<u8>> {
    let ua_pk = PublicKey::from_sec1_bytes(ua_public).map_err(|e| anyhow::anyhow!("bad p256dh: {e}"))?;
    let as_secret = EphemeralSecret::random(&mut rand::rngs::OsRng);
    let as_public = EncodedPoint::from(as_secret.public_key());
    let shared = as_secret.diffie_hellman(&ua_pk);
    let mut key_info = b"WebPush: info\0".to_vec();
    key_info.extend_from_slice(ua_public);
    key_info.extend_from_slice(as_public.as_bytes());
    let mut ikm = [0u8; 32];
    Hkdf::<Sha256>::new(Some(auth), shared.raw_secret_bytes()).expand(&key_info, &mut ikm).map_err(|e| anyhow::anyhow!("hkdf: {e}"))?;
    let mut salt = [0u8; 16];
    rand::RngCore::fill_bytes(&mut rand::rngs::OsRng, &mut salt);
    let hk = Hkdf::<Sha256>::new(Some(&salt), &ikm);
    let (mut cek, mut nonce) = ([0u8; 16], [0u8; 12]);
    hk.expand(b"Content-Encoding: aes128gcm\0", &mut cek).map_err(|e| anyhow::anyhow!("hkdf: {e}"))?;
    hk.expand(b"Content-Encoding: nonce\0", &mut nonce).map_err(|e| anyhow::anyhow!("hkdf: {e}"))?;
    let mut data = plaintext.to_vec();
    data.push(0x02);
    let ct = Aes128Gcm::new_from_slice(&cek)
        .map_err(|e| anyhow::anyhow!("aes key: {e}"))?
        .encrypt(Nonce::from_slice(&nonce), data.as_slice())
        .map_err(|e| anyhow::anyhow!("aes-gcm: {e}"))?;
    let mut body = Vec::with_capacity(86 + ct.len());
    body.extend_from_slice(&salt);
    body.extend_from_slice(&4096u32.to_be_bytes());
    body.push(as_public.len() as u8);
    body.extend_from_slice(as_public.as_bytes());
    body.extend_from_slice(&ct);
    Ok(body)
}

fn vapid_header(sk: &SigningKey, endpoint: &str, subject: &str, now_secs: u64) -> anyhow::Result<String> {
    let url = reqwest::Url::parse(endpoint)?;
    let aud = format!("{}://{}", url.scheme(), url.host_str().ok_or_else(|| anyhow::anyhow!("endpoint has no host"))?);
    let aud = match url.port() {
        Some(p) => format!("{aud}:{p}"),
        None => aud,
    };
    let head = B64.encode(br#"{"typ":"JWT","alg":"ES256"}"#);
    let claims = B64.encode(json!({"aud": aud, "exp": now_secs + VAPID_TTL_SECS, "sub": subject}).to_string());
    let signing_input = format!("{head}.{claims}");
    let sig: Signature = sk.sign(signing_input.as_bytes());
    Ok(format!("vapid t={signing_input}.{}, k={}", B64.encode(sig.to_bytes()), public_key_b64(sk)))
}

/// 結果：`Gone`＝訂閱失效（404／410），要刪；`Failed`＝暫時性失敗，保留。
#[derive(Debug, PartialEq)]
pub enum SendOutcome {
    Sent,
    Gone,
    Failed(String),
}

type SendFut = std::pin::Pin<Box<dyn std::future::Future<Output = SendOutcome> + Send>>;
/// 測試用的假 sender（正式環境永遠是 `None`，走真的 HTTP 推送）。
pub(crate) type SendFn = Arc<dyn Fn(Subscription, Vec<u8>) -> SendFut + Send + Sync>;
static SENDER_OVERRIDE: std::sync::Mutex<Option<SendFn>> = std::sync::Mutex::new(None);

#[cfg(test)]
pub(crate) fn set_test_sender(f: Option<SendFn>) {
    *SENDER_OVERRIDE.lock().unwrap() = f;
}

fn now_secs() -> u64 {
    std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).map(|d| d.as_secs()).unwrap_or(0)
}

async fn send_http(client: &reqwest::Client, sk: &SigningKey, configured_subject: Option<&str>, sub: &Subscription, payload: &[u8]) -> SendOutcome {
    let build = || -> anyhow::Result<(String, Vec<u8>)> {
        let ua = B64.decode(&sub.p256dh)?;
        let auth = B64.decode(&sub.auth)?;
        Ok((vapid_header(sk, &sub.endpoint, &pick_subject(configured_subject, sub.origin.as_deref()), now_secs())?, encrypt(&ua, &auth, payload)?))
    };
    let (authz, body) = match build() {
        Ok(x) => x,
        Err(e) => return SendOutcome::Failed(format!("{e:#}")),
    };
    let res = client
        .post(&sub.endpoint)
        .header("Authorization", authz)
        .header("Content-Encoding", "aes128gcm")
        .header("Content-Type", "application/octet-stream")
        .header("TTL", "86400")
        .header("Urgency", "high")
        .body(body)
        .timeout(SEND_TIMEOUT)
        .send()
        .await;
    match res {
        Ok(r) if r.status().is_success() => SendOutcome::Sent,
        Ok(r) if matches!(r.status().as_u16(), 404 | 410) => SendOutcome::Gone,
        Ok(r) => {
            let status = r.status();
            let body = r.text().await.unwrap_or_default();
            let reason = extract_reason(&body);
            SendOutcome::Failed(if reason.is_empty() { format!("push service answered {status}") } else { format!("push service answered {status}: {reason}") })
        }
        Err(e) => SendOutcome::Failed(format!("{e}")),
    }
}

/// 對所有訂閱發同一則通知；404／410 的訂閱順手刪掉。回 `(sent, removed, failed)`。
/// 任一手機版前景可見時抑制所有非 `close: true` 推播（`test_push` 走 `broadcast_detail` 不受此限）。
pub async fn broadcast(dir: &Path, subject: Option<&str>, payload: &Value) -> (usize, usize, usize) {
    if payload.get("close").and_then(Value::as_bool) != Some(true) && phone_in_foreground() {
        return (0, 0, 0);
    }
    let r = broadcast_detail(dir, subject, payload).await;
    (r.0, r.1, r.2)
}

/// iOS（Apple 的推播服務）每則推播都必須顯示通知，收到「關閉」指令只會留下空白卡片（#2330），所以關閉指令不送給它。
fn is_apple_endpoint(endpoint: &str) -> bool {
    endpoint.starts_with("https://web.push.apple.com/")
}

/// 同 `broadcast`，另回失敗原因（去重、已截短）。
pub async fn broadcast_detail(dir: &Path, subject: Option<&str>, payload: &Value) -> (usize, usize, usize, Vec<String>) {
    let mut subs = { let _g = FILE_LOCK.lock().await; load_subs(dir) };
    if payload.get("close").and_then(Value::as_bool) == Some(true) {
        subs.retain(|s| !is_apple_endpoint(&s.endpoint));
    }
    if subs.is_empty() {
        return (0, 0, 0, Vec::new());
    }
    let sk = match { let _g = FILE_LOCK.lock().await; load_or_create_key(dir) } {
        Ok(sk) => sk,
        Err(e) => {
            tracing::warn!(error = %e, "web push: vapid key unavailable");
            return (0, 0, subs.len(), vec!["vapid key unavailable".into()]);
        }
    };
    let body = payload.to_string().into_bytes();
    let over = SENDER_OVERRIDE.lock().unwrap().clone();
    let client = reqwest::Client::new();
    let subject = subject.map(String::from);
    let outcomes = futures::future::join_all(subs.iter().map(|sub| {
        let (over, client, sk, body, sub, subject) = (over.clone(), client.clone(), sk.clone(), body.clone(), sub.clone(), subject.clone());
        async move {
            match over {
                Some(f) => f(sub, body).await,
                None => send_http(&client, &sk, subject.as_deref(), &sub, &body).await,
            }
        }
    }))
    .await;
    let (mut sent, mut failed) = (0, 0);
    let mut gone = Vec::new();
    let mut reasons: Vec<String> = Vec::new();
    for (sub, out) in subs.iter().zip(outcomes) {
        match out {
            SendOutcome::Sent => sent += 1,
            SendOutcome::Gone => gone.push(sub.endpoint.clone()),
            SendOutcome::Failed(why) => {
                failed += 1;
                tracing::warn!(reason = %why, "web push send failed");
                if !reasons.contains(&why) {
                    reasons.push(why);
                }
            }
        }
    }
    if !gone.is_empty() {
        let _g = FILE_LOCK.lock().await;
        let mut cur = load_subs(dir);
        cur.retain(|s| !gone.contains(&s.endpoint));
        if let Err(e) = save_subs(dir, &cur) {
            tracing::warn!(error = %e, "web push: could not prune subscriptions");
        }
    }
    (sent, gone.len(), failed, reasons)
}

/// 排程終態通知的內容：`S3 DON上班 ✅ 08:58 完成（47 秒）`。時間用排程的時區。
pub(crate) fn schedule_payload(code: &str, name: &str, outcome: &str, status: &str, finished: chrono::DateTime<chrono::Utc>, tz: &str, duration_ms: Option<i64>, project_id: &str, schedule_id: &str, occurrence_id: &str) -> Value {
    let label = match (status, outcome) {
        ("unknown", _) | (_, "unknown") => "⚠ 結果不明",
        (_, "refused") => "⚠ 拒絕執行",
        ("failed", _) | (_, "failed") => "❌ 失敗",
        _ => "✅",
    };
    let tz: chrono_tz::Tz = tz.parse().unwrap_or(chrono_tz::UTC);
    let hhmm = finished.with_timezone(&tz).format("%H:%M");
    let verb = if label == "✅" { "完成" } else { "結束" };
    let dur = duration_ms.filter(|d| *d >= 0).map(|d| format!("（{}）", fmt_duration(d))).unwrap_or_default();
    let title = [code, name].iter().filter(|p| !p.is_empty()).copied().collect::<Vec<_>>().join(" ");
    json!({
        "title": title,
        "body": format!("{label} {hhmm} {verb}{dur}"),
        "tag": format!("schedule:{occurrence_id}"),
        "url": format!("/?schedule={schedule_id}&project={project_id}&occurrence={occurrence_id}"),
    })
}

fn fmt_duration(ms: i64) -> String {
    let s = (ms + 500) / 1000;
    if s < 60 {
        format!("{s} 秒")
    } else if s < 3600 {
        format!("{} 分 {} 秒", s / 60, s % 60)
    } else {
        format!("{} 小時 {} 分", s / 3600, (s % 3600) / 60)
    }
}

/// 在送 `schedule_notice` 的同一處呼叫：背景送出，失敗不影響排程。
pub(crate) fn spawn_schedule_push(app: &Arc<App>, t: &crate::schedules::store::Transition) {
    let app = app.clone();
    let (code, name, outcome, status, pid, sid, oid) = (
        t.schedule_code.clone(),
        t.schedule_name.clone(),
        t.outcome.clone(),
        t.status.clone(),
        t.project_id.clone(),
        t.schedule_id.clone(),
        t.occurrence_id.clone(),
    );
    tokio::spawn(async move {
        if load_subs(&app.data_dir).is_empty() {
            return;
        }
        let subject = app.cfg.get().await.server.push_subject.clone();
        let tz: String = sqlx::query_scalar("SELECT tz FROM schedules WHERE id = ?").bind(&sid).fetch_optional(&app.db).await.ok().flatten().unwrap_or_default();
        let started: Option<String> = sqlx::query_scalar("SELECT first_started_at FROM schedule_occurrences WHERE id = ?").bind(&oid).fetch_optional(&app.db).await.ok().flatten().flatten();
        let now = chrono::Utc::now();
        let dur = started.and_then(|s| chrono::DateTime::parse_from_rfc3339(&s).ok()).map(|s| (now - s.with_timezone(&chrono::Utc)).num_milliseconds());
        let payload = schedule_payload(&code, &name, &outcome, &status, now, &tz, dur, &pid, &sid, &oid);
        let _ = tokio::time::timeout(Duration::from_secs(60), broadcast(&app.data_dir, subject.as_deref(), &payload)).await;
    });
}

/// 同 bot 同類通知的最短間隔：30 秒內多次合併（只送第一則）。
const MAIN_THROTTLE: Duration = Duration::from_secs(30);
/// blocked 要等畫面判斷（假 blocked 會被改回）才送。
const BLOCKED_SETTLE: Duration = Duration::from_secs(3);
/// presence 超過這麼久沒更新就視為失效（頁面關了或被凍結），照推。
const PRESENCE_STALE: Duration = Duration::from_secs(90);
/// 「正在看」要求最近這麼久內有互動。
const PRESENCE_ACTIVE_SECS: u64 = 60;
/// 「桌面網頁使用中」要求最近這麼久內有互動（看長回覆時不一定有輸入事件，60 秒太短；使用者 2026-11-30）。
const DESKTOP_ACTIVE_SECS: u64 = 180;
const BODY_MAX: usize = 80;
/// 推播內文的短句上限（字）：單行且不超過才直接用原文；長的或多行的一律用 `LONG_BODY`（不再呼叫模型摘要，2026-11-19）。
const SHORT_MAX_CHARS: usize = 40;
/// 長訊息的固定內文（使用者 2026-11-19：長訊息不要摘要，直接說明這是長訊息，點開看完整內容）。
const LONG_BODY: &str = "長訊息，點開查看完整內容";
/// 訊息類推播（回合完成／需要回應）送出前等這麼久再判斷一次「已讀」：期間在任一端讀了就不送（使用者 2026-11-11）。
/// 可設常數；測試會設成 0（`READ_DELAY_MS`）。
static READ_DELAY_MS: std::sync::atomic::AtomicU64 = std::sync::atomic::AtomicU64::new(20_000);

/// 訊息類推播的「已讀」對象。
#[derive(Clone, Debug)]
pub(crate) enum ReadTarget {
    /// 回合完成／失敗：這個回合最新的一則訊息（沒有＝無從判斷，照推）。已讀＝跟 `read_marks` 的標記比，同前端 `isUnread`。
    Message(Option<String>),
    /// 需要回應：這個時刻之後，這顆 bot 在任一端被打開過（`POST /read`）才算已讀。
    Since(std::time::Instant),
}

/// 最近一次 `POST /api/bots/{id}/read`（任一端）。只給 `ReadTarget::Since` 用；不寫 DB，重啟清空。
static LAST_READ: std::sync::Mutex<Option<std::collections::HashMap<String, std::time::Instant>>> = std::sync::Mutex::new(None);

/// 已送出、還可能在別的裝置上被讀掉的訊息類推播。每 (bot, 類別) 只留最新一則：同 tag 的通知在裝置上會互相覆蓋。
struct SentPush {
    seq: u64,
    tag: String,
    read: ReadTarget,
}

static SENT: std::sync::Mutex<Option<std::collections::HashMap<(String, MainKind), SentPush>>> = std::sync::Mutex::new(None);
static SENT_SEQ: std::sync::atomic::AtomicU64 = std::sync::atomic::AtomicU64::new(0);

const AUTH_THROTTLE: Duration = Duration::from_secs(3600);
const QUOTA_THROTTLE: Duration = Duration::from_secs(3600);

fn settings_path(dir: &Path) -> PathBuf {
    dir.join("push-settings.json")
}

/// 推播開關（`main_bots`／`other_bots`／`updates`／`reset_credits`／`auth`／`quota`／`schedules`／`ops`／`new_models`）；沒有檔案、沒有這個鍵或讀不懂＝開（預設開）。
pub(crate) fn setting_enabled(dir: &Path, key: &str) -> bool {
    std::fs::read_to_string(settings_path(dir)).ok().and_then(|t| serde_json::from_str::<Value>(&t).ok()).and_then(|v| v[key].as_bool()).unwrap_or(true)
}

pub(crate) fn main_bots_enabled(dir: &Path) -> bool {
    setting_enabled(dir, "main_bots")
}

/// 「其他 bot 需要回應時推播」開關；沒有檔案或讀不懂＝開（預設開）。
pub(crate) fn other_bots_enabled(dir: &Path) -> bool {
    setting_enabled(dir, "other_bots")
}

pub(crate) fn hosts_enabled(dir: &Path) -> bool {
    setting_enabled(dir, "hosts")
}

fn settings_json(dir: &Path) -> Value {
    json!({
        "main_bots": setting_enabled(dir, "main_bots"),
        "jev_filter": setting_enabled(dir, "jev_filter"),
        "hosts": setting_enabled(dir, "hosts"),
        "other_bots": setting_enabled(dir, "other_bots"),
        "updates": setting_enabled(dir, "updates"),
        "reset_credits": setting_enabled(dir, "reset_credits"),
        "auth": setting_enabled(dir, "auth"),
        "quota": setting_enabled(dir, "quota"),
        "schedules": setting_enabled(dir, "schedules"),
        "ops": setting_enabled(dir, "ops"),
        "new_models": setting_enabled(dir, "new_models"),
        "suppress_when_desktop_active": setting_enabled(dir, "suppress_when_desktop_active")
    })
}

/// 「排程等不到 bot 超時推播」開關；沒有檔案或讀不懂＝開（預設開）。
pub(crate) fn schedules_enabled(dir: &Path) -> bool {
    setting_enabled(dir, "schedules")
}

/// 「被登出／憑證失效時推播」開關；沒有檔案或讀不懂＝開（預設開）。
pub(crate) fn auth_enabled(dir: &Path) -> bool {
    std::fs::read_to_string(settings_path(dir))
        .ok()
        .and_then(|t| serde_json::from_str::<Value>(&t).ok())
        .and_then(|v| v["auth"].as_bool())
        .unwrap_or(true)
}

/// 「撞額度上限時推播」開關；沒有檔案或讀不懂＝開（預設開）。
pub(crate) fn quota_enabled(dir: &Path) -> bool {
    std::fs::read_to_string(settings_path(dir))
        .ok()
        .and_then(|t| serde_json::from_str::<Value>(&t).ok())
        .and_then(|v| v["quota"].as_bool())
        .unwrap_or(true)
}
#[derive(Clone, Debug)]
struct Presence {
    bot_id: Option<String>,
    visible: bool,
    /// 回報當下距離上次互動幾秒。
    idle_secs: u64,
    mobile: bool,
    received: std::time::Instant,
}

static PRESENCE: std::sync::Mutex<Option<std::collections::HashMap<String, Presence>>> = std::sync::Mutex::new(None);

fn record_presence(client: &str, p: Presence) {
    let mut g = PRESENCE.lock().unwrap_or_else(|e| e.into_inner());
    let map = g.get_or_insert_with(Default::default);
    map.retain(|_, v| v.received.elapsed() < PRESENCE_STALE * 4);
    if map.len() < 64 || map.contains_key(client) {
        map.insert(client.to_string(), p);
    }
}

/// 有任何一個網頁正看著這顆 bot（可見、選中、最近 60 秒有互動、回報沒過期）。
fn user_is_watching(bot_id: &str) -> bool {
    let g = PRESENCE.lock().unwrap_or_else(|e| e.into_inner());
    g.as_ref().is_some_and(|m| {
        m.values().any(|p| {
            p.visible && p.bot_id.as_deref() == Some(bot_id) && p.received.elapsed() < PRESENCE_STALE && p.idle_secs + p.received.elapsed().as_secs() <= PRESENCE_ACTIVE_SECS
        })
    })
}

/// 任一個網頁分頁可見、最近 60 秒有互動（系統警報與主機推播用：有人正盯著網頁就不推，網頁本身已有提示）。
fn user_is_present() -> bool {
    let g = PRESENCE.lock().unwrap_or_else(|e| e.into_inner());
    g.as_ref().is_some_and(|m| {
        m.values().any(|p| p.visible && p.received.elapsed() < PRESENCE_STALE && p.idle_secs + p.received.elapsed().as_secs() <= PRESENCE_ACTIVE_SECS)
    })
}

/// 任一手機版網頁正處於前景（可見且回報未逾期 90 秒；不要求選中同一顆 bot、不看 idle_secs）。
fn phone_in_foreground() -> bool {
    let g = PRESENCE.lock().unwrap_or_else(|e| e.into_inner());
    g.as_ref().is_some_and(|m| {
        m.values().any(|p| p.mobile && p.visible && p.received.elapsed() < PRESENCE_STALE)
    })
}

/// 任一個非手機版網頁可見、回報未過期、最近 [`DESKTOP_ACTIVE_SECS`] 內有互動（不看選中哪顆 bot）。
fn desktop_in_use() -> bool {
    let g = PRESENCE.lock().unwrap_or_else(|e| e.into_inner());
    g.as_ref().is_some_and(|m| {
        m.values().any(|p| !p.mobile && p.visible && p.received.elapsed() < PRESENCE_STALE && p.idle_secs + p.received.elapsed().as_secs() <= DESKTOP_ACTIVE_SECS)
    })
}

/// 桌面網頁使用中就不推訊息類與 bot 停止推播（開關 `suppress_when_desktop_active`，預設開；使用者 2026-11-30）。
fn desktop_suppresses(dir: &Path) -> bool {
    setting_enabled(dir, "suppress_when_desktop_active") && desktop_in_use()
}

#[cfg(test)]
fn clear_presence() {
    *PRESENCE.lock().unwrap() = None;
}

#[derive(Clone, Copy, PartialEq, Eq, Hash, Debug)]
enum MainKind {
    Done,
    Blocked,
}

/// 去重與節流的帳：同一個 key（回合 id／blocked 段落）只推一次，同 bot 同類 30 秒內只推一次。
#[derive(Default)]
pub(crate) struct MainNotifier {
    last_key: std::sync::Mutex<std::collections::HashMap<(String, MainKind), String>>,
    last_sent: std::sync::Mutex<std::collections::HashMap<(String, MainKind), std::time::Instant>>,
    blocked_open: std::sync::Mutex<std::collections::HashSet<String>>,
    episode: std::sync::atomic::AtomicU64,
    /// 已推過的更新通知 key（同版本只推一次）。
    updates_seen: std::sync::Mutex<std::collections::HashSet<String>>,
    /// 測試把它設 0；正式環境用 `BLOCKED_SETTLE`。
    settle: std::sync::Mutex<Option<Duration>>,
}

impl MainNotifier {
    /// 該不該送；順便把 key 記成「已處理」（被節流或被 presence 擋掉的也不補送）。
    fn admit(&self, bot_id: &str, kind: MainKind, key: &str, watching: bool) -> bool {
        let id = (bot_id.to_string(), kind);
        {
            let mut keys = self.last_key.lock().unwrap_or_else(|e| e.into_inner());
            if keys.get(&id).is_some_and(|k| k == key) {
                return false;
            }
            keys.insert(id.clone(), key.to_string());
        }
        if watching {
            return false;
        }
        let mut sent = self.last_sent.lock().unwrap_or_else(|e| e.into_inner());
        if sent.get(&id).is_some_and(|t| t.elapsed() < MAIN_THROTTLE) {
            return false;
        }
        sent.insert(id, std::time::Instant::now());
        true
    }

    fn release_throttle(&self, bot_id: &str, kind: MainKind) {
        self.last_sent.lock().unwrap_or_else(|e| e.into_inner()).remove(&(bot_id.to_string(), kind));
    }
}

/// 第一個非空行，截 80 字（以字元計）。
pub(crate) fn first_line(text: &str, max: usize) -> String {
    let line = text.lines().map(str::trim).find(|l| !l.is_empty()).unwrap_or("");
    let mut out: String = line.chars().filter(|c| !c.is_control()).take(max).collect();
    if line.chars().count() > max {
        out.push('…');
    }
    out
}

fn main_payload(bot_id: &str, bot_name: &str, project: &str, kind: MainKind, line: &str) -> Value {
    let body = match kind {
        MainKind::Done => if line.is_empty() { "回覆完成".to_string() } else { line.to_string() },
        MainKind::Blocked => if line.is_empty() { "需要你回應".to_string() } else { format!("需要你回應：{line}") },
    };
    let k = if kind == MainKind::Done { "done" } else { "blocked" };
    let title = if project.is_empty() { bot_name.to_string() } else { format!("{bot_name}（{project}）") };
    json!({"title": title, "body": body, "tag": format!("bot:{bot_id}:{k}"), "url": format!("/bots/{bot_id}")})
}

async fn send_main(
    app: &Arc<App>,
    n: &MainNotifier,
    bot: &crate::db::Bot,
    kind: MainKind,
    key: &str,
    read: ReadTarget,
    jev_check: Option<crate::judge::push_worth::Sample>,
    line: impl std::future::Future<Output = String>,
) {
    let desktop = desktop_suppresses(&app.data_dir);
    if desktop {
        tracing::debug!(bot = %bot.name, turn = %key, reason = "desktop_in_use", "web push: suppressed");
    }
    if !n.admit(&bot.id, kind, key, user_is_watching(&bot.id) || phone_in_foreground() || desktop) {
        return;
    }
    tokio::time::sleep(Duration::from_millis(READ_DELAY_MS.load(Ordering::Relaxed))).await;
    if is_read(app, &bot.id, &read).await || phone_in_foreground() {
        return;
    }
    if desktop_suppresses(&app.data_dir) {
        tracing::debug!(bot = %bot.name, turn = %key, reason = "desktop_in_use", "web push: suppressed");
        n.release_throttle(&bot.id, kind);
        return;
    }
    if let Some(sample) = jev_check {
        match crate::judge::push_worth::evaluate(app.as_ref(), &sample).await {
            Ok(Some(prob)) if !crate::judge::push_worth::should_notify_prob(prob) => {
                tracing::info!(bot = %bot.name, turn = %key, prob, "web push: suppressed by Jev (low-priority reply)");
                n.release_throttle(&bot.id, kind);
                return;
            }
            Ok(_) => {}
            Err(e) => {
                tracing::debug!(bot = %bot.name, turn = %key, error = %e, "web push: Jev filter failed, falling back to notify");
            }
        }
    }
    let project = crate::db::project(&app.db, &bot.project_id).await.ok().flatten().map(|p| p.label).unwrap_or_default();
    let payload = main_payload(&bot.id, &bot.name, &project, kind, &line.await);
    if is_read(app, &bot.id, &read).await || phone_in_foreground() {
        return;
    }
    if desktop_suppresses(&app.data_dir) {
        tracing::debug!(bot = %bot.name, turn = %key, reason = "desktop_in_use", "web push: suppressed");
        n.release_throttle(&bot.id, kind);
        return;
    }
    let seq = SENT_SEQ.fetch_add(1, Ordering::SeqCst) + 1;
    let tag = payload["tag"].as_str().unwrap_or_default().to_string();
    SENT.lock().unwrap_or_else(|e| e.into_inner()).get_or_insert_with(Default::default).insert((bot.id.clone(), kind), SentPush { seq, tag, read: read.clone() });
    let subject = app.cfg.get().await.server.push_subject.clone();
    let _ = tokio::time::timeout(Duration::from_secs(60), broadcast(&app.data_dir, subject.as_deref(), &payload)).await;
    if is_read(app, &bot.id, &read).await {
        close_sent(app, &bot.id, kind, seq).await;
    }
}

/// 已讀判斷：`Message` 看 `read_marks` 的標記是否已涵蓋那則訊息；`Since` 看這之後有沒有任何一端打開過這顆 bot。
async fn is_read(app: &Arc<App>, bot_id: &str, read: &ReadTarget) -> bool {
    match read {
        ReadTarget::Message(None) => false,
        ReadTarget::Message(Some(mid)) => crate::read_marks::covers(&app.db, bot_id, mid).await.unwrap_or(false),
        ReadTarget::Since(at) => LAST_READ.lock().unwrap_or_else(|e| e.into_inner()).as_ref().and_then(|m| m.get(bot_id)).is_some_and(|t| t >= at),
    }
}

/// 把仍是「最新」的那則已送出推播關掉（同 tag，裝置上的通知會被關）。`seq` 不符＝已被更新的一則取代，不動它。
async fn close_sent(app: &Arc<App>, bot_id: &str, kind: MainKind, seq: u64) {
    let tag = {
        let mut g = SENT.lock().unwrap_or_else(|e| e.into_inner());
        let map = g.get_or_insert_with(Default::default);
        match map.get(&(bot_id.to_string(), kind)) {
            Some(s) if s.seq == seq => {
                let tag = s.tag.clone();
                map.remove(&(bot_id.to_string(), kind));
                tag
            }
            _ => return,
        }
    };
    let subject = app.cfg.get().await.server.push_subject.clone();
    let _ = tokio::time::timeout(Duration::from_secs(60), broadcast(&app.data_dir, subject.as_deref(), &json!({"tag": tag, "close": true}))).await;
}

/// `POST /api/bots/{id}/read` 收到（任一端讀了）：記下時間，並在背景檢查已送出的推播，已讀的就關掉。
pub(crate) fn on_bot_read(app: &Arc<App>, bot_id: &str) {
    LAST_READ.lock().unwrap_or_else(|e| e.into_inner()).get_or_insert_with(Default::default).insert(bot_id.to_string(), std::time::Instant::now());
    let pending: Vec<(MainKind, u64, ReadTarget)> = SENT
        .lock()
        .unwrap_or_else(|e| e.into_inner())
        .as_ref()
        .map(|m| m.iter().filter(|((b, _), _)| b == bot_id).map(|((_, k), s)| (*k, s.seq, s.read.clone())).collect())
        .unwrap_or_default();
    if pending.is_empty() {
        return;
    }
    let (app, bot_id) = (app.clone(), bot_id.to_string());
    tokio::spawn(async move {
        for (kind, seq, read) in pending {
            if is_read(&app, &bot_id, &read).await {
                close_sent(&app, &bot_id, kind, seq).await;
            }
        }
    });
}

/// 回合最新的一則訊息（回覆；失敗回合沒有回覆時就是使用者那則）。
async fn newest_in_turn(app: &Arc<App>, turn_id: &str) -> Option<String> {
    sqlx::query_scalar("SELECT id FROM messages WHERE turn_id = ? ORDER BY rowid DESC LIMIT 1").bind(turn_id).fetch_optional(&app.db).await.ok().flatten()
}

/// 等譯文、等摘要各自的上限（毫秒）；測試會縮短。
static LINE_WAIT_MS: std::sync::atomic::AtomicU64 = std::sync::atomic::AtomicU64::new(20_000);

fn line_wait() -> Duration {
    Duration::from_millis(LINE_WAIT_MS.load(Ordering::Relaxed))
}

/// 推播內文（使用者 2026-11-10）：會被系統自動翻譯的（英文、自動翻譯開著）等譯文（上限 `line_wait`，逾時用原文）；
/// 之後一律是一句短的話：單行且 ≤ 40 字直接用，否則用同一個 claude_api 通道摘要成一句，失敗或功能關閉退回第一行截斷。
/// `id`：譯文快取的鍵（回覆用訊息 id，與網頁共用快取）。
async fn push_line(app: &Arc<App>, id: &str, text: &str) -> String {
    use crate::message_translate as mt;
    let raw = text;
    let text = text.trim();
    if text.is_empty() {
        return String::new();
    }
    let (master, state) = {
        let cfg = app.cfg.get().await;
        (cfg.claude_api.enabled, cfg.claude_use_state("message_translate"))
    };
    let on = master && state.as_ref().is_some_and(|s| s.enabled);
    let auto = on && state.as_ref().is_some_and(|s| s.auto == Some(true));
    let mut work = text.to_string();
    if auto && (mt::is_mostly_english(text) || crate::zh_convert::local_applies(text)) && text.chars().count() <= mt::MAX_CHARS {
        if let Ok(Ok(v)) = tokio::time::timeout(line_wait(), mt::translate(app, id, raw)).await {
            if let Some(t) = v["translation"].as_str().map(str::trim).filter(|t| !t.is_empty()) {
                work = t.to_string();
            }
        }
    }
    let nonblank = work.lines().filter(|l| !l.trim().is_empty()).count();
    if nonblank <= 1 && work.chars().count() <= SHORT_MAX_CHARS {
        return first_line(&work, BODY_MAX);
    }
    LONG_BODY.to_string()
}

async fn primary_bot(app: &Arc<App>, bot_id: &str) -> Option<crate::db::Bot> {
    crate::db::bot(&app.db, bot_id).await.ok().flatten().filter(|b| b.is_primary == 1)
}

/// 這一回合是使用者的訊息觸發的嗎：回合在一般佇列（不是 daemon 通知／別的 bot 轉來的），且帶著不是代發的 user 訊息。
/// daemon 通知（請求結果、後續、子 agent 完成）、hook 喚醒與背景任務自續（沒有 user 訊息）都不算。
async fn user_triggered(app: &Arc<App>, turn_id: &str) -> bool {
    sqlx::query_scalar::<_, bool>("SELECT EXISTS(SELECT 1 FROM turns t WHERE t.id = ? AND t.queue_class = 'user' AND EXISTS(SELECT 1 FROM messages m WHERE m.turn_id = t.id AND m.role = 'user' AND m.relay_from IS NULL))")
        .bind(turn_id)
        .fetch_one(&app.db)
        .await
        .unwrap_or(false)
}

/// CLI 內建、不產生實質工作的斜線指令（claude／codex／grok 共通或常見）：壓縮、清空、換設定、看狀態、登入登出…。
/// 使用者自己下的這類指令結束時沒有「回覆」可讀，不推播（2026-11-13）。技能與自訂指令（`/review`、`/simplify`、`/init`…）
/// 會交給模型做事，不在這份名單裡，照舊通知。
const BUILTIN_SLASH: &[&str] = &[
    "compact", "clear", "reset", "new", "context", "cost", "usage", "stats", "status", "help", "model", "effort", "fast", "login", "logout", "config", "settings", "doctor",
    "memory", "resume", "continue", "rewind", "theme", "vim", "permissions", "mcp", "agents", "hooks", "ide", "export", "copy", "rename", "color", "add-dir", "statusline",
    "terminal-setup", "release-notes", "bug", "feedback", "exit", "quit", "keybindings", "output-style", "privacy-settings", "upgrade", "plan", "diff", "mention", "approvals",
    "skills", "plugin", "plugins", "apps", "title", "personality", "experimental",
];

/// `text` 是不是 CLI 內建指令（`/compact`、`/compact 保留 X`、`/clear`）。路徑（`/home/x`）與技能名不算。
pub(crate) fn is_builtin_slash(text: &str) -> bool {
    let t = text.trim();
    let Some(rest) = t.strip_prefix('/') else { return false };
    let word = rest.split_whitespace().next().unwrap_or("");
    !word.is_empty() && BUILTIN_SLASH.contains(&word.to_ascii_lowercase().as_str())
}

/// 這一回合是「CLI 內建指令／壓縮」造成的嗎：使用者本人那則 user 訊息是內建指令，或回合裡有壓縮說明（自動壓縮、閒置壓縮收掉的空回合）。
/// 這種回合結束（含沒收到 Stop 被備援標失敗）都不推播。
async fn builtin_command_turn(app: &Arc<App>, turn_id: &str) -> bool {
    let users: Vec<String> = sqlx::query_scalar("SELECT content FROM messages WHERE turn_id = ? AND role = 'user' AND relay_from IS NULL").bind(turn_id).fetch_all(&app.db).await.unwrap_or_default();
    if users.iter().any(|c| is_builtin_slash(c)) {
        return true;
    }
    let sql = format!("SELECT EXISTS(SELECT 1 FROM messages WHERE turn_id = ? AND role = 'system' AND {})", am_base::cache_clock::any_compact_note_sql("content"));
    sqlx::query_scalar::<_, bool>(&sql).bind(turn_id).fetch_one(&app.db).await.unwrap_or(false)
}

async fn on_turn_done(app: &Arc<App>, n: &MainNotifier, bot_id: &str, turn_id: &str, failed: bool) {
    if !main_bots_enabled(&app.data_dir) || load_subs(&app.data_dir).is_empty() {
        return;
    }
    let Some(bot) = primary_bot(app, bot_id).await else { return };
    if builtin_command_turn(app, turn_id).await {
        return;
    }
    if failed {
        let read = ReadTarget::Message(newest_in_turn(app, turn_id).await);
        send_main(app, n, &bot, MainKind::Done, turn_id, read, None, async { "回合失敗".to_string() }).await;
        return;
    }
    if !user_triggered(app, turn_id).await {
        return;
    }
    let reply: Option<(String, String)> = sqlx::query_as(&format!("SELECT m.id, m.content FROM messages m WHERE m.turn_id = ? AND m.role = 'assistant' {}", am_base::db::predicates::TURN_REPLY_ORDER_SQL))
        .bind(turn_id)
        .fetch_optional(&app.db)
        .await
        .ok()
        .flatten();
    let (mid, text) = reply.unwrap_or_default();
    let jev_check = if !text.trim().is_empty() && setting_enabled(&app.data_dir, "jev_filter") {
        let user_prompt: String = sqlx::query_scalar("SELECT content FROM messages WHERE turn_id = ? AND role = 'user' AND relay_from IS NULL ORDER BY rowid DESC LIMIT 1")
            .bind(turn_id)
            .fetch_optional(&app.db)
            .await
            .ok()
            .flatten()
            .unwrap_or_default();
        Some(crate::judge::push_worth::Sample {
            bot_id: bot.id.clone(),
            project_id: bot.project_id.clone(),
            kind: bot.kind.clone(),
            turn_id: turn_id.to_string(),
            user_prompt,
            reply: text.clone(),
        })
    } else {
        None
    };
    let read = ReadTarget::Message(newest_in_turn(app, turn_id).await);
    send_main(app, n, &bot, MainKind::Done, turn_id, read, jev_check, async { push_line(app, &mid, &text).await }).await;
}

fn is_other_top_level_bot(b: &crate::db::Bot) -> bool {
    b.deleted_at.is_none()
        && b.is_primary != 1
        && b.managed_by != "child"
        && b.parent_bot_id.as_deref().is_none_or(|p| p.trim().is_empty())
        && b.role.as_deref() != Some("scheduler")
}

async fn blocked_line(app: &Arc<App>, bot_id: &str, run_id: &str) -> String {
    use axum::extract::Path;
    let mut text = String::new();
    if let Ok(Json(v)) = crate::runners::pending_question::get_pending_question(State(app.clone()), Path(bot_id.to_string())).await {
        if let Some(q) = v["questions"][0]["question"].as_str() {
            text = q.to_string();
        }
    }
    if text.trim().is_empty() {
        text = crate::blocked_reason::of(run_id).map(|r| r.text).unwrap_or_default();
    }
    push_line(app, "push-blocked", &text).await
}

/// 需要回應推播的對象：主力 bot 受 `main_bots` 管；其他頂層 bot（非子 agent、非排程專屬）受 `other_bots` 管。
fn blocked_notify_enabled(dir: &Path, b: &crate::db::Bot) -> bool {
    if b.is_primary == 1 {
        main_bots_enabled(dir)
    } else {
        is_other_top_level_bot(b) && other_bots_enabled(dir)
    }
}

async fn on_blocked(app: Arc<App>, n: Arc<MainNotifier>, bot_id: String, episode: u64, opened: std::time::Instant) {
    let settle = n.settle.lock().unwrap_or_else(|e| e.into_inner()).unwrap_or(BLOCKED_SETTLE);
    tokio::time::sleep(settle).await;
    if load_subs(&app.data_dir).is_empty() {
        return;
    }
    let Some(bot) = crate::db::bot(&app.db, &bot_id).await.ok().flatten() else { return };
    if !blocked_notify_enabled(&app.data_dir, &bot) {
        return;
    }
    let Some(run) = crate::db::active_run(&app.db, &bot_id).await.ok().flatten() else { return };
    if run.agent_status != "blocked" {
        return;
    }
    send_main(&app, &n, &bot, MainKind::Blocked, &format!("{}:{episode}", run.id), ReadTarget::Since(opened), None, blocked_line(&app, &bot_id, &run.id)).await;
}

pub(crate) async fn handle_event(app: &Arc<App>, n: &Arc<MainNotifier>, ev: &crate::state::WsEvent) {
    match ev.kind.as_str() {
        "turn_updated" => {
            let status = ev.data["turn"]["status"].as_str().unwrap_or("");
            if !matches!(status, "completed" | "completed_fallback" | "failed") {
                return;
            }
            if let (Some(bot_id), Some(turn_id)) = (ev.data["bot_id"].as_str(), ev.data["turn"]["id"].as_str()) {
                on_turn_done(app, n, bot_id, turn_id, status == "failed").await;
            }
        }
        "bot_status" => {
            let Some(bot_id) = ev.data["bot_id"].as_str() else { return };
            if ev.data["run"]["agent_status"].as_str() == Some("blocked") {
                let first = n.blocked_open.lock().unwrap_or_else(|e| e.into_inner()).insert(bot_id.to_string());
                if first {
                    let episode = n.episode.fetch_add(1, Ordering::SeqCst) + 1;
                    tokio::spawn(on_blocked(app.clone(), n.clone(), bot_id.to_string(), episode, std::time::Instant::now()));
                }
            } else {
                n.blocked_open.lock().unwrap_or_else(|e| e.into_inner()).remove(bot_id);
            }
        }
        "upstream_update" | "cli_update_done" => {
            if !setting_enabled(&app.data_dir, "updates") {
                return;
            }
            if let Some((key, payload)) = update_notice(&ev.kind, &ev.data) {
                if n.updates_seen.lock().unwrap_or_else(|e| e.into_inner()).insert(key) {
                    send_plain(app, payload).await;
                }
            }
        }
        _ => {}
    }
}

/// 啟動時呼叫一次：訂閱事件流，主力 bot 回合做完／需要回應就推播。
pub fn spawn_main_notifier(app: Arc<App>) {
    let mut rx = app.subscribe();
    let n = Arc::new(MainNotifier::default());
    tokio::spawn(async move {
        loop {
            match rx.recv().await {
                Ok(ev) if ev.kind == "turn_updated" => {
                    let (app, n) = (app.clone(), n.clone());
                    tokio::spawn(async move { handle_event(&app, &n, &ev).await });
                }
                Ok(ev) => handle_event(&app, &n, &ev).await,
                Err(tokio::sync::broadcast::error::RecvError::Lagged(_)) => continue,
                Err(_) => break,
            }
        }
    });
}

const INCIDENT_THROTTLE: Duration = Duration::from_secs(30);

#[derive(Default)]
pub(crate) struct IncidentNotifier {
    /// 已經推過「故障開立（open）」的 incident id，供 resolve 時判定是否補推「已恢復」（同 incident 只推一次）。
    pushed_open: std::sync::Mutex<std::collections::HashSet<String>>,
    /// resource（主機名或 bot_id）上一次推播時間，用於合理節流（30 秒內不重複洗版）。
    last_sent: std::sync::Mutex<std::collections::HashMap<String, std::time::Instant>>,
}

impl IncidentNotifier {
    /// 檢查是否可開立：如果此 incident_id 已經推過，或者該 resource 仍在節流窗口內，則略過。
    fn admit_open(&self, incident_id: &str, resource: &str) -> bool {
        let mut open = self.pushed_open.lock().unwrap_or_else(|e| e.into_inner());
        if open.contains(incident_id) {
            return false;
        }
        let mut sent = self.last_sent.lock().unwrap_or_else(|e| e.into_inner());
        if sent.get(resource).is_some_and(|t| t.elapsed() < INCIDENT_THROTTLE) {
            return false;
        }
        open.insert(incident_id.to_string());
        sent.insert(resource.to_string(), std::time::Instant::now());
        true
    }

    /// 檢查是否可恢復：同 incident 只推一次，且先前必須確實有推過 open 告警。
    fn admit_resolve(&self, incident_id: &str, resource: &str) -> bool {
        let mut open = self.pushed_open.lock().unwrap_or_else(|e| e.into_inner());
        if !open.remove(incident_id) {
            return false;
        }
        let mut sent = self.last_sent.lock().unwrap_or_else(|e| e.into_inner());
        sent.insert(resource.to_string(), std::time::Instant::now());
        true
    }
}

pub(crate) fn spawn_broadcast(app: &Arc<App>, payload: Value) {
    let app = app.clone();
    tokio::spawn(async move {
        if load_subs(&app.data_dir).is_empty() {
            return;
        }
        let subject = app.cfg.get().await.server.push_subject.clone();
        let _ = tokio::time::timeout(Duration::from_secs(60), broadcast(&app.data_dir, subject.as_deref(), &payload)).await;
    });
}

pub(crate) async fn handle_incident(
    app: &Arc<App>,
    notifier: &Arc<IncidentNotifier>,
    inc: &Value,
) -> bool {
    if !hosts_enabled(&app.data_dir) {
        return false;
    }
    let Some(kind) = inc.get("kind").and_then(Value::as_str) else { return false };
    let Some(resource) = inc.get("resource").and_then(Value::as_str) else { return false };
    let Some(status) = inc.get("status").and_then(Value::as_str) else { return false };
    let incident_id = inc.get("id").and_then(Value::as_str).unwrap_or(resource);

    match kind {
        "host_disconnected" => {
            if status == "open" {
                if user_is_present() || phone_in_foreground() {
                    return false;
                }
                if !notifier.admit_open(incident_id, resource) {
                    return false;
                }
                let affected = crate::db::live_bots_on_host(&app.db, resource)
                    .await
                    .unwrap_or_default()
                    .len();
                let body = if affected > 0 {
                    format!("{resource} 已斷線（{affected} 顆 bot 受影響）")
                } else {
                    format!("{resource} 已斷線")
                };
                let payload = json!({
                    "title": format!("主機 {resource}"),
                    "body": body,
                    "tag": format!("host:{resource}"),
                    "url": "/hosts",
                });
                spawn_broadcast(app, payload);
                true
            } else if status == "resolved" {
                if !notifier.admit_resolve(incident_id, resource) {
                    return false;
                }
                let payload = json!({
                    "title": format!("主機 {resource}"),
                    "body": format!("{resource} 已恢復"),
                    "tag": format!("host:{resource}"),
                    "url": "/hosts",
                });
                spawn_broadcast(app, payload);
                true
            } else {
                false
            }
        }
        "bot_stopped" => {
            if let Ok(Some(bot)) = crate::db::bot(&app.db, resource).await {
                if bot.managed_by == "child" || bot.parent_bot_id.is_some() {
                    return false;
                }
            }
            if user_is_watching(resource) || phone_in_foreground() {
                return false;
            }
            if desktop_suppresses(&app.data_dir) {
                tracing::debug!(bot = %resource, reason = "desktop_in_use", "web push: bot_stopped suppressed");
                return false;
            }
            let name = inc.pointer("/detail/name")
                .and_then(Value::as_str)
                .unwrap_or(resource);
            if status == "open" {
                if !notifier.admit_open(incident_id, resource) {
                    return false;
                }
                let payload = json!({
                    "title": name,
                    "body": format!("{name} 已停止（自動補開失敗）"),
                    "tag": format!("bot:{resource}"),
                    "url": format!("/bots/{resource}"),
                });
                spawn_broadcast(app, payload);
                true
            } else if status == "resolved" {
                if !notifier.admit_resolve(incident_id, resource) {
                    return false;
                }
                let payload = json!({
                    "title": name,
                    "body": format!("{name} 已恢復"),
                    "tag": format!("bot:{resource}"),
                    "url": format!("/bots/{resource}"),
                });
                spawn_broadcast(app, payload);
                true
            } else {
                false
            }
        }
        _ => false,
    }
}

pub(crate) async fn handle_incident_event(app: &Arc<App>, notifier: &Arc<IncidentNotifier>, ev: &crate::state::WsEvent) {
    if ev.kind == "supervisor_changed" {
        if let Some(inc) = ev.data.get("incident") {
            handle_incident(app, notifier, inc).await;
        }
    }
}

/// 啟動時呼叫一次：訂閱事件流，監聽 incident 開立與恢復並送出推播。
pub fn spawn_incident_notifier(app: Arc<App>) {
    let mut rx = app.subscribe();
    let notifier = Arc::new(IncidentNotifier::default());
    tokio::spawn(async move {
        loop {
            match rx.recv().await {
                Ok(ev) => handle_incident_event(&app, &notifier, &ev).await,
                Err(tokio::sync::broadcast::error::RecvError::Lagged(_)) => continue,
                Err(_) => break,
            }
        }
    });
}

/// 不是 bot 的通用通知：標題固定 AG Man 以外的短標題＋內文。
fn plain_payload(title: &str, body: &str, tag: &str, url: &str) -> Value {
    json!({"title": title, "body": body, "tag": tag, "url": url})
}

pub(crate) async fn send_plain(app: &Arc<App>, payload: Value) {
    if load_subs(&app.data_dir).is_empty() {
        return;
    }
    let subject = app.cfg.get().await.server.push_subject.clone();
    let _ = tokio::time::timeout(Duration::from_secs(60), broadcast(&app.data_dir, subject.as_deref(), &payload)).await;
}

fn kind_label(kind: &str) -> String {
    match kind {
        "herdr" => "herdr".to_string(),
        k => format!("{k} CLI"),
    }
}

/// 更新類事件 → 通知內容（沒有要通知就 ）。key 用來同版本只推一次。
pub(crate) fn update_notice(kind: &str, data: &Value) -> Option<(String, Value)> {
    match kind {
        "upstream_update" if data["notify"] == "update" => {
            let k = data["kind"].as_str()?;
            let v = data["latest_version"].as_str()?;
            Some((format!("upstream:{k}:{v}"), plain_payload("有新版", &format!("{} 有新版 {v}", kind_label(k)), &format!("update:{k}"), "/")))
        }
        "upstream_update" if data["notify"] == "error" && data["auto_update"] == true => {
            let k = data["kind"].as_str()?;
            let h = data["host"].as_str().unwrap_or("local");
            let text = data["text"].as_str().unwrap_or("自動更新失敗");
            Some((format!("auto_update_error:{h}:{k}"), plain_payload("自動更新失敗", text, &format!("auto_update_error:{h}:{k}"), "/")))
        }
        "cli_update_done" if data["ok"] == true => {
            let k = data["kind"].as_str()?;
            let v = data["target_version"].as_str()?;
            let h = data["host"].as_str().unwrap_or("local");
            Some((format!("installed:{h}:{k}:{v}"), plain_payload("已更新", &format!("{} 已更新到 {v}", kind_label(k)), &format!("updated:{k}"), "/")))
        }
        _ => None,
    }
}

#[derive(Default)]
pub(crate) struct AuthQuotaNotifier {
    auth_sent: std::sync::Mutex<std::collections::HashMap<(String, String, String), std::time::Instant>>,
    quota_sent: std::sync::Mutex<std::collections::HashMap<(String, Option<String>), (Option<String>, std::time::Instant)>>,
    login_expiry_sent: std::sync::Mutex<std::collections::HashMap<(String, String), &'static str>>,
}

static NOTIFIER: std::sync::OnceLock<AuthQuotaNotifier> = std::sync::OnceLock::new();

fn notifier() -> &'static AuthQuotaNotifier {
    NOTIFIER.get_or_init(Default::default)
}

#[cfg(test)]
pub(crate) fn clear_notifier() {
    let n = notifier();
    n.auth_sent.lock().unwrap().clear();
    n.quota_sent.lock().unwrap().clear();
    n.login_expiry_sent.lock().unwrap().clear();
}

impl AuthQuotaNotifier {
    fn admit_auth(&self, host: &str, kind: &str, identity: &str) -> bool {
        let key = (host.to_string(), kind.to_string(), identity.to_string());
        let mut g = self.auth_sent.lock().unwrap_or_else(|e| e.into_inner());
        if let Some(prev) = g.get(&key) {
            if prev.elapsed() < AUTH_THROTTLE {
                return false;
            }
        }
        g.insert(key, std::time::Instant::now());
        true
    }

    fn clear_auth(&self, host: &str, kind: &str, identity: &str) {
        let key = (host.to_string(), kind.to_string(), identity.to_string());
        let mut g = self.auth_sent.lock().unwrap_or_else(|e| e.into_inner());
        g.remove(&key);
    }

    fn admit_quota(&self, quota_key: &str, bucket: Option<&str>, until: Option<&str>) -> bool {
        let key = (quota_key.to_string(), bucket.map(String::from));
        let mut g = self.quota_sent.lock().unwrap_or_else(|e| e.into_inner());
        if let Some((prev_until, prev_time)) = g.get(&key) {
            if let Some(u) = until {
                if prev_until.as_deref() == Some(u) && prev_time.elapsed() < QUOTA_THROTTLE {
                    return false;
                }
            } else if prev_time.elapsed() < QUOTA_THROTTLE {
                return false;
            }
        }
        g.insert(key, (until.map(String::from), std::time::Instant::now()));
        true
    }

    fn clear_quota(&self, quota_key: &str) {
        let mut g = self.quota_sent.lock().unwrap_or_else(|e| e.into_inner());
        g.retain(|(k, _), _| k != quota_key);
    }

    fn admit_login_expiry(&self, host: &str, account: &str, stage: &'static str) -> bool {
        let key = (host.to_string(), account.to_string());
        let mut g = self.login_expiry_sent.lock().unwrap_or_else(|e| e.into_inner());
        if g.get(&key).copied() == Some(stage) {
            return false;
        }
        g.insert(key, stage);
        true
    }

    fn clear_login_expiry(&self, host: &str, account: &str) {
        let mut g = self.login_expiry_sent.lock().unwrap_or_else(|e| e.into_inner());
        g.remove(&(host.to_string(), account.to_string()));
    }

    /// 已經記下、但最後沒有送出（手機前景抑制）的這一次：把 stage 收回，下一輪重新整理時才會再判一次。
    fn forget_login_expiry(&self, host: &str, account: &str, stage: &'static str) {
        let key = (host.to_string(), account.to_string());
        let mut g = self.login_expiry_sent.lock().unwrap_or_else(|e| e.into_inner());
        if g.get(&key).copied() == Some(stage) {
            g.remove(&key);
        }
    }
}

/// 手機正在前景時這一次不收（也不記 stage）；其餘照舊去重。
fn login_expiry_admitted(foreground: bool, n: &AuthQuotaNotifier, host: &str, account: &str, stage: &'static str) -> bool {
    !foreground && n.admit_login_expiry(host, account, stage)
}

pub(crate) fn clear_auth_push(host: &str, kind: &str, identity: &str) {
    notifier().clear_auth(host, kind, identity);
}

pub(crate) fn clear_auth_push_all_kinds(host: &str, identity: &str) {
    let mut g = notifier().auth_sent.lock().unwrap_or_else(|e| e.into_inner());
    g.retain(|(h, _, i), _| h != host || i != identity);
}

pub(crate) fn clear_quota_push(quota_key: &str) {
    notifier().clear_quota(quota_key);
}

pub(crate) fn clear_login_expiry_push(host: &str, account: &str) {
    notifier().clear_login_expiry(host, account);
}

pub(crate) fn spawn_login_expiry_push(app: &Arc<App>, host: &str, account: &str, stage: &'static str, expires_at_ms: i64) {
    if !auth_enabled(&app.data_dir) {
        return;
    }
    if !login_expiry_admitted(phone_in_foreground(), notifier(), host, account, stage) {
        return;
    }
    let (app, host, account) = (app.clone(), host.to_string(), account.to_string());
    tokio::spawn(async move {
        if load_subs(&app.data_dir).is_empty() {
            return;
        }
        let where_label = if host == crate::config::LOCAL_HOST { "本機" } else { host.as_str() };
        let (title, body) = if stage == "expired" {
            (
                "Claude 登入已過期",
                format!("{account}（{where_label}）的 Claude 登入已過期，請重新登入"),
            )
        } else {
            let formatted = chrono::DateTime::from_timestamp_millis(expires_at_ms)
                .map(|dt| {
                    let offset = chrono::FixedOffset::east_opt(8 * 3600).unwrap();
                    dt.with_timezone(&offset).format("%m/%d %H:%M (+8)").to_string()
                })
                .unwrap_or_else(|| "即將".to_string());
            (
                "Claude 登入即將到期",
                format!("{account}（{where_label}）的 Claude 登入將於 {formatted} 到期"),
            )
        };
        let payload = plain_payload(title, &body, &format!("claude_expiry:{host}:{account}:{stage}"), "/");
        if phone_in_foreground() {
            notifier().forget_login_expiry(&host, &account, stage);
            return;
        }
        let subject = app.cfg.get().await.server.push_subject.clone();
        let _ = tokio::time::timeout(Duration::from_secs(60), broadcast(&app.data_dir, subject.as_deref(), &payload)).await;
    });
}

pub(crate) fn spawn_agy_kickstart_push(app: &Arc<App>, title: &str, body: &str, tag: &str) {
    if !auth_enabled(&app.data_dir) {
        return;
    }
    let (app, title, body, tag) = (app.clone(), title.to_string(), body.to_string(), tag.to_string());
    tokio::spawn(async move {
        if load_subs(&app.data_dir).is_empty() || phone_in_foreground() {
            return;
        }
        let payload = plain_payload(&title, &body, &tag, "/");
        let subject = app.cfg.get().await.server.push_subject.clone();
        let _ = tokio::time::timeout(Duration::from_secs(60), broadcast(&app.data_dir, subject.as_deref(), &payload)).await;
    });
}

fn model_of_bucket(bucket: &str) -> Option<&'static str> {
    match bucket {
        "fable" => Some("fable"),
        "opus" => Some("opus"),
        "sonnet" => Some("sonnet"),        _ => None,
    }
}

/// daemon 換版：記下上次啟動的 build，不同就是剛換版（第一次沒有紀錄回 false）。不推播。
pub(crate) fn build_changed(dir: &Path, sha: &str) -> bool {
    let path = dir.join("push-last-build");
    let prev = std::fs::read_to_string(&path).ok().map(|t| t.trim().to_string());
    if prev.as_deref() != Some(sha) {
        let _ = write_private(&path, sha.as_bytes());
    }
    prev.is_some_and(|p| !p.is_empty() && p != sha)
}

/// 額度格是不是用完了（同前端 `exhaustionMarker`）：回事件標記，同一次耗盡不變。
pub(crate) fn exhaustion_marker(cell: &Value, now: chrono::DateTime<chrono::Utc>) -> Option<String> {
    let later = |t: &Value| t.as_str().and_then(|s| chrono::DateTime::parse_from_rfc3339(s).ok()).is_some_and(|d| d > now);
    let hit = &cell["limit_hit"];
    if hit.is_object() && (hit["until"].is_null() || later(&hit["until"])) {
        return Some(format!("hit:{}", hit["at"].as_str().unwrap_or("")));
    }
    for name in ["five_hour", "seven_day"] {
        let w = &cell[name];
        let used_up = w["used_pct"].as_f64().is_some_and(|p| p > 99.9);
        if used_up && later(&w["resets_at"]) {
            return Some(format!("win:{name}:{}", w["resets_at"].as_str().unwrap_or("")));
        }
    }
    None
}

#[derive(Debug, PartialEq)]
pub(crate) struct ResetOffer {
    pub id: String,
    pub key: String,
    pub available: i64,
    pub held: Vec<String>,
}

/// 額度快照（`/api/quota` 的 `kinds`）→ 目前用完且有券的 codex 帳號。
pub(crate) fn reset_offers(snap: &Value, now: chrono::DateTime<chrono::Utc>) -> Vec<ResetOffer> {
    let mut out = Vec::new();
    let Some(kinds) = snap["kinds"].as_object() else { return out };
    for (key, cell) in kinds {
        let kind = key.rsplit('/').next().unwrap_or("").split(':').next().unwrap_or("");
        let available = cell["reset_credits"]["available"].as_i64().unwrap_or(0);
        if kind != "codex" || cell["stale"] == true || available <= 0 {
            continue;
        }
        let Some(marker) = exhaustion_marker(cell, now) else { continue };
        let held = cell["held_bots"].as_array().map(|a| a.iter().filter_map(|v| v.as_str().map(String::from)).collect()).unwrap_or_default();
        out.push(ResetOffer { id: format!("{key}|{marker}"), key: key.clone(), available, held });
    }
    out
}

fn reset_payload(o: &ResetOffer) -> Value {
    let held = if o.held.is_empty() { String::new() } else { format!("（影響：{}）", o.held.join("、")) };
    let key_enc: String = o.key.bytes().map(|b| if b.is_ascii_alphanumeric() || b"-_.~".contains(&b) { (b as char).to_string() } else { format!("%{b:02X}") }).collect();
    plain_payload("額度用完", &format!("codex 額度用完，有 {} 張重置券可用{held}", o.available), &format!("reset:{}", o.key), &format!("/?reset_offer={key_enc}"))
}

/// 已通知過的耗盡事件（持久化，7 天後清掉）。只通知，絕不兌換。
fn load_reset_seen(dir: &Path) -> std::collections::HashMap<String, i64> {
    std::fs::read_to_string(dir.join("push-reset-seen.json")).ok().and_then(|t| serde_json::from_str(&t).ok()).unwrap_or_default()
}

pub(crate) async fn scan_reset_credits(app: &Arc<App>, snap: &Value, now: chrono::DateTime<chrono::Utc>) -> usize {
    if !setting_enabled(&app.data_dir, "reset_credits") {
        return 0;
    }
    let mut seen = load_reset_seen(&app.data_dir);
    let ts = now.timestamp();
    seen.retain(|_, at| ts - *at < 7 * 86400);
    let snoozed = crate::reset_offer_snooze::load(&app.data_dir, now);
    let fresh: Vec<ResetOffer> = reset_offers(snap, now).into_iter().filter(|o| !snoozed.contains_key(&o.key) && !seen.contains_key(&o.id)).collect();
    if fresh.is_empty() {
        return 0;
    }
    for o in &fresh {
        seen.insert(o.id.clone(), ts);
    }
    let _ = write_private(&app.data_dir.join("push-reset-seen.json"), serde_json::to_string(&seen).unwrap_or_default().as_bytes());
    for o in &fresh {
        send_plain(app, reset_payload(o)).await;
    }
    fresh.len()
}

/// 啟動時呼叫：每分鐘看一次額度，用完且有重置券就推一次；另在 daemon 換版後推一次。
pub fn spawn_extra_notifiers(app: Arc<App>) {
    let observed = app.clone();
    crate::supervisor_inbox::set_inbox_observer(Box::new(move |_key, kind, payload| spawn_system_alert(&observed, kind, payload)));
    let _ = build_changed(&app.data_dir, crate::build_info::BUILD_SHA);
    crate::background_loop::spawn_periodic(&app, "new model scan", crate::runners::new_models::SCAN_EVERY, crate::runners::new_models::SCAN_FIRST, |app| async move {
        crate::runners::new_models::run(&app).await;
    });
    crate::background_loop::spawn_periodic(&app, "reset credit push", Duration::from_secs(60), Duration::from_secs(30), |app| async move {
        let mut snap = crate::quota::snapshot(&app).await;
        crate::runners::reset_credit::annotate_held_bots(&app, &mut snap).await;
        scan_reset_credits(&app, &snap, chrono::Utc::now()).await;
    });
}

pub(crate) async fn query_affected_bots(
    db: &sqlx::SqlitePool,
    host: &str,
    kind: &str,
    identity: Option<&str>,
    bucket: Option<&str>,
) -> Vec<(String, String)> {
    let id_str = identity.unwrap_or("").trim();
    let is_default = id_str.is_empty() || matches!(id_str, "cc0" | "co0" | "ag0" | "agy");
    let rows: Vec<(String, String, Option<String>)> = if is_default {
        sqlx::query_as::<_, (String, String, Option<String>)>(
            "SELECT b.id, b.name, b.model FROM bots b
             JOIN projects p ON p.id = b.project_id
             WHERE b.deleted_at IS NULL
               AND p.host = ?
               AND b.kind = ?
               AND (
                 b.identity IS NULL OR TRIM(b.identity) = '' OR b.identity IN ('cc0', 'co0', 'ag0', 'agy') OR b.identity = ?
                 OR EXISTS (
                   SELECT 1 FROM runs r
                   WHERE r.bot_id = b.id
                     AND r.state IN ('starting', 'running', 'stopping')
                     AND (r.runtime_identity = ? OR (r.runtime_identity IS NULL AND (? IN ('cc0', 'co0', 'ag0', 'agy') OR ? = '')))
                 )
               )
             ORDER BY b.is_primary DESC, b.name ASC",
        )
        .bind(host)
        .bind(kind)
        .bind(id_str)
        .bind(id_str)
        .bind(id_str)
        .bind(id_str)
        .fetch_all(db)
        .await
        .unwrap_or_default()
    } else {
        sqlx::query_as::<_, (String, String, Option<String>)>(
            "SELECT b.id, b.name, b.model FROM bots b
             JOIN projects p ON p.id = b.project_id
             WHERE b.deleted_at IS NULL
               AND p.host = ?
               AND b.kind = ?
               AND (
                 b.identity = ?
                 OR EXISTS (
                   SELECT 1 FROM runs r
                   WHERE r.bot_id = b.id
                     AND r.state IN ('starting', 'running', 'stopping')
                     AND r.runtime_identity = ?
                 )
               )
             ORDER BY b.is_primary DESC, b.name ASC",
        )
        .bind(host)
        .bind(kind)
        .bind(id_str)
        .bind(id_str)
        .fetch_all(db)
        .await
        .unwrap_or_default()
    };

    if let Some(family) = bucket.and_then(model_of_bucket) {
        let filtered: Vec<(String, String)> = rows
            .iter()
            .filter(|(_, _, m)| m.as_deref().map(|s| s.to_ascii_lowercase().contains(family)).unwrap_or(false))
            .map(|(id, name, _)| (id.clone(), name.clone()))
            .collect();
        if !filtered.is_empty() {
            return filtered;
        }
    }
    rows.into_iter().map(|(id, name, _)| (id, name)).collect()
}

pub(crate) fn format_auth_payload(
    host: &str,
    kind: &str,
    identity: &str,
    bot_ids: &[String],
    bot_names: &[String],
) -> Value {
    let identity = match identity.trim() {
        "" | "agy" if kind == "agy" => crate::tools::AGY_DEFAULT_IDENTITY,
        other => other,
    };
    let ident_label = if identity.is_empty() {
        if host == crate::config::LOCAL_HOST {
            kind.to_string()
        } else {
            format!("{kind}（{host}）")
        }
    } else {
        if host == crate::config::LOCAL_HOST {
            format!("{kind} {identity}")
        } else {
            format!("{kind} {identity}（{host}）")
        }
    };
    let title = if ident_label.ends_with('）') {
        format!("{ident_label}被登出")
    } else {
        format!("{ident_label} 被登出")
    };
    let count = bot_names.len();
    let body = if count == 0 {
        "需重新登入".to_string()
    } else if count == 1 {
        format!("{} 受影響，需重新登入", bot_names[0])
    } else if count == 2 {
        format!("{}、{} 共 2 顆 bot 受影響，需重新登入", bot_names[0], bot_names[1])
    } else {
        format!("{}… 共 {} 顆 bot 受影響，需重新登入", bot_names[..2].join("、"), count)
    };
    let url = if let Some(first_id) = bot_ids.first() {
        format!("/bots/{first_id}")
    } else if host != crate::config::LOCAL_HOST {
        format!("/?host={host}")
    } else {
        "/".to_string()
    };
    let tag = format!("auth:{host}:{kind}:{identity}");
    json!({
        "title": title,
        "body": body,
        "tag": tag,
        "url": url,
    })
}

pub(crate) fn format_reset_time(until_iso: &str) -> Option<String> {
    let dt = chrono::DateTime::parse_from_rfc3339(until_iso).ok()?;
    let local = dt.with_timezone(&chrono::Local);
    let now = chrono::Local::now();
    if local.date_naive() == now.date_naive() {
        Some(format!("{} 重置", local.format("%H:%M")))
    } else {
        Some(format!("{} 重置", local.format("%m/%d %H:%M")))
    }
}

pub(crate) fn format_quota_payload(
    host: &str,
    kind: &str,
    identity: Option<&str>,
    bucket: Option<&str>,
    until: Option<&str>,
    bot_ids: &[String],
    bot_names: &[String],
    quota_key: &str,
) -> Value {
    let id_str = identity.map(str::trim).unwrap_or("");
    let base_label = if kind == "agy" && matches!(id_str, "" | "agy") {
        crate::tools::AGY_DEFAULT_IDENTITY.to_string()
    } else if !id_str.is_empty() {
        id_str.to_string()
    } else {
        kind.to_string()
    };
    let bucket_label = match bucket {
        Some("five_hour") => " 5h",
        Some("seven_day") => " 7d",
        _ => "",
    };
    let host_label = if host != crate::config::LOCAL_HOST {
        format!("（{host}）")
    } else {
        String::new()
    };
    let prefix = format!("{base_label}{bucket_label}{host_label}");
    let title = if prefix.ends_with('）') {
        format!("{prefix}額度用完")
    } else {
        format!("{prefix} 額度用完")
    };

    let count = bot_names.len();
    let bot_part = if count == 0 {
        "受影響 bot 停擺".to_string()
    } else if count == 1 {
        format!("{} 停擺", bot_names[0])
    } else if count == 2 {
        format!("{}、{} 共 2 顆停擺", bot_names[0], bot_names[1])
    } else {
        format!("{}… 共 {} 顆停擺", bot_names[..2].join("、"), count)
    };

    let reset_str = until.and_then(format_reset_time).unwrap_or_default();
    let body = if !reset_str.is_empty() {
        format!("{bot_part}，{reset_str}")
    } else {
        bot_part
    };

    let url = if let Some(first_id) = bot_ids.first() {
        format!("/bots/{first_id}")
    } else {
        "/".to_string()
    };
    let tag = format!("quota:{quota_key}");
    json!({
        "title": title,
        "body": body,
        "tag": tag,
        "url": url,
    })
}

pub(crate) fn spawn_auth_push(app: &Arc<App>, host: &str, kind: &str, identity: &str) {
    if !auth_enabled(&app.data_dir) {
        return;
    }
    if !notifier().admit_auth(host, kind, identity) {
        return;
    }
    let (app, host, kind, identity) = (app.clone(), host.to_string(), kind.to_string(), identity.to_string());
    tokio::spawn(async move {
        if load_subs(&app.data_dir).is_empty() {
            return;
        }
        let rows = query_affected_bots(&app.db, &host, &kind, Some(&identity), None).await;
        let bot_ids: Vec<String> = rows.iter().map(|(id, _)| id.clone()).collect();
        let bot_names: Vec<String> = rows.iter().map(|(_, name)| name.clone()).collect();
        let payload = format_auth_payload(&host, &kind, &identity, &bot_ids, &bot_names);
        let subject = app.cfg.get().await.server.push_subject.clone();
        let _ = tokio::time::timeout(Duration::from_secs(60), broadcast(&app.data_dir, subject.as_deref(), &payload)).await;
    });
}

pub(crate) fn spawn_quota_push(
    app: &Arc<App>,
    host: &str,
    base: &str,
    bucket: Option<&str>,
    until: Option<&str>,
) {
    if !quota_enabled(&app.data_dir) {
        return;
    }
    let quota_key = crate::quota::quota_key(host, base);
    if !notifier().admit_quota(&quota_key, bucket, until) {
        return;
    }
    let (kind, identity) = match base.split_once(':') {
        Some((k, id)) => (k.to_string(), Some(id.to_string())),
        None => (base.to_string(), None),
    };
    let (app, host, bucket, until, quota_key) = (
        app.clone(),
        host.to_string(),
        bucket.map(String::from),
        until.map(String::from),
        quota_key,
    );
    tokio::spawn(async move {
        if load_subs(&app.data_dir).is_empty() {
            return;
        }
        let rows = query_affected_bots(&app.db, &host, &kind, identity.as_deref(), bucket.as_deref()).await;
        let bot_ids: Vec<String> = rows.iter().map(|(id, _)| id.clone()).collect();
        let bot_names: Vec<String> = rows.iter().map(|(_, name)| name.clone()).collect();
        let payload = format_quota_payload(
            &host,
            &kind,
            identity.as_deref(),
            bucket.as_deref(),
            until.as_deref(),
            &bot_ids,
            &bot_names,
            &quota_key,
        );
        let subject = app.cfg.get().await.server.push_subject.clone();
        let _ = tokio::time::timeout(Duration::from_secs(60), broadcast(&app.data_dir, subject.as_deref(), &payload)).await;
    });
}

/// 會打斷人的系統事件（`ops_alert` 的 `reason`，或獨立的 kind）。其他 ops_alert 只給巡檢，不推。
const SYSTEM_ALERT_REASONS: [&str; 7] = [
    "swap_rolled_back",
    "swap_forward_fixed",
    "now_failed",
    "disk_low",
    "herdr_unexpected_restart",
    "agents_gone_burst",
    "watchdog_gave_up",
];

/// 新事件的系統警報推播內容（不在白名單就 `None`）。tag 依 reason 合併，同類只留最新一則。
pub(crate) fn system_alert_notice(kind: &str, payload: &Value) -> Option<Value> {
    let reason = if kind == "ops_alert" { payload["reason"].as_str()? } else { kind };
    if !SYSTEM_ALERT_REASONS.contains(&reason) {
        return None;
    }
    let detail = first_line(payload["detail"].as_str().unwrap_or_default(), BODY_MAX);
    let (title, body) = match reason {
        "swap_rolled_back" => ("換版失敗，已回滾", "AG Man 換版失敗，線上仍是舊版；之後不再自動挑這顆".to_string()),
        "swap_forward_fixed" => ("換版失敗，已往前修", "AG Man 換版失敗，已改用往前修復".to_string()),
        "now_failed" => ("立即部署失敗", "立即部署連續失敗，已收掉這次請求".to_string()),
        "disk_low" => ("磁碟不足", if detail.is_empty() { "磁碟剩餘空間偏低".to_string() } else { detail }),
        "herdr_unexpected_restart" => (
            "herdr 非預期重啟",
            format!(
                "已復原 {} 顆、失敗 {} 顆、遺失 {} 顆",
                payload["resumed_count"].as_u64().unwrap_or(0),
                payload["failed_count"].as_u64().unwrap_or(0),
                payload["children_lost_count"].as_u64().unwrap_or(0),
            ),
        ),
        "agents_gone_burst" => (
            "多顆 agent 同時消失",
            format!("{} 上 {} 顆 agent 同時不見", payload["host"].as_str().unwrap_or("某主機"), payload["count"].as_u64().unwrap_or(0)),
        ),
        _ => (
            "巡檢停止，需手動重啟",
            format!("自動重試 {} 次仍失敗；需執行 agm supervisor-start", payload["attempts"].as_u64().unwrap_or(0)),
        ),
    };
    Some(plain_payload(title, &body, &format!("ops:{reason}"), "/"))
}

/// 系統警報要不要推：開關開、有訂閱、沒有任何分頁正看著。
pub(crate) fn should_push_system_alert(enabled: bool, has_subs: bool, watching: bool) -> bool {
    enabled && has_subs && !watching
}

/// 新事件寫進 inbox 後呼叫（am-base 的 observer）：不阻塞寫入端，去重已由 inbox 的 event_key 保證。
pub(crate) fn spawn_system_alert(app: &Arc<App>, kind: &str, payload: &Value) {
    let Some(notice) = system_alert_notice(kind, payload) else { return };
    if !should_push_system_alert(setting_enabled(&app.data_dir, "ops"), !load_subs(&app.data_dir).is_empty(), user_is_present() || phone_in_foreground()) {
        return;
    }
    let app = app.clone();
    tokio::spawn(async move { send_plain(&app, notice).await });
}

pub(crate) async fn get_vapid_key(State(app): State<Arc<App>>, Extension(p): Extension<RequestPrincipal>) -> Result<Json<Value>, LcError> {
    user_only(&p)?;
    let _g = FILE_LOCK.lock().await;
    let sk = load_or_create_key(&app.data_dir).map_err(|e| LcError::Upstream(format!("{e:#}")))?;
    Ok(Json(json!({"public_key": public_key_b64(&sk)})))
}

pub(crate) async fn list(State(app): State<Arc<App>>, Extension(p): Extension<RequestPrincipal>) -> Result<Json<Value>, LcError> {
    user_only(&p)?;
    let _g = FILE_LOCK.lock().await;
    let subs: Vec<Value> = load_subs(&app.data_dir).into_iter().map(|s| json!({"endpoint": s.endpoint, "created_at": s.created_at})).collect();
    Ok(Json(json!({"subscriptions": subs})))
}

#[derive(Deserialize)]
pub(crate) struct SubKeys {
    p256dh: String,
    auth: String,
}
#[derive(Deserialize)]
pub(crate) struct SubInput {
    endpoint: String,
    keys: SubKeys,
    /// 訂閱當下網頁的 origin（`location.origin`），選填。
    #[serde(default)]
    origin: Option<String>,
}

fn bad(reason: &str) -> LcError {
    LcError::BadValue(json!({"error": "bad_request", "reason": reason}))
}

pub(crate) async fn subscribe(State(app): State<Arc<App>>, Extension(p): Extension<RequestPrincipal>, Json(input): Json<SubInput>) -> Result<Json<Value>, LcError> {
    user_only(&p)?;
    let url = reqwest::Url::parse(&input.endpoint).map_err(|_| bad("invalid_endpoint"))?;
    if url.scheme() != "https" || url.host_str().is_none() || input.endpoint.len() > 2048 {
        return Err(bad("invalid_endpoint"));
    }
    let ua = B64.decode(input.keys.p256dh.trim_end_matches('=')).map_err(|_| bad("invalid_p256dh"))?;
    if PublicKey::from_sec1_bytes(&ua).is_err() {
        return Err(bad("invalid_p256dh"));
    }
    if B64.decode(input.keys.auth.trim_end_matches('=')).map(|a| a.len() != 16).unwrap_or(true) {
        return Err(bad("invalid_auth"));
    }
    let origin = input.origin.as_deref().and_then(|o| reqwest::Url::parse(o).ok()).filter(|u| u.scheme() == "https" && u.host_str().is_some()).map(|u| u.origin().ascii_serialization());
    let _g = FILE_LOCK.lock().await;
    let mut subs = load_subs(&app.data_dir);
    let sub = Subscription { endpoint: input.endpoint.clone(), p256dh: input.keys.p256dh.trim_end_matches('=').into(), auth: input.keys.auth.trim_end_matches('=').into(), created_at: crate::db::now(), origin };
    let existed = subs.iter().any(|s| s.endpoint == sub.endpoint);
    if let Some(slot) = subs.iter_mut().find(|s| s.endpoint == sub.endpoint) {
        *slot = sub;
    } else {
        if subs.len() >= MAX_SUBSCRIPTIONS {
            return Err(bad("too_many_subscriptions"));
        }
        subs.push(sub);
    }
    save_subs(&app.data_dir, &subs).map_err(|e| LcError::Upstream(format!("{e}")))?;
    Ok(Json(json!({"ok": true, "created": !existed, "count": subs.len()})))
}

#[derive(Deserialize)]
pub(crate) struct EndpointQuery {
    endpoint: String,
}

pub(crate) async fn unsubscribe(State(app): State<Arc<App>>, Extension(p): Extension<RequestPrincipal>, Query(q): Query<EndpointQuery>) -> Result<Json<Value>, LcError> {
    user_only(&p)?;
    let _g = FILE_LOCK.lock().await;
    let mut subs = load_subs(&app.data_dir);
    let before = subs.len();
    subs.retain(|s| s.endpoint != q.endpoint);
    if subs.len() != before {
        save_subs(&app.data_dir, &subs).map_err(|e| LcError::Upstream(format!("{e}")))?;
    }
    Ok(Json(json!({"ok": true, "removed": before - subs.len()})))
}

pub(crate) async fn test_push(State(app): State<Arc<App>>, Extension(p): Extension<RequestPrincipal>) -> Result<Json<Value>, LcError> {
    user_only(&p)?;
    let payload = json!({"title": "AG Man", "body": "測試通知：推播正常 ✅", "tag": "test", "url": "/"});
    let subject = app.cfg.get().await.server.push_subject.clone();
    let (sent, removed, failed, reasons) = broadcast_detail(&app.data_dir, subject.as_deref(), &payload).await;
    Ok(Json(json!({"sent": sent, "removed": removed, "failed": failed, "reasons": reasons})))
}

pub(crate) async fn get_settings(State(app): State<Arc<App>>, Extension(p): Extension<RequestPrincipal>) -> Result<Json<Value>, LcError> {
    user_only(&p)?;
    Ok(Json(settings_json(&app.data_dir)))
}

#[derive(Deserialize, Serialize, Clone, Debug, Default)]
pub(crate) struct SettingsInput {
    #[serde(default)]
    pub main_bots: Option<bool>,
    #[serde(default)]
    pub jev_filter: Option<bool>,
    #[serde(default)]
    pub hosts: Option<bool>,
    #[serde(default)]
    pub other_bots: Option<bool>,
    #[serde(default)]
    pub updates: Option<bool>,
    #[serde(default)]
    pub reset_credits: Option<bool>,
    #[serde(default)]
    pub auth: Option<bool>,
    #[serde(default)]
    pub quota: Option<bool>,
    #[serde(default)]
    pub schedules: Option<bool>,
    #[serde(default)]
    pub ops: Option<bool>,
    #[serde(default)]
    pub new_models: Option<bool>,
    #[serde(default)]
    pub suppress_when_desktop_active: Option<bool>,
}

pub(crate) async fn put_settings(State(app): State<Arc<App>>, Extension(p): Extension<RequestPrincipal>, Json(input): Json<SettingsInput>) -> Result<Json<Value>, LcError> {
    user_only(&p)?;
    let _g = FILE_LOCK.lock().await;
    let mut cur = settings_json(&app.data_dir);
    for (k, v) in [
        ("main_bots", input.main_bots),
        ("jev_filter", input.jev_filter),
        ("hosts", input.hosts),
        ("other_bots", input.other_bots),
        ("updates", input.updates),
        ("reset_credits", input.reset_credits),
        ("auth", input.auth),
        ("quota", input.quota),
        ("schedules", input.schedules),
        ("ops", input.ops),
        ("new_models", input.new_models),
        ("suppress_when_desktop_active", input.suppress_when_desktop_active),
    ] {
        if let Some(v) = v {
            cur[k] = json!(v);
        }
    }
    write_private(&settings_path(&app.data_dir), cur.to_string().as_bytes()).map_err(|e| LcError::Upstream(format!("{e}")))?;
    Ok(Json(cur))
}
#[derive(Deserialize)]
pub(crate) struct PresenceInput {
    client_id: String,
    #[serde(default)]
    bot_id: Option<String>,
    #[serde(default)]
    visible: bool,
    #[serde(default)]
    idle_secs: u64,
    #[serde(default)]
    mobile: bool,
}

/// 網頁回報「我正看著哪顆 bot」：只存記憶體，供推播抑制用。
pub(crate) async fn post_presence(Extension(p): Extension<RequestPrincipal>, Json(input): Json<PresenceInput>) -> Result<Json<Value>, LcError> {
    user_only(&p)?;
    if input.client_id.is_empty() || input.client_id.len() > 64 {
        return Err(bad("invalid_client_id"));
    }
    record_presence(&input.client_id, Presence { bot_id: input.bot_id, visible: input.visible, idle_secs: input.idle_secs, mobile: input.mobile, received: std::time::Instant::now() });
    Ok(Json(json!({"ok": true})))
}

static SCHED_WAIT_NOTIFIED: std::sync::Mutex<Option<std::collections::HashSet<String>>> =
    std::sync::Mutex::new(None);

#[cfg(test)]
pub(crate) fn clear_sched_wait_notified() {
    let mut g = SCHED_WAIT_NOTIFIED.lock().unwrap_or_else(|e| e.into_inner());
    if let Some(set) = g.as_mut() {
        set.clear();
    }
}

/// 排程等不到 bot 通知內容：「S<n> <名稱>：綁定的 bot 不可用（原因）」。
pub(crate) fn schedule_bot_unavailable_payload(
    code: &str,
    name: &str,
    reason: &str,
    project_id: &str,
    schedule_id: &str,
    occurrence_id: &str,
) -> Value {
    let title = [code, name].iter().filter(|p| !p.is_empty()).copied().collect::<Vec<_>>().join(" ");
    json!({
        "title": title,
        "body": format!("綁定的 bot 不可用（{reason}）"),
        "tag": format!("schedule:{occurrence_id}"),
        "url": format!("/?schedule={schedule_id}&project={project_id}&occurrence={occurrence_id}"),
    })
}

/// 排程等待超過合理時間且 bot 不可用時觸發：每個 occurrence 只推一次、尊重推播開關。
pub(crate) fn spawn_schedule_bot_unavailable_push(
    app: &Arc<App>,
    code: &str,
    name: &str,
    reason: &str,
    project_id: &str,
    schedule_id: &str,
    occurrence_id: &str,
) {
    {
        let mut g = SCHED_WAIT_NOTIFIED.lock().unwrap_or_else(|e| e.into_inner());
        let set = g.get_or_insert_with(Default::default);
        if set.contains(occurrence_id) {
            return;
        }
        set.insert(occurrence_id.to_string());
    }

    if !schedules_enabled(&app.data_dir) {
        return;
    }

    let app = app.clone();
    let payload = schedule_bot_unavailable_payload(code, name, reason, project_id, schedule_id, occurrence_id);
    tokio::spawn(async move {
        if load_subs(&app.data_dir).is_empty() {
            return;
        }
        let subject = app.cfg.get().await.server.push_subject.clone();
        let _ = tokio::time::timeout(
            Duration::from_secs(60),
            broadcast(&app.data_dir, subject.as_deref(), &payload),
        )
        .await;
    });
}

#[cfg(test)]
pub(crate) mod tests {
    use super::*;
    use std::os::unix::fs::PermissionsExt as _;
    use std::sync::atomic::{AtomicUsize, Ordering};

    /// 瀏覽器端的解密（測試用）：驗證 `encrypt` 真的符合 RFC 8291。
    fn decrypt(ua_secret: &p256::SecretKey, auth: &[u8], body: &[u8]) -> Vec<u8> {
        let salt = &body[..16];
        let idlen = body[20] as usize;
        let as_public = &body[21..21 + idlen];
        let ct = &body[21 + idlen..];
        let ua_public = EncodedPoint::from(ua_secret.public_key());
        let shared = p256::ecdh::diffie_hellman(ua_secret.to_nonzero_scalar(), PublicKey::from_sec1_bytes(as_public).unwrap().as_affine());
        let mut key_info = b"WebPush: info\0".to_vec();
        key_info.extend_from_slice(ua_public.as_bytes());
        key_info.extend_from_slice(as_public);
        let mut ikm = [0u8; 32];
        Hkdf::<Sha256>::new(Some(auth), shared.raw_secret_bytes()).expand(&key_info, &mut ikm).unwrap();
        let hk = Hkdf::<Sha256>::new(Some(salt), &ikm);
        let (mut cek, mut nonce) = ([0u8; 16], [0u8; 12]);
        hk.expand(b"Content-Encoding: aes128gcm\0", &mut cek).unwrap();
        hk.expand(b"Content-Encoding: nonce\0", &mut nonce).unwrap();
        let mut pt = Aes128Gcm::new_from_slice(&cek).unwrap().decrypt(Nonce::from_slice(&nonce), ct).unwrap();
        assert_eq!(pt.pop(), Some(0x02), "padding delimiter");
        pt
    }

    pub(crate) fn fresh_sub(endpoint: &str) -> (Subscription, p256::SecretKey, [u8; 16]) {
        let sk = p256::SecretKey::random(&mut rand::rngs::OsRng);
        let mut auth = [0u8; 16];
        rand::RngCore::fill_bytes(&mut rand::rngs::OsRng, &mut auth);
        let pubkey = EncodedPoint::from(sk.public_key());
        (Subscription { endpoint: endpoint.into(), p256dh: B64.encode(pubkey.as_bytes()), auth: B64.encode(auth), created_at: "t".into(), origin: None }, sk, auth)
    }

    #[test]
    fn encryption_roundtrips_and_vapid_header_verifies() {
        let (sub, ua_sk, auth) = fresh_sub("https://push.example/x");
        let body = encrypt(&B64.decode(&sub.p256dh).unwrap(), &auth, "S3 DON上班 ✅".as_bytes()).unwrap();
        assert_eq!(decrypt(&ua_sk, &auth, &body), "S3 DON上班 ✅".as_bytes());
        let dir = crate::testing::scratch_dir("am-webpush-vapid");
        let sk = load_or_create_key(&dir).unwrap();
        let h = vapid_header(&sk, "https://push.example:8443/x/y", "https://agm.example.ts.net", 1_000).unwrap();
        let (t, k) = h.strip_prefix("vapid t=").unwrap().split_once(", k=").unwrap();
        assert_eq!(k, public_key_b64(&sk));
        let parts: Vec<&str> = t.split('.').collect();
        let claims: Value = serde_json::from_slice(&B64.decode(parts[1]).unwrap()).unwrap();
        assert_eq!(claims["aud"], "https://push.example:8443");
        assert_eq!(claims["exp"], 1_000 + 3600);
        assert_eq!(claims["sub"], "https://agm.example.ts.net");
        assert_eq!(parts[0], B64.encode(br#"{"typ":"JWT","alg":"ES256"}"#));
        assert_eq!(B64.decode(parts[2]).unwrap().len(), 64, "raw r||s");
        assert_eq!(B64.decode(k).unwrap().len(), 65);
        assert_eq!(B64.decode(k).unwrap()[0], 0x04);
        assert!(!k.contains('=') && !parts[2].contains('='));
        use p256::ecdsa::signature::Verifier as _;
        let sig = Signature::from_slice(&B64.decode(parts[2]).unwrap()).unwrap();
        sk.verifying_key().verify(format!("{}.{}", parts[0], parts[1]).as_bytes(), &sig).unwrap();
        assert_eq!(std::fs::metadata(vapid_path(&dir)).unwrap().permissions().mode() & 0o777, 0o600);
        assert_eq!(public_key_b64(&load_or_create_key(&dir).unwrap()), k);
        let _ = std::fs::remove_dir_all(&dir);
    }

    #[test]
    fn apple_aud_and_subject_and_reason() {
        let sk = SigningKey::random(&mut rand::rngs::OsRng);
        let h = vapid_header(&sk, "https://web.push.apple.com/QOabc", FALLBACK_SUBJECT, 5).unwrap();
        let claims: Value = serde_json::from_slice(&B64.decode(h.strip_prefix("vapid t=").unwrap().split('.').nth(1).unwrap()).unwrap()).unwrap();
        assert_eq!(claims["aud"], "https://web.push.apple.com");
        assert_eq!(claims["sub"], "mailto:noreply@example.com");
        assert!(claims["exp"].as_u64().unwrap() - 5 <= 3600);
        assert_eq!(pick_subject(Some("https://cfg.example"), Some("https://o.example")), "https://cfg.example");
        assert_eq!(pick_subject(None, Some("https://agm.example.ts.net")), "https://agm.example.ts.net");
        assert_eq!(pick_subject(Some("mailto:noreply@agents-manager.invalid"), Some("http://insecure")), FALLBACK_SUBJECT);
        assert_eq!(pick_subject(None, None), FALLBACK_SUBJECT);
        assert_eq!(extract_reason(r#"{"reason":"BadJwtToken"}"#), "BadJwtToken");
        assert_eq!(extract_reason("plain\nbody"), "plainbody");
        assert!(extract_reason(&"x".repeat(500)).len() <= REASON_MAX);
    }

    #[test]
    fn payload_text_and_url() {
        let at = chrono::DateTime::parse_from_rfc3339("2026-11-09T00:58:00Z").unwrap().with_timezone(&chrono::Utc);
        let p = schedule_payload("S3", "DON上班", "success", "done", at, "Asia/Taipei", Some(47_000), "p1", "sch1", "occ1");
        assert_eq!(p["title"], "S3 DON上班");
        assert_eq!(p["body"], "✅ 08:58 完成（47 秒）");
        assert_eq!(p["url"], "/?schedule=sch1&project=p1&occurrence=occ1");
        assert!(schedule_payload("S3", "x", "failed", "done", at, "UTC", None, "p", "s", "o")["body"].as_str().unwrap().starts_with("❌ 失敗 00:58"));
        assert!(schedule_payload("S3", "x", "unknown", "unknown", at, "UTC", None, "p", "s", "o")["body"].as_str().unwrap().contains("結果不明"));
        assert!(schedule_payload("S3", "x", "refused", "done", at, "UTC", None, "p", "s", "o")["body"].as_str().unwrap().contains("拒絕"));
    }

    #[tokio::test]
    async fn subscription_crud_dedup_and_permissions() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let user = || Extension(RequestPrincipal::User);
        let (sub, _, _) = fresh_sub("https://push.example/a");
        let input = || SubInput { endpoint: sub.endpoint.clone(), keys: SubKeys { p256dh: sub.p256dh.clone(), auth: sub.auth.clone() }, origin: None };
        let r = subscribe(State(app.clone()), user(), Json(input())).await.unwrap().0;
        assert_eq!(r["created"], true);
        let r = subscribe(State(app.clone()), user(), Json(input())).await.unwrap().0;
        assert_eq!(r["created"], false, "同 endpoint 去重");
        assert_eq!(r["count"], 1);
        let listed = list(State(app.clone()), user()).await.unwrap().0;
        assert_eq!(listed["subscriptions"].as_array().unwrap().len(), 1);
        assert!(listed.to_string().find("p256dh").is_none(), "列表不回 keys");
        assert_eq!(std::fs::metadata(subs_path(&app.data_dir)).unwrap().permissions().mode() & 0o777, 0o600);
        let bad_ep = SubInput { endpoint: "http://insecure/x".into(), keys: SubKeys { p256dh: sub.p256dh.clone(), auth: sub.auth.clone() }, origin: None };
        assert!(matches!(subscribe(State(app.clone()), user(), Json(bad_ep)).await, Err(LcError::BadValue(_))));
        let bad_key = SubInput { endpoint: sub.endpoint.clone(), keys: SubKeys { p256dh: "AAAA".into(), auth: sub.auth.clone() }, origin: None };
        assert!(matches!(subscribe(State(app.clone()), user(), Json(bad_key)).await, Err(LcError::BadValue(_))));
        let r = unsubscribe(State(app.clone()), user(), Query(EndpointQuery { endpoint: sub.endpoint.clone() })).await.unwrap().0;
        assert_eq!(r["removed"], 1);
        assert_eq!(list(State(app.clone()), user()).await.unwrap().0["subscriptions"].as_array().unwrap().len(), 0);
        let bot = || Extension(RequestPrincipal::Bot("b1".into()));
        assert!(matches!(get_vapid_key(State(app.clone()), bot()).await, Err(LcError::Forbidden(_))));
        assert!(matches!(list(State(app.clone()), bot()).await, Err(LcError::Forbidden(_))));
        assert!(matches!(subscribe(State(app.clone()), bot(), Json(input())).await, Err(LcError::Forbidden(_))));
        assert!(matches!(unsubscribe(State(app.clone()), bot(), Query(EndpointQuery { endpoint: "x".into() })).await, Err(LcError::Forbidden(_))));
        assert!(matches!(test_push(State(app.clone()), bot()).await, Err(LcError::Forbidden(_))));
        assert!(get_vapid_key(State(app), user()).await.unwrap().0["public_key"].as_str().unwrap().len() >= 86);
    }

    /// 全域假 sender 只有一份：用到的測試在同一把鎖裡跑。
    static SENDER_TESTS: tokio::sync::Mutex<()> = tokio::sync::Mutex::const_new(());

    #[tokio::test]
    async fn gone_subscriptions_are_pruned_and_failures_kept() {
        let _g = SENDER_TESTS.lock().await;
        let dir = crate::testing::scratch_dir("am-webpush-gone");
        let subs: Vec<Subscription> = ["ok", "gone", "flaky"].iter().map(|n| fresh_sub(&format!("https://push.example/{n}")).0).collect();
        save_subs(&dir, &subs).unwrap();
        let seen = Arc::new(AtomicUsize::new(0));
        let seen2 = seen.clone();
        set_test_sender(Some(Arc::new(move |sub: Subscription, _body: Vec<u8>| {
            seen2.fetch_add(1, Ordering::SeqCst);
            Box::pin(async move {
                if sub.endpoint.ends_with("/gone") {
                    SendOutcome::Gone
                } else if sub.endpoint.ends_with("/flaky") {
                    SendOutcome::Failed("503".into())
                } else {
                    SendOutcome::Sent
                }
            })
        })));
        let (sent, removed, failed) = broadcast(&dir, None, &json!({"title": "t"})).await;
        set_test_sender(None);
        assert_eq!((sent, removed, failed), (1, 1, 1));
        assert_eq!(seen.load(Ordering::SeqCst), 3);
        let left: Vec<String> = load_subs(&dir).into_iter().map(|s| s.endpoint).collect();
        assert_eq!(left, vec!["https://push.example/ok".to_string(), "https://push.example/flaky".to_string()]);
        let _ = std::fs::remove_dir_all(&dir);
    }

    #[tokio::test]
    async fn terminal_transition_triggers_push_with_schedule_text() {
        let _g = SENDER_TESTS.lock().await;
        let env = crate::testing::env().await;
        let app = env.app.clone();
        save_subs(&app.data_dir, &[fresh_sub("https://push.example/t").0]).unwrap();
        let (tx, mut rx) = tokio::sync::mpsc::unbounded_channel::<Value>();
        set_test_sender(Some(Arc::new(move |_sub: Subscription, body: Vec<u8>| {
            let _ = tx.send(serde_json::from_slice(&body).unwrap());
            Box::pin(async { SendOutcome::Sent })
        })));
        let t = crate::schedules::store::Transition {
            schedule_id: "sch1".into(),
            schedule_name: "DON上班".into(),
            schedule_code: "S3".into(),
            project_id: "p1".into(),
            occurrence_id: "occ1".into(),
            status: "done".into(),
            notify: "all".into(),
            error: None,
            bot_id: "b".into(),
            clear_after: false,
            outcome: "success".into(),
            attempt_no: 1,
        };
        spawn_schedule_push(&app, &t);
        let got = tokio::time::timeout(Duration::from_secs(10), rx.recv()).await.expect("應在逾時內收到推播").unwrap();
        set_test_sender(None);
        assert_eq!(got["title"], "S3 DON上班");
        assert!(got["body"].as_str().unwrap().starts_with("✅ "), "{got}");
        assert!(got["url"].as_str().unwrap().contains("schedule=sch1"), "{got}");
    }

    #[test]
    fn first_line_truncates_and_admit_dedups_throttles_and_respects_presence() {
        assert_eq!(first_line("\n  hello world \nsecond", 80), "hello world");
        let long = "字".repeat(100);
        assert_eq!(first_line(&long, 80).chars().count(), 81, "80 字加省略號");
        assert_eq!(first_line("", 80), "");
        let n = MainNotifier::default();
        assert!(n.admit("b", MainKind::Done, "t1", false));
        assert!(!n.admit("b", MainKind::Done, "t1", false), "同一回合只推一次");
        assert!(!n.admit("b", MainKind::Done, "t2", false), "30 秒內合併");
        assert!(n.admit("b", MainKind::Blocked, "r1:1", false), "done 與 blocked 分開算");
        assert!(n.admit("other", MainKind::Done, "t9", false), "別顆 bot 不受影響");
        assert!(!n.admit("c", MainKind::Done, "t1", true), "正在看就不推");
        assert!(!n.admit("c", MainKind::Done, "t1", false), "被 presence 擋掉的回合不補送");
        let p = main_payload("b1", "foo", "專案甲", MainKind::Blocked, "要繼續嗎？");
        assert_eq!((p["title"].as_str(), p["body"].as_str(), p["url"].as_str()), (Some("foo（專案甲）"), Some("需要你回應：要繼續嗎？"), Some("/bots/b1")));
        assert_eq!(main_payload("b1", "foo", "", MainKind::Done, "")["title"], "foo", "沒有專案名就只放 bot 名");
        assert_eq!(main_payload("b1", "foo", "專案甲", MainKind::Done, "")["body"], "回覆完成");
    }

    #[test]
    fn presence_requires_visible_selected_and_recent() {
        let _ = SENDER_TESTS.try_lock();
        clear_presence();
        let at = |bot: Option<&str>, visible, idle| Presence { bot_id: bot.map(String::from), visible, idle_secs: idle, mobile: false, received: std::time::Instant::now() };
        record_presence("c1", at(Some("b1"), true, 5));
        assert!(user_is_watching("b1"));
        assert!(!user_is_watching("b2"), "選中別顆");
        record_presence("c1", at(Some("b1"), false, 5));
        assert!(!user_is_watching("b1"), "頁面不可見");
        record_presence("c1", at(Some("b1"), true, 61));
        assert!(!user_is_watching("b1"), "超過 60 秒沒互動");
        clear_presence();
    }

    async fn primary_env() -> (crate::testing::Env, String, Arc<MainNotifier>, tokio::sync::mpsc::UnboundedReceiver<Value>) {
        let env = crate::testing::env().await;
        let bot = crate::testing::claude_bot(&env.app, &env.project_id, "主力一號").await;
        sqlx::query("UPDATE bots SET is_primary = 1 WHERE id = ?").bind(&bot.id).execute(&env.app.db).await.unwrap();
        save_subs(&env.app.data_dir, &[fresh_sub("https://push.example/m").0]).unwrap();
        let (tx, rx) = tokio::sync::mpsc::unbounded_channel::<Value>();
        set_test_sender(Some(Arc::new(move |_s: Subscription, body: Vec<u8>| {
            let _ = tx.send(serde_json::from_slice(&body).unwrap());
            Box::pin(async { SendOutcome::Sent })
        })));
        let n = Arc::new(MainNotifier::default());
        *n.settle.lock().unwrap() = Some(Duration::ZERO);
        READ_DELAY_MS.store(0, Ordering::Relaxed);
        (env, bot.id, n, rx)
    }

    async fn created_at_of(app: &Arc<App>, msg_id: &str) -> String {
        sqlx::query_scalar("SELECT created_at FROM messages WHERE id = ?").bind(msg_id).fetch_one(&app.db).await.unwrap()
    }

    #[tokio::test]
    async fn a_reply_already_read_on_any_device_is_not_pushed() {
        let _g = SENDER_TESTS.lock().await;
        clear_presence();
        let (env, bot_id, n, mut rx) = primary_env().await;
        let app = env.app.clone();
        add_reply(&env, &bot_id, "r1", "ok").await;
        let at = created_at_of(&app, "m-r1").await;
        crate::read_marks::mark(&app.db, &bot_id, &at, "m-r1").await.unwrap();
        handle_event(&app, &n, &turn_ev(&bot_id, "r1", "completed")).await;
        assert!(rx.try_recv().is_err(), "別的裝置已經讀到這則回覆：不推");
        set_test_sender(None);
    }

    #[tokio::test]
    async fn a_read_during_the_delay_cancels_the_push() {
        let _g = SENDER_TESTS.lock().await;
        clear_presence();
        let (env, bot_id, n, mut rx) = primary_env().await;
        let app = env.app.clone();
        add_reply(&env, &bot_id, "r2", "ok").await;
        let at = created_at_of(&app, "m-r2").await;
        READ_DELAY_MS.store(300, Ordering::Relaxed);
        let reader = async {
            tokio::time::sleep(Duration::from_millis(50)).await;
            crate::read_marks::mark(&app.db, &bot_id, &at, "m-r2").await.unwrap();
        };
        let ev = turn_ev(&bot_id, "r2", "completed");
        tokio::join!(handle_event(&app, &n, &ev), reader);
        READ_DELAY_MS.store(0, Ordering::Relaxed);
        assert!(rx.try_recv().is_err(), "等的期間在任一端讀了就取消");
        set_test_sender(None);
    }

    #[tokio::test]
    async fn a_pushed_reply_is_closed_when_any_device_reads_it() {
        let _g = SENDER_TESTS.lock().await;
        clear_presence();
        let (env, bot_id, n, mut rx) = primary_env().await;
        let app = env.app.clone();
        add_reply(&env, &bot_id, "r3", "ok").await;
        handle_event(&app, &n, &turn_ev(&bot_id, "r3", "completed")).await;
        let pushed = rx.try_recv().expect("沒讀過，照推");
        let at = created_at_of(&app, "m-r3").await;
        crate::read_marks::mark(&app.db, &bot_id, &at, "m-r3").await.unwrap();
        crate::webpush::on_bot_read(&app, &bot_id);
        let closed = tokio::time::timeout(Duration::from_secs(5), rx.recv()).await.expect("要送關閉指令").unwrap();
        assert_eq!(closed["tag"], pushed["tag"], "關掉的是同一個 tag");
        assert_eq!(closed["close"], true);
        set_test_sender(None);
    }

    #[tokio::test]
    async fn a_blocked_push_is_read_only_by_a_read_after_it_opened() {
        let _g = SENDER_TESTS.lock().await;
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let bx = "bot-read-since";
        crate::webpush::on_bot_read(&app, bx);
        std::thread::sleep(Duration::from_millis(2));
        let opened = std::time::Instant::now();
        assert!(!is_read(&app, bx, &ReadTarget::Since(opened)).await, "開始之前的讀取不算");
        crate::webpush::on_bot_read(&app, bx);
        assert!(is_read(&app, bx, &ReadTarget::Since(opened)).await, "開始之後有人打開過就算已讀");
    }

    fn turn_ev(bot_id: &str, turn: &str, status: &str) -> crate::state::WsEvent {
        crate::state::WsEvent { seq: 1, kind: "turn_updated".into(), data: json!({"bot_id": bot_id, "turn": {"id": turn, "status": status}}) }
    }

    #[tokio::test]
    async fn primary_turn_done_pushes_once_and_respects_switch_and_presence() {
        let _g = SENDER_TESTS.lock().await;
        clear_presence();
        let (env, bot_id, n, mut rx) = primary_env().await;
        let app = env.app.clone();
        for t in ["t1", "t2", "t4", "t5", "t6"] {
            add_reply(&env, &bot_id, t, "ok").await;
        }
        handle_event(&app, &n, &turn_ev(&bot_id, "t1", "in_flight")).await;
        assert!(rx.try_recv().is_err(), "還在跑不推");
        handle_event(&app, &n, &turn_ev(&bot_id, "t1", "completed")).await;
        let got = rx.try_recv().expect("主力回合做完要推");
        assert_eq!((got["title"].as_str(), got["url"].as_str()), (Some("主力一號（proj）"), Some(&*format!("/bots/{bot_id}"))));
        handle_event(&app, &n, &turn_ev(&bot_id, "t1", "completed")).await;
        handle_event(&app, &n, &turn_ev(&bot_id, "t2", "completed")).await;
        assert!(rx.try_recv().is_err(), "同回合與 30 秒內都不再推");
        let plain = crate::testing::claude_bot(&app, &env.project_id, "一般").await;
        handle_event(&app, &n, &turn_ev(&plain.id, "t3", "completed")).await;
        assert!(rx.try_recv().is_err(), "非主力不推");
        let n2 = Arc::new(MainNotifier::default());
        write_private(&settings_path(&app.data_dir), br#"{"main_bots":false}"#).unwrap();
        handle_event(&app, &n2, &turn_ev(&bot_id, "t4", "completed")).await;
        assert!(rx.try_recv().is_err(), "開關關了不推");
        write_private(&settings_path(&app.data_dir), br#"{"main_bots":true}"#).unwrap();
        record_presence("c", Presence { bot_id: Some(bot_id.clone()), visible: true, idle_secs: 1, mobile: false, received: std::time::Instant::now() });
        handle_event(&app, &n2, &turn_ev(&bot_id, "t5", "completed")).await;
        assert!(rx.try_recv().is_err(), "正在看不推");
        clear_presence();
        handle_event(&app, &n2, &turn_ev(&bot_id, "t6", "completed")).await;
        assert!(rx.try_recv().is_ok(), "沒在看就推");
        set_test_sender(None);
    }

    #[tokio::test]
    async fn system_triggered_turns_do_not_push_but_failures_do() {
        let _g = SENDER_TESTS.lock().await;
        clear_presence();
        let (env, bot_id, n, mut rx) = primary_env().await;
        let app = env.app.clone();
        add_turn(&env, &bot_id, "daemon", "ag2 這則是空的", "daemon", Some("daemon")).await;
        add_turn(&env, &bot_id, "relay", "收到", "relay", Some("other-bot")).await;
        add_turn(&env, &bot_id, "hook", "背景任務完成", "hook", None).await;
        for t in ["daemon", "relay", "hook"] {
            handle_event(&app, &n, &turn_ev(&bot_id, t, "completed")).await;
        }
        assert!(rx.try_recv().is_err(), "daemon 通知、別的 bot 轉來的、hook／背景自續回合都不推");
        add_turn(&env, &bot_id, "human", "好了", "user", None).await;
        handle_event(&app, &n, &turn_ev(&bot_id, "human", "completed")).await;
        assert_eq!(rx.try_recv().expect("使用者訊息觸發的回合照推")["body"], "好了");
        let n2 = Arc::new(MainNotifier::default());
        handle_event(&app, &n2, &turn_ev(&bot_id, "hook", "failed")).await;
        assert_eq!(rx.try_recv().expect("回合失敗照推")["body"], "回合失敗");
        set_test_sender(None);
    }

    #[test]
    fn builtin_slash_commands_are_recognised_but_skills_and_paths_are_not() {
        for t in ["/compact", " /compact  ", "/compact keep the plan", "/clear", "/CLEAR", "/model opus", "/effort max", "/context", "/login"] {
            assert!(is_builtin_slash(t), "{t}");
        }
        for t in ["", "compact", "/", "/review", "/simplify the diff", "/init", "/home/me/x.log is broken", "please /compact", "//compact"] {
            assert!(!is_builtin_slash(t), "{t}");
        }
    }

    #[tokio::test]
    async fn a_users_builtin_slash_turn_and_compaction_turns_do_not_push_even_when_they_fail() {
        let _g = SENDER_TESTS.lock().await;
        clear_presence();
        let (env, bot_id, n, mut rx) = primary_env().await;
        let app = env.app.clone();
        let conv = crate::db::conversation_id(&app.db, &bot_id).await.unwrap();
        for (t, cmd) in [("c1", "/compact"), ("c2", "/clear"), ("c3", "/compact 保留計畫")] {
            add_reply(&env, &bot_id, t, "ok").await;
            sqlx::query("UPDATE messages SET content=? WHERE id=?").bind(cmd).bind(format!("u-{t}")).execute(&app.db).await.unwrap();
        }
        for t in ["c1", "c2", "c3"] {
            handle_event(&app, &n, &turn_ev(&bot_id, t, "completed")).await;
        }
        handle_event(&app, &Arc::new(MainNotifier::default()), &turn_ev(&bot_id, "c1", "failed")).await;
        assert!(rx.try_recv().is_err(), "使用者的 /compact、/clear 不推（含失敗）");
        let run: String = sqlx::query_scalar("SELECT id FROM runs WHERE bot_id = ?").bind(&bot_id).fetch_one(&app.db).await.unwrap();
        sqlx::query("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES('auto',?,?,'external','failed','ok',?)").bind(&conv).bind(&run).bind(crate::db::now()).execute(&app.db).await.unwrap();
        sqlx::query("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES('n-auto',?,'auto','system',?,'system',?)")
            .bind(&conv).bind(am_base::cache_clock::COMPACT_NOTE_PREFIXES[1]).bind(crate::db::now()).execute(&app.db).await.unwrap();
        handle_event(&app, &Arc::new(MainNotifier::default()), &turn_ev(&bot_id, "auto", "failed")).await;
        assert!(rx.try_recv().is_err(), "自動壓縮不推");
        add_reply(&env, &bot_id, "w1", "做完了").await;
        handle_event(&app, &n, &turn_ev(&bot_id, "w1", "completed")).await;
        assert_eq!(rx.try_recv().expect("一般工作回合照推")["body"], "做完了");
        let n2 = Arc::new(MainNotifier::default());
        add_reply(&env, &bot_id, "w2", "review 好了").await;
        sqlx::query("UPDATE messages SET content='/review 這個 PR' WHERE id='u-w2'").execute(&app.db).await.unwrap();
        handle_event(&app, &n2, &turn_ev(&bot_id, "w2", "completed")).await;
        assert_eq!(rx.try_recv().expect("技能指令是工作，照推")["body"], "review 好了");
        set_test_sender(None);
    }

    #[tokio::test]
    async fn primary_blocked_pushes_once_per_episode() {
        let _g = SENDER_TESTS.lock().await;
        clear_presence();
        let (env, bot_id, n, mut rx) = primary_env().await;
        let app = env.app.clone();
        let run_id = crate::testing::fake_run(&app, &bot_id).await;
        sqlx::query("UPDATE runs SET agent_status = 'blocked' WHERE id = ?").bind(&run_id).execute(&app.db).await.unwrap();
        let ev = |st: &str| crate::state::WsEvent { seq: 1, kind: "bot_status".into(), data: json!({"bot_id": bot_id, "run": {"agent_status": st}}) };
        handle_event(&app, &n, &ev("blocked")).await;
        handle_event(&app, &n, &ev("blocked")).await;
        let got = tokio::time::timeout(Duration::from_secs(10), rx.recv()).await.expect("blocked 要推").unwrap();
        assert_eq!(got["title"], "主力一號（proj）");
        assert!(got["body"].as_str().unwrap().starts_with("需要你回應"), "{got}");
        tokio::time::sleep(Duration::from_millis(200)).await;
        assert!(rx.try_recv().is_err(), "同一段 blocked 只推一次");
        set_test_sender(None);
    }

    struct PFake {
        tr_calls: AtomicUsize,
        sum_calls: AtomicUsize,
        tr_delay_ms: u64,
        sum_prompts: std::sync::Mutex<Vec<String>>,
        tr_text: std::sync::Mutex<String>,
    }

    impl crate::claude_api::MessagesClient for PFake {
        fn complete<'a>(&'a self, req: &'a crate::claude_api::MessagesRequest) -> std::pin::Pin<Box<dyn std::future::Future<Output = Result<crate::claude_api::ClientOutcome, crate::claude_api::ClientError>> + Send + 'a>> {
            let is_tr = req.system.as_deref().is_some_and(|s| s.contains("translation engine"));
            let prompt = req.prompt.clone();
            Box::pin(async move {
                let text = if is_tr {
                    self.tr_calls.fetch_add(1, Ordering::SeqCst);
                    tokio::time::sleep(Duration::from_millis(self.tr_delay_ms)).await;
                    self.tr_text.lock().unwrap().clone()
                } else {
                    self.sum_calls.fetch_add(1, Ordering::SeqCst);
                    self.sum_prompts.lock().unwrap().push(prompt);
                    "摘要：部署完成並通過測試".to_string()
                };
                Ok(crate::claude_api::ClientOutcome { text, model: Some("claude-haiku-5-5".into()), stop_reason: Some("end_turn".into()), usage: None })
            })
        }
    }

    async fn push_env(enabled: bool, auto: bool, tr_delay_ms: u64) -> (crate::testing::Env, String, Arc<MainNotifier>, tokio::sync::mpsc::UnboundedReceiver<Value>, Arc<PFake>) {
        let (env, bot_id, n, rx) = primary_env().await;
        let key = env.app.data_dir.join("key");
        crate::key_file::stage_key(&key.to_string_lossy(), "sk-ant-test-push").unwrap().publish().unwrap();
        let key = key.to_string_lossy().into_owned();
        env.app
            .cfg
            .update(move |c| {
                c.claude_api.key_file = key;
                c.claude_api.enabled = enabled;
                c.claude_api.uses.insert("message_translate".into(), crate::config::ClaudeApiUseCfg { enabled: Some(enabled), auto: Some(auto), ..Default::default() });
                Ok(())
            })
            .await
            .unwrap();
        let f = Arc::new(PFake { tr_calls: AtomicUsize::new(0), sum_calls: AtomicUsize::new(0), tr_delay_ms, sum_prompts: Default::default(), tr_text: std::sync::Mutex::new("已部署完成，測試全數通過".to_string()) });
        env.app.claude_api.set_client(f.clone());
        (env, bot_id, n, rx, f)
    }

    async fn add_reply(env: &crate::testing::Env, bot_id: &str, turn: &str, text: &str) {
        add_turn(env, bot_id, turn, text, "user", None).await;
    }

    /// `class`＝佇列類別；`user_msg_from`＝user 訊息的 `relay_from`（None＝使用者本人）；class 為 "hook" 時不放 user 訊息（背景自續）。
    async fn add_turn(env: &crate::testing::Env, bot_id: &str, turn: &str, text: &str, class: &str, user_msg_from: Option<&str>) {
        let hook = class == "hook";
        let class = if hook { "user" } else { class };
        let conv = crate::db::conversation_id(&env.app.db, bot_id).await.unwrap();
        let run: String = match sqlx::query_scalar("SELECT id FROM runs WHERE bot_id = ?").bind(bot_id).fetch_optional(&env.app.db).await.unwrap() { Some(r) => r, None => crate::testing::fake_run(&env.app, bot_id).await };
        sqlx::query("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES(?,?,?,?,'completed','ok',?)").bind(turn).bind(&conv).bind(&run).bind(if hook { "external" } else { "web" }).bind(crate::db::now()).execute(&env.app.db).await.unwrap();
        sqlx::query("UPDATE turns SET queue_class=? WHERE id=?").bind(class).bind(turn).execute(&env.app.db).await.unwrap();
        if !hook {
            sqlx::query("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,relay_from,created_at) VALUES(?,?,?,'user','hi','web',?,?)").bind(format!("u-{turn}")).bind(&conv).bind(turn).bind(user_msg_from).bind(crate::db::now()).execute(&env.app.db).await.unwrap();
        }
        sqlx::query("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES(?,?,?,'assistant',?,'hook',?)").bind(format!("m-{turn}")).bind(&conv).bind(turn).bind(text).bind(crate::db::now()).execute(&env.app.db).await.unwrap();
    }

    const EN_SHORT: &str = "Deployed, all tests pass fine";
    const EN_LONG: &str = "I finished the deployment of the new daemon build and all of the tests passed on the first try.";

    #[tokio::test]
    async fn english_reply_waits_for_translation_once_and_uses_it() {
        let _g = SENDER_TESTS.lock().await;
        clear_presence();
        let (env, bot_id, n, mut rx, f) = push_env(true, true, 150).await;
        add_reply(&env, &bot_id, "t1", EN_SHORT).await;
        let ev = turn_ev(&bot_id, "t1", "completed");
        tokio::join!(handle_event(&env.app, &n, &ev), handle_event(&env.app, &n, &ev));
        let got = rx.try_recv().expect("等到譯文後要推");
        assert_eq!(got["body"], "已部署完成，測試全數通過");
        assert!(rx.try_recv().is_err(), "等譯文時重複事件不會重複推");
        assert_eq!((f.tr_calls.load(Ordering::SeqCst), f.sum_calls.load(Ordering::SeqCst)), (1, 0), "短句不摘要");
        let again = crate::message_translate::translate(&env.app, "m-t1", EN_SHORT).await.unwrap();
        assert_eq!(again["cached"], true);
        set_test_sender(None);
    }

    #[tokio::test]
    async fn translation_timeout_falls_back_to_the_original_text() {
        let _g = SENDER_TESTS.lock().await;
        clear_presence();
        LINE_WAIT_MS.store(60, Ordering::Relaxed);
        let (env, bot_id, n, mut rx, f) = push_env(true, true, 2000).await;
        add_reply(&env, &bot_id, "t1", EN_SHORT).await;
        handle_event(&env.app, &n, &turn_ev(&bot_id, "t1", "completed")).await;
        LINE_WAIT_MS.store(20_000, Ordering::Relaxed);
        let got = rx.try_recv().expect("逾時也要推，不漏推");
        assert_eq!(got["body"], EN_SHORT, "逾時用原文（短句直接用）");
        assert_eq!(f.tr_calls.load(Ordering::SeqCst), 1);
        set_test_sender(None);
    }

    #[tokio::test]
    async fn long_or_multiline_reply_gets_the_fixed_long_body_and_is_never_summarized() {
        let _g = SENDER_TESTS.lock().await;
        clear_presence();
        let (env, bot_id, n, mut rx, f) = push_env(true, false, 0).await;
        let long_zh = "第一行說明目前的進度，已經完成部署\n第二行是更多細節：測試全部通過\n第三行列出檔案路徑 /tmp/a/b/c";
        add_reply(&env, &bot_id, "t1", long_zh).await;
        handle_event(&env.app, &n, &turn_ev(&bot_id, "t1", "completed")).await;
        assert_eq!(rx.try_recv().expect("要推")["body"], LONG_BODY);
        let single_long = "這是一句很長很長的中文訊息，超過四十個字的上限，所以不能直接當推播內文送出去，要改用固定的長訊息提示";
        let n2 = Arc::new(MainNotifier::default());
        add_reply(&env, &bot_id, "t2", single_long).await;
        handle_event(&env.app, &n2, &turn_ev(&bot_id, "t2", "completed")).await;
        assert_eq!(rx.try_recv().expect("要推")["body"], LONG_BODY);
        let n3 = Arc::new(MainNotifier::default());
        add_reply(&env, &bot_id, "t3", EN_LONG).await;
        handle_event(&env.app, &n3, &turn_ev(&bot_id, "t3", "completed")).await;
        assert_eq!(rx.try_recv().expect("要推")["body"], LONG_BODY);
        assert_eq!((f.tr_calls.load(Ordering::SeqCst), f.sum_calls.load(Ordering::SeqCst)), (0, 0), "auto 關著不翻，且長訊息從不呼叫模型摘要");
        set_test_sender(None);
    }

    #[tokio::test]
    async fn english_long_reply_translated_to_multiple_lines_gets_the_fixed_long_body() {
        let _g = SENDER_TESTS.lock().await;
        clear_presence();
        let (env, bot_id, n, mut rx, f) = push_env(true, true, 0).await;
        *f.tr_text.lock().unwrap() = "第一行：部署完成\n第二行：測試通過".to_string();
        add_reply(&env, &bot_id, "t1", EN_LONG).await;
        handle_event(&env.app, &n, &turn_ev(&bot_id, "t1", "completed")).await;
        assert_eq!(rx.try_recv().expect("要推")["body"], LONG_BODY, "譯文多行也是固定句");
        assert_eq!((f.tr_calls.load(Ordering::SeqCst), f.sum_calls.load(Ordering::SeqCst)), (1, 0));
        set_test_sender(None);
    }

    #[tokio::test]
    async fn disabled_feature_sends_the_long_body_without_any_call() {
        let _g = SENDER_TESTS.lock().await;
        clear_presence();
        let (env, bot_id, n, mut rx, f) = push_env(false, true, 0).await;
        add_reply(&env, &bot_id, "t1", &format!("{EN_LONG}\nsecond line")).await;
        handle_event(&env.app, &n, &turn_ev(&bot_id, "t1", "completed")).await;
        let got = rx.try_recv().expect("功能關閉也要推");
        assert_eq!(got["body"], LONG_BODY, "多行一律固定句，不論翻譯或摘要開關");
        assert_eq!((f.tr_calls.load(Ordering::SeqCst), f.sum_calls.load(Ordering::SeqCst)), (0, 0));
        set_test_sender(None);
    }

    #[test]
    fn english_detection_matches_the_web_rule() {
        use crate::message_translate::is_mostly_english;
        assert!(is_mostly_english(EN_LONG));
        assert!(!is_mostly_english("已經完成部署，測試全部通過，請放心 deployed ok"));
        assert!(!is_mostly_english("short"), "拉丁字母不足 20");
        assert!(!is_mostly_english("```\nlots of english code here and more and more\n```\n好"), "程式碼區塊不算");
        assert!(!is_mostly_english("see https://example.com/a/very/long/path/name/here"), "網址不算");
    }

    #[tokio::test]
    async fn other_top_level_bot_blocked_pushes_and_filters_children_and_schedulers() {
        let _g = SENDER_TESTS.lock().await;
        clear_presence();
        let env = crate::testing::env().await;
        let app = env.app.clone();
        save_subs(&app.data_dir, &[fresh_sub("https://push.example/o").0]).unwrap();
        let (tx, mut rx) = tokio::sync::mpsc::unbounded_channel::<Value>();
        set_test_sender(Some(Arc::new(move |_s: Subscription, body: Vec<u8>| {
            let _ = tx.send(serde_json::from_slice(&body).unwrap());
            Box::pin(async { SendOutcome::Sent })
        })));
        let n = Arc::new(MainNotifier::default());
        *n.settle.lock().unwrap() = Some(Duration::ZERO);

        let bot = crate::testing::claude_bot(&app, &env.project_id, "頂層一般").await;
        let run_id = crate::testing::fake_run(&app, &bot.id).await;
        sqlx::query("UPDATE runs SET agent_status = 'blocked' WHERE id = ?").bind(&run_id).execute(&app.db).await.unwrap();
        let ev = |b: &str, st: &str| crate::state::WsEvent { seq: 1, kind: "bot_status".into(), data: json!({"bot_id": b, "run": {"agent_status": st}}) };
        handle_event(&app, &n, &ev(&bot.id, "blocked")).await;
        let got = tokio::time::timeout(Duration::from_secs(10), rx.recv()).await.expect("其他頂層 bot blocked 要推").unwrap();
        assert_eq!(got["title"], "頂層一般（proj）");
        assert!(got["body"].as_str().unwrap().starts_with("需要你回應"), "{got}");

        let child = crate::testing::claude_bot(&app, &env.project_id, "子代理").await;
        sqlx::query("UPDATE bots SET managed_by = 'child', parent_bot_id = ? WHERE id = ?").bind(&bot.id).bind(&child.id).execute(&app.db).await.unwrap();
        let child_run = crate::testing::fake_run(&app, &child.id).await;
        sqlx::query("UPDATE runs SET agent_status = 'blocked' WHERE id = ?").bind(&child_run).execute(&app.db).await.unwrap();
        handle_event(&app, &n, &ev(&child.id, "blocked")).await;
        tokio::time::sleep(Duration::from_millis(50)).await;
        assert!(rx.try_recv().is_err(), "子 agent blocked 絕不推播");

        let sched = crate::testing::claude_bot(&app, &env.project_id, "排程專屬").await;
        sqlx::query("UPDATE bots SET role = 'scheduler' WHERE id = ?").bind(&sched.id).execute(&app.db).await.unwrap();
        let sched_run = crate::testing::fake_run(&app, &sched.id).await;
        sqlx::query("UPDATE runs SET agent_status = 'blocked' WHERE id = ?").bind(&sched_run).execute(&app.db).await.unwrap();
        handle_event(&app, &n, &ev(&sched.id, "blocked")).await;
        tokio::time::sleep(Duration::from_millis(50)).await;
        assert!(rx.try_recv().is_err(), "排程專屬 bot blocked 絕不推播");

        let n2 = Arc::new(MainNotifier::default());
        *n2.settle.lock().unwrap() = Some(Duration::ZERO);
        write_private(&settings_path(&app.data_dir), br#"{"other_bots":false}"#).unwrap();
        let bot2 = crate::testing::claude_bot(&app, &env.project_id, "頂層二號").await;
        let run2 = crate::testing::fake_run(&app, &bot2.id).await;
        sqlx::query("UPDATE runs SET agent_status = 'blocked' WHERE id = ?").bind(&run2).execute(&app.db).await.unwrap();
        handle_event(&app, &n2, &ev(&bot2.id, "blocked")).await;
        tokio::time::sleep(Duration::from_millis(50)).await;
        assert!(rx.try_recv().is_err(), "other_bots 關閉時不推");
        write_private(&settings_path(&app.data_dir), br#"{"other_bots":true}"#).unwrap();

        record_presence("c", Presence { bot_id: Some(bot2.id.clone()), visible: true, idle_secs: 1, mobile: false, received: std::time::Instant::now() });
        let n3 = Arc::new(MainNotifier::default());
        *n3.settle.lock().unwrap() = Some(Duration::ZERO);
        handle_event(&app, &n3, &ev(&bot2.id, "blocked")).await;
        tokio::time::sleep(Duration::from_millis(50)).await;
        assert!(rx.try_recv().is_err(), "正在看該其他 bot 時不推");
        clear_presence();

        set_test_sender(None);
    }

    #[test]
    fn schedule_bot_unavailable_payload_format() {
        let p = schedule_bot_unavailable_payload("S5", "每日報告", "bot 已刪除", "p1", "sch1", "occ1");
        assert_eq!(p["title"], "S5 每日報告");
        assert_eq!(p["body"], "綁定的 bot 不可用（bot 已刪除）");
        assert_eq!(p["tag"], "schedule:occ1");
        assert_eq!(p["url"], "/?schedule=sch1&project=p1&occurrence=occ1");
    }

    #[tokio::test]
    async fn schedule_bot_unavailable_pushes_once_and_respects_switch() {
        let _g = SENDER_TESTS.lock().await;
        clear_sched_wait_notified();
        let env = crate::testing::env().await;
        let app = env.app.clone();
        save_subs(&app.data_dir, &[fresh_sub("https://push.example/t").0]).unwrap();
        let (tx, mut rx) = tokio::sync::mpsc::unbounded_channel::<Value>();
        set_test_sender(Some(Arc::new(move |_sub: Subscription, body: Vec<u8>| {
            let _ = tx.send(serde_json::from_slice(&body).unwrap());
            Box::pin(async { SendOutcome::Sent })
        })));

        spawn_schedule_bot_unavailable_push(&app, "S5", "每日報告", "bot 已刪除", "p1", "sch1", "occ1");
        let got = tokio::time::timeout(Duration::from_secs(10), rx.recv()).await.expect("應收到推播").unwrap();
        assert_eq!(got["title"], "S5 每日報告");
        assert_eq!(got["body"], "綁定的 bot 不可用（bot 已刪除）");

        spawn_schedule_bot_unavailable_push(&app, "S5", "每日報告", "bot 已刪除", "p1", "sch1", "occ1");
        assert!(rx.try_recv().is_err(), "同 occurrence 不重複推播");

        write_private(&settings_path(&app.data_dir), br#"{"schedules":false}"#).unwrap();
        spawn_schedule_bot_unavailable_push(&app, "S5", "每日報告", "bot 已刪除", "p1", "sch1", "occ2");
        assert!(rx.try_recv().is_err(), "開關關閉不推播");

        write_private(&settings_path(&app.data_dir), br#"{"schedules":true}"#).unwrap();
        spawn_schedule_bot_unavailable_push(&app, "S5", "每日報告", "bot 已刪除", "p1", "sch1", "occ3");
        let got3 = tokio::time::timeout(Duration::from_secs(10), rx.recv()).await.expect("開關開啟應收到推播").unwrap();
        assert_eq!(got3["title"], "S5 每日報告");
        assert_eq!(got3["body"], "綁定的 bot 不可用（bot 已刪除）");

        set_test_sender(None);
        clear_sched_wait_notified();
    }

    #[tokio::test]
    async fn host_and_bot_incident_push_dedup_and_recovery() {
        let _g = SENDER_TESTS.lock().await;
        clear_presence();
        let env = crate::testing::env().await;
        let app = env.app.clone();
        save_subs(&app.data_dir, &[fresh_sub("https://push.example/t").0]).unwrap();
        let (tx, mut rx) = tokio::sync::mpsc::unbounded_channel::<Value>();
        set_test_sender(Some(Arc::new(move |_sub: Subscription, body: Vec<u8>| {
            let _ = tx.send(serde_json::from_slice(&body).unwrap());
            Box::pin(async { SendOutcome::Sent })
        })));
        let notifier = Arc::new(IncidentNotifier::default());

        let host_inc = json!({
            "id": "inc_host_h1",
            "kind": "host_disconnected",
            "resource": "h1",
            "status": "open",
            "detail": {}
        });
        assert!(handle_incident(&app, &notifier, &host_inc).await);
        let got = tokio::time::timeout(Duration::from_secs(5), rx.recv()).await.expect("host open 應送推播").unwrap();
        assert_eq!(got["title"], "主機 h1");
        assert_eq!(got["body"], "h1 已斷線");
        assert_eq!(got["url"], "/hosts");

        assert!(!handle_incident(&app, &notifier, &host_inc).await);
        let host_inc_new_id = json!({
            "id": "inc_host_h1_2",
            "kind": "host_disconnected",
            "resource": "h1",
            "status": "open",
            "detail": {}
        });
        assert!(!handle_incident(&app, &notifier, &host_inc_new_id).await);
        assert!(rx.try_recv().is_err(), "節流期間不應送出");

        let host_resolved = json!({
            "id": "inc_host_h1",
            "kind": "host_disconnected",
            "resource": "h1",
            "status": "resolved",
            "detail": {}
        });
        assert!(handle_incident(&app, &notifier, &host_resolved).await);
        let got = tokio::time::timeout(Duration::from_secs(5), rx.recv()).await.expect("host resolved 應送推播").unwrap();
        assert_eq!(got["title"], "主機 h1");
        assert_eq!(got["body"], "h1 已恢復");

        assert!(!handle_incident(&app, &notifier, &host_resolved).await);
        assert!(rx.try_recv().is_err(), "已恢復只推一次");

        let ghost_resolved = json!({
            "id": "inc_ghost",
            "kind": "host_disconnected",
            "resource": "h2",
            "status": "resolved",
            "detail": {}
        });
        assert!(!handle_incident(&app, &notifier, &ghost_resolved).await);
        assert!(rx.try_recv().is_err(), "未 open 不推 resolved");

        let bot = crate::testing::claude_bot(&app, &env.project_id, "工作bot").await;
        let bot_inc = json!({
            "id": "inc_bot_b1",
            "kind": "bot_stopped",
            "resource": bot.id,
            "status": "open",
            "detail": {"bot_id": bot.id, "name": bot.name}
        });
        assert!(handle_incident(&app, &notifier, &bot_inc).await);
        let got = tokio::time::timeout(Duration::from_secs(5), rx.recv()).await.expect("bot stopped 應送推播").unwrap();
        assert_eq!(got["title"], bot.name);
        assert_eq!(got["body"], format!("{} 已停止（自動補開失敗）", bot.name));
        assert_eq!(got["url"], format!("/bots/{}", bot.id));

        let bot_resolved = json!({
            "id": "inc_bot_b1",
            "kind": "bot_stopped",
            "resource": bot.id,
            "status": "resolved",
            "detail": {"bot_id": bot.id, "name": bot.name}
        });
        assert!(handle_incident(&app, &notifier, &bot_resolved).await);
        let got = tokio::time::timeout(Duration::from_secs(5), rx.recv()).await.expect("bot recovered 應送推播").unwrap();
        assert_eq!(got["title"], bot.name);
        assert_eq!(got["body"], format!("{} 已恢復", bot.name));

        let child_bot = crate::testing::claude_bot(&app, &env.project_id, "子代理").await;
        sqlx::query("UPDATE bots SET managed_by = 'child' WHERE id = ?").bind(&child_bot.id).execute(&app.db).await.unwrap();
        let child_inc = json!({
            "id": "inc_child",
            "kind": "bot_stopped",
            "resource": child_bot.id,
            "status": "open",
            "detail": {"bot_id": child_bot.id, "name": child_bot.name}
        });
        assert!(!handle_incident(&app, &notifier, &child_inc).await);
        assert!(rx.try_recv().is_err(), "子 agent 不推");

        let notifier2 = Arc::new(IncidentNotifier::default());
        write_private(&settings_path(&app.data_dir), br#"{"hosts":false}"#).unwrap();
        assert!(!handle_incident(&app, &notifier2, &host_inc).await);
        assert!(rx.try_recv().is_err(), "開關關了不推");

        set_test_sender(None);
    }

    #[tokio::test]
    async fn settings_roundtrip_user_only() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let user = || Extension(RequestPrincipal::User);
        let s = get_settings(State(app.clone()), user()).await.unwrap().0;
        assert_eq!(s["main_bots"], true, "預設開");
        assert_eq!(s["other_bots"], true, "預設開");
        assert_eq!(s["hosts"], true, "預設開");
        assert_eq!(s["schedules"], true, "預設開");
        assert_eq!(s["ops"], true, "系統警報預設開");
        put_settings(State(app.clone()), user(), Json(SettingsInput { main_bots: Some(false), ..Default::default() })).await.unwrap();
        assert_eq!(get_settings(State(app.clone()), user()).await.unwrap().0["main_bots"], false);
        let bot = || Extension(RequestPrincipal::Bot("b1".into()));
        assert!(matches!(get_settings(State(app.clone()), bot()).await, Err(LcError::Forbidden(_))));
        assert!(matches!(put_settings(State(app), bot(), Json(SettingsInput { main_bots: Some(true), ..Default::default() })).await, Err(LcError::Forbidden(_))));
        assert!(matches!(post_presence(bot(), Json(PresenceInput { client_id: "c".into(), bot_id: None, visible: true, idle_secs: 0, mobile: false })).await, Err(LcError::Forbidden(_))));
    }

    #[test]
    fn system_alerts_only_whitelisted_reasons_and_keep_their_tag() {
        let swap = json!({"source": "daemon-update-kick", "reason": "swap_rolled_back", "detail": "換上 a1b2c3d 失敗、已回滾到 9f8e7d6"});
        let p = system_alert_notice("ops_alert", &swap).unwrap();
        assert_eq!(p["title"], "換版失敗，已回滾");
        assert_eq!(p["tag"], "ops:swap_rolled_back");
        assert_eq!(p["url"], "/");
        assert!(system_alert_notice("ops_alert", &json!({"reason": "check_failing", "detail": "x"})).is_none());
        assert!(system_alert_notice("ops_alert", &json!({"detail": "no reason"})).is_none());
        let gave_up = system_alert_notice("watchdog_gave_up", &json!({"attempts": 3, "why": "CLI 起來就死"})).unwrap();
        assert!(gave_up["body"].as_str().unwrap().contains("3 次"));
        assert!(system_alert_notice("turn_updated", &json!({})).is_none());
        let disk = system_alert_notice("ops_alert", &json!({"reason": "disk_low", "detail": "ubuntu 磁碟剩 4 GB（96%）"})).unwrap();
        assert_eq!(disk["body"], "ubuntu 磁碟剩 4 GB（96%）");
        let herdr = system_alert_notice("ops_alert", &json!({"reason": "herdr_unexpected_restart", "resumed_count": 12, "failed_count": 2, "children_lost_count": 0})).unwrap();
        assert_eq!(herdr["body"], "已復原 12 顆、失敗 2 顆、遺失 0 顆");
    }

    #[test]
    fn system_alert_push_gate_respects_switch_subs_and_presence() {
        assert!(should_push_system_alert(true, true, false));
        assert!(!should_push_system_alert(false, true, false), "開關關掉");
        assert!(!should_push_system_alert(true, false, false), "沒有訂閱");
        assert!(!should_push_system_alert(true, true, true), "任一分頁正看著就不推");
    }

    #[test]
    fn any_page_watching_counts_visible_recent_pages_only() {
        clear_presence();
        assert!(!user_is_present());
        record_presence("c1", Presence { bot_id: None, visible: false, idle_secs: 0, mobile: false, received: std::time::Instant::now() });
        assert!(!user_is_present(), "隱藏的分頁不算");
        record_presence("c2", Presence { bot_id: None, visible: true, idle_secs: 600, mobile: false, received: std::time::Instant::now() });
        assert!(!user_is_present(), "太久沒互動不算");
        record_presence("c3", Presence { bot_id: Some("b9".into()), visible: true, idle_secs: 5, mobile: false, received: std::time::Instant::now() });
        assert!(user_is_present());
        clear_presence();
    }

    #[test]
    fn desktop_in_use_needs_a_visible_fresh_recently_used_non_mobile_page() {
        let _ = SENDER_TESTS.try_lock();
        clear_presence();
        let now = std::time::Instant::now();
        let desk = |visible, idle, received| Presence { bot_id: Some("a".into()), visible, idle_secs: idle, mobile: false, received };
        record_presence("d", desk(true, 30, now));
        assert!(desktop_in_use(), "互動 30 秒內");
        record_presence("d", desk(true, 181, now));
        assert!(!desktop_in_use(), "超過 180 秒沒互動");
        record_presence("d", desk(false, 0, now));
        assert!(!desktop_in_use(), "頁面不可見");
        record_presence("d", desk(true, 0, now.checked_sub(PRESENCE_STALE + Duration::from_secs(1)).unwrap()));
        assert!(!desktop_in_use(), "回報過期");
        clear_presence();
        record_presence("m", Presence { bot_id: None, visible: true, idle_secs: 0, mobile: true, received: now });
        assert!(!desktop_in_use(), "只有手機不算桌面");
        clear_presence();
    }

    #[tokio::test]
    async fn desktop_in_use_suppresses_other_bots_pushes_until_turned_off() {
        let _g = SENDER_TESTS.lock().await;
        clear_presence();
        let (env, bot_id, n, mut rx) = primary_env().await;
        let app = env.app.clone();
        for t in ["d1", "d2", "d3"] {
            add_reply(&env, &bot_id, t, "ok").await;
        }
        record_presence("desk", Presence { bot_id: Some("another-bot".into()), visible: true, idle_secs: 30, mobile: false, received: std::time::Instant::now() });
        handle_event(&app, &n, &turn_ev(&bot_id, "d1", "completed")).await;
        assert!(rx.try_recv().is_err(), "桌面正在用（看別顆 bot）：不推");

        let notifier = Arc::new(IncidentNotifier::default());
        let stopped = crate::testing::claude_bot(&app, &env.project_id, "停掉的").await;
        let inc = json!({"id": "inc_desk", "kind": "bot_stopped", "resource": stopped.id, "status": "open", "detail": {"bot_id": stopped.id, "name": stopped.name}});
        assert!(!handle_incident(&app, &notifier, &inc).await, "桌面正在用：bot 停止也不推");

        record_presence("desk", Presence { bot_id: Some("another-bot".into()), visible: true, idle_secs: 200, mobile: false, received: std::time::Instant::now() });
        handle_event(&app, &n, &turn_ev(&bot_id, "d2", "completed")).await;
        assert!(rx.try_recv().is_ok(), "桌面閒置超過 180 秒：推");

        write_private(&settings_path(&app.data_dir), br#"{"suppress_when_desktop_active":false}"#).unwrap();
        record_presence("desk", Presence { bot_id: Some("another-bot".into()), visible: true, idle_secs: 1, mobile: false, received: std::time::Instant::now() });
        let n2 = Arc::new(MainNotifier::default());
        handle_event(&app, &n2, &turn_ev(&bot_id, "d3", "completed")).await;
        assert!(rx.try_recv().is_ok(), "開關關掉：回到舊行為，推");
        clear_presence();
        set_test_sender(None);
    }

    #[test]
    fn phone_in_foreground_suppression_and_desktop_fallback() {
        let _ = SENDER_TESTS.try_lock();
        clear_presence();
        let parsed: PresenceInput = serde_json::from_str(r#"{"client_id":"c","visible":true,"idle_secs":0}"#).unwrap();
        assert!(!parsed.mobile);

        record_presence("m1", Presence { bot_id: None, visible: true, idle_secs: 300, mobile: true, received: std::time::Instant::now() });
        assert!(phone_in_foreground());
        assert!(!user_is_watching("b1"));
        assert!(!user_is_present());

        let n = MainNotifier::default();
        assert!(!n.admit("b1", MainKind::Done, "t1", user_is_watching("b1") || phone_in_foreground()));
        clear_presence();
        assert!(!n.admit("b1", MainKind::Done, "t1", false), "被抑制的回合不補送");

        record_presence("m2", Presence { bot_id: None, visible: false, idle_secs: 0, mobile: true, received: std::time::Instant::now() });
        assert!(!phone_in_foreground());
        clear_presence();

        let expired = std::time::Instant::now().checked_sub(PRESENCE_STALE + Duration::from_secs(1)).unwrap();
        record_presence("m3", Presence { bot_id: None, visible: true, idle_secs: 0, mobile: true, received: expired });
        assert!(!phone_in_foreground());
        clear_presence();

        record_presence("d1", Presence { bot_id: Some("b1".into()), visible: true, idle_secs: 5, mobile: false, received: std::time::Instant::now() });
        assert!(!phone_in_foreground());
        assert!(user_is_watching("b1"));
        assert!(!user_is_watching("b2"));
        assert!(user_is_present());
        clear_presence();
    }

    #[test]
    fn a_login_expiry_notice_skipped_for_the_phone_is_not_marked_sent() {
        let _ = SENDER_TESTS.try_lock();
        clear_presence();
        clear_notifier();
        let n = notifier();
        record_presence("m1", Presence { bot_id: None, visible: true, idle_secs: 0, mobile: true, received: std::time::Instant::now() });
        assert!(!login_expiry_admitted(phone_in_foreground(), n, "h", "a", "3d"), "手機在前景：這一次不收");
        assert!(n.login_expiry_sent.lock().unwrap().is_empty(), "被前景擋下就不記 stage");
        clear_presence();
        assert!(login_expiry_admitted(phone_in_foreground(), n, "h", "a", "3d"), "離開前景，下一輪照樣送");
        assert!(!login_expiry_admitted(false, n, "h", "a", "3d"), "同一 stage 仍去重");
        n.forget_login_expiry("h", "a", "3d");
        assert!(login_expiry_admitted(false, n, "h", "a", "3d"), "送出前才被抑制（broadcast 丟掉）→ 收回後可再送");
        clear_notifier();
    }

    #[tokio::test]
    async fn close_pushes_skip_apple_endpoints_because_ios_draws_a_blank_card_for_them() {
        let _g = SENDER_TESTS.lock().await;
        clear_presence();
        let dir = crate::testing::scratch_dir("am-webpush-apple-close");
        save_subs(&dir, &[fresh_sub("https://web.push.apple.com/abc").0, fresh_sub("https://fcm.googleapis.com/x").0]).unwrap();
        let seen = Arc::new(std::sync::Mutex::new(Vec::<String>::new()));
        let seen_c = seen.clone();
        set_test_sender(Some(Arc::new(move |sub, _body| {
            seen_c.lock().unwrap().push(sub.endpoint.clone());
            Box::pin(async { SendOutcome::Sent })
        })));
        assert_eq!(broadcast(&dir, None, &json!({"tag": "bot:b1:done", "close": true})).await, (1, 0, 0));
        assert_eq!(*seen.lock().unwrap(), vec!["https://fcm.googleapis.com/x".to_string()], "關閉指令不送 Apple");
        seen.lock().unwrap().clear();
        assert_eq!(broadcast(&dir, None, &json!({"title": "t", "body": "b", "tag": "bot:b1:done"})).await, (2, 0, 0));
        assert_eq!(seen.lock().unwrap().len(), 2, "一般推播 Apple 照送");
        set_test_sender(None);
        let _ = std::fs::remove_dir_all(&dir);
    }

    #[tokio::test]
    async fn broadcast_suppresses_non_close_payloads_while_phone_is_in_foreground() {
        let _g = SENDER_TESTS.lock().await;
        clear_presence();
        let dir = crate::testing::scratch_dir("am-webpush-phone-fg");
        save_subs(&dir, &[fresh_sub("https://push.example/fg").0]).unwrap();
        let sent = Arc::new(std::sync::Mutex::new(Vec::<Value>::new()));
        let sent_c = sent.clone();
        set_test_sender(Some(Arc::new(move |_sub, body| {
            let v: Value = serde_json::from_slice(&body).unwrap();
            sent_c.lock().unwrap().push(v);
            Box::pin(async { SendOutcome::Sent })
        })));

        record_presence("m-fg", Presence { bot_id: None, visible: true, idle_secs: 120, mobile: true, received: std::time::Instant::now() });
        assert_eq!(broadcast(&dir, None, &json!({"title": "排程完成", "body": "ok", "tag": "sched:1"})).await, (0, 0, 0));
        assert!(sent.lock().unwrap().is_empty(), "手機前景時應抑制所有非 close 推播");

        assert_eq!(broadcast(&dir, None, &json!({"tag": "bot:b1:done", "close": true})).await, (1, 0, 0));
        assert_eq!(sent.lock().unwrap().len(), 1, "靜默關閉舊通知不受前景抑制");

        clear_presence();
        assert_eq!(broadcast(&dir, None, &json!({"title": "排程完成", "body": "ok", "tag": "sched:2"})).await, (1, 0, 0));
        assert_eq!(sent.lock().unwrap().len(), 2);
        set_test_sender(None);
        let _ = std::fs::remove_dir_all(&dir);
    }

    #[test]
    fn update_notices_and_build_change_and_exhaustion() {
        let up = json!({"kind": "codex", "latest_version": "0.130.0", "notify": "update"});
        let (key, p) = update_notice("upstream_update", &up).unwrap();
        assert_eq!(key, "upstream:codex:0.130.0");
        assert_eq!(p["body"], "codex CLI 有新版 0.130.0");
        assert!(update_notice("upstream_update", &json!({"kind": "codex", "latest_version": "1", "notify": null})).is_none());
        assert!(update_notice("upstream_update", &json!({"kind": "codex", "latest_version": "1", "notify": "error"})).is_none());
        let auto_err = json!({"kind": "codex", "host": "local", "notify": "error", "auto_update": true, "text": "local 的 codex 自動安裝失敗：逾時"});
        let (err_key, err_p) = update_notice("upstream_update", &auto_err).unwrap();
        assert_eq!(err_key, "auto_update_error:local:codex");
        assert_eq!(err_p["body"], "local 的 codex 自動安裝失敗：逾時");
        let done = json!({"ok": true, "kind": "claude", "host": "mac_builder", "target_version": "2.1.300"});
        assert_eq!(update_notice("cli_update_done", &done).unwrap().1["body"], "claude CLI 已更新到 2.1.300");
        assert!(update_notice("cli_update_done", &json!({"ok": false, "kind": "claude", "target_version": "2"})).is_none());
        let dir = crate::testing::scratch_dir("am-webpush-build");
        assert!(!build_changed(&dir, "aaa1111"), "第一次沒有紀錄");
        assert!(!build_changed(&dir, "aaa1111"), "沒換版");
        assert!(build_changed(&dir, "bbb2222"), "換版要偵測到（但 AG Man 自己換版不推播）");
        assert!(!build_changed(&dir, "bbb2222"));
        let _ = std::fs::remove_dir_all(&dir);
        let now = chrono::DateTime::parse_from_rfc3339("2026-11-10T00:00:00Z").unwrap().with_timezone(&chrono::Utc);
        assert_eq!(exhaustion_marker(&json!({"limit_hit": {"at": "A", "until": "2026-11-10T05:00:00Z"}}), now).unwrap(), "hit:A");
        assert!(exhaustion_marker(&json!({"limit_hit": {"at": "A", "until": "2026-11-09T05:00:00Z"}}), now).is_none(), "撞限已過期");
        assert_eq!(exhaustion_marker(&json!({"five_hour": {"used_pct": 100, "resets_at": "2026-11-10T03:00:00Z"}}), now).unwrap(), "win:five_hour:2026-11-10T03:00:00Z");
        assert!(exhaustion_marker(&json!({"five_hour": {"used_pct": 80, "resets_at": "2026-11-10T03:00:00Z"}}), now).is_none());
    }

    #[tokio::test]
    async fn upstream_update_pushes_once_per_version_and_respects_switch() {
        let _g = SENDER_TESTS.lock().await;
        let (env, _bot, n, mut rx) = primary_env().await;
        let app = env.app.clone();
        let ev = |v: &str| crate::state::WsEvent { seq: 1, kind: "upstream_update".into(), data: json!({"kind": "codex", "latest_version": v, "notify": "update"}) };
        handle_event(&app, &n, &ev("0.130.0")).await;
        assert_eq!(rx.try_recv().unwrap()["body"], "codex CLI 有新版 0.130.0");
        handle_event(&app, &n, &ev("0.130.0")).await;
        assert!(rx.try_recv().is_err(), "同版本只推一次");
        handle_event(&app, &n, &ev("0.131.0")).await;
        assert!(rx.try_recv().is_ok(), "新版本再推");
        write_private(&settings_path(&app.data_dir), br#"{"updates":false}"#).unwrap();
        handle_event(&app, &n, &ev("0.132.0")).await;
        assert!(rx.try_recv().is_err(), "開關關了不推");
        set_test_sender(None);
    }

    #[test]
    fn format_auth_payload_formatting() {
        let p1 = format_auth_payload("local", "codex", "co0", &["b1".into()], &["sn-wkr".into()]);
        assert_eq!(p1["title"], "codex co0 被登出");
        assert_eq!(p1["body"], "sn-wkr 受影響，需重新登入");
        assert_eq!(p1["url"], "/bots/b1");
        assert_eq!(p1["tag"], "auth:local:codex:co0");

        let p2 = format_auth_payload("local", "claude", "cc1", &["b1".into(), "b2".into()], &["sn-wkr".into(), "hk-wkr".into()]);
        assert_eq!(p2["title"], "claude cc1 被登出");
        assert_eq!(p2["body"], "sn-wkr、hk-wkr 共 2 顆 bot 受影響，需重新登入");

        let p3 = format_auth_payload("local", "codex", "co0", &["b1".into(), "b2".into(), "b3".into()], &["sn-wkr".into(), "hk-wkr".into(), "am-repo".into()]);
        assert_eq!(p3["title"], "codex co0 被登出");
        assert_eq!(p3["body"], "sn-wkr、hk-wkr… 共 3 顆 bot 受影響，需重新登入");

        let pr = format_auth_payload("ubuntu", "claude", "cc1", &["b1".into()], &["sn-wkr".into()]);
        assert_eq!(pr["title"], "claude cc1（ubuntu）被登出");

        let pa = format_auth_payload("local", "agy", "", &["b1".into()], &["agy-wkr".into()]);
        assert_eq!(pa["title"], "agy ag0 被登出", "agy 的預設帳號叫 ag0");
    }

    #[test]
    fn format_quota_payload_formatting() {
        let ids4_of = |n: usize| -> Vec<String> { (1..=n).map(|i| format!("x{i}")).collect() };
        let bots: Vec<String> = (1..=7).map(|i| format!("wkr-{i}")).collect();
        let ids: Vec<String> = (1..=7).map(|i| format!("b{i}")).collect();
        let until = "2026-11-12T11:00:00Z";
        let p = format_quota_payload("local", "claude", Some("cc1"), None, Some(until), &ids, &bots, "local/claude:cc1");
        assert_eq!(p["title"], "cc1 額度用完");
        assert!(p["body"].as_str().unwrap().starts_with("wkr-1、wkr-2… 共 7 顆停擺，"));
        assert!(p["body"].as_str().unwrap().ends_with("重置"));
        assert_eq!(p["url"], "/bots/b1");
        assert_eq!(p["tag"], "quota:local/claude:cc1");

        let pa = format_quota_payload("local", "agy", None, None, None, &ids4_of(1), &ids4_of(1), "agy");
        assert_eq!(pa["title"], "ag0 額度用完");
        assert_eq!(format_quota_payload("m4p", "agy", Some("ag1"), None, None, &ids4_of(1), &ids4_of(1), "m4p/agy:ag1")["title"], "ag1（m4p）額度用完");
        assert_eq!(format_auth_payload("local", "agy", "", &ids4_of(1), &ids4_of(1))["title"], "agy ag0 被登出");
        assert_eq!(format_auth_payload("local", "agy", "ag1", &ids4_of(1), &ids4_of(1))["title"], "agy ag1 被登出");

        let bots4: Vec<String> = (1..=4).map(|i| format!("b-{i}")).collect();
        let ids4: Vec<String> = (1..=4).map(|i| format!("id-{i}")).collect();
        let p4 = format_quota_payload("local", "codex", None, Some("five_hour"), None, &ids4, &bots4, "codex");
        assert_eq!(p4["title"], "codex 5h 額度用完");
        assert_eq!(p4["body"], "b-1、b-2… 共 4 顆停擺");

        let premote = format_quota_payload("ubuntu", "claude", Some("cc2"), Some("seven_day"), None, &ids4, &bots4, "ubuntu/claude:cc2");
        assert_eq!(premote["title"], "cc2 7d（ubuntu）額度用完");
    }

    #[test]
    fn notifier_admit_and_dedup() {
        let n = AuthQuotaNotifier::default();
        assert!(n.admit_auth("local", "claude", "cc1"));
        assert!(!n.admit_auth("local", "claude", "cc1"), "短期內不可重複推");
        assert!(n.admit_auth("local", "claude", "cc2"), "不同身份可推");
        n.clear_auth("local", "claude", "cc1");
        assert!(n.admit_auth("local", "claude", "cc1"), "clear 後可重推");

        let u1 = "2026-11-12T11:00:00Z";
        let u2 = "2026-11-12T16:00:00Z";
        assert!(n.admit_quota("claude:cc1", Some("five_hour"), Some(u1)));
        assert!(!n.admit_quota("claude:cc1", Some("five_hour"), Some(u1)), "同窗不可重複推");
        assert!(n.admit_quota("claude:cc1", Some("five_hour"), Some(u2)), "新重置窗可推");
        n.clear_quota("claude:cc1");
        assert!(n.admit_quota("claude:cc1", Some("five_hour"), Some(u2)), "clear 後可重推");
    }

    #[tokio::test]
    async fn push_settings_roundtrip_and_permissions() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let user = || Extension(RequestPrincipal::User);
        let bot = || Extension(RequestPrincipal::Bot("b1".into()));

        let res = get_settings(State(app.clone()), user()).await.unwrap().0;
        assert_eq!(res["auth"], true);
        assert_eq!(res["quota"], true);
        assert_eq!(res["jev_filter"], true);
        assert_eq!(res["suppress_when_desktop_active"], true, "預設開");

        let off = put_settings(State(app.clone()), user(), Json(SettingsInput { suppress_when_desktop_active: Some(false), ..Default::default() })).await.unwrap().0;
        assert_eq!(off["suppress_when_desktop_active"], false);
        assert!(!setting_enabled(&app.data_dir, "suppress_when_desktop_active"));

        let updated = put_settings(State(app.clone()), user(), Json(SettingsInput {
            auth: Some(false),
            jev_filter: Some(false),
            ..Default::default()
        })).await.unwrap().0;
        assert_eq!(updated["auth"], false);
        assert_eq!(updated["jev_filter"], false);
        assert_eq!(updated["quota"], true);
        assert_eq!(auth_enabled(&app.data_dir), false);
        assert_eq!(setting_enabled(&app.data_dir, "jev_filter"), false);
        assert_eq!(quota_enabled(&app.data_dir), true);

        assert!(matches!(get_settings(State(app.clone()), bot()).await, Err(LcError::Forbidden(_))));
        assert!(matches!(put_settings(State(app), bot(), Json(SettingsInput { auth: Some(true), ..Default::default() })).await, Err(LcError::Forbidden(_))));
    }

    #[tokio::test]
    async fn jev_filter_suppresses_low_priority_reply_and_releases_throttle() {
        let _g = SENDER_TESTS.lock().await;
        clear_presence();
        let (env, bot_id, n, mut rx) = primary_env().await;
        let app = env.app.clone();

        let scores = Arc::new(std::sync::Mutex::new(std::collections::VecDeque::from([
            Some(0.08_f64),
            Some(0.91_f64),
            None,
        ])));
        let scores_srv = scores.clone();
        let router = axum::Router::new().route(
            "/judge",
            axum::routing::post(move || {
                let s = scores_srv.lock().unwrap().pop_front().flatten();
                async move {
                    match s {
                        Some(prob) => (
                            axum::http::StatusCode::OK,
                            Json(json!({
                                "model": "jev-test",
                                "answers": { "should_notify": { "noul": prob } },
                                "usage": { "input_tokens": 42 }
                            })),
                        ),
                        None => (axum::http::StatusCode::INTERNAL_SERVER_ERROR, Json(json!({"error": "boom"}))),
                    }
                }
            }),
        );
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let srv = tokio::spawn(async move { let _ = axum::serve(listener, router).await; });

        let key_path = app.data_dir.join("jev.key");
        write_private(&key_path, b"test-jev-key").unwrap();
        let endpoint = format!("http://{addr}/judge");
        let key_file = key_path.to_string_lossy().to_string();
        let pid = env.project_id.clone();
        app.cfg
            .update(move |c| {
                c.judge.enabled = true;
                c.judge.projects = vec![pid];
                c.judge.endpoint = endpoint;
                c.judge.key_file = key_file;
                Ok(())
            })
            .await
            .unwrap();

        add_reply(&env, &bot_id, "t-ack", "已分配任務給 cc0-op-1，完成後回報").await;
        add_reply(&env, &bot_id, "t-real", "已修好並推上 main，測試全綠").await;
        add_reply(&env, &bot_id, "t-err", "這是 Jev 500 時的回覆").await;
        add_reply(&env, &bot_id, "t-off", "關閉過濾後直接推").await;

        handle_event(&app, &n, &turn_ev(&bot_id, "t-ack", "completed")).await;
        assert!(rx.try_recv().is_err(), "低分（0.08 < 0.35）應壓掉推播");
        let recorded: Option<f64> = sqlx::query_scalar("SELECT jev_is_live_ui FROM judge_shadow WHERE run_id = 't-ack' AND regex_verdict = 'push_worth'")
            .fetch_optional(&app.db)
            .await
            .unwrap()
            .flatten();
        assert_eq!(recorded, Some(0.08), "帳本應記下 push_worth 分數");

        handle_event(&app, &n, &turn_ev(&bot_id, "t-real", "completed")).await;
        let got = rx.try_recv().expect("前次被壓掉不應佔用節流，高分回覆應立即推播");
        assert!(got["body"].as_str().unwrap().contains("已修好並推上 main"));

        let n2 = Arc::new(MainNotifier::default());
        handle_event(&app, &n2, &turn_ev(&bot_id, "t-err", "completed")).await;
        assert!(rx.try_recv().is_ok(), "Jev 500 應 fail-open 照常推播");

        let n3 = Arc::new(MainNotifier::default());
        write_private(&settings_path(&app.data_dir), br#"{"main_bots":true,"jev_filter":false}"#).unwrap();
        handle_event(&app, &n3, &turn_ev(&bot_id, "t-off", "completed")).await;
        assert!(rx.try_recv().is_ok(), "jev_filter 關閉時直接推播");

        srv.abort();
        set_test_sender(None);
    }

    #[tokio::test]
    async fn auth_push_aggregates_bots_and_deduplicates() {
        let _g = SENDER_TESTS.lock().await;
        clear_notifier();
        let env = crate::testing::env().await;
        let app = env.app.clone();
        save_subs(&app.data_dir, &[fresh_sub("https://push.example/auth").0]).unwrap();

        let b1 = crate::testing::claude_bot(&app, &env.project_id, "b1-worker").await;
        let b2 = crate::testing::claude_bot(&app, &env.project_id, "b2-worker").await;
        let b3 = crate::testing::claude_bot(&app, &env.project_id, "b3-worker").await;
        for b in [&b1, &b2, &b3] {
            sqlx::query("UPDATE bots SET identity = 'cc1' WHERE id = ?").bind(&b.id).execute(&app.db).await.unwrap();
        }

        let (tx, mut rx) = tokio::sync::mpsc::unbounded_channel::<Value>();
        set_test_sender(Some(Arc::new(move |_sub: Subscription, body: Vec<u8>| {
            let _ = tx.send(serde_json::from_slice(&body).unwrap());
            Box::pin(async { SendOutcome::Sent })
        })));

        spawn_auth_push(&app, "local", "claude", "cc1");
        let got = tokio::time::timeout(Duration::from_secs(10), rx.recv()).await.expect("應收到 auth 推播").unwrap();
        assert_eq!(got["title"], "claude cc1 被登出");
        assert!(got["body"].as_str().unwrap().contains("共 3 顆 bot 受影響，需重新登入"), "{got}");

        spawn_auth_push(&app, "local", "claude", "cc1");
        tokio::time::sleep(Duration::from_millis(100)).await;
        assert!(rx.try_recv().is_err(), "同身份去重不重複推");

        clear_auth_push("local", "claude", "cc1");
        spawn_auth_push(&app, "local", "claude", "cc1");
        let got2 = tokio::time::timeout(Duration::from_secs(10), rx.recv()).await.expect("clear 後應再次收到推播").unwrap();
        assert_eq!(got2["title"], "claude cc1 被登出");

        write_private(&settings_path(&app.data_dir), br#"{"auth":false}"#).unwrap();
        clear_auth_push("local", "claude", "cc1");
        spawn_auth_push(&app, "local", "claude", "cc1");
        tokio::time::sleep(Duration::from_millis(100)).await;
        assert!(rx.try_recv().is_err(), "開關關閉不推");

        set_test_sender(None);
    }

    #[tokio::test]
    async fn reset_credit_offer_pushes_once_per_exhaustion_and_never_redeems() {
        let _g = SENDER_TESTS.lock().await;
        let (env, _bot, _n, mut rx) = primary_env().await;
        let app = env.app.clone();
        let now = chrono::DateTime::parse_from_rfc3339("2026-11-10T00:00:00Z").unwrap().with_timezone(&chrono::Utc);
        let snap = |at: &str| json!({"kinds": {
            "mac_builder/codex:co0": {"limit_hit": {"at": at, "until": "2026-11-10T05:00:00Z"}, "reset_credits": {"available": 2}, "held_bots": ["a", "b"]},
            "codex": {"limit_hit": {"at": at, "until": "2026-11-10T05:00:00Z"}, "reset_credits": {"available": 0}},
            "claude": {"limit_hit": {"at": at}, "reset_credits": {"available": 3}},
        }});
        assert_eq!(scan_reset_credits(&app, &snap("T1"), now).await, 1, "只有 codex 且有券的帳號");
        let got = rx.try_recv().unwrap();
        assert_eq!(got["body"], "codex 額度用完，有 2 張重置券可用（影響：a、b）");
        assert_eq!(got["url"], "/?reset_offer=mac_builder%2Fcodex%3Aco0");
        assert_eq!(scan_reset_credits(&app, &snap("T1"), now).await, 0, "同一次停工只推一次");
        assert!(rx.try_recv().is_err());
        assert_eq!(scan_reset_credits(&app, &snap("T2"), now).await, 1, "新的一次停工再推");
        write_private(&settings_path(&app.data_dir), br#"{"reset_credits":false}"#).unwrap();
        assert_eq!(scan_reset_credits(&app, &snap("T3"), now).await, 0, "開關關了不推");
        set_test_sender(None);
    }

    #[tokio::test]
    async fn reset_credit_snooze_suppresses_push_then_same_event_pushes_after_expiry() {
        let _g = SENDER_TESTS.lock().await;
        let (env, _bot, _n, mut rx) = primary_env().await;
        let app = env.app.clone();
        let t = |s: &str| chrono::DateTime::parse_from_rfc3339(s).unwrap().with_timezone(&chrono::Utc);
        let now = t("2026-11-10T00:00:00Z");
        let snap = json!({"kinds": {
            "mac_builder/codex:co0": {"limit_hit": {"at": "T1", "until": "2026-11-10T05:00:00Z"}, "reset_credits": {"available": 2}},
        }});
        let key = "mac_builder/codex:co0";
        crate::reset_offer_snooze::set(&app.data_dir, key, now + chrono::Duration::hours(1), now).unwrap();
        assert_eq!(scan_reset_credits(&app, &snap, now).await, 0, "暫停中不推");
        assert!(rx.try_recv().is_err());
        assert_eq!(scan_reset_credits(&app, &snap, now + chrono::Duration::minutes(59)).await, 0);
        assert_eq!(scan_reset_credits(&app, &snap, now + chrono::Duration::hours(2)).await, 1, "暫停過期後同一事件再推");
        assert!(rx.try_recv().is_ok());
        assert_eq!(scan_reset_credits(&app, &snap, now + chrono::Duration::hours(2)).await, 0, "推過就不重推");
        crate::reset_offer_snooze::set(&app.data_dir, key, now + chrono::Duration::hours(4), now + chrono::Duration::hours(2)).unwrap();
        assert_eq!(scan_reset_credits(&app, &snap, now + chrono::Duration::hours(3)).await, 0, "暫停中");
        assert_eq!(scan_reset_credits(&app, &snap, now + chrono::Duration::minutes(270)).await, 1, "過期後再推");
        set_test_sender(None);
    }

    #[tokio::test]
    async fn quota_push_aggregates_bots_and_deduplicates() {
        let _g = SENDER_TESTS.lock().await;
        clear_notifier();
        let env = crate::testing::env().await;
        let app = env.app.clone();
        save_subs(&app.data_dir, &[fresh_sub("https://push.example/quota").0]).unwrap();

        for i in 1..=4 {
            let b = crate::testing::claude_bot(&app, &env.project_id, &format!("codex-{i}")).await;
            sqlx::query("UPDATE bots SET kind = 'codex', identity = 'co0' WHERE id = ?").bind(&b.id).execute(&app.db).await.unwrap();
        }

        let (tx, mut rx) = tokio::sync::mpsc::unbounded_channel::<Value>();
        set_test_sender(Some(Arc::new(move |_sub: Subscription, body: Vec<u8>| {
            let _ = tx.send(serde_json::from_slice(&body).unwrap());
            Box::pin(async { SendOutcome::Sent })
        })));

        let until1 = "2026-11-12T11:00:00Z";
        spawn_quota_push(&app, "local", "codex:co0", Some("five_hour"), Some(until1));
        let got = tokio::time::timeout(Duration::from_secs(10), rx.recv()).await.expect("應收到 quota 推播").unwrap();
        assert_eq!(got["title"], "co0 5h 額度用完");
        assert!(got["body"].as_str().unwrap().contains("共 4 顆停擺"), "{got}");
        assert!(got["body"].as_str().unwrap().contains("重置"), "{got}");

        spawn_quota_push(&app, "local", "codex:co0", Some("five_hour"), Some(until1));
        tokio::time::sleep(Duration::from_millis(100)).await;
        assert!(rx.try_recv().is_err(), "同窗不重複推");

        let until2 = "2026-11-12T16:00:00Z";
        spawn_quota_push(&app, "local", "codex:co0", Some("five_hour"), Some(until2));
        let got2 = tokio::time::timeout(Duration::from_secs(10), rx.recv()).await.expect("新窗應收到推播").unwrap();
        assert_eq!(got2["title"], "co0 5h 額度用完");

        write_private(&settings_path(&app.data_dir), br#"{"quota":false}"#).unwrap();
        spawn_quota_push(&app, "local", "codex:co0", Some("five_hour"), Some("2026-11-12T21:00:00Z"));
        tokio::time::sleep(Duration::from_millis(100)).await;
        assert!(rx.try_recv().is_err(), "開關關閉不推");

        set_test_sender(None);
    }

    #[tokio::test]
    async fn login_expiry_push_sends_once_per_stage_and_resets_when_cleared() {
        let _g = SENDER_TESTS.lock().await;
        clear_notifier();
        let env = crate::testing::env().await;
        let app = env.app.clone();
        save_subs(&app.data_dir, &[fresh_sub("https://push.example/expiry").0]).unwrap();
        let (tx, mut rx) = tokio::sync::mpsc::unbounded_channel::<Value>();
        set_test_sender(Some(Arc::new(move |_sub: Subscription, body: Vec<u8>| {
            let _ = tx.send(serde_json::from_slice(&body).unwrap());
            Box::pin(async { SendOutcome::Sent })
        })));

        let ts = 1_795_363_200_000i64;
        spawn_login_expiry_push(&app, "local", "cc0", "3d", ts);
        let got_3d = tokio::time::timeout(Duration::from_secs(10), rx.recv()).await.unwrap().unwrap();
        assert_eq!(got_3d["title"], "Claude 登入即將到期");
        assert!(got_3d["body"].as_str().unwrap().contains("cc0（本機）"), "{got_3d}");

        spawn_login_expiry_push(&app, "local", "cc0", "3d", ts);
        tokio::time::sleep(Duration::from_millis(80)).await;
        assert!(rx.try_recv().is_err());

        spawn_login_expiry_push(&app, "local", "cc0", "1d", ts);
        let got_1d = tokio::time::timeout(Duration::from_secs(10), rx.recv()).await.unwrap().unwrap();
        assert_eq!(got_1d["title"], "Claude 登入即將到期");

        spawn_login_expiry_push(&app, "local", "cc0", "expired", ts);
        let got_exp = tokio::time::timeout(Duration::from_secs(10), rx.recv()).await.unwrap().unwrap();
        assert_eq!(got_exp["title"], "Claude 登入已過期");

        clear_login_expiry_push("local", "cc0");
        spawn_login_expiry_push(&app, "local", "cc0", "3d", ts);
        let got_again = tokio::time::timeout(Duration::from_secs(10), rx.recv()).await.unwrap().unwrap();
        assert_eq!(got_again["title"], "Claude 登入即將到期");

        set_test_sender(None);
    }
}

#[cfg(windows)]
pub(crate) fn write_private(path: &Path, bytes: &[u8]) -> std::io::Result<()> {
    am_config::windows_fs::write_atomic(path, bytes)
}
