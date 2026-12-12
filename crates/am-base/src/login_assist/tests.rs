//! 手機版登入協助：畫面取網址、送 code 的守衛。畫面來自 claude 2.1.289 `auth login` 的真輸出
//! （`lifecycle/fixtures/claude-2.1.289-auth-login-*`；state／code_challenge 換成等長的假值）。

use super::*;
use std::sync::Arc;
use crate::runners::login_assist::{prune_dead, reserve, status, submit_code};
use crate::testing as tt;
use serde_json::Value;

const UNWRAPPED: &str = include_str!("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.289-auth-login-unwrapped.txt");
const WRAPPED: &str = include_str!("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.289-auth-login-wrapped.txt");
const FAILED: &str = include_str!("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.289-auth-login-failed.txt");
const MAC_BUILDER_RAW: &str = include_str!("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.289-auth-login-mac_builder.ansi");

const URL: &str = "https://claude.com/cai/oauth/authorize?code=true&client_id=9d1c250a-e61b-44d9-88ed-5944d1962f5e&response_type=code&redirect_uri=https%3A%2F%2Fplatform.claude.com%2Foauth%2Fcode%2Fcallback&scope=org%3Acreate_api_key+user%3Aprofile+user%3Ainference+user%3Asessions%3Aclaude_code+user%3Amcp_servers+user%3Afile_upload+user%3Aplugins&code_challenge=FAKEchallengeFAKEchallengeFAKEchallenge0000&code_challenge_method=S256&state=FAKEstateFAKEstateFAKEstateFAKEstate0000000";

/// 終端畫出來的字：拿掉 OSC（超連結 `ESC ] 8 ; ; url BEL`）與 CSI（顏色）。mac_builder 的真輸出是帶這些的原始位元組。
fn rendered(raw: &str) -> String {
    let mut out = String::new();
    let mut it = raw.chars().peekable();
    while let Some(c) = it.next() {
        match (c, it.peek().copied()) {
            ('\u{1b}', Some(']')) => {
                for d in it.by_ref() {
                    if d == '\u{7}' {
                        break;
                    }
                }
            }
            ('\u{1b}', Some('[')) => {
                it.next();
                for d in it.by_ref() {
                    if ('@'..='~').contains(&d) {
                        break;
                    }
                }
            }
            ('\r', _) => {}
            _ => out.push(c),
        }
    }
    out
}

#[test]
fn the_real_screens_give_the_url_and_the_prompt() {
    for (name, screen) in [("unwrapped", UNWRAPPED.to_string()), ("wrapped", WRAPPED.to_string()), ("mac_builder", rendered(MAC_BUILDER_RAW))] {
        let s = parse_screen(&screen);
        assert_eq!(s.url.as_deref(), Some(URL), "{name}");
        assert!(s.awaiting_code, "{name}: 最後一行是 Paste code 提示");
        assert_eq!(s.failure, None, "{name}");
    }
}

#[test]
fn the_wrapped_screen_really_is_wrapped_mid_word() {
    assert!(WRAPPED.lines().filter(|l| l.contains("oauth") || l.starts_with("callback") || l.starts_with("p_servers")).count() >= 3);
    assert!(!WRAPPED.lines().any(|l| l.contains(URL)));
}

#[test]
fn after_a_failed_code_the_cli_is_no_longer_waiting() {
    let s = parse_screen(FAILED);
    assert!(!s.awaiting_code, "提示後面接了 Login failed、shell 提示又回來了");
    assert_eq!(s.failure.as_deref(), Some("Login failed: Request failed with status code 400"));
    assert_eq!(s.url.as_deref(), Some(URL), "網址還在畫面上，但不會被當成可送 code");
}

