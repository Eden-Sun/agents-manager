use crate::lifecycle::setup::test_seams::*;
use crate::lifecycle::setup::*;
use crate::lifecycle_tests::prelude::*;
use crate::testing as tt;
use std::collections::BTreeSet;
use std::os::unix::fs::PermissionsExt as _;

const LOCAL_EVENTS: [&str; 8] = ["SessionStart", "UserPromptSubmit", "Stop", "StopFailure", "Notification", "Interrupt", "SessionEnd", "PostLLMCall"];

fn mode_of(p: &Path) -> u32 {
    std::fs::metadata(p).unwrap().permissions().mode() & 0o7777
}

fn hooks_muse_receives(shim: &Path, args: &[String]) -> Value {
    let real = tt::scratch_dir("am-muse-real");
    tt::write_exec(real.join("muse"), "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done\n");
    let path = format!("{}:{}:/usr/bin:/bin", shim.parent().unwrap().display(), real.display());
    let out = crate::exec_retry::output(std::process::Command::new(shim).args(args).env("PATH", path)).unwrap();
    assert!(out.status.success(), "{out:?}");
    let got: Vec<String> = String::from_utf8(out.stdout).unwrap().lines().map(str::to_string).collect();
    assert_eq!(got.len(), args.len(), "{got:?}");
    let at = got.iter().position(|a| a.starts_with("hooks=")).expect("hooks override");
    assert_eq!(got[at - 1], "-c");
    serde_json::from_str(got[at].strip_prefix("hooks=").unwrap()).unwrap()
}

fn event_names(hooks: &Value) -> BTreeSet<&str> {
    hooks.as_object().unwrap().keys().map(String::as_str).collect()
}

#[tokio::test]
async fn no_kind_is_started_with_a_truncated_argument() {
    for kind in crate::config::KINDS {
        let e = tt::env().await;
        let bot = tt::claude_bot(&e.app, &e.project_id, &format!("argv-{kind}")).await;
        let home = tt::scratch_dir("am-argv-home");
        let env_json = json!({"CODEX_HOME": home.join("codex"), "GROK_HOME": home.join("grok")}).to_string();
        sqlx::query("UPDATE bots SET kind=?, hook_token='hook-secret', identity=NULL, auto_approve=1, inject_hooks=1, persona=?, env_json=? WHERE id=?")
            .bind(kind)
            .bind("完整的人設內容".repeat(400))
            .bind(&env_json)
            .bind(&bot.id)
            .execute(e.app.db())
            .await
            .unwrap();

        crate::lifecycle::start::start_bot(&e.app, &bot.id).await.unwrap();

        let call = e.herdr.calls_to("agent.start").pop().unwrap();
        assert_eq!(call["kind"], kind);
        let args: Vec<String> = serde_json::from_value(call["args"].clone()).unwrap();
        assert!(!args.iter().any(|a| a.contains("後略")), "{kind}: {args:?}");
        if kind == "muse" {
            let hooks = hooks_muse_receives(&e.app.data_dir.join("bots").join(&bot.id).join("bin/muse"), &args);
            assert_eq!(event_names(&hooks), BTreeSet::from(LOCAL_EVENTS));
            let command = hooks["Stop"][0]["hooks"][0]["command"].as_str().unwrap();
            assert!(command.contains(&format!("hook muse --bot {}", bot.id)), "{command}");
            let run: String = sqlx::query_scalar("SELECT id FROM runs WHERE bot_id=?").bind(&bot.id).fetch_one(e.app.db()).await.unwrap();
            assert!(command.contains(&format!("/{}/{run}", am_base::muse_shim::RUN_ENV_DIR)), "{command}");
            assert!(!args.iter().any(|a| a.contains("hook-secret")) && !hooks.to_string().contains("hook-secret"));
        }
    }
}

