//! agents-managerd 的函式庫；`am-base` 模組由此 re-export，`main.rs` 只做 CLI 解析與派發。

mod child_credentials;
mod reply_quote_route;
mod identity_sync;
mod relay_title;
mod host_baseline_auto;
pub mod model_mode;
pub mod user_settings;
pub mod auto_update_settings;
pub mod codex_stop_hook_api;
pub mod update_restart;
pub mod webpush;
pub mod reset_offer_snooze;
mod expert_peers;
pub mod expert_cluster;
mod expert_member;
mod session_lineage;
mod ledger_api;
pub mod relay_policy;
mod specialist_dispatch;
mod pane_authority;
pub mod low_priority_ops;
pub mod runners;
pub mod codex_reset;
pub mod schedules;
pub use am_base::config;
pub use am_lifecycle::{ask_answers, child_done, codex_history, daemon_notice, handoff};
pub use am_lifecycle::{
    background_jobs,
    blocked_reason,
    child_alerts,
    compaction,
    codex_live,
    codex_model_migration,
    default_session,
    dangerous_rm,
    events,
    hookrecv,
    judge,
    lifecycle,
    tui_prompts,
    turn_error,
};
pub use am_supervisor::{build_info, relay_auth, supervisor};
#[cfg(test)]
mod lifecycle_tests;
pub use am_base::identity_fence;
pub use am_base::{
    agent_relay,
    agy_remote,
    agy_screen,
    agy_support,
    assets,
    attach,
    background_hook,
    background_loop,
    bot_input,
    bot_trash,
    build_scheduler,
    bulk_restart,
    cache_clock,
    capabilities,
    capture,
    cargo_shim,
    changelog,
    child_reconcile_safety,
    child_runtime,
    claude_live,
    claude_mode,
    codex_async_question,
    codex_update,
    composer_parse,
    config_audit,
    codex_status,
    credential_spawn,
    db,
    exec_retry,
    fork_ops,
    git_sh,
    github,
    herdr,
    key_file,
    herdr_maintenance,
    herdr_shim,
    herdr_unit,
    herdr_update,
    herdr_version,
    home,
    hook_body,
    hook_cmd,
    hook_inbox,
    host_baseline,
    hosts,
    kids_cache,
    kill_guard,
    kind_probe,
    launch_rev,
    lc_error,
    linux_proc,
    local_image,
    local_sh,
    login_assist,
    login_prompt,
    memproc,
    memstat,
    models,
    muse, muse_identity,
    outbox,
    outbox_remote,
    pane_identity,
    pasted_content,
    pending_question,
    preview_bind,
    primary_keep_warm,
    private_files,
    probe_ws,
    prompt_cache,
    prompt_suggestion,
    quota,
    quota_agy,
    quota_claude,
    quota_grok,
    release_triage,
    remote_health,
    remote_purge,
    remote_trash,
    request_id,
    restart_coalesce,
    restart_intents,
    rewind,
    session_paused,
    shared_host,
    shim_path,
    shim_refresh,
    spawn_hints,
    statusline_cmd,
    supervisor_inbox,
    tools,
    transcript_read,
    trust,
    trusted_open,
    update_watch,
    upstream_update,
};

#[cfg(test)]
pub use am_base::race_point;
mod projection;
mod project_relocate;
mod identity_kind;
mod child_retire;
pub mod due_actions;
mod panes;
mod supervisor_owned;
mod app_ports_p6;
#[cfg(test)]
use am_base::test_dirs;
mod app_ports_r2a9;
mod api;
#[cfg(test)]
mod bot_read_scope_tests;
#[cfg(test)]
mod confirm_query_tests;
#[cfg(test)]
mod ops_sql_contract_tests;
#[cfg(test)]
mod ws_event_docs_tests;
mod bot_state;
mod intents;
mod delete_intents;
mod deploy_now;
mod ledger_deploy;
mod deploy_wait;
mod drafts;
mod promote_intents;
mod autostart_revive;
mod claude_review;
mod claude_review_api;
pub mod release_triage_auto;
pub mod changelog_translate;
pub mod message_translate;
pub mod message_pretranslate;
pub mod zh_convert;
pub mod claude_api;
pub mod openai_api_settings;
pub mod openai_text;
mod voice_audio;
mod voice_transcription;
pub mod balance_utils;
pub mod claude_api_balance;
pub mod openai_api_balance;
pub mod claude_console_balance;
pub mod openai_console_balance;
pub mod claude_api_cap;
mod api_bot;
mod api_bot_retire_route;
mod api_bot_turn_cost;
mod cli_update;
pub mod update_chain;
mod app_ports_p0;
mod app_ports_p1;
mod app_ports_p10;
pub(crate) mod app_ports_p4;
pub(crate) mod app_ports_p4obs;
pub(crate) mod app_ports_p4send;
pub(crate) mod app_ports_p4state;
pub(crate) mod app_ports_p9;
mod app_ports_p12;
mod app_ports_p13;
mod app_ports_p3;
mod app_ports_p5;
pub(crate) mod app_ports_p8;
mod app_ports_r2a8;
mod agy_live;
mod grok_live;
mod role_policy;
mod fork;
mod remote_perms;
mod remote_guard;
mod promote;
mod gh_auth;
mod git_quick;
pub use am_share::share;
mod herdr_upgrade;
mod claude_session_watch;
mod herdr_integration;
mod herdr_recovery;
mod gone_burst;
mod swap_window;
#[cfg(test)]
mod share_tests;
#[cfg(test)]
mod supervisor_tests;
pub mod identity_prefs;
mod preview;
mod preview_proxy;
mod primary_order;
mod pane_probe;
mod agy_install;
mod tool_install_shell;
pub(crate) mod shell_stream;
mod read_marks;
#[cfg(unix)]
pub mod remote_cargo;
#[cfg(windows)]
#[path = "platform/remote_cargo_windows.rs"]
pub mod remote_cargo;
#[cfg(unix)]
pub mod remote_cargo_runs;
#[cfg(windows)]
#[path = "platform/remote_cargo_runs_windows.rs"]
pub mod remote_cargo_runs;
mod reconcile;
mod state;
mod state_timing;
mod supervisor_evidence;
mod external_access;
mod internal_emit;
mod startup;
mod service_auth;
#[cfg(test)]
mod ingress_ports;
#[cfg(test)]
mod testing;
#[cfg(test)]
mod test_home;
#[cfg(all(test, target_os = "linux"))]
mod test_sqlite;
#[cfg(test)]
mod timestamp_compat_tests;
#[cfg(test)]
mod same_ms_order_tests;
mod send_now_capability;
pub mod serve;
#[cfg(any(windows, test))]
pub mod windows_launch;
pub mod cli;
pub use cli::{Cli, Cmd};