#[test]
fn the_prompt_must_be_the_last_non_empty_line() {
    let waiting = format!("{UNWRAPPED}\n\n  \n");
    assert!(parse_screen(&waiting).awaiting_code, "後面只有空行：照舊");
    for tail in [" 123abc", "\nuser@host:~$", "\nsomething else"] {
        let screen = format!("{}{tail}", UNWRAPPED.trim_end());
        assert!(!parse_screen(&screen).awaiting_code, "{tail:?}");
    }
    assert!(!parse_screen("user@host:~$ claude auth login\n").awaiting_code, "還沒有提示");
    assert_eq!(parse_screen("").url, None);
}

#[test]
fn only_claude_login_urls_are_handed_to_the_page() {
    assert!(is_login_url(URL));
    for bad in [
        "http://claude.com/cai/oauth/authorize?x=1",
        "https://evil.example/cai/oauth/authorize?x=1",
        "https://claude.com.evil.example/oauth/authorize",
        "https://evilclaude.com/oauth/authorize",
        "https://claude.com@evil.example/oauth/authorize",
        "https://claude.com:8443/oauth/authorize",
        "https://claude.com/cai/other?x=1",
        "https://claude.com/oauth/authorize?x=\"<script>",
        "javascript:alert(1)",
        "",
    ] {
        assert!(!is_login_url(bad), "{bad}");
    }
    assert!(is_login_url("https://platform.claude.com/oauth/authorize?a=b"));
    assert!(is_login_url("https://claude.ai/oauth/authorize?a=b"));
    let evil = UNWRAPPED.replace("https://claude.com/", "https://evil.example/");
    assert_eq!(parse_screen(&evil).url, None);
    let trailing = "visit: https://claude.com/oauth/authorize?a=b and then\nTAIL\nPaste code here if prompted >";
    assert_eq!(parse_screen(trailing).url.as_deref(), Some("https://claude.com/oauth/authorize?a=b"));
}

#[test]
fn only_oauth_code_characters_are_typed() {
    for ok in ["abc123", "AbC-def_ghi.jkl~mno", "code#state", "a/b+c=d%20e:f"] {
        assert!(valid_code(ok), "{ok}");
    }
    for bad in ["", "two words", "a;rm -rf /", "$(id)", "`id`", "a|b", "a&b", "x\ny", "x\ty", "a'b", "a\"b", "é", &"a".repeat(MAX_CODE_LEN + 1)] {
        assert!(!valid_code(bad), "{bad:?}");
    }
}

struct Fx {
    env: tt::Env,
    pane: String,
}

/// 開一顆 shell、當成 claude 身份 `cc9` 的登入 pane 登記，畫面是 `screen`，前景程序 `claude`。
async fn login_pane(screen: &str) -> Fx {
    let env = tt::env().await;
    let shell = crate::api::shell::open(&env.app, "local", Some("/tmp")).await.unwrap();
    reserve(&env.app, "local", "cc9").unwrap().register(&shell.pane_id, &shell.created_at, "claude");
    env.herdr.set_screen(&shell.pane_id, screen);
    env.herdr.set_shell_pid(&shell.pane_id, 41101);
    *env.app.pane_probe.lock().unwrap() = Arc::new(crate::pane_probe::Fixed::tree(&[(41101, 1, "-zsh")]));
    env.herdr.argvs.lock().unwrap().insert(shell.pane_id.clone(), vec!["claude".into(), "auth".into(), "login".into()]);
    Fx { env, pane: shell.pane_id }
}

impl Fx {
    fn typed(&self) -> Vec<Value> {
        self.env.herdr.calls_to("pane.send_text")
    }
    fn keys(&self) -> Vec<Value> {
        self.env.herdr.calls_to("pane.send_keys").into_iter().filter_map(|c| c.get("keys").cloned()).collect()
    }
}

fn conflict(r: LcResult<Value>) -> Value {
    match r {
        Err(LcError::Conflict(v)) => v,
        other => panic!("expected a 409, got {other:?}"),
    }
}

