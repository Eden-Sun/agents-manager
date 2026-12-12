//! 登入失效的主動提示（daemon 那一半）：回合授權失敗記下、host 快照帶出、各種情況清掉。

use super::*;
use crate::hookrecv::{process, HookBody};
use crate::testing as tt;
use serde_json::{json, Value};

const HOST: &str = "local";

fn identity(name: &str, logged_in: Option<bool>) -> crate::tools::IdentityInfo {
    crate::tools::IdentityInfo {
        name: name.into(),
        kind: "claude".into(),
        logged_in,
        reason: None,
        account: Some("fake@example.test".into()),
        plan: None,
        login_expires_at: None,
        source: crate::tools::SOURCE_CONFIG,
        config_dir: None,
        checked_at: None,
        basis: None,
    }
}

async fn with_identities(app: &Arc<App>, list: &[(&str, Option<bool>)]) {
    app.tools.lock().await.insert(
        HOST.to_string(),
        crate::tools::HostTools {
            tools: Default::default(),
            identities: list.iter().map(|(n, li)| (n.to_string(), identity(n, *li))).collect(),
            shell_identities: vec![],
            utc_offset_secs: None,
            herdr_cli: None,
            checked_at: db::now(),
        },
    );
}

/// 綁著 `identity` 的 claude bot＋一個在跑的 run。
async fn bound_bot(env: &tt::Env, name: &str, identity: &str) -> db::Bot {
    let bot = tt::claude_bot(&env.app, &env.project_id, name).await;
    sqlx::query("UPDATE bots SET identity = ? WHERE id = ?").bind(identity).bind(&bot.id).execute(&env.app.db).await.unwrap();
    tt::fake_run(&env.app, &bot.id).await;
    db::bot(&env.app.db, &bot.id).await.unwrap().unwrap()
}

fn hook(bot: &db::Bot, payload: Value) -> HookBody {
    HookBody { bot_id: bot.id.clone(), provider: "claude".into(), payload, received_at: None, truncated: false, run_id: None }
}

fn auth_failure(bot: &db::Bot, pid: &str) -> HookBody {
    hook(bot, json!({"hook_event_name": "StopFailure", "session_id": "s1", "prompt_id": pid, "reason": "authentication_error: 401 invalid credentials"}))
}

fn stop(bot: &db::Bot, pid: &str, text: &str) -> HookBody {
    hook(bot, json!({"hook_event_name": "Stop", "session_id": "s1", "prompt_id": pid, "last_assistant_message": text}))
}

async fn json_of(app: &Arc<App>, name: &str) -> Value {
    let all = app.tools.lock().await;
    identities_json(app, HOST, &all.get(HOST).unwrap().identities)[name].clone()
}

#[test]
fn the_not_logged_in_line_must_be_the_whole_message() {
    for yes in [
        "Not logged in · Please run /login",
        "Not logged in · Run /login",
        "  ⎿  Not logged in · Please run /login.",
        "not logged in · please run /login",
    ] {
        assert!(is_not_logged_in_line(yes), "{yes:?}");
    }
    for no in [
        "",
        "我看到 Not logged in · Please run /login 這行",
        "Not logged in · Please run /login\n然後呢",
        "Logged in as someone",
        "Not logged in",
    ] {
        assert!(!is_not_logged_in_line(no), "{no:?}");
    }
}

#[tokio::test]
async fn the_snapshot_carries_login_needed_only_for_marked_identities() {
    let env = tt::env().await;
    with_identities(&env.app, &[("cc1", Some(true)), ("cc2", Some(true))]).await;
    assert!(json_of(&env.app, "cc1").await.get("login_needed").is_none(), "沒記：不帶");
    assert!(mark(&env.app, HOST, "cc1", VIA_TURN));
    assert!(!mark(&env.app, HOST, "cc1", VIA_TURN), "已經有：沒變");
    let n = json_of(&env.app, "cc1").await["login_needed"].clone();
    assert_eq!(n["via"], VIA_TURN);
    assert!(n["since"].as_str().is_some_and(|s| !s.is_empty()));
    assert!(json_of(&env.app, "cc2").await.get("login_needed").is_none(), "別的身份不受影響");
    assert_eq!(get(&env.app, "mac_builder", "cc1"), None);
    assert!(clear(&env.app, HOST, "cc1"));
    assert!(!clear(&env.app, HOST, "cc1"));
}

