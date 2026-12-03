use std::sync::Arc;

use crate::db;
use crate::lc_error::LcError;
use crate::rewind::agy_fake::FakeAgy;
use crate::rewind::Pane;
use crate::testing as tt;

use super::rewind_with;

async fn agy_bot(app: &Arc<crate::state::App>, project_id: &str, inject_hooks: i64) -> db::Bot {
    let id = db::ulid();
    sqlx::query(
        "INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, managed_by, created_at)
         VALUES (?,?,?,'agy','[]',0,?,'tok','user',?)",
    )
    .bind(&id)
    .bind(project_id)
    .bind(format!("agy-{id}"))
    .bind(inject_hooks)
    .bind(db::now())
    .execute(&app.db)
    .await
    .unwrap();
    db::bot(&app.db, &id).await.unwrap().unwrap()
}

async fn run_with_session(app: &Arc<crate::state::App>, bot_id: &str, session: Option<&str>) -> String {
    let run_id = tt::fake_run(app, bot_id).await;
    sqlx::query("UPDATE runs SET native_session_id = ? WHERE id = ?")
        .bind(session)
        .bind(&run_id)
        .execute(&app.db)
        .await
        .unwrap();
    run_id
}

async fn say(app: &Arc<crate::state::App>, conv: &str, run_id: &str, turn_session: Option<&str>, text: &str) -> String {
    let turn_id = db::ulid();
    let msg_id = db::ulid();
    sqlx::query(
        "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, prompt_text, native_session_id, created_at)
         VALUES (?,?,?,'web','completed','ok',?,?,?)",
    )
    .bind(&turn_id)
    .bind(conv)
    .bind(run_id)
    .bind(text)
    .bind(turn_session)
    .bind(db::now())
    .execute(&app.db)
    .await
    .unwrap();
    sqlx::query(
        "INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES (?,?,?,'user',?,'web',?)",
    )
    .bind(&msg_id)
    .bind(conv)
    .bind(&turn_id)
    .bind(text)
    .bind(db::now())
    .execute(&app.db)
    .await
    .unwrap();
    msg_id
}

async fn rewound(app: &Arc<crate::state::App>, msg_id: &str) -> bool {
    let at: Option<String> = sqlx::query_scalar("SELECT rewound_at FROM messages WHERE id = ?")
        .bind(msg_id)
        .fetch_one(&app.db)
        .await
        .unwrap();
    at.is_some()
}

fn conflict_reason(e: LcError) -> String {
    match e {
        LcError::Conflict(v) => v["reason"].as_str().unwrap_or_default().to_string(),
        other => panic!("expected a conflict, got {other:?}"),
    }
}

fn pane_of(agy: &Arc<FakeAgy>) -> Arc<dyn Pane> {
    Arc::new(agy.clone())
}

#[tokio::test]
async fn agy_rewinds_to_the_middle_and_marks_only_that_message_and_later_ones() {
    let env = tt::env().await;
    let app = env.app.clone();
    let bot = agy_bot(&app, &env.project_id, 1).await;
    let conv = db::conversation_id(&app.db, &bot.id).await.unwrap();
    let run = run_with_session(&app, &bot.id, Some("S1")).await;
    let a = say(&app, &conv, &run, None, "first sentence").await;
    let b = say(&app, &conv, &run, None, "middle sentence").await;
    let c = say(&app, &conv, &run, None, "last sentence").await;
    let agy = FakeAgy::new(&["first sentence", "middle sentence", "last sentence"], "");

    let out = rewind_with(&app, &bot.id, &b, Some(pane_of(&agy)), None).await.unwrap();

    assert_eq!(out["rewound"], true);
    assert_eq!(out["hidden"], 2);
    assert!(!rewound(&app, &a).await);
    assert!(rewound(&app, &b).await);
    assert!(rewound(&app, &c).await);
    assert_eq!(agy.composer(), "", "倒回後輸入列清乾淨");
    assert!(agy.log().iter().any(|k| k == "Enter"));
    assert!(!agy.log().iter().any(|k| k == "ctrl+c"), "agy 絕不送 ctrl+c");
}

#[tokio::test]
async fn an_imported_agy_is_refused_before_any_key_is_sent() {
    let env = tt::env().await;
    let app = env.app.clone();
    let bot = agy_bot(&app, &env.project_id, 0).await;
    let conv = db::conversation_id(&app.db, &bot.id).await.unwrap();
    let run = run_with_session(&app, &bot.id, Some("S1")).await;
    let m = say(&app, &conv, &run, None, "only sentence").await;
    let agy = FakeAgy::new(&["only sentence"], "");

    let err = rewind_with(&app, &bot.id, &m, Some(pane_of(&agy)), None).await.unwrap_err();

    assert_eq!(conflict_reason(err), "unsupported_kind");
    assert!(agy.log().is_empty());
}