#[tokio::test]
async fn the_status_gives_the_url_the_identity_and_whether_a_code_is_wanted() {
    let f = login_pane(UNWRAPPED).await;
    let v = status(&f.env.app, "local", &f.pane).await.unwrap();
    assert_eq!(v["url"], URL);
    assert_eq!(v["awaiting_code"], true);
    assert_eq!(v["identity"], "cc9");
    assert_eq!(v["kind"], "claude");
    assert_eq!(v["code_sent"], false);
    assert_eq!(v["failure"], Value::Null);
    f.env.herdr.set_screen(&f.pane, "user@host:~$ claude auth login\n");
    let v = status(&f.env.app, "local", &f.pane).await.unwrap();
    assert_eq!((v["url"].clone(), v["awaiting_code"].clone()), (Value::Null, json!(false)));
}

/// 不是 daemon 開的登入 pane（沒登記、登記過但 shell 已被收掉、pane id 被另一個 shell 重用）：404，什麼都不讀不打。
#[tokio::test]
async fn only_registered_login_panes_are_served() {
    let env = tt::env().await;
    let plain = crate::api::shell::open(&env.app, "local", Some("/tmp")).await.unwrap();
    env.herdr.set_screen(&plain.pane_id, UNWRAPPED);
    assert!(matches!(status(&env.app, "local", &plain.pane_id).await, Err(LcError::NotFound(_))), "沒登記");
    assert!(matches!(submit_code(&env.app, "local", &plain.pane_id, "abc").await, Err(LcError::NotFound(_))));
    assert!(env.herdr.calls_to("pane.send_text").is_empty());

    reserve(&env.app, "local", "cc9").unwrap().register(&plain.pane_id, "some-other-shell", "claude");
    assert!(matches!(status(&env.app, "local", &plain.pane_id).await, Err(LcError::NotFound(_))));
    assert!(!is_registered(&env.app, "local", &plain.pane_id), "對不上就順手清掉");

    let f = login_pane(UNWRAPPED).await;
    assert!(is_registered(&f.env.app, "local", &f.pane));
    crate::api::shell::close(&f.env.app, "local", &f.pane).await.unwrap();
    assert!(!is_registered(&f.env.app, "local", &f.pane));
    assert!(matches!(status(&f.env.app, "local", &f.pane).await, Err(LcError::NotFound(_))));
}

#[tokio::test]
async fn a_second_live_pane_for_the_same_host_identity_is_rejected() {
    let env = tt::env().await;
    let first = crate::api::shell::open(&env.app, "local", Some("/tmp")).await.unwrap();
    let second = crate::api::shell::open(&env.app, "local", Some("/tmp")).await.unwrap();
    reserve(&env.app, "local", "cc9").unwrap().register(&first.pane_id, &first.created_at, "claude");
    let conflict = match reserve(&env.app, "local", "cc9") {
        Err(error) => error,
        Ok(_) => panic!("a second live pane for this identity was reserved"),
    };
    assert!(matches!(conflict, LcError::Conflict(body) if body["reason"] == "identity_login_in_progress"));

    assert!(is_registered(&env.app, "local", &first.pane_id));
    assert!(
        !is_registered(&env.app, "local", &second.pane_id),
        "same host and identity must not have two live OAuth code entry panes"
    );
}

#[tokio::test]
async fn identity_login_reservations_serialize_open_and_release_when_closed() {
    let env = tt::env().await;
    let first = reserve(&env.app, "local", "cc9").unwrap();
    let conflict = match reserve(&env.app, "local", "cc9") {
        Err(error) => error,
        Ok(_) => panic!("same identity was reserved twice"),
    };
    assert!(matches!(conflict, LcError::Conflict(body) if body["reason"] == "identity_login_in_progress"));
    drop(first);

    let second = reserve(&env.app, "local", "cc9").unwrap();
    second.register("w1:p1", "shell-1", "claude");
    let conflict = match reserve(&env.app, "local", "cc9") {
        Err(error) => error,
        Ok(_) => panic!("an active login pane did not keep the identity reservation"),
    };
    assert!(matches!(conflict, LcError::Conflict(body) if body["reason"] == "identity_login_in_progress"));
    let other_host = reserve(&env.app, "remote", "cc9").unwrap();
    drop(other_host);

    forget(&env.app, "local", "w1:p1");
    assert!(reserve(&env.app, "local", "cc9").is_ok(), "closing a pane releases the identity");
}

