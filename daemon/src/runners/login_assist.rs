//! `login_assist` runner。

use crate::api::shell;
use crate::lc_error::{LcError, LcResult};
use crate::login_assist::{
    agy_menu_cursor, claim_code_send, parse_agy_screen, parse_device_screen, parse_screen, valid_code, Entry, LoginScreen, Target,
    AGY_MAX_MENU_PICKS, MAX_AGE, OUTCOME_POLL, OUTCOME_WAIT, READ_LINES,
};
use crate::state::App;
use serde_json::{json, Value};
use std::sync::Arc;
use std::time::Instant;

/// Held while `identity_auth` opens and registers the pane. Active panes take over the same
/// `(host, identity)` key, so another request cannot start a competing OAuth flow in the gap.
pub struct IdentityReservation {
    app: Arc<App>,
    key: (String, String),
    active: bool,
}

impl IdentityReservation {
    pub fn register(mut self, pane_id: &str, shell_created_at: &str, kind: &str) {
        let mut reservations = self.app.login_reservations.lock().unwrap_or_else(|e| e.into_inner());
        let mut panes = self.app.login_panes.lock().unwrap_or_else(|e| e.into_inner());
        panes.insert(
            (self.key.0.clone(), pane_id.to_string()),
            Entry {
                identity: self.key.1.clone(),
                kind: kind.to_string(),
                shell_created_at: shell_created_at.to_string(),
                opened: Instant::now(),
                code_sent: false,
                menu_picks: 0,
                quit_sent: false,
            },
        );
        drop(panes);
        reservations.remove(&self.key);
        drop(reservations);
        self.active = false;
    }
}

impl Drop for IdentityReservation {
    fn drop(&mut self) {
        if self.active {
            self.app.login_reservations.lock().unwrap_or_else(|e| e.into_inner()).remove(&self.key);
        }
    }
}

/// Claim a single active Claude login flow for this host and configured identity. The host is part
/// of the key because identity env expansion and its credential directory are host-local.
pub fn reserve(app: &Arc<App>, host: &str, identity: &str) -> LcResult<IdentityReservation> {
    let key = (host.to_string(), identity.to_string());
    let mut reservations = app.login_reservations.lock().unwrap_or_else(|e| e.into_inner());
    if reservations.contains(&key) {
        return Err(identity_login_in_progress(host, identity, None));
    }
    let panes = app.login_panes.lock().unwrap_or_else(|e| e.into_inner());
    let active = panes.iter().find(|((entry_host, _), entry)| {
        entry_host == host && entry.identity == identity && entry.opened.elapsed() < MAX_AGE
    });
    if let Some(((_, pane_id), entry)) = active {
        return Err(identity_login_in_progress(host, identity, Some((pane_id, &entry.kind))));
    }
    reservations.insert(key.clone());
    Ok(IdentityReservation { app: app.clone(), key, active: true })
}

/// 409 `identity_login_in_progress`：已有登入 pane 時帶上 `pane_id`／`kind`，網頁據此把那顆既有登入終端的登入輔助面板重開
/// （使用者關掉面板後找不到原終端、只能乾等逾時的死路）。還在 reservation 階段（pane 尚未登記）就沒有這兩欄。
fn identity_login_in_progress(host: &str, identity: &str, pane: Option<(&str, &str)>) -> LcError {
    let mut body = json!({"host": host, "identity": identity, "message": "這個身份已有登入程序；先完成或關閉原登入終端再重試"});
    if let Some((pane_id, kind)) = pane {
        body["pane_id"] = json!(pane_id);
        body["kind"] = json!(kind);
    }
    LcError::conflict("identity_login_in_progress", body)
}

/// 開新登入之前先把這個 `(host, identity)` 帳上已死的登入 pane 清掉（shell 已被收掉、pane id 被重用都算死），
/// 免得 `reserve` 被一顆早就不在的終端卡到逾時。
pub async fn prune_dead(app: &Arc<App>, host: &str, identity: &str) {
    let candidates: Vec<(String, String)> = {
        let m = app.login_panes.lock().unwrap_or_else(|e| e.into_inner());
        m.iter()
            .filter(|((h, _), e)| h == host && e.identity == identity && e.opened.elapsed() < MAX_AGE)
            .map(|((_, pane_id), e)| (pane_id.clone(), e.shell_created_at.clone()))
            .collect()
    };
    for (pane_id, created) in candidates {
        let live = app.host_shells.lock().await.iter().any(|s| s.host == host && s.pane_id == pane_id && s.created_at == created);
        if !live {
            crate::login_assist::forget(app, host, &pane_id);
        }
    }
}

async fn read_screen(app: &Arc<App>, host: &str, pane_id: &str, kind: &str) -> LcResult<LoginScreen> {
    let v = shell::read(app, host, pane_id, "recent_unwrapped", READ_LINES).await?;
    let text = v.get("text").and_then(Value::as_str).unwrap_or("");
    Ok(match kind {
        "codex" => parse_device_screen(text),
        "agy" => parse_agy_screen(text),
        "muse" => crate::muse_identity::parse_login_screen(text),
        _ => parse_screen(text),
    })
}