#[tokio::test]
async fn a_remote_muse_bot_gets_the_same_file_and_shim_on_its_host() {
    let env = tt::env().await;
    let host = format!("muse-{}", db::ulid());
    let home = tt::scratch_dir("am-remote-muse");
    let conn = env
        .app
        .hosts
        .insert_remote_for_test(crate::config::HostCfg { name: host.clone(), ssh: "unused".into(), herdr_session: "am-test".into(), ..Default::default() })
        .await;
    *conn.remote_home.lock().await = Some(home.to_string_lossy().into_owned());
    crate::hosts::set_ssh_fake(&host, |script| {
        let out = std::process::Command::new("/bin/sh").arg("-c").arg(script).output()?;
        if !out.status.success() {
            anyhow::bail!("script failed: {}", String::from_utf8_lossy(&out.stderr));
        }
        Ok(String::from_utf8_lossy(&out.stdout).into_owned())
    });
    let mut bot = tt::claude_bot(&env.app, &env.project_id, "muse-remote").await;
    bot.kind = "muse".into();
    bot.hook_token = "hook-secret".into();
    let mut project = db::project(env.app.db(), &env.project_id).await.unwrap().unwrap();
    project.host = host;

    let args = injected_args(&env.app, &bot, &project, &json!({"AM_RUN_ID": "01RUN"})).await.unwrap();

    let fitted = crate::herdr::fit_command_line(args.clone());
    assert_eq!(fitted, args);
    let dir = home.join(crate::hosts::REMOTE_ROOT).join("bots").join(&bot.id);
    assert_eq!(mode_of(&dir.join(am_base::muse_shim::HOOKS_FILE)), 0o600);
    let hooks = hooks_muse_receives(&dir.join("bin/muse"), &fitted);
    assert_eq!(event_names(&hooks), LOCAL_EVENTS.into_iter().filter(|e| *e != "PostLLMCall").collect::<BTreeSet<_>>());
    let command = hooks["Stop"][0]["hooks"][0]["command"].as_str().unwrap();
    assert!(command.contains("hook.sh") && command.contains(&bot.id), "{command}");
    assert!(command.ends_with(&format!(" - {}/{}/01RUN", dir.display(), am_base::muse_shim::RUN_ENV_DIR)), "{command}");
    assert!(!hooks.to_string().contains("hook-secret"));
}

#[tokio::test]
async fn a_local_muse_bot_gets_its_hooks_from_a_private_file() {
    let env = tt::env().await;
    let mut bot = tt::claude_bot(&env.app, &env.project_id, "muse-hooks").await;
    sqlx::query("UPDATE bots SET kind='muse' WHERE id=?").bind(&bot.id).execute(env.app.db()).await.unwrap();
    bot.kind = "muse".into();
    bot.hook_token = "hook-secret".into();
    let project = db::project(env.app.db(), &env.project_id).await.unwrap().unwrap();

    let args = injected_args(&env.app, &bot, &project, &json!({"AM_RUN_ID": "01RUN"})).await.unwrap();

    let at = args.iter().position(|a| a.starts_with("hooks=")).expect("帶 hooks 覆寫");
    assert_eq!(args[at - 1], "-c");
    let dir = env.app.data_dir.join("bots").join(&bot.id);
    let file = dir.join(am_base::muse_shim::HOOKS_FILE);
    assert_eq!(args[at], format!("hooks=@{}", file.display()));
    assert_eq!(mode_of(&file), 0o600);
    assert_eq!(std::fs::read_to_string(dir.join("bin/muse")).unwrap(), am_base::muse_shim::SHIM_SH);
    assert_eq!(mode_of(&dir.join("bin/muse")), 0o755);
    let hooks: Value = serde_json::from_str(&std::fs::read_to_string(&file).unwrap()).unwrap();
    let command = hooks["Stop"][0]["hooks"][0]["command"].as_str().unwrap();
    let parts = hook_cmd_parts(&env.app, &bot, "muse");
    assert!(command.contains(&parts[0]) && command.contains(&format!("hook muse --bot {}", bot.id)), "{command}");
    assert!(command.ends_with(&format!("--env-file {}/{}/01RUN", dir.display(), am_base::muse_shim::RUN_ENV_DIR)), "{command}");
    assert!(!hooks.to_string().contains("hook-secret"));
    assert!(injected_args(&env.app, &bot, &project, &json!({})).await.is_err());
    for event in LOCAL_EVENTS {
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
    bot.hook_token = "hook-secret".into();
    bot.inject_hooks = 0;
    let project = db::project(env.app.db(), &env.project_id).await.unwrap().unwrap();
    let args = injected_args(&env.app, &bot, &project, &json!({"AM_RUN_ID": "01RUN"})).await.unwrap();
    assert!(!args.iter().any(|a| a.starts_with("hooks=")));
}