/// 使用者先前按登入開了終端、面板關掉後找不到它：409 要指出那顆 pane，網頁才能把面板重開。
/// 還在 reservation 階段（pane 尚未登記）沒有 pane 可指，照舊。
#[tokio::test]
async fn the_conflict_names_the_existing_login_pane_so_the_page_can_reopen_it() {
    let env = tt::env().await;
    let first = reserve(&env.app, "local", "cc9").unwrap();
    let body = conflict(reserve(&env.app, "local", "cc9").map(|_| json!(null)));
    assert_eq!(body["reason"], "identity_login_in_progress");
    assert!(body.get("pane_id").is_none(), "pane 還沒登記：沒有 pane_id");

    let shell = crate::api::shell::open(&env.app, "local", Some("/tmp")).await.unwrap();
    first.register(&shell.pane_id, &shell.created_at, "claude");
    let body = conflict(reserve(&env.app, "local", "cc9").map(|_| json!(null)));
    assert_eq!(body["pane_id"], json!(shell.pane_id));
    assert_eq!((body["host"].as_str(), body["kind"].as_str()), (Some("local"), Some("claude")));

    prune_dead(&env.app, "local", "cc9").await;
    assert!(is_registered(&env.app, "local", &shell.pane_id));
    assert!(reserve(&env.app, "local", "cc9").is_err());
}

/// 登入 pane 的 shell 已經不在帳上（被收掉、或 pane id 被別的 shell 重用）：不能再把這個身份卡到逾時。
#[tokio::test]
async fn a_dead_login_pane_does_not_block_a_new_login() {
    let env = tt::env().await;
    reserve(&env.app, "local", "cc9").unwrap().register("w1:p1", "shell-gone", "claude");
    assert!(reserve(&env.app, "local", "cc9").is_err(), "reserve 本身不問 herdr，帳上有就擋");
    prune_dead(&env.app, "local", "cc9").await;
    assert!(!is_registered(&env.app, "local", "w1:p1"), "死 pane 順手忘掉");
    assert!(reserve(&env.app, "local", "cc9").is_ok());

    let plain = crate::api::shell::open(&env.app, "local", Some("/tmp")).await.unwrap();
    reserve(&env.app, "local", "cc8").unwrap().register(&plain.pane_id, "some-other-shell", "claude");
    prune_dead(&env.app, "local", "cc8").await;
    assert!(reserve(&env.app, "local", "cc8").is_ok());

    reserve(&env.app, "local", "cc7").unwrap().register("w2:p2", "shell-gone", "claude");
    prune_dead(&env.app, "local", "cc6").await;
    assert!(is_registered(&env.app, "local", "w2:p2"));
}

#[tokio::test]
async fn a_code_sent_once_cannot_be_submitted_again_while_the_prompt_is_still_visible() {
    let f = login_pane(UNWRAPPED).await;
    f.env
        .app
        .login_panes
        .lock()
        .unwrap()
        .get_mut(&("local".into(), f.pane.clone()))
        .unwrap()
        .code_sent = true;

    let later = f.env.herdr.set_screen_later();
    let pane = f.pane.clone();
    tokio::spawn(async move {
        tokio::time::sleep(Duration::from_millis(300)).await;
        later(&pane, FAILED);
    });
    let result = submit_code(&f.env.app, "local", &f.pane, "second-code").await;

    assert!(
        matches!(&result, Err(LcError::Conflict(body)) if body["reason"] == "code_already_sent"),
        "a pending or repeated browser request must not type a second code: {result:?}"
    );
    assert!(f.typed().is_empty() && f.keys().is_empty(), "one pane gets one code submission");
}