async fn read_text(app: &Arc<App>, host: &str, pane_id: &str) -> LcResult<String> {
    let v = shell::read(app, host, pane_id, "recent_unwrapped", READ_LINES).await?;
    Ok(v.get("text").and_then(Value::as_str).unwrap_or("").to_string())
}

/// agy 登入 pane 的每拍輔助（由登入 watcher 呼叫）：畫面正好是登入方式選單才選 Google（最多 [`AGY_MAX_MENU_PICKS`] 次）；
/// 身份已確認登入、而且畫面已不是登入畫面（沒有選單、沒在等 code、沒有錯誤頁）才送一次 `/quit`。其他畫面一律不送鍵。
pub async fn agy_assist_tick(app: &Arc<App>, host: &str, pane_id: &str, logged_in: bool) {
    let key = (host.to_string(), pane_id.to_string());
    let (picks, quit_sent) = {
        let m = app.login_panes.lock().unwrap_or_else(|e| e.into_inner());
        match m.get(&key).filter(|e| e.kind == "agy" && e.opened.elapsed() < MAX_AGE) {
            Some(e) => (e.menu_picks, e.quit_sent),
            None => return,
        }
    };
    let Ok(text) = read_text(app, host, pane_id).await else { return };
    if let Some(on_google) = agy_menu_cursor(&text) {
        if logged_in || picks >= AGY_MAX_MENU_PICKS {
            return;
        }
        if let Some(e) = app.login_panes.lock().unwrap_or_else(|e| e.into_inner()).get_mut(&key) {
            e.menu_picks += 1;
        }
        let keys: &[&str] = if on_google { &["enter"] } else { &["up", "enter"] };
        let keys: Vec<String> = keys.iter().map(|k| k.to_string()).collect();
        if let Err(e) = shell::send_keys(app, host, pane_id, &keys).await {
            tracing::warn!(host, pane_id, error = ?e, "could not pick the agy login method");
        }
        return;
    }
    if !logged_in || quit_sent {
        return;
    }
    let screen = parse_agy_screen(&text);
    if screen.awaiting_code || screen.failure.is_some() || text.contains("Press any key to go back.") {
        return;
    }
    if foreground_pids(app, host, pane_id, "agy").await.map(|p| p.is_empty()).unwrap_or(true) {
        return;
    }
    if let Some(e) = app.login_panes.lock().unwrap_or_else(|e| e.into_inner()).get_mut(&key) {
        e.quit_sent = true;
    }
    if shell::send_text(app, host, pane_id, "/quit", false).await.is_ok() {
        let _ = shell::send_keys(app, host, pane_id, &["enter".to_string()]).await;
    }
}

/// 帳上有、而且就是現在這顆 shell（pane id 被重用、shell 已被收掉都算沒有）。
async fn target(app: &Arc<App>, host: &str, pane_id: &str) -> LcResult<Target> {
    let key = (host.to_string(), pane_id.to_string());
    let (identity, kind, created, code_sent) = {
        let m = app.login_panes.lock().unwrap_or_else(|e| e.into_inner());
        let e = m.get(&key).filter(|e| e.opened.elapsed() < MAX_AGE).ok_or_else(|| LcError::NotFound("login pane".into()))?;
        (e.identity.clone(), e.kind.clone(), e.shell_created_at.clone(), e.code_sent)
    };
    let live = app.host_shells.lock().await.iter().any(|s| s.host == host && s.pane_id == pane_id && s.created_at == created);
    if !live {
        crate::login_assist::forget(app, host, pane_id);
        return Err(LcError::NotFound("login pane".into()));
    }
    Ok(Target { identity, kind, code_sent })
}

/// `GET /api/hosts/:name/shells/:pane_id/login`。`flow`：`code`（claude：網址＋貼回 code）或 `device`（codex：網址＋裝置碼，不貼回）。
pub async fn status(app: &Arc<App>, host: &str, pane_id: &str) -> LcResult<Value> {
    let t = target(app, host, pane_id).await?;
    let screen = read_screen(app, host, pane_id, &t.kind).await?;
    let device = crate::login_assist::is_device_flow(&t.kind);
    Ok(json!({
        "host": host,
        "pane_id": pane_id,
        "identity": t.identity,
        "kind": t.kind,
        "flow": if device { "device" } else { "code" },
        "url": screen.url,
        "device_code": screen.device_code,
        "awaiting_code": screen.awaiting_code,
        "code_sent": t.code_sent,
        "failure": screen.failure,
    }))
}

fn not_awaiting(why: &str) -> LcError {
    LcError::conflict(
        "not_awaiting_code",
        json!({"sent": false, "message": format!("登入終端現在不在等 code（{why}），一個字都沒送；到「終端」看一下或重新按登入"), "retryable": true}),
    )
}

