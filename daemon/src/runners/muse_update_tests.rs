use super::*;
use crate::runners::bulk_restart::{candidates, spawn};
use crate::runners::update_watch::sweep;
use crate::testing as tt;
use crate::update_watch::DiskVersionEntry;

const OLD: &str = "/home/u/.local/bin/muse-bin-1.4.28-R10562.1";
const NEW: &str = "/home/u/.local/bin/muse-bin-1.5.0-R10700.1";

async fn muse_bot(env: &tt::Env, name: &str, exe: &str) -> (String, String) {
    let bot = tt::claude_bot(&env.app, &env.project_id, name).await;
    sqlx::query("UPDATE bots SET kind='muse', identity='nope' WHERE id=?").bind(&bot.id).execute(&env.app.db).await.unwrap();
    let run = tt::fake_run(&env.app, &bot.id).await;
    env.herdr.set_argv(&format!("pane-{}", bot.id), &[exe, "-c", "context.foreign_personal_rules=false"]);
    (bot.id, run)
}

async fn disk(app: &Arc<App>, version: Option<&str>) {
    let fence = app.hosts.fence(crate::config::LOCAL_HOST).await.unwrap();
    app.disk_versions.lock().await.insert(
        format!("muse@{}", crate::config::LOCAL_HOST),
        DiskVersionEntry { at: std::time::Instant::now(), authority: fence.authority_key(), version: version.map(str::to_string) },
    );
}

async fn notice(app: &Arc<App>, run: &str) -> Option<String> {
    db::run(&app.db, run).await.unwrap().unwrap().update_notice
}

async fn candidate_names(app: &Arc<App>) -> Vec<String> {
    candidates(app, None).await.unwrap().into_iter().filter(crate::bulk_restart::is_candidate).map(|c| c.name).collect()
}

#[tokio::test]
async fn only_a_muse_still_running_an_older_version_than_the_disk_becomes_a_candidate() {
    let env = tt::env().await;
    let app = env.app.clone();
    let (_, old) = muse_bot(&env, "old", OLD).await;
    let (_, same) = muse_bot(&env, "same", NEW).await;
    let (_, unknown) = muse_bot(&env, "unknown", "muse-bin-nightly").await;

    disk(&app, Some("1.4.28")).await;
    sweep(&app).await;
    assert_eq!(notice(&app, &old).await, None, "新版還沒安裝：不標可重啟");

    disk(&app, Some("1.5.0")).await;
    sweep(&app).await;
    assert!(notice(&app, &old).await.is_some_and(|n| n.contains("1.5.0") && n.contains("1.4.28") && n.contains("重啟套用")));
    assert_eq!(notice(&app, &same).await, None, "版本相同");
    assert_eq!(notice(&app, &unknown).await, None, "版本讀不出來");
    assert_eq!(candidate_names(&app).await, ["old"]);

    disk(&app, None).await;
    sweep(&app).await;
    assert!(notice(&app, &old).await.is_some(), "磁碟版本這一輪讀不到：留著");
}

#[tokio::test]
async fn after_the_restart_the_new_run_is_not_a_candidate_again() {
    let env = tt::env().await;
    let app = env.app.clone();
    let (bot, old) = muse_bot(&env, "once", OLD).await;
    disk(&app, Some("1.5.0")).await;
    sweep(&app).await;
    assert_eq!(candidate_names(&app).await, ["once"]);

    sqlx::query("UPDATE runs SET state='exited', ended_at=? WHERE id=?").bind(db::now()).bind(&old).execute(&app.db).await.unwrap();
    tt::fake_run(&app, &bot).await;
    env.herdr.set_argv(&format!("pane-{bot}"), &[NEW]);
    sweep(&app).await;
    assert!(candidate_names(&app).await.is_empty());
}

#[tokio::test]
async fn an_empty_foreground_process_list_keeps_the_notice_but_an_unreadable_version_clears_it() {
    let env = tt::env().await;
    let app = env.app.clone();
    let (bot, old) = muse_bot(&env, "old", OLD).await;
    disk(&app, Some("1.5.0")).await;
    sweep(&app).await;
    assert!(notice(&app, &old).await.is_some());
    let pane = format!("pane-{bot}");
    env.herdr.argvs.lock().unwrap().remove(&pane);
    env.herdr.set_shell_pid(&pane, 41101);
    sweep(&app).await;
    assert!(notice(&app, &old).await.is_some(), "清單空：分不出讀不到還是沒有 muse，保留原通知");
    env.herdr.set_argv(&pane, &["muse-bin-nightly"]);
    sweep(&app).await;
    assert_eq!(notice(&app, &old).await, None, "清單有東西但版本讀不懂：照舊清掉");
}

#[tokio::test]
async fn a_busy_muse_or_one_with_a_background_shell_is_skipped() {
    let env = tt::env().await;
    let app = env.app.clone();
    let (working, run) = muse_bot(&env, "working", OLD).await;
    sqlx::query("UPDATE runs SET agent_status='working' WHERE id=?").bind(&run).execute(&app.db).await.unwrap();
    let (background, _) = muse_bot(&env, "background", OLD).await;
    env.herdr.set_shell_pid(&format!("pane-{background}"), 41101);
    *app.pane_probe.lock().unwrap() = Arc::new(crate::pane_probe::Fixed::tree(&[
        (41101, 1, "-zsh"),
        (41102, 41101, OLD),
        (41103, 41102, "node /x/codegraph serve --mcp"),
        (41104, 41102, "/bin/bash -c scripts/check.sh"),
    ]));
    disk(&app, Some("1.5.0")).await;
    sweep(&app).await;

    let plan = spawn(&app).await.unwrap();
    assert_eq!(plan["total"], 0, "{plan}");
    let reason = |id: &str| plan["skipped"].as_array().unwrap().iter().find(|r| r["bot_id"] == id).map(|r| r["reason"].clone());
    assert_eq!(reason(&working), Some("working".into()), "{plan}");
    assert_eq!(reason(&background), Some("background_jobs".into()), "{plan}");
}