/// 畫面還在等 code：code 整個打進 pane、再按 Enter；之後 CLI 吐出 `Login failed` 就把那一句回給網頁。
#[tokio::test]
async fn a_code_is_typed_only_while_the_prompt_is_the_last_line() {
    let f = login_pane(UNWRAPPED).await;
    let later = f.env.herdr.set_screen_later();
    let pane = f.pane.clone();
    tokio::spawn(async move {
        tokio::time::sleep(Duration::from_millis(300)).await;
        later(&pane, FAILED);
    });
    let out = submit_code(&f.env.app, "local", &f.pane, "  fake-code#state123  ").await.unwrap_or_else(|e| panic!("{e:?}"));
    assert_eq!(out["sent"], true);
    assert_eq!(out["outcome"], "failed");
    assert_eq!(out["message"], "Login failed: Request failed with status code 400");
    assert_eq!(f.typed().iter().map(|c| c["text"].as_str().unwrap().to_string()).collect::<Vec<_>>(), ["fake-code#state123"], "去頭尾空白、整段一次");
    assert_eq!(f.keys(), [json!(["enter"])], "Enter 另送");
    let order: Vec<String> = f
        .env
        .herdr
        .calls
        .lock()
        .unwrap()
        .iter()
        .filter(|(m, _)| m == "pane.send_text" || m == "pane.send_keys")
        .map(|(m, _)| m.clone())
        .collect();
    assert_eq!(order, ["pane.send_text", "pane.send_keys"], "先打字、再複查後按 Enter");
    let v = status(&f.env.app, "local", &f.pane).await.unwrap();
    assert_eq!(v["code_sent"], true);
}

#[tokio::test]
async fn a_code_is_refused_when_the_screen_is_not_waiting_for_one() {
    for (why, screen) in [
        ("CLI 已吐出失敗", FAILED.to_string()),
        ("還沒有提示", "user@host:~$ claude auth login\nOpening browser to sign in…\n".to_string()),
        ("提示後面有字", format!("{} typed", UNWRAPPED.trim_end())),
        ("回到 shell", format!("{}\nuser@host:~$ ", UNWRAPPED.trim_end())),
    ] {
        let f = login_pane(&screen).await;
        let body = conflict(submit_code(&f.env.app, "local", &f.pane, "abc123").await);
        assert_eq!(body["reason"], "not_awaiting_code", "{why}: {body}");
        assert_eq!(body["sent"], false, "{why}");
        assert!(f.typed().is_empty() && f.keys().is_empty(), "{why}：一個字、一個鍵都沒送");
    }
}

/// 畫面看起來在等，但 pane 的前景已經不是 claude（讀畫面之後 CLI 結束）：不送，字不能落進 shell。
#[tokio::test]
async fn a_code_is_not_typed_when_claude_is_no_longer_the_foreground_process() {
    let f = login_pane(UNWRAPPED).await;
    f.env.herdr.argvs.lock().unwrap().insert(f.pane.clone(), vec!["-zsh".into()]);
    let body = conflict(submit_code(&f.env.app, "local", &f.pane, "abc123").await);
    assert_eq!(body["reason"], "not_awaiting_code", "{body}");
    assert!(f.typed().is_empty() && f.keys().is_empty());
}

/// 打字之後、Enter 之前 claude 結束（issue #846）：不按 Enter，清掉 shell 命令列上的字，code 視為已送過。
#[tokio::test]
async fn a_login_that_exits_after_the_code_is_typed_gets_no_enter() {
    let f = login_pane(UNWRAPPED).await;
    let (argvs, pane) = (f.env.herdr.argvs.clone(), f.pane.clone());
    crate::race_point::arm("login_code_typed", &f.pane, move || async move {
        argvs.lock().unwrap().insert(pane, vec!["-zsh".into()]);
    });
    let body = conflict(submit_code(&f.env.app, "local", &f.pane, "abc123").await);
    assert_eq!(body["reason"], "not_awaiting_code", "{body}");
    assert_eq!(body["sent"], false, "{body}");
    let keys = f.keys();
    assert!(!keys.contains(&json!(["enter"])), "claude 已結束：不能按 Enter {keys:?}");
    assert!(keys.contains(&json!(["ctrl+u"])), "清掉 shell 命令列上的字 {keys:?}");
    assert_eq!(f.typed().len(), 1, "只有 code 那一筆");
    let v = status(&f.env.app, "local", &f.pane).await.unwrap();
    assert_eq!(v["code_sent"], true, "字進過 pane，同一組 code 不能再送");
}