/// 這顆 pane 前景程序裡 argv 是 `cli` 的那幾個 pid（`pid` 沒給＝`None`）；空＝沒有該 CLI 在跑。問不到就當沒有。
async fn foreground_pids(app: &Arc<App>, host: &str, pane_id: &str, cli: &str) -> LcResult<Vec<Option<i64>>> {
    let Some(fence) = app.hosts.fence(host).await else { return Err(LcError::NotFound("host".into())) };
    Ok(match fence.conn().client.pane_process_info(pane_id).await {
        Ok(ps) => ps
            .iter()
            .filter(|p| p.argv.iter().chain(p.argv0.iter()).any(|a| std::path::Path::new(a).file_name().and_then(|v| v.to_str()) == Some(cli)))
            .map(|p| p.pid)
            .collect(),
        Err(_) => Vec::new(),
    })
}

fn code_already_sent() -> LcError {
    LcError::conflict(
        "code_already_sent",
        json!({"sent": false, "message": "這個登入終端已送過 code；請等結果，或關閉終端後重新登入"}),
    )
}

/// `POST /api/hosts/:name/shells/:pane_id/login/code`：確認畫面還在等 code 才把它打進去、按 Enter。
/// 兩段式送出：先打字（不按 Enter）、再複查同一顆 claude 還在才按 Enter；不在就送 ctrl+u 清掉命令列、回 `not_awaiting`。
/// 殘餘窗口：複查到 Enter 之間 claude 剛好結束，Enter 仍會落進 shell；要根治需要 herdr 的條件式輸入（#787，issue #846）。
/// 回 `{sent:true, outcome}`：`failed`（帶 `message`＝CLI 的 `Login failed: …`）／`finished`（CLI 結束了或 pane 已收掉，成功與否看身份列重驗）／`pending`。
pub async fn submit_code(app: &Arc<App>, host: &str, pane_id: &str, code: &str) -> LcResult<Value> {
    let code = code.trim();
    if !valid_code(code) {
        return Err(LcError::Bad("code 只能有英數字與 _ . ~ # : / + = % -，最長 1024 字".into()));
    }
    let t = target(app, host, pane_id).await?;
    if crate::login_assist::is_device_flow(&t.kind) {
        return Err(LcError::conflict(
            "login_code_not_used",
            json!({"sent": false, "message": "這個身份用裝置碼登入：到登入網站輸入畫面上的碼就好，不需要貼回終端"}),
        ));
    }
    if t.code_sent {
        return Err(code_already_sent());
    }
    let screen = read_screen(app, host, pane_id, &t.kind).await?;
    if !screen.awaiting_code {
        return Err(not_awaiting(if screen.url.is_some() { "提示已經不在畫面最後一行" } else { "畫面上還沒有等 code 的提示" }));
    }
    let claude_pids = foreground_pids(app, host, pane_id, &t.kind).await?;
    if claude_pids.is_empty() {
        return Err(not_awaiting(&format!("{} 已經不在這個終端裡跑了", t.kind)));
    }
    claim_code_send(app, host, pane_id)?;
    shell::send_text(app, host, pane_id, code, false).await?;
    #[cfg(test)]
    crate::race_point::hit("login_code_typed", pane_id).await;
    let still_there = foreground_pids(app, host, pane_id, &t.kind).await.map(|now| now.iter().any(|p| claude_pids.contains(p))).unwrap_or(false);
    if !still_there {
        if let Err(e) = shell::send_keys(app, host, pane_id, &["ctrl+u".to_string()]).await {
            tracing::warn!(host, pane_id, error = ?e, "could not clear the login code typed into the shell");
        }
        return Err(not_awaiting(&format!("送出前 {} 已經結束；code 沒有送出，請重新登入", t.kind)));
    }
    shell::send_keys(app, host, pane_id, &["enter".to_string()]).await?;
    tracing::info!(host, pane_id, identity = %t.identity, "a login code was typed into the login pane");
    let deadline = Instant::now() + OUTCOME_WAIT;
    loop {
        tokio::time::sleep(OUTCOME_POLL).await;
        match read_screen(app, host, pane_id, &t.kind).await {
            Err(_) => return Ok(finished(app, host, &t.identity).await),
            Ok(s) if s.failure.is_some() => return Ok(json!({"sent": true, "outcome": "failed", "message": s.failure})),
            Ok(s) if !s.awaiting_code => return Ok(finished(app, host, &t.identity).await),
            Ok(_) => {}
        }
        if Instant::now() >= deadline {
            return Ok(json!({"sent": true, "outcome": "pending", "message": Value::Null}));
        }
    }
}

/// CLI 收下 code 之後結束了、沒報失敗：主動提示（`login_prompt`）到此為止。
/// 偶爾是「失敗訊息來不及讀、pane 就被收掉」被當成 finished——那時提示會少一次，下一次授權失敗或探測會再把它叫回來。
async fn finished(app: &Arc<App>, host: &str, identity: &str) -> Value {
    crate::runners::login_prompt::clear_and_push(app, host, identity).await;
    crate::runners::claude_login_expiry::refresh_host(app, host).await;
    json!({"sent": true, "outcome": "finished", "message": Value::Null})
}