/// `StopFailure` 被分類成授權失敗：記下、推 `host_changed`（帶 `login_needed`），重送同一則不再推。
#[tokio::test]
async fn an_auth_stop_failure_marks_the_identity_and_pushes_the_snapshot() {
    let env = tt::env().await;
    with_identities(&env.app, &[("cc1", Some(true))]).await;
    let bot = bound_bot(&env, "logout-a", "cc1").await;
    let mut rx = env.app.subscribe();

    process(&env.app, &auth_failure(&bot, "p1")).await.unwrap();
    assert!(get(&env.app, HOST, "cc1").is_some());
    let frames: Vec<_> = std::iter::from_fn(|| rx.try_recv().ok()).filter(|f| f.kind == "host_changed").collect();
    assert_eq!(frames.len(), 1, "變了才推一次");
    assert_eq!(frames[0].data["identities"]["cc1"]["login_needed"]["via"], VIA_TURN);

    let since = get(&env.app, HOST, "cc1").unwrap().since;
    process(&env.app, &auth_failure(&bot, "p1")).await.unwrap();
    assert_eq!(get(&env.app, HOST, "cc1").unwrap().since, since, "同一次登出：since 不變，網頁不會當成新的一次");
    assert!(std::iter::from_fn(|| rx.try_recv().ok()).all(|f| f.kind != "host_changed"), "不重複推");
}

/// 其他種類的失敗、沒綁身份的 bot、不是 claude：都不記。
#[tokio::test]
async fn other_failures_unbound_bots_and_other_kinds_are_ignored() {
    let env = tt::env().await;
    with_identities(&env.app, &[("cc1", Some(true))]).await;
    let bot = bound_bot(&env, "logout-b", "cc1").await;
    process(&env.app, &hook(&bot, json!({"hook_event_name": "StopFailure", "session_id": "s", "prompt_id": "p", "reason": "API Error: 500"}))).await.unwrap();
    process(&env.app, &hook(&bot, json!({"hook_event_name": "StopFailure", "session_id": "s", "prompt_id": "p2", "reason": "rate_limit_error 429"}))).await.unwrap();
    assert_eq!(get(&env.app, HOST, "cc1"), None, "API／額度失敗不是登出");

    let unbound = tt::claude_bot(&env.app, &env.project_id, "logout-unbound").await;
    tt::fake_run(&env.app, &unbound.id).await;
    process(&env.app, &auth_failure(&unbound, "p3")).await.unwrap();
    assert!(env.app.login_needed.lock().unwrap().is_empty(), "沒綁身份：沒有哪個身份可以提示");

    let ghost = bound_bot(&env, "logout-ghost", "cc-gone").await;
    process(&env.app, &auth_failure(&ghost, "p4")).await.unwrap();
    assert!(env.app.login_needed.lock().unwrap().is_empty());
}

/// 沒登入時回合只回 `Not logged in · Please run /login`（走 `Stop`）也算；一般答覆、引用那句話的回報不算，而且一般答覆會清掉。
#[tokio::test]
async fn a_not_logged_in_reply_marks_and_a_normal_reply_clears() {
    let env = tt::env().await;
    with_identities(&env.app, &[("cc1", Some(true))]).await;
    let bot = bound_bot(&env, "logout-c", "cc1").await;

    process(&env.app, &stop(&bot, "p1", "我讀到的錯誤是 Not logged in · Please run /login，所以先停下來")).await.unwrap();
    assert_eq!(get(&env.app, HOST, "cc1"), None, "引用那句話不算");

    process(&env.app, &stop(&bot, "p2", "Not logged in · Please run /login")).await.unwrap();
    assert!(get(&env.app, HOST, "cc1").is_some());

    let mut rx = env.app.subscribe();
    process(&env.app, &stop(&bot, "p3", "好了，測試都過了")).await.unwrap();
    assert_eq!(get(&env.app, HOST, "cc1"), None, "又能正常答完一回合：通了");
    let pushed: Vec<_> = std::iter::from_fn(|| rx.try_recv().ok()).filter(|f| f.kind == "host_changed").collect();
    assert_eq!(pushed.len(), 1);
    assert!(pushed[0].data["identities"]["cc1"].get("login_needed").is_none());
}

/// 探測把身份從非已登入變成已登入：提示跟著消失；已經是已登入時重複寫不會誤清（由回合／登入完成負責）。
#[tokio::test]
async fn a_probe_that_flips_the_identity_to_logged_in_clears_the_marker() {
    let env = tt::env().await;
    with_identities(&env.app, &[("cc1", Some(false))]).await;
    let fence = env.app.hosts.fence(HOST).await.unwrap();
    mark(&env.app, HOST, "cc1", VIA_TURN);
    let changed = crate::tools::record_identity_login_fenced(&env.app, HOST, "cc1", &fence, Some(true), Some("a@b.test".into()), None).await;
    assert!(changed);
    assert_eq!(get(&env.app, HOST, "cc1"), None);

    mark(&env.app, HOST, "cc1", VIA_TURN);
    let changed = crate::tools::record_identity_login_fenced(&env.app, HOST, "cc1", &fence, Some(true), None, None).await;
    assert!(!changed, "本來就是已登入、沒有新資訊");
    assert!(get(&env.app, HOST, "cc1").is_some(), "探測一直說已登入：不代表授權失敗好了（過期憑證），不清");
}