#[tokio::test]
async fn a_malformed_code_is_a_400_before_anything_is_read() {
    let f = login_pane(UNWRAPPED).await;
    for bad in ["", "   ", "a b", "x;y", "$(id)"] {
        assert!(matches!(submit_code(&f.env.app, "local", &f.pane, bad).await, Err(LcError::Bad(_))), "{bad:?}");
    }
    assert!(f.typed().is_empty() && f.keys().is_empty());
}

/// 主動提示（`login_prompt`）：貼完 code、CLI 收下後結束（沒報失敗）→ 提示到此為止；`Login failed` 則照舊留著。
#[tokio::test]
async fn a_finished_login_clears_the_login_prompt_but_a_failed_one_keeps_it() {
    for (screen_after, cleared) in [("user@host:~$ \n", true), (FAILED, false)] {
        let f = login_pane(UNWRAPPED).await;
        f.env.app.tools.lock().await.insert(
            "local".into(),
            crate::tools::HostTools {
                tools: Default::default(),
                identities: Default::default(),
                shell_identities: vec![],
                unsyncable_aliases: Vec::new(),
                utc_offset_secs: None,
                herdr_cli: None,
                checked_at: crate::db::now(),
            },
        );
        crate::login_prompt::mark(&f.env.app, "local", "cc9", crate::login_prompt::VIA_TURN);
        let later = f.env.herdr.set_screen_later();
        let pane = f.pane.clone();
        let after = screen_after.to_string();
        tokio::spawn(async move {
            tokio::time::sleep(Duration::from_millis(300)).await;
            later(&pane, &after);
        });
        let out = submit_code(&f.env.app, "local", &f.pane, "fake-code#1").await.unwrap();
        assert_eq!(out["outcome"], if cleared { "finished" } else { "failed" });
        assert_eq!(crate::login_prompt::get(&f.env.app, "local", "cc9").is_none(), cleared);
    }
}

/// `codex login --device-auth` 的真輸出（codex-cli 0.166.0，本機拋棄式 CODEX_HOME 實測；碼換成假的）。
const CODEX_DEVICE: &str = "WARNING: proceeding, even though we could not create PATH aliases: Refusing to create helper binaries under temporary dir \"/tmp\"\n\
\n\
Welcome to Codex [v0.166.0]\n\
OpenAI's command-line coding agent\n\
\n\
Follow these steps to sign in with ChatGPT using device code authorization:\n\
\n\
1. Open this link in your browser and sign in to your account\n\
   https://auth.openai.com/codex/device\n\
\n\
2. Enter this one-time code (expires in 15 minutes)\n\
   AB7K-QX29\n\
\n\
Continue only if you started this login in Codex. If a website or another person gave you this code, cancel.\n";

#[test]
fn codex_device_screen_gives_the_fixed_url_and_the_one_time_code() {
    let s = parse_device_screen(CODEX_DEVICE);
    assert_eq!(s.url.as_deref(), Some("https://auth.openai.com/codex/device"));
    assert_eq!(s.device_code.as_deref(), Some("AB7K-QX29"));
    assert!(!s.awaiting_code, "裝置碼流程不貼 code");
    assert_eq!(s.failure, None);
}