#[tokio::test]
async fn the_same_sentence_said_in_an_earlier_session_does_not_block_the_rewind() {
    let env = tt::env().await;
    let app = env.app.clone();
    let bot = agy_bot(&app, &env.project_id, 1).await;
    let conv = db::conversation_id(&app.db, &bot.id).await.unwrap();
    let run = run_with_session(&app, &bot.id, Some("S1")).await;
    say(&app, &conv, &run, Some("S0"), "進度").await;
    say(&app, &conv, &run, None, "在做什麼").await;
    let now = say(&app, &conv, &run, None, "進度").await;
    let agy = FakeAgy::new(&["在做什麼", "進度"], "");

    let out = rewind_with(&app, &bot.id, &now, Some(pane_of(&agy)), None).await.unwrap();

    assert_eq!(out["rewound"], true);
    assert!(rewound(&app, &now).await);
}

#[tokio::test]
async fn a_target_from_an_earlier_session_is_refused_without_a_key() {
    let env = tt::env().await;
    let app = env.app.clone();
    let bot = agy_bot(&app, &env.project_id, 1).await;
    let conv = db::conversation_id(&app.db, &bot.id).await.unwrap();
    let run = run_with_session(&app, &bot.id, Some("S1")).await;
    let old = say(&app, &conv, &run, Some("S0"), "來自前一段").await;
    say(&app, &conv, &run, None, "這段的話").await;
    let agy = FakeAgy::new(&["這段的話"], "");

    let err = rewind_with(&app, &bot.id, &old, Some(pane_of(&agy)), None).await.unwrap_err();

    assert_eq!(conflict_reason(err), "not_in_menu");
    assert!(agy.log().is_empty(), "一個鍵都不送");
    assert!(!rewound(&app, &old).await);
}

#[tokio::test]
async fn a_run_without_a_session_id_is_refused_without_a_key() {
    let env = tt::env().await;
    let app = env.app.clone();
    let bot = agy_bot(&app, &env.project_id, 1).await;
    let conv = db::conversation_id(&app.db, &bot.id).await.unwrap();
    let run = run_with_session(&app, &bot.id, None).await;
    let m = say(&app, &conv, &run, None, "some sentence").await;
    let agy = FakeAgy::new(&["some sentence"], "");

    let err = rewind_with(&app, &bot.id, &m, Some(pane_of(&agy)), None).await.unwrap_err();

    assert_eq!(conflict_reason(err), "not_in_menu");
    assert!(agy.log().is_empty());
}

#[tokio::test]
async fn the_first_message_of_the_session_is_refused_as_first_message_without_enter() {
    let env = tt::env().await;
    let app = env.app.clone();
    let bot = agy_bot(&app, &env.project_id, 1).await;
    let conv = db::conversation_id(&app.db, &bot.id).await.unwrap();
    let run = run_with_session(&app, &bot.id, Some("S1")).await;
    let first = say(&app, &conv, &run, None, "opening line").await;
    say(&app, &conv, &run, None, "follow up").await;
    let agy = FakeAgy::new(&["opening line", "follow up"], "");

    let err = rewind_with(&app, &bot.id, &first, Some(pane_of(&agy)), None).await.unwrap_err();

    assert_eq!(conflict_reason(err), "first_message");
    assert!(!agy.log().iter().any(|k| k == "Enter"));
    assert!(!rewound(&app, &first).await);
}

#[tokio::test]
async fn an_attachment_message_is_counted_by_its_body_next_to_a_plain_one_and_rewound_with_its_path() {
    let env = tt::env().await;
    let app = env.app.clone();
    let bot = agy_bot(&app, &env.project_id, 1).await;
    let conv = db::conversation_id(&app.db, &bot.id).await.unwrap();
    let run = run_with_session(&app, &bot.id, Some("S1")).await;
    let body = "look at this, then reply only: done";
    let plain = say(&app, &conv, &run, None, body).await;
    let delivered = format!("{body}\n\n附加圖片（請讀取這個檔案來查看）：\n/tmp/proof.png");
    let attached = {
        let turn_id = db::ulid();
        let msg_id = db::ulid();
        sqlx::query(
            "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, prompt_text, native_session_id, created_at)
             VALUES (?,?,?,'web','completed','ok',?,?,?)",
        )
        .bind(&turn_id)
        .bind(&conv)
        .bind(&run)
        .bind(&delivered)
        .bind(Some("S1"))
        .bind(db::now())
        .execute(&app.db)
        .await
        .unwrap();
        sqlx::query("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES (?,?,?,'user',?,'web',?)")
            .bind(&msg_id)
            .bind(&conv)
            .bind(&turn_id)
            .bind(body)
            .bind(db::now())
            .execute(&app.db)
            .await
            .unwrap();
        msg_id
    };
    let agy = FakeAgy::new(&[body, delivered.as_str()], "");

    let out = rewind_with(&app, &bot.id, &attached, Some(pane_of(&agy)), None).await.unwrap();

    assert_eq!(out["rewound"], true);
    assert_eq!(out["hidden"], 1);
    assert!(!rewound(&app, &plain).await, "純文字那則在前面，不能被倒掉");
    assert!(rewound(&app, &attached).await);
    assert_eq!(agy.composer(), "", "倒回後輸入列清乾淨");
}
