//! agents-managerd — a local multi-agent manager on top of herdr.
//!
//! Subcommands:
//!   serve                       run the daemon (REST + WS + hook receiver)
//!   (none, Windows only)        double-click: `serve`, then open the web page (`windows_launch`)
//!   hook claude|codex ...       the tiny process agent CLIs invoke; always exits 0
//!
//! 薄 bin：只做 CLI 解析與派發，其餘都在 `agents_managerd` 函式庫（lib.rs）。

use agents_managerd::{herdr_update, hook_cmd, release_triage, remote_cargo, serve, Cli, Cmd};
use clap::Parser;

fn main() {
    #[cfg(windows)]
    if agents_managerd::windows_launch::no_arguments(std::env::args_os()) {
        std::process::exit(agents_managerd::windows_launch::run());
    }
    let cli = Cli::parse();
    match cli.cmd {
        Cmd::Hook { provider, bot, token, port, data_dir, event, env_file, payload } => {
            let payload_arg = if provider == "codex" { payload.last().cloned() } else { None };
            hook_cmd::run(hook_cmd::HookArgs { provider, bot, token, port, data_dir, event, env_file, payload_arg });
            std::process::exit(0);
        }
        #[cfg(unix)]
        Cmd::Statusline { bot, token, port, data_dir: _ } => {
            use agents_managerd::statusline_cmd;
            statusline_cmd::run(statusline_cmd::StatuslineArgs { bot, token, port });
            std::process::exit(0);
        }
        #[cfg(not(unix))]
        Cmd::Statusline { .. } => {
            eprintln!("unsupported_on_windows: statusline command");
            std::process::exit(1);
        }
        Cmd::RemoteCargo { config, data_dir, cwd, host, list_hosts, engine, cargo_args } => std::process::exit(
            remote_cargo::run_command_cli(&config, data_dir.as_deref(), &cwd, &cargo_args, host.as_deref(), list_hosts, engine),
        ),
        Cmd::HerdrUpdateCheck { installed, latest, changelog_file, last_notified } => {
            let md = std::fs::read_to_string(&changelog_file).unwrap_or_else(|e| {
                eprintln!("讀不了 {}: {e}", changelog_file.display());
                std::process::exit(2);
            });
            let Some(report) = herdr_update::build_report(&installed, &latest, &md) else {
                eprintln!("看不懂版本號：installed=`{installed}` latest=`{latest}`");
                std::process::exit(2);
            };
            let should_notify = herdr_update::should_notify(&report, last_notified.as_deref());
            let brief = should_notify.then(|| herdr_update::render_agm_brief(&report));
            println!(
                "{}",
                serde_json::json!({
                    "installed_version": report.installed_version,
                    "latest_version": report.latest_version,
                    "has_update": report.has_update,
                    "should_notify": should_notify,
                    "brief": brief,
                })
            );
            std::process::exit(0);
        }
        Cmd::ReleaseTriageCheck { kind, since, to, json: _, installed, db, feed_file } => {
            let rt = tokio::runtime::Runtime::new().expect("tokio runtime");
            match rt.block_on(async move {
                let target = match (to, feed_file.is_some()) {
                    (Some(to), _) => Some(to),
                    (None, true) => None,
                    (None, false) => Some(agents_managerd::runners::upstream_update::fetch_latest(&kind).await?),
                };
                release_triage::run_check(release_triage::CheckArgs { kind, since, target, installed, db, feed_file }).await
            }) {
                Ok(report) => {
                    println!("{}", serde_json::to_string(&report).expect("serialize CheckReport"));
                    std::process::exit(0);
                }
                Err(e) => {
                    println!("{}", serde_json::json!({"error": format!("{e:#}")}));
                    eprintln!("release-triage-check: {e:#}");
                    std::process::exit(1);
                }
            }
        }
        Cmd::Serve { config, dev_watch_all_panes } => {
            let rt = tokio::runtime::Runtime::new().expect("tokio runtime");
            if let Err(e) = rt.block_on(serve::serve(config, dev_watch_all_panes)) {
                eprintln!("fatal: {e:?}");
                std::process::exit(1);
            }
        }
    }
}