#[test]
fn a_device_code_is_only_taken_from_the_line_after_the_prompt() {
    let before = "   https://auth.openai.com/codex/device\n2. Enter this one-time code (expires in 15 minutes)\n";
    assert_eq!(parse_device_screen(before).device_code, None);
    for bad in ["   <b>AB7K-QX29</b>", "   AB7K QX29", "   AB7K_QX29", "   ABCDEFGHIJKLMNOPQRSTUVWXYZ"] {
        let text = format!("https://auth.openai.com/codex/device\nenter this one-time code\n{bad}\n");
        let s = parse_device_screen(&text);
        assert_eq!(s.device_code, None, "{bad:?}");
        assert!(s.url.is_some());
    }
    assert_eq!(parse_device_screen("https://evil.example/codex/device\none-time code\nAB7K-QX29").url, None);
}

#[test]
fn a_failed_device_login_reports_the_cli_line() {
    let s = parse_device_screen("Login failed: device code expired\n");
    assert_eq!(s.failure.as_deref(), Some("Login failed: device code expired"));
}

const AGY_MENU: &str = include_str!("agy_1_menu.txt");
const AGY_URL: &str = include_str!("agy_2_url.txt");
const AGY_FAILED: &str = include_str!("agy_4_failed.txt");

const AGY_FULL_URL: &str = "https://accounts.google.com/o/oauth2/auth?access_type=offline&client_id=1071006060591-tmhssin2h21lcre235vtolojh4g403ep.apps.googleusercontent.com&code_challenge=AZACQEgomic4tzhEkHOik4tsX_Jonr9Sieqvx2zgZ9s&code_challenge_method=S256&prompt=consent&redirect_uri=https%3A%2F%2Fantigravity.google%2Foauth-callback&response_type=code&scope=https%3A%2F%2Fwww.googleapis.com%2Fauth%2Fcloud-platform+https%3A%2F%2Fwww.googleapis.com%2Fauth%2Fuserinfo.email+https%3A%2F%2Fwww.googleapis.com%2Fauth%2Fuserinfo.profile+https%3A%2F%2Fwww.googleapis.com%2Fauth%2Fcclog+https%3A%2F%2Fwww.googleapis.com%2Fauth%2Fexperimentsandconfigs+https%3A%2F%2Fwww.googleapis.com%2Fauth%2Faicode+openid&state=sBA1zPfivfOXbw8g4b6zjA";

#[test]
fn the_real_agy_screens_give_menu_url_prompt_and_failure() {
    assert_eq!(agy_menu_cursor(AGY_MENU), Some(true));
    assert_eq!(agy_menu_cursor(AGY_URL), None);
    let menu = parse_agy_screen(AGY_MENU);
    assert_eq!((menu.url, menu.awaiting_code, menu.failure), (None, false, None));
    let s = parse_agy_screen(AGY_URL);
    assert_eq!(s.url.as_deref(), Some(AGY_FULL_URL), "TUI 折行的網址要接回一整條");
    assert!(s.awaiting_code);
    assert_eq!(s.failure, None);
    let f = parse_agy_screen(AGY_FAILED);
    assert!(!f.awaiting_code);
    assert_eq!(f.failure.as_deref(), Some("Got an error: token exchange failed: oauth2: \"invalid_grant\" \"Malformed auth code.\""));
    let failed_after_prompt = format!("{AGY_URL}\n{AGY_FAILED}");
    assert!(!parse_agy_screen(&failed_after_prompt).awaiting_code);
    assert!(!parse_agy_screen("user@host:~$ agy\n").awaiting_code, "沒有提示就不算在等 code");
}

#[test]
fn only_google_accounts_urls_are_handed_to_the_page_for_agy() {
    assert!(is_agy_login_url(AGY_FULL_URL));
    for bad in [
        "http://accounts.google.com/o/oauth2/auth?a=b",
        "https://accounts.google.com.evil.example/o/oauth2/auth?a=b",
        "https://evilaccounts.google.com/o/oauth2/auth?a=b",
        "https://accounts.google.com@evil.example/o/oauth2/auth?a=b",
        "https://accounts.google.com:8443/o/oauth2/auth?a=b",
        "https://www.google.com/o/oauth2/auth?a=b",
        "https://accounts.google.com/other?a=b",
        "https://accounts.google.com/o/oauth2/auth?x=\"<script>",
        "",
    ] {
        assert!(!is_agy_login_url(bad), "{bad}");
    }
    let evil = AGY_URL.replace("https://accounts.google.com/", "https://evil.example/");
    assert_eq!(parse_agy_screen(&evil).url, None);
}