/// 改了身份還沒重啟：pane 裡跑的是啟動時的帳號（`runs.runtime_identity`），失敗要記在那一個，不是設定的新帳號上（#238）。
#[tokio::test]
async fn an_auth_failure_is_charged_to_the_identity_the_run_started_with() {
    let env = tt::env().await;
    with_identities(&env.app, &[("cc1", Some(true)), ("cc2", Some(true))]).await;
    let bot = bound_bot(&env, "swap-a", "cc2").await;
    sqlx::query("UPDATE runs SET runtime_identity = 'cc1' WHERE bot_id = ?").bind(&bot.id).execute(&env.app.db).await.unwrap();

    process(&env.app, &auth_failure(&bot, "p1")).await.unwrap();
    assert!(get(&env.app, HOST, "cc1").is_some(), "pane 裡跑的是 cc1，壞掉的是它");
    assert!(get(&env.app, HOST, "cc2").is_none(), "設定的新帳號沒有壞");
}

/// A delayed auth failure from an old host generation must not mark the current generation's same-name identity.
#[tokio::test]
async fn a_stale_auth_failure_does_not_mark_the_repointed_host_identity() {
    let env = tt::env().await;
    with_identities(&env.app, &[("cc1", Some(true))]).await;
    let bot = bound_bot(&env, "stale-auth-failure", "cc1").await;
    let admitted = env.app.hosts.fence(HOST).await.unwrap();

    env.app.hosts.bump_generation_for_test(HOST).await;
    assert!(!env.app.hosts.is_current(&admitted).await);

    crate::runners::login_prompt::on_auth_failure(&env.app, &bot, Some(&admitted)).await;
    assert_eq!(get(&env.app, HOST, "cc1"), None, "舊主機回合不得污染新世代同名身份");
}

/// 同一個情況下正常答完一回合：清掉的是啟動時那個帳號的記號，不是設定的新帳號。
#[tokio::test]
async fn a_good_turn_clears_the_marker_of_the_identity_the_run_started_with() {
    let env = tt::env().await;
    with_identities(&env.app, &[("cc1", Some(true)), ("cc2", Some(true))]).await;
    let bot = bound_bot(&env, "swap-b", "cc2").await;
    sqlx::query("UPDATE runs SET runtime_identity = 'cc1' WHERE bot_id = ?").bind(&bot.id).execute(&env.app.db).await.unwrap();
    mark(&env.app, HOST, "cc1", VIA_TURN);

    process(&env.app, &stop(&bot, "p2", "ok")).await.unwrap();
    assert_eq!(get(&env.app, HOST, "cc1"), None, "cc1 自己的提示清掉");
}

/// A successful completion from an old host generation must not clear the current generation's login marker.
#[tokio::test]
async fn a_stale_success_does_not_clear_the_repointed_host_identity_marker() {
    let env = tt::env().await;
    with_identities(&env.app, &[("cc1", Some(true))]).await;
    let bot = bound_bot(&env, "stale-success", "cc1").await;
    let admitted = env.app.hosts.fence(HOST).await.unwrap();
    env.app.hosts.bump_generation_for_test(HOST).await;
    assert!(!env.app.hosts.is_current(&admitted).await);
    assert!(mark(&env.app, HOST, "cc1", VIA_TURN));

    crate::runners::login_prompt::on_turn_ok(&env.app, &bot, Some(&admitted)).await;
    assert!(get(&env.app, HOST, "cc1").is_some(), "舊主機的成功回合不得清掉新世代提示");
}

/// 同名主機改指／移除：只丟那台主機的記號，別台與本機不動；已經沒有時回 false。
#[tokio::test]
async fn forgetting_a_host_drops_only_that_hosts_markers() {
    let env = tt::env().await;
    assert!(mark(&env.app, "mac_builder", "cc1", VIA_TURN));
    assert!(mark(&env.app, HOST, "cc1", VIA_TURN));
    assert!(forget_host(&env.app, "mac_builder"));
    assert_eq!(get(&env.app, "mac_builder", "cc1"), None, "改指後不能留著舊機器的記號");
    assert!(get(&env.app, HOST, "cc1").is_some(), "別台不受影響");
    assert!(!forget_host(&env.app, "mac_builder"), "已經沒有：回 false");
}

