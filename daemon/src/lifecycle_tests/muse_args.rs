use crate::lifecycle::setup::test_seams::*;
use crate::lifecycle::setup::*;
use crate::lifecycle_tests::prelude::*;
use crate::testing as tt;

#[tokio::test]
async fn a_local_muse_bot_gets_its_hooks_as_one_config_override() {
    let env = tt::env().await;
    let mut bot = tt::claude_bot(&env.app, &env.project_id, "muse-hooks").await;
    sqlx::query("UPDATE bots SET kind='muse' WHERE id=?").bind(&bot.id).execute(env.app.db()).await.unwrap();
    bot.kind = "muse".into();
    let project = db::project(env.app.db(), &env.project_id).await.unwrap().unwrap();

    let args = injected_args(&env.app, &bot, &project, &json!({})).await.unwrap();

    let at = args.iter().position(|a| a.starts_with("hooks=")).expect("帶 hooks 覆寫");
    assert_eq!(args[at - 1], "-c");
    let hooks: Value = serde_json::from_str(args[at].strip_prefix("hooks=").unwrap()).unwrap();
    let command = hooks["Stop"][0]["hooks"][0]["command"].as_str().unwrap();
    let parts = hook_cmd_parts(&env.app, &bot, "muse");
    assert!(command.contains(&parts[0]) && command.contains(&format!("hook muse --bot {}", bot.id)), "{command}");
    for event in ["SessionStart", "UserPromptSubmit", "Stop", "StopFailure", "Notification", "Interrupt", "SessionEnd", "PostLLMCall"] {
        assert_eq!(hooks[event][0]["hooks"][0]["command"], command, "{event}");
    }
    assert_eq!(hooks["Interrupt"][0]["hooks"][0]["async"], true);
    assert!(hooks.get("PreToolUse").is_none() && hooks.get("SubagentStop").is_none());
}

#[tokio::test]
async fn a_muse_bot_without_hook_injection_gets_no_hooks() {
    let env = tt::env().await;
    let mut bot = tt::claude_bot(&env.app, &env.project_id, "muse-nohooks").await;
    sqlx::query("UPDATE bots SET kind='muse', inject_hooks=0 WHERE id=?").bind(&bot.id).execute(env.app.db()).await.unwrap();
    bot.kind = "muse".into();
    bot.inject_hooks = 0;
    let project = db::project(env.app.db(), &env.project_id).await.unwrap().unwrap();
    let args = injected_args(&env.app, &bot, &project, &json!({})).await.unwrap();
    assert!(!args.iter().any(|a| a.starts_with("hooks=")));
}