async fn agy_login_pane(screen: &str) -> Fx {
    let env = tt::env().await;
    let shell = crate::api::shell::open(&env.app, "local", Some("/tmp")).await.unwrap();
    reserve(&env.app, "local", "ag9").unwrap().register(&shell.pane_id, &shell.created_at, "agy");
    env.herdr.set_screen(&shell.pane_id, screen);
    env.herdr.set_shell_pid(&shell.pane_id, 41101);
    *env.app.pane_probe.lock().unwrap() = Arc::new(crate::pane_probe::Fixed::tree(&[(41101, 1, "-zsh")]));
    env.herdr.argvs.lock().unwrap().insert(shell.pane_id.clone(), vec!["agy".into()]);
    Fx { env, pane: shell.pane_id }
}

#[tokio::test]
async fn an_agy_login_pane_is_registered_and_serves_url_and_code() {
    let f = agy_login_pane(AGY_URL).await;
    assert!(is_registered(&f.env.app, "local", &f.pane));
    let v = status(&f.env.app, "local", &f.pane).await.unwrap();
    assert_eq!((v["kind"].clone(), v["flow"].clone(), v["identity"].clone()), (json!("agy"), json!("code"), json!("ag9")));
    assert_eq!(v["url"], AGY_FULL_URL);
    assert_eq!(v["awaiting_code"], true);
    let out = submit_code(&f.env.app, "local", &f.pane, "4/0AXgood-code").await.unwrap();
    assert_eq!(out["sent"], true);
    assert_eq!(f.typed().len(), 1);
    assert!(conflict(submit_code(&f.env.app, "local", &f.pane, "4/0AXgood-code").await)["reason"] == "code_already_sent");
}

#[tokio::test]
async fn agy_without_the_prompt_gets_no_code() {
    let f = agy_login_pane(AGY_MENU).await;
    assert_eq!(conflict(submit_code(&f.env.app, "local", &f.pane, "4/0AXgood-code").await)["reason"], "not_awaiting_code");
    assert!(f.typed().is_empty());
}

#[tokio::test]
async fn the_agy_assist_picks_google_only_on_the_menu_and_quits_only_after_a_confirmed_login() {
    use crate::runners::login_assist::agy_assist_tick;
    let f = agy_login_pane(AGY_MENU).await;
    agy_assist_tick(&f.env.app, "local", &f.pane, false).await;
    assert_eq!(f.keys(), vec![json!(["enter"])]);
    f.env.herdr.set_screen(&f.pane, AGY_URL);
    agy_assist_tick(&f.env.app, "local", &f.pane, false).await;
    agy_assist_tick(&f.env.app, "local", &f.pane, true).await;
    assert_eq!(f.keys().len(), 1, "網址／等 code 畫面不送鍵，登入確認了也不在這種畫面送 /quit");
    f.env.herdr.set_screen(&f.pane, AGY_FAILED);
    agy_assist_tick(&f.env.app, "local", &f.pane, true).await;
    assert!(f.typed().is_empty(), "錯誤頁不送 /quit");
    f.env.herdr.set_screen(&f.pane, "\n Antigravity CLI ready\n\n > \n");
    agy_assist_tick(&f.env.app, "local", &f.pane, false).await;
    assert!(f.typed().is_empty(), "還沒確認登入不送 /quit");
    agy_assist_tick(&f.env.app, "local", &f.pane, true).await;
    assert_eq!(f.typed().len(), 1);
    agy_assist_tick(&f.env.app, "local", &f.pane, true).await;
    assert_eq!(f.typed().len(), 1, "/quit 只送一次");
}