/// codex 的整則授權失敗才算；引用、夾在敘述裡、多行、或別的錯誤都不算。
#[test]
fn a_codex_auth_failure_must_be_the_whole_message() {
    for yes in [
        "Your access token could not be refreshed because your refresh token was already used. Please log out and sign in again.",
        "Error: refresh token has expired",
        "unexpected status 401 Unauthorized",
        "401 Unauthorized",
    ] {
        assert!(is_auth_failure_line("codex", yes), "{yes:?}");
    }
    for no in [
        "",
        "我看到 unexpected status 401 Unauthorized 這行",
        "unexpected status 401 Unauthorized\n然後呢",
        "rate limit reached, try again later",
        "refresh token 是存在 auth.json 裡的",
        "Your access token could not be refreshed. Retry in a moment.",
    ] {
        assert!(!is_codex_auth_failure_line(no), "{no:?}");
    }
    assert!(!is_auth_failure_line("grok", "Not logged in · Please run /login"), "grok 沒有這條提示");
    assert!(is_auth_failure_line("claude", "Not logged in · Please run /login"));
}

const MUSE_LOGGED_OUT: &str = "not logged in: run `muse login` first";

async fn bound_muse(env: &tt::Env, name: &str, identity: &str) -> db::Bot {
    let bot = bound_bot(env, name, identity).await;
    sqlx::query("UPDATE bots SET kind = 'muse' WHERE id = ?").bind(&bot.id).execute(&env.app.db).await.unwrap();
    db::bot(&env.app.db, &bot.id).await.unwrap().unwrap()
}

fn muse(body: HookBody) -> HookBody {
    HookBody { provider: "muse".into(), ..body }
}

/// muse 的 `Stop` 整則就是登入錯誤才標；引用那句話不算，正常答完清掉。
#[tokio::test]
async fn a_muse_reply_that_is_the_logged_out_error_marks_and_a_normal_reply_clears() {
    let env = tt::env().await;
    with_identities(&env.app, &[("mu1", Some(true))]).await;
    let bot = bound_muse(&env, "muse-logout", "mu1").await;

    let quoted = format!("我讀到的錯誤是 {MUSE_LOGGED_OUT}，所以先停下來");
    process(&env.app, &muse(stop(&bot, "p1", &quoted))).await.unwrap();
    assert_eq!(get(&env.app, HOST, "mu1"), None, "引用那句話不算");

    process(&env.app, &muse(stop(&bot, "p2", MUSE_LOGGED_OUT))).await.unwrap();
    assert!(get(&env.app, HOST, "mu1").is_some());

    process(&env.app, &muse(stop(&bot, "p3", "好了，測試都過了"))).await.unwrap();
    assert_eq!(get(&env.app, HOST, "mu1"), None, "又能正常答完一回合：通了");
}

/// muse 的 `StopFailure` 分類成授權失敗也標；API 錯誤、沒綁身份、未知身份不標。
#[tokio::test]
async fn a_muse_stop_failure_marks_only_a_known_bound_identity() {
    let env = tt::env().await;
    with_identities(&env.app, &[("mu1", Some(true))]).await;
    let failure = |bot: &db::Bot, pid: &str, error: &str| {
        muse(hook(bot, json!({"hook_event_name": "StopFailure", "session_id": "s1", "turn_id": pid, "error": error})))
    };

    let unbound = tt::claude_bot(&env.app, &env.project_id, "muse-unbound").await;
    sqlx::query("UPDATE bots SET kind = 'muse' WHERE id = ?").bind(&unbound.id).execute(&env.app.db).await.unwrap();
    tt::fake_run(&env.app, &unbound.id).await;
    process(&env.app, &failure(&unbound, "p1", MUSE_LOGGED_OUT)).await.unwrap();
    let ghost = bound_muse(&env, "muse-ghost", "mu-gone").await;
    process(&env.app, &failure(&ghost, "p2", MUSE_LOGGED_OUT)).await.unwrap();
    let bot = bound_muse(&env, "muse-failure", "mu1").await;
    process(&env.app, &failure(&bot, "p3", "API Error: 500")).await.unwrap();
    assert!(env.app.login_needed.lock().unwrap().is_empty());

    process(&env.app, &failure(&bot, "p4", MUSE_LOGGED_OUT)).await.unwrap();
    assert!(get(&env.app, HOST, "mu1").is_some());
}

/// 舊主機世代的 muse 回合不標、也不清新世代同名身份的記號。
#[tokio::test]
async fn a_stale_muse_turn_neither_marks_nor_clears() {
    let env = tt::env().await;
    with_identities(&env.app, &[("mu1", Some(true))]).await;
    let bot = bound_muse(&env, "muse-stale", "mu1").await;
    let admitted = env.app.hosts.fence(HOST).await.unwrap();
    env.app.hosts.bump_generation_for_test(HOST).await;

    crate::runners::login_prompt::on_auth_failure(&env.app, &bot, Some(&admitted)).await;
    assert_eq!(get(&env.app, HOST, "mu1"), None);
    assert!(mark(&env.app, HOST, "mu1", VIA_TURN));
    crate::runners::login_prompt::on_turn_ok(&env.app, &bot, Some(&admitted)).await;
    assert!(get(&env.app, HOST, "mu1").is_some());
}
