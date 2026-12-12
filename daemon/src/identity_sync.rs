use crate::api::RequestPrincipal;
use crate::config::IdentityCfg;
use crate::lc_error::{LcError, LcResult};
use crate::state::App;
use crate::{hosts, projection};
use am_base::tools::identity_alias as policy;
use axum::extract::{Extension, Path, State};
use axum::http::StatusCode;
use axum::response::{IntoResponse, Response};
use axum::Json;
use serde::Deserialize;
use serde_json::{json, Value};
use std::collections::{BTreeMap, BTreeSet};
use std::sync::{Arc, Mutex, OnceLock};
use std::time::Duration;

const SYNC_TIMEOUT: Duration = Duration::from_secs(30);
static HOST_LOCKS: OnceLock<Mutex<BTreeMap<String, Arc<tokio::sync::Mutex<()>>>>> = OnceLock::new();

fn host_lock(host: &str) -> Arc<tokio::sync::Mutex<()>> {
    HOST_LOCKS
        .get_or_init(Default::default)
        .lock()
        .unwrap_or_else(|e| e.into_inner())
        .entry(host.to_string())
        .or_default()
        .clone()
}

const FILES: &str = include_str!("identity_sync_files.py");
const PROBE: &str = include_str!("identity_sync_probe.py");
const HELPER: &str = include_str!("identity_sync_helper.py");

fn python_script(body: &str) -> String {
    hosts::sh_quote(&format!("{}\n{FILES}\n{body}", policy::PYTHON))
}

fn command_failure(err: anyhow::Error) -> LcError {
    let reason = err.downcast_ref::<am_base::hosts::SshCommandExit>()
        .and_then(|exit| exit.code)
        .map_or_else(|| "identity sync command failed".into(),
            |code| format!("identity sync command failed (exit status: {code})"));
    LcError::Upstream(reason)
}

#[derive(Debug, Clone)]
struct Candidate {
    name: String,
    kind: String,
    source: &'static str,
    env: BTreeMap<String, String>,
    args: Vec<String>,
    raw_alias: Option<String>,
    blocked: Option<String>,
}

fn syncable_spec(name: &str) -> Option<(&'static str, &'static str, &'static str)> {
    policy::spec(name).map(|(kind, key)| (kind, key, kind))
}

fn is_syncable(name: &str) -> bool {
    syncable_spec(name).is_some()
}

pub fn normalize_home(value: &str, home: &str) -> String {
    if home.is_empty() {
        return value.to_string();
    }
    if value == home {
        return "$HOME".into();
    }
    if let Some(rest) = value.strip_prefix(&format!("{home}/")) {
        return format!("$HOME/{rest}");
    }
    if let Some(rest) = value.strip_prefix("~/") {
        return format!("$HOME/{rest}");
    }
    value.to_string()
}

fn normalize_env(env: &BTreeMap<String, String>, home: &str) -> BTreeMap<String, String> {
    env.iter().map(|(k, v)| (k.clone(), normalize_home(v, home))).collect()
}

type ParsedAlias = (IdentityCfg, String, Option<String>);

fn parse_sync_aliases(out: &str, home: &str) -> Vec<ParsedAlias> {
    let mut found: BTreeMap<String, ParsedAlias> = BTreeMap::new();
    for line in out.lines().filter(|line| line.starts_with("AM_ALIAS ") || line.starts_with("AM_ALIAS_BLOCKED ")) {
        let Some((name, parsed)) = policy::parse(line) else { continue };
        if found.get(&name).is_some_and(|(_, _, denied)| denied.is_some()) {
            continue;
        }
        let Some((kind, _)) = policy::spec(&name) else { continue };
        let (env, line, denied) = match parsed {
            None => (BTreeMap::new(), String::new(), Some(policy::BLOCKED.to_string())),
            Some(mut cmd) => {
                for (key, value) in cmd.env.iter_mut() {
                    let next = normalize_home(value, home);
                    let token = format!("{key}={value}");
                    if let Some(part) = cmd.parts.iter_mut().find(|part| (**part).as_str() == token.as_str()) {
                        *part = format!("{key}={next}");
                    }
                    *value = next;
                }
                (cmd.env, format!("alias {name}='{}'", cmd.parts.join(" ")), None)
            }
        };
        found.insert(name.clone(), (IdentityCfg { name, kind: kind.into(), host: None, env, args: vec![] }, line, denied));
    }
    found.into_values().collect()
}

pub fn alias_line(name: &str, env: &BTreeMap<String, String>) -> String {
    if let Some((_, env_key, bin)) = syncable_spec(name) {
        return match env.get(env_key) {
            Some(dir) => format!("alias {name}='{env_key}={dir} {bin}'"),
            None => format!("alias {name}='{bin}'"),
        };
    }
    match env.get("CLAUDE_CONFIG_DIR") {
        Some(dir) => format!("alias {name}='CLAUDE_CONFIG_DIR={dir} claude'"),
        None => format!("alias {name}='claude'"),
    }
}

fn local_home() -> String {
    std::env::var("HOME").unwrap_or_default()
}

fn read_local_rc_aliases(home: &str) -> Vec<(IdentityCfg, String, Option<String>)> {
    if home.is_empty() {
        return Vec::new();
    }
    let shell = std::env::var("SHELL").unwrap_or_default();
    let rc = if shell.ends_with("/zsh") { ".zshrc" } else { ".bashrc" };
    let Ok(relative) = std::path::Path::new(home).strip_prefix("/") else { return Vec::new() };
    let Some(mut components) = am_base::trusted_open::safe_relative_components(relative) else { return Vec::new() };
    components.push(std::ffi::OsStr::new(rc));
    let Ok(mut file) = am_base::trusted_open::open_bound_file(std::path::Path::new("/"), &components, None) else {
        return Vec::new();
    };
    let mut text = Vec::new();
    if std::io::Read::read_to_end(&mut file, &mut text).is_err() { return Vec::new(); }
    let mut prefixed = String::new();
    for line in String::from_utf8_lossy(&text).lines() {
        let t = line.trim_matches(policy::space);
        if t.starts_with("alias ") || t.contains('=') {
            prefixed.push_str("AM_ALIAS ");
            prefixed.push_str(t);
            prefixed.push('\n');
        }
    }
    parse_sync_aliases(&prefixed, home)
}

async fn local_candidates(app: &Arc<App>) -> Vec<Candidate> {
    let home = local_home();
    let cfg = app.cfg.get().await;
    let mut out = Vec::new();
    let mut seen = BTreeSet::new();
    let rc = read_local_rc_aliases(&home);
    let (shell, rejected) = app.tools.lock().await.get("local")
        .map(|t| (t.shell_identities.clone(), t.unsyncable_aliases.clone())).unwrap_or_default();
    let mut blocked: BTreeSet<_> = rejected.into_iter().collect();
    blocked.extend(rc.iter().filter(|(_, _, denied)| denied.is_some()).map(|(i, _, _)| i.name.clone()));
    for name in &blocked {
        let Some((kind, _)) = policy::spec(name) else { continue };
        seen.insert(name.clone());
        out.push(Candidate { name: name.clone(), kind: kind.into(), source: "shell",
            env: BTreeMap::new(), args: vec![], raw_alias: None, blocked: Some(policy::BLOCKED.into()) });
    }
    let configured = |name: &str| cfg.identities.iter().any(|i| i.name == name && i.host_or_local() == "local");
    for (identity, raw, _) in rc {
        if !configured(&identity.name) && seen.insert(identity.name.clone()) {
            out.push(Candidate { name: identity.name, kind: identity.kind, source: "shell", env: identity.env,
                args: vec![], raw_alias: Some(raw), blocked: None });
        }
    }
    for i in shell {
        if !is_syncable(&i.name) || configured(&i.name) || !seen.insert(i.name.clone()) {
            continue;
        }
        let valid = policy::config_ok(&i.kind, &i.env, &i.args);
        out.push(Candidate { name: i.name, kind: i.kind, source: "shell",
            env: if valid { normalize_env(&i.env, &home) } else { BTreeMap::new() },
            args: vec![], raw_alias: None, blocked: (!valid).then(|| policy::BLOCKED.into()) });
    }
    for c in cfg.identities.iter().filter(|c| c.host.as_deref() == Some("local") && !blocked.contains(&c.name)) {
        let valid = policy::config_ok(&c.kind, &c.env, &c.args);
        out.push(Candidate { name: c.name.clone(), kind: c.kind.clone(), source: "config",
            env: if valid { normalize_env(&c.env, &home) } else { BTreeMap::new() },
            args: if valid { c.args.clone() } else { vec![] }, raw_alias: None,
            blocked: (!valid).then(|| policy::BLOCKED.into()) });
    }
    out
}

async fn ensure_known_host(app: &Arc<App>, host: &str) -> LcResult<hosts::HostFence> {
    if host == "local" {
        return Err(LcError::BadValue(json!({"error": "bad_request", "reason": "cannot_sync_local", "host": host})));
    }
    if app.hosts.get(host).await.is_none() {
        return Err(LcError::conflict("unknown_host", json!({"host": host})));
    }
    app.hosts.fence(host).await.ok_or_else(|| LcError::conflict("host_offline", json!({"host": host})))
}

fn require_user(principal: &RequestPrincipal) -> LcResult<()> {
    if *principal != RequestPrincipal::User {
        return Err(LcError::Forbidden(json!({"error": "forbidden", "reason": "user_only"})));
    }
    Ok(())
}

async fn probe_remote(app: &Arc<App>, fence: &hosts::HostFence) -> LcResult<(String, String, Vec<ParsedAlias>)> {
    let script = format!("LC_ALL=C python3 -B -I -c {} 2>/dev/null", python_script(PROBE));
    let out = fence.conn().ssh_exec_path_stdin(&script, &[], SYNC_TIMEOUT).await.map_err(command_failure)?;
    let failed = || LcError::Upstream("identity sync probe failed".into());
    let home = out.lines().find_map(|l| l.strip_prefix("AM_SYNC home "))
        .filter(|home| home.starts_with('/') && policy::path_ok(home)).ok_or_else(failed)?.to_string();
    let shell = out.lines().find_map(|l| l.strip_prefix("AM_SYNC shell "))
        .filter(|shell| matches!(*shell, "bash" | "zsh")).ok_or_else(failed)?.to_string();
    if out.lines().last() != Some("AM_SYNC end") {
        return Err(failed());
    }
    let mut aliases = parse_sync_aliases(&out, &home);
    if let Some(snapshot) = app.tools.lock().await.get(&fence.conn().name) {
        for name in &snapshot.unsyncable_aliases {
            aliases.retain(|(i, _, _)| i.name != *name);
            if let Some((kind, _)) = policy::spec(name) {
                aliases.push((IdentityCfg { name: name.clone(), kind: kind.into(), host: None,
                    env: BTreeMap::new(), args: vec![] }, String::new(), Some(policy::BLOCKED.into())));
            }
        }
    }
    Ok((home, shell, aliases))
}

fn rc_name(shell: &str) -> &'static str {
    if shell == "zsh" {
        ".zshrc"
    } else {
        ".bashrc"
    }
}

fn dirs_of(env: &BTreeMap<String, String>) -> Vec<String> {
    env.values().filter(|v| v.starts_with("$HOME/")).cloned().collect()
}

pub async fn sync_plan(
    State(app): State<Arc<App>>,
    Path(host): Path<String>,
    Extension(principal): Extension<RequestPrincipal>,
) -> LcResult<Response> {
    require_user(&principal)?;
    let fence = ensure_known_host(&app, &host).await?;
    let (remote_home, shell, remote_aliases) = probe_remote(&app, &fence).await?;
    let cfg = app.cfg.get().await;
    let remote_config: Vec<&IdentityCfg> = cfg.identities.iter().filter(|c| c.host.as_deref() == Some(host.as_str())).collect();
    let local = local_candidates(&app).await;
    let mut items = Vec::new();
    let mut already = 0usize;
    for c in local {
        let same = remote_config.iter().find(|r| r.name == c.name);
        let alias = remote_aliases.iter().find(|(r, _, _)| r.name == c.name);
        let blocked = c.blocked.is_some() || alias.is_some_and(|(_, _, denied)| denied.is_some()) ||
            same.is_some_and(|r| !policy::config_ok(&r.kind, &r.env, &r.args));
        let (status, can_apply, note, remote_env) = if blocked {
            ("different", false, Some(policy::NOTE), None)
        } else if c.source == "shell" {
            match (same, alias) {
                (Some(_), _) => ("different", false, Some("遠端已有同名的設定身份，不覆寫"), None),
                (None, None) => ("missing", true, None, None),
                (None, Some((r, _, _))) => {
                    let env = normalize_env(&r.env, &remote_home);
                    if env == c.env {
                        already += 1;
                        continue;
                    }
                    ("different", false, Some("遠端已有同名的 alias 但目錄不同，不覆寫"), Some(env))
                }
            }
        } else if let Some(r) = same {
            let env = normalize_env(&r.env, &remote_home);
            if r.kind == c.kind && env == c.env && r.args == c.args {
                already += 1;
                continue;
            }
            ("different", false, Some("遠端已有同名的設定身份但內容不同，不覆寫"), Some(env))
        } else if alias.is_some() {
            ("different", false, Some("遠端已有同名的 alias，不覆寫"), None)
        } else {
            ("missing", true, None, None)
        };
        let alias = (!blocked && c.source == "shell").then(|| c.raw_alias.clone().unwrap_or_else(|| alias_line(&c.name, &c.env)));
        items.push(json!({
            "name": c.name, "kind": c.kind, "source": c.source, "status": status, "can_apply": can_apply,
            "local_env": if blocked { BTreeMap::new() } else { c.env },
            "remote_env": remote_env, "alias_line": alias, "note": note,
        }));
    }
    Ok((
        StatusCode::OK,
        Json(json!({
            "host": host,
            "remote_shell": shell,
            "remote_rc": format!("~/{}", rc_name(&shell)),
            "already_synced": already,
            "items": items,
        })),
    )
        .into_response())
}

#[derive(Deserialize)]
pub struct SyncBody {
    pub names: Vec<String>,
    #[serde(default)]
    pub dry_run: bool,
}

#[derive(Debug)]
struct ConfigExists(bool);

impl std::fmt::Display for ConfigExists {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("identity name already exists")
    }
}

impl std::error::Error for ConfigExists {}

pub async fn apply_sync(
    State(app): State<Arc<App>>,
    Path(host): Path<String>,
    Extension(principal): Extension<RequestPrincipal>,
    Json(body): Json<SyncBody>,
) -> LcResult<Response> {
    require_user(&principal)?;
    if body.names.is_empty() {
        return Err(LcError::BadValue(json!({"error": "bad_request", "reason": "names_required"})));
    }
    let _guard = host_lock(&host).lock_owned().await;
    let fence = ensure_known_host(&app, &host).await?;
    let (remote_home, shell, remote_aliases) = probe_remote(&app, &fence).await?;
    let cfg = app.cfg.get().await;
    let remote_config: BTreeMap<_, _> = cfg.identities.iter().filter(|i| i.host.as_deref() == Some(host.as_str())).map(|i| (i.name.as_str(), i)).collect();
    let local = local_candidates(&app).await;
    let mut results = Vec::new();
    let mut writes = Vec::new();
    let mut requested = Vec::new();
    let mut seen = BTreeSet::new();
    for name in &body.names {
        if !seen.insert(name.as_str()) {
            continue;
        }
        let Some(c) = local.iter().find(|c| &c.name == name) else {
            results.push(json!({"name": name, "status": "skipped", "reason": "not_found_on_local", "created_dirs": []}));
            continue;
        };
        let configured = remote_config.get(name.as_str());
        let remote_alias = remote_aliases.iter().find(|(r, _, _)| r.name == *name);
        if c.blocked.is_some() || remote_alias.is_some_and(|(_, _, blocked)| blocked.is_some()) ||
            configured.is_some_and(|r| !policy::config_ok(&r.kind, &r.env, &r.args)) {
            results.push(json!({"name": name, "kind": c.kind, "source": c.source, "status": "skipped",
                "reason": policy::BLOCKED, "message": policy::NOTE, "created_dirs": []}));
            continue;
        }
        let taken = configured.is_some() || remote_alias.is_some();
        if taken {
            results.push(json!({"name": name, "kind": c.kind, "source": c.source, "status": "skipped", "reason": "already_exists", "created_dirs": []}));
            continue;
        }
        if body.dry_run {
            let alias = (c.source == "shell").then(|| c.raw_alias.clone().unwrap_or_else(|| alias_line(&c.name, &c.env)));
            results.push(json!({"name": name, "kind": c.kind, "source": c.source, "status": "would_create", "reason": null, "message": null, "alias_line": alias, "created_dirs": dirs_of(&c.env)}));
            continue;
        }
        let alias = (c.source == "shell").then(|| c.raw_alias.clone().unwrap_or_else(|| alias_line(&c.name, &c.env)));
        writes.push(json!({"name": c.name, "alias_line": alias, "dirs": dirs_of(&c.env)}));
        requested.push(c);
    }
    let mut backup_path: Option<String> = None;
    let mut created_names: Vec<(String, String, &'static str, Option<String>)> = Vec::new();
    let mut added_config = false;
    if !writes.is_empty() {
        if !app.hosts.is_current(&fence).await {
            return Err(LcError::Upstream("identity sync host changed".into()));
        }
        let req = serde_json::to_vec(&json!({"items": writes}))
            .map_err(|_| LcError::Upstream("identity sync request failed".into()))?;
        let script = format!("python3 -I -c {} 2>/dev/null", python_script(HELPER));
        let out = fence.conn().ssh_exec_stdin(&script, &req, SYNC_TIMEOUT).await.map_err(command_failure)?;
        let parsed: Value = serde_json::from_str(out.trim())
            .map_err(|_| LcError::Upstream("identity sync helper output was not JSON".into()))?;
        if let Some(error) = parsed.get("error").and_then(Value::as_str) {
            let reason = match error {
                "no_home" | "unknown_shell" | "symlink" | "not_a_file" | "bad_dir" |
                "syntax_check_unavailable" | "syntax_check_failed" | "rc_changed" | "io_error" => error,
                _ => "identity_sync_helper_failed",
            };
            return Err(LcError::conflict("identity_sync_failed", json!({"host": host, "reason": reason})));
        }
        let backup_prefix = format!("{remote_home}/.config/agents-manager/shell-alias-backups/");
        backup_path = parsed.get("backup_path").and_then(Value::as_str)
            .filter(|path| path.starts_with(&backup_prefix) && policy::path_ok(path)).map(str::to_string);
        let rows = parsed.get("results").and_then(Value::as_array).map(Vec::as_slice).unwrap_or_default();
        for c in requested {
            let mut matching = rows.iter().filter(|row| row.get("name").and_then(Value::as_str) == Some(c.name.as_str()));
            let row = matching.next().filter(|_| matching.next().is_none());
            let (mut status, mut reason, mut message) = match row {
                Some(row) if row.get("status").and_then(Value::as_str) == Some("created") && row.get("reason").is_none_or(Value::is_null) => ("created", None, None),
                Some(row) if row.get("reason").and_then(Value::as_str) == Some(policy::BLOCKED) =>
                    ("skipped", Some(policy::BLOCKED), Some(policy::NOTE)),
                Some(_) => ("skipped", Some("already_exists"), None),
                None => ("skipped", Some("invalid_helper_result"), None),
            };
            if status == "created" && c.source == "config" {
                let candidate = IdentityCfg {
                    name: c.name.clone(), kind: c.kind.clone(), host: Some(host.clone()),
                    env: c.env.clone(), args: c.args.clone(),
                };
                let operation = async {
                    if app.tools.lock().await.get(&host).is_some_and(|t| t.unsyncable_aliases.contains(&c.name)) {
                        return Err(ConfigExists(true).into());
                    }
                    projection::update_and_project(&app.cfg, &app.db, move |cfg| {
                        if let Some(i) = cfg.identities.iter().find(|i| i.name == candidate.name && i.host == candidate.host) {
                            return Err(ConfigExists(!policy::config_ok(&i.kind, &i.env, &i.args)).into());
                        }
                        cfg.identities.push(candidate);
                        Ok(())
                    }).await
                };
                match app.hosts.run_if_current(&fence, operation).await {
                    Some(Ok(())) => {
                        added_config = true;
                        if c.kind == "agy" {
                            crate::tools::ensure_agy_shadow_home(&fence, &c.env, &remote_home).await.map_err(command_failure)?;
                        }
                    }
                    None => {
                        status = "skipped";
                        reason = Some("host_changed");
                    }
                    Some(Err(e)) if e.is::<ConfigExists>() => {
                        status = "skipped";
                        if e.downcast_ref::<ConfigExists>().is_some_and(|e| e.0) {
                            reason = Some(policy::BLOCKED);
                            message = Some(policy::NOTE);
                        } else {
                            reason = Some("already_exists");
                        }
                    }
                    Some(Err(_)) => return Err(LcError::conflict("config.toml was not changed", json!({"reason": "identity_sync_config_failed"}))),
                }
            }
            let mut dirs = Vec::new();
            if status == "created" {
                created_names.push((c.name.clone(), c.kind.clone(), c.source, c.env.get("CLAUDE_CONFIG_DIR").cloned()));
                if let Some(made) = row.and_then(|r| r.get("created_dirs")).and_then(Value::as_array) {
                    dirs = dirs_of(&c.env).into_iter().filter(|value|
                        made.iter().any(|item| item.as_str() == Some(value.as_str()))).collect();
                }
            }
            results.push(json!({
                "name": c.name, "kind": c.kind, "source": c.source, "status": status, "reason": reason,
                "message": message, "alias_line": (c.source == "shell" && reason != Some(policy::BLOCKED))
                    .then(|| c.raw_alias.clone().unwrap_or_else(|| alias_line(&c.name, &c.env))),
                "created_dirs": dirs,
            }));
        }
    }
    if !body.dry_run && (!created_names.is_empty() || added_config) && app.hosts.is_current(&fence).await {
        {
            let mut tools = app.tools.lock().await;
            let ht = tools.entry(host.clone()).or_insert_with(|| crate::tools::HostTools {
                tools: Default::default(),
                identities: Default::default(),
                shell_identities: Vec::new(),
                unsyncable_aliases: Vec::new(),
                utc_offset_secs: None,
                herdr_cli: None,
                checked_at: crate::db::now(),
            });
            for (name, kind, source, config_dir) in &created_names {
                if ht.unsyncable_aliases.contains(name) { continue; }
                if *source == "shell" && !ht.shell_identities.iter().any(|i| i.name == *name) {
                    let mut env = BTreeMap::new();
                    if let Some(dir) = config_dir {
                        env.insert("CLAUDE_CONFIG_DIR".to_string(), dir.clone());
                    }
                    ht.shell_identities.push(IdentityCfg { name: name.clone(), kind: kind.clone(), host: None, env, args: vec![] });
                }
                ht.identities.insert(
                    name.clone(),
                    crate::tools::IdentityInfo {
                        name: name.clone(),
                        kind: kind.clone(),
                        logged_in: Some(false),
                        reason: Some("新建於遠端，尚未登入".into()),
                        account: None,
                        plan: None,
                        login_expires_at: None,
                        source: if *source == "shell" { crate::tools::SOURCE_SHELL } else { crate::tools::SOURCE_CONFIG },
                        config_dir: config_dir.clone(),
                        checked_at: None,
                        basis: None,
                    },
                );
            }
        }
        {
            let mut cache = app.models_cache.lock().await;
            for (name, _, _, _) in &created_names {
                cache.retain(|k, _| k.splitn(3, '/').nth(2) != Some(name.as_str()));
            }
        }
        if added_config {
            app.emit("identities_changed", json!({})).await;
        }
        crate::state::emit_host_changed(&app, &fence).await;
        crate::tools::spawn_detect(app.clone(), host.clone());
    }
    Ok((
        StatusCode::OK,
        Json(json!({"host": host, "dry_run": body.dry_run, "backup_path": backup_path, "shell": shell, "results": results})),
    )
        .into_response())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn home_paths_are_written_relative_to_home() {
        assert_eq!(normalize_home("/home/ubuntu/.claude-cc2", "/home/ubuntu"), "$HOME/.claude-cc2");
        assert_eq!(normalize_home("/home/ubuntu", "/home/ubuntu"), "$HOME");
        assert_eq!(normalize_home("~/.claude-cc3", "/home/ubuntu"), "$HOME/.claude-cc3");
        assert_eq!(normalize_home("/home/ubuntux/.x", "/home/ubuntu"), "/home/ubuntux/.x");
        assert_eq!(normalize_home("$HOME/.claude-cc1", "/home/ubuntu"), "$HOME/.claude-cc1");
    }

    #[test]
    fn an_alias_line_round_trips_through_the_probe_parser() {
        let mut env = BTreeMap::new();
        env.insert("CLAUDE_CONFIG_DIR".to_string(), "$HOME/.claude-cc2".to_string());
        let line = alias_line("cc2", &env);
        assert_eq!(line, "alias cc2='CLAUDE_CONFIG_DIR=$HOME/.claude-cc2 claude'");
        let parsed = crate::tools::parse_shell_identities(&format!("AM_ALIAS {line}\n"));
        assert_eq!(parsed.len(), 1);
        assert_eq!(parsed[0].name, "cc2");
        assert_eq!(parsed[0].env.get("CLAUDE_CONFIG_DIR").map(String::as_str), Some("$HOME/.claude-cc2"));
        assert_eq!(alias_line("cc0", &BTreeMap::new()), "alias cc0='claude'");
    }

    #[test]
    fn only_the_seven_alias_names_are_syncable() {
        assert!(is_syncable("cc0") && is_syncable("cc6"));
        assert!(is_syncable("co0") && is_syncable("co1") && is_syncable("co6"));
        assert!(is_syncable("gk0") && is_syncable("ag1") && !is_syncable("ag0"));
        assert!(!is_syncable("cc7") && !is_syncable("lead") && !is_syncable("cc"));
    }

    #[test]
    fn parses_codex_and_claude_shell_aliases_preserving_flags_and_normalizing_home() {
        let out = "AM_ALIAS alias co0='codex --dangerously-bypass-approvals-and-sandbox'\nAM_ALIAS alias co1='CODEX_HOME=/home/ubuntu/.codex-co1 codex --dangerously-bypass-approvals-and-sandbox'\nAM_ALIAS alias cc1='CLAUDE_CONFIG_DIR=$HOME/.claude-cc1 claude --dangerously-skip-permissions'\n";
        let parsed = parse_sync_aliases(out, "/home/ubuntu");
        assert_eq!(parsed.len(), 3);
        let co0 = parsed.iter().find(|(c, _, _)| c.name == "co0").unwrap();
        assert_eq!(co0.0.kind, "codex");
        assert!(co0.0.env.is_empty());
        assert_eq!(co0.1, "alias co0='codex --dangerously-bypass-approvals-and-sandbox'");
        let co1 = parsed.iter().find(|(c, _, _)| c.name == "co1").unwrap();
        assert_eq!(co1.0.kind, "codex");
        assert_eq!(co1.0.env.get("CODEX_HOME").map(String::as_str), Some("$HOME/.codex-co1"));
        assert_eq!(co1.1, "alias co1='CODEX_HOME=$HOME/.codex-co1 codex --dangerously-bypass-approvals-and-sandbox'");
    }

    #[test]
    fn aliases_with_credentials_never_keep_their_values() {
        for (body, _name) in [
            ("CLAUDE_CODE_OAUTH_TOKEN=FAKE_VALUE CLAUDE_CONFIG_DIR=$HOME/.claude-x claude", "CLAUDE_CODE_OAUTH_TOKEN"),
            ("CLAUDE_CONFIG_DIR=$HOME/.x api_secret=FAKE_VALUE claude", "api_secret"),
            ("env API_KEY=FAKE_VALUE claude", "API_KEY"),
            ("export PASSWORD=FAKE_VALUE; claude", "PASSWORD"),
            ("export AUTH=\"FAKE_VALUE\" && claude", "AUTH"),
            ("claude --api-key FAKE_VALUE", "--api-key"),
            ("claude --token=FAKE_VALUE", "--token"),
            ("claude \"--token=FAKE_VALUE\"", "--token"),
            ("env \"API_KEY=FAKE_VALUE\" claude", "API_KEY"),
            (r"env API\_KEY=FAKE_VALUE claude", "API_KEY"),
            ("KEYMAP=FAKE_VALUE claude", "KEYMAP"),
        ] {
            let parsed = parse_sync_aliases(&format!("AM_ALIAS alias cc3='{body}'\n"), "/home/example");
            assert_eq!(parsed.len(), 1);
            assert_eq!(parsed[0].2.as_deref(), Some(policy::BLOCKED));
            assert!(parsed[0].1.is_empty());
            assert!(!format!("{:?}", parsed).contains("FAKE_VALUE"));
        }
        let parsed = parse_sync_aliases("AM_ALIAS alias cc1='CLAUDE_CONFIG_DIR=$HOME/.x claude'\nAM_ALIAS alias cc2='claude'\n", "/home/example");
        assert_eq!(parsed[0].1, "alias cc1='CLAUDE_CONFIG_DIR=$HOME/.x claude'");
        assert_eq!(parsed[1].1, "alias cc2='claude'");
    }

    #[test]
    fn mixed_and_remote_aliases_keep_only_safe_data() {
        let local = parse_sync_aliases("AM_ALIAS alias cc2='claude'\nAM_ALIAS alias cc3='TOKEN=FAKE_VALUE claude'\n", "/home/example");
        assert_eq!(local.len(), 2);
        assert_eq!(local[0].1, "alias cc2='claude'");
        assert_eq!(local[1].2.as_deref(), Some(policy::BLOCKED));
        assert!(!format!("{local:?}").contains("FAKE_VALUE"));
        let remote = parse_sync_aliases("AM_ALIAS alias cc2='--token=FAKE_VALUE claude'\n", "/home/example");
        assert_eq!(remote[0].0.name, "cc2");
        assert_eq!(remote[0].2.as_deref(), Some(policy::BLOCKED));
        assert!(!format!("{remote:?}").contains("FAKE_VALUE"));
    }

    fn run_helper(home: &std::path::Path, shell: &str, input: &str) -> String {
        run_helper_with_path(home, shell, "/usr/bin:/bin", input)
    }

    fn run_helper_with_path(home: &std::path::Path, shell: &str, path: &str, input: &str) -> String {
        use std::io::Write;
        let script = format!("python3 -I -c {}", python_script(HELPER));
        let mut child = std::process::Command::new("/bin/sh")
            .arg("-c")
            .arg(script)
            .env_clear()
            .env("HOME", home)
            .env("SHELL", shell)
            .env("PATH", path)
            .stdin(std::process::Stdio::piped())
            .stdout(std::process::Stdio::piped())
            .stderr(std::process::Stdio::piped())
            .spawn()
            .unwrap();
        child.stdin.take().unwrap().write_all(input.as_bytes()).unwrap();
        let out = child.wait_with_output().unwrap();
        String::from_utf8(out.stdout).unwrap()
    }

    fn scratch(tag: &str) -> std::path::PathBuf {
        crate::testing::scratch_dir(&format!("am-identity-sync-{tag}")).canonicalize().unwrap()
    }

    #[test]
    fn helper_creates_the_alias_and_its_directory_once_in_a_fake_home() {
        let home = scratch("create");
        let input = json!({"items": [{"name": "cc2", "alias_line": "alias cc2='CLAUDE_CONFIG_DIR=$HOME/.claude-cc2 claude'", "dirs": ["$HOME/.claude-cc2"]}]}).to_string();
        let first: Value = serde_json::from_str(run_helper(&home, "/bin/bash", &input).trim()).unwrap();
        assert!(first.get("error").is_none(), "{first}");
        assert!(first["backup_path"].is_null(), "no backup when the rc did not exist: {first}");
        assert_eq!(first["results"][0]["status"], "created");
        assert!(home.join(".claude-cc2").is_dir());
        let rc = std::fs::read_to_string(home.join(".bashrc")).unwrap();
        assert!(rc.contains("alias cc2='CLAUDE_CONFIG_DIR=$HOME/.claude-cc2 claude'"), "{rc}");
        let again: Value = serde_json::from_str(run_helper(&home, "/bin/bash", &input).trim()).unwrap();
        assert_eq!(again["results"][0]["status"], "skipped");
        assert_eq!(again["results"][0]["reason"], "already_exists");
        assert_eq!(std::fs::read_to_string(home.join(".bashrc")).unwrap().matches("alias cc2=").count(), 1);
        std::fs::remove_dir_all(&home).ok();
    }

    #[test]
    fn helper_backs_up_an_existing_rc_before_appending_and_never_writes_credentials() {
        let home = scratch("backup");
        std::fs::write(home.join(".zshrc"), "export FOO=1\n").unwrap();
        std::fs::create_dir_all(home.join(".claude-cc1")).unwrap();
        std::fs::write(home.join(".claude-cc1/.credentials.json"), "secret").unwrap();
        let input = json!({"items": [{"name": "cc3", "alias_line": "alias cc3='claude'", "dirs": []}]}).to_string();
        let out: Value = serde_json::from_str(run_helper(&home, "/bin/zsh", &input).trim()).unwrap();
        let backup = out["backup_path"].as_str().expect("a backup path");
        assert_eq!(std::fs::read_to_string(backup).unwrap(), "export FOO=1\n");
        let rc = std::fs::read_to_string(home.join(".zshrc")).unwrap();
        assert!(rc.starts_with("export FOO=1\n") && rc.contains("alias cc3='claude'"), "{rc}");
        assert!(!home.join(".claude-cc3/.credentials.json").exists());
        std::fs::remove_dir_all(&home).ok();
    }

    #[test]
    fn helper_rejects_parent_directory_traversal() {
        let home = scratch("traversal");
        let input = json!({"items": [{"name": "cc2", "alias_line": "alias cc2='claude'", "dirs": ["$HOME/../escape"]}]}).to_string();
        let out: Value = serde_json::from_str(run_helper(&home, "/bin/bash", &input).trim()).unwrap();
        assert_eq!(out["error"], "bad_dir");
        std::fs::remove_dir_all(&home).ok();
    }
    #[test]
    fn sync_aliases_allow_only_validated_values() {
        for declaration in [
            "cc3='claude $(export TOKEN=FAKE_VALUE)'",
            "cc3='claude T\"OK\"EN=FAKE_VALUE'",
            "cc3+='claude'",
            "c'c'3='claude'",
            "cc3='claude $1'",
            "cc3='claude # FAKE_VALUE'",
            r#"cc3='claude --settings {"auth":"FAKE_VALUE"}'"#,
            "cc3='CLAUDE_CONFIG_DIR=$HOME/../FAKE_VALUE claude'",
            "cc3='CLAUDE_CODE_MAX_OUTPUT_TOKENS=FAKE_VALUE claude'",
            "cc3='claude --max-tokens FAKE_VALUE'",
        ] {
            let parsed = parse_sync_aliases(&format!("AM_ALIAS alias {declaration}"), "/home/example");
            assert_eq!(parsed.len(), 1);
            assert_eq!(parsed[0].2.as_deref(), Some(policy::BLOCKED));
            assert!(!format!("{parsed:?}").contains("FAKE_VALUE"));
        }
        let alias = "alias cc3='CLAUDE_CODE_MAX_OUTPUT_TOKENS=4096 claude --settings=$HOME/.claude/settings.json --max-tokens 123'";
        let parsed = parse_sync_aliases(&format!("AM_ALIAS {alias}"), "/home/example");
        assert_eq!(parsed[0].1, alias);
        assert!(parsed[0].2.is_none());
    }

    #[cfg(unix)]
    #[test]
    fn helper_preserves_rc_bytes_and_mode_on_retry() {
        use std::os::unix::fs::PermissionsExt;
        let home = scratch("bytes");
        let rc = home.join(".bashrc");
        let original = b"# original \xff\r\n";
        std::fs::write(&rc, original).unwrap();
        std::fs::set_permissions(&rc, std::fs::Permissions::from_mode(0o640)).unwrap();
        let req = json!({"items":[{"name":"cc2","alias_line":"alias cc2='claude'","dirs":[]}]}).to_string();
        let first: Value = serde_json::from_str(&run_helper(&home, "/bin/bash", &req)).unwrap();
        let backup = first["backup_path"].as_str().unwrap();
        let content = std::fs::read(&rc).unwrap();
        assert!(content.starts_with(original));
        assert_eq!(&content[original.len()..], b"alias cc2='claude'\n");
        assert_eq!(std::fs::metadata(&rc).unwrap().permissions().mode() & 0o777, 0o640);
        let again: Value = serde_json::from_str(&run_helper(&home, "/bin/bash", &req)).unwrap();
        assert_eq!(again["results"][0]["status"], "skipped");
        assert_eq!(std::fs::read(backup).unwrap().as_slice(), original);
        std::fs::remove_dir_all(&home).unwrap();
    }

    #[test]
    fn remote_probe_keeps_unsyncable_aliases_off_the_wire() {
        let home = scratch("probe");
        std::fs::write(home.join(".bashrc"), "alias cc3='CLAUDE_CONFIG_DIR=$HOME/.x;TOKEN=FAKE_VALUE claude'\nalias cc2='claude'\n").unwrap();
        let out = std::process::Command::new("/bin/sh").arg("-c")
            .arg(format!("python3 -B -I -c {}", python_script(PROBE)))
            .env_clear().env("HOME", &home).env("PATH", "/usr/bin:/bin").env("SHELL", "/bin/bash")
            .output().unwrap();
        assert!(out.status.success());
        let stdout = String::from_utf8(out.stdout).unwrap();
        assert!(stdout.contains("AM_ALIAS_BLOCKED cc3"));
        assert!(stdout.contains("AM_ALIAS alias cc2='claude'"));
        assert!(!stdout.contains("FAKE_VALUE"));
        assert!(!String::from_utf8_lossy(&out.stderr).contains("FAKE_VALUE"));
        std::fs::remove_dir_all(&home).unwrap();
    }

    #[tokio::test]
    async fn apply_requires_a_matching_successful_helper_row() {
        let e = crate::testing::env().await;
        let host = format!("identity-fixture-{}", crate::db::ulid());
        let name = "fixture".to_string();
        e.app.hosts.insert_remote_for_test(crate::config::HostCfg {
            name: host.clone(), ssh: "unused".into(), ..Default::default()
        }).await;
        e.app.cfg.update(|cfg| {
            cfg.identities.push(IdentityCfg { name: name.clone(), kind: "claude".into(),
                host: Some("local".into()), env: BTreeMap::new(), args: vec![] });
            Ok(())
        }).await.unwrap();
        for reply in [
            json!({"results":[]}),
            json!({"results":[{"name":"fixture","status":"skipped","reason":policy::BLOCKED,"created_dirs":["FAKE_VALUE"]}]}),
            json!({"results":[{"name":"different","status":"created"}]}),
            json!({"results":[{"name":"fixture","status":"created"},{"name":"fixture","status":"created"}]}),
            json!({"results":[{"name":"fixture","status":"created","reason":policy::BLOCKED}]}),
        ] {
            let reply = reply.to_string();
            am_base::hosts::set_ssh_fake_io(&host, move |script, stdin| {
                assert!(!script.contains("FAKE_VALUE"));
                assert!(!String::from_utf8_lossy(stdin).contains("FAKE_VALUE"));
                if stdin.is_empty() {
                    return Ok(b"AM_SYNC home /home/fixture\nAM_SYNC shell bash\nAM_SYNC end\n".to_vec());
                }
                Ok(reply.as_bytes().to_vec())
            });
            let response = apply_sync(State(e.app.clone()), Path(host.clone()), Extension(RequestPrincipal::User),
                Json(SyncBody { names: vec![name.clone()], dry_run: false })).await.unwrap();
            let bytes = axum::body::to_bytes(response.into_body(), 65536).await.unwrap();
            let body: Value = serde_json::from_slice(&bytes).unwrap();
            assert_eq!(body["results"][0]["status"], "skipped");
            assert!(!body.to_string().contains("FAKE_VALUE"));
            assert!(e.app.cfg.get().await.identities.iter().all(|i| i.host.as_deref() != Some(host.as_str())));
            assert!(!e.app.tools.lock().await.contains_key(&host));
        }
    }

    #[tokio::test]
    async fn sync_rejects_configured_credentials_on_both_sides_and_hides_helper_errors() {
        let e = crate::testing::env().await;
        let host = format!("identity-fixture-{}", crate::db::ulid());
        e.app.hosts.insert_remote_for_test(crate::config::HostCfg {
            name: host.clone(), ssh: "unused".into(), ..Default::default()
        }).await;
        let helper_calls = Arc::new(std::sync::atomic::AtomicUsize::new(0));
        let calls = helper_calls.clone();
        am_base::hosts::set_ssh_fake_io(&host, move |script, stdin| {
            assert!(!script.contains("FAKE_VALUE"));
            assert!(!String::from_utf8_lossy(stdin).contains("FAKE_VALUE"));
            if stdin.is_empty() {
                return Ok(b"AM_SYNC home /home/fixture\nAM_SYNC shell bash\nAM_SYNC end\n".to_vec());
            }
            calls.fetch_add(1, std::sync::atomic::Ordering::SeqCst);
            Err(anyhow::anyhow!("FAKE_VALUE"))
        });
        for where_unsafe in [Some("local"), Some(host.as_str()), None] {
            e.app.cfg.update(|cfg| {
                let local = IdentityCfg { name: "fixture".into(), kind: "claude".into(),
                    host: Some("local".into()), env: BTreeMap::new(), args: vec![] };
                cfg.identities = vec![local.clone()];
                if let Some(unsafe_host) = where_unsafe {
                    let mut unsafe_identity = local;
                    unsafe_identity.host = Some(unsafe_host.into());
                    unsafe_identity.args = vec!["--settings".into(), r#"{"auth":"FAKE_VALUE"}"#.into()];
                    if unsafe_host == "local" { cfg.identities.clear(); }
                    cfg.identities.push(unsafe_identity);
                }
                Ok(())
            }).await.unwrap();
            let response = sync_plan(State(e.app.clone()), Path(host.clone()), Extension(RequestPrincipal::User)).await.unwrap();
            let bytes = axum::body::to_bytes(response.into_body(), 65536).await.unwrap();
            assert!(!String::from_utf8_lossy(&bytes).contains("FAKE_VALUE"));
            let result = apply_sync(State(e.app.clone()), Path(host.clone()), Extension(RequestPrincipal::User),
                Json(SyncBody { names: vec!["fixture".into()], dry_run: false })).await;
            if where_unsafe.is_some() {
                let response = result.unwrap();
                let bytes = axum::body::to_bytes(response.into_body(), 65536).await.unwrap();
                assert!(!String::from_utf8_lossy(&bytes).contains("FAKE_VALUE"));
                let body: Value = serde_json::from_slice(&bytes).unwrap();
                assert_eq!(body["results"][0]["reason"], policy::BLOCKED);
                assert_eq!(helper_calls.load(std::sync::atomic::Ordering::SeqCst), 0);
            } else {
                assert!(matches!(result, Err(LcError::Upstream(ref text)) if text == "identity sync command failed"));
                assert_eq!(helper_calls.load(std::sync::atomic::Ordering::SeqCst), 1);
            }
        }
    }

    #[cfg(unix)]
    #[test]
    fn helper_refuses_intermediate_symlinks_and_keeps_the_rc() {
        use std::os::unix::fs::symlink;
        for (link, dir) in [(".config", "$HOME/.work"), (".work", "$HOME/.work/inside")] {
            let home = scratch("symlink-home");
            let outside = scratch("symlink-external");
            let rc = home.join(".bashrc");
            std::fs::write(&rc, "# unchanged\n").unwrap();
            symlink(&outside, home.join(link)).unwrap();
            let req = json!({"items":[{"name":"cc2","alias_line":"alias cc2='claude'","dirs":[dir]}]}).to_string();
            let result: Value = serde_json::from_str(&run_helper(&home, "/bin/bash", &req)).unwrap();
            assert_eq!(result["error"], "symlink");
            assert_eq!(std::fs::read_to_string(&rc).unwrap(), "# unchanged\n");
            assert!(std::fs::read_dir(&outside).unwrap().next().is_none());
            std::fs::remove_dir_all(&home).unwrap();
            std::fs::remove_dir_all(&outside).unwrap();
        }
    }

    #[cfg(unix)]
    #[test]
    fn helper_refuses_concurrent_rc_creation_or_replacement() {
        use std::os::unix::fs::PermissionsExt;
        for exists in [false, true] {
            let home = scratch("interleaved-rc");
            let rc = home.join(".bashrc");
            if exists { std::fs::write(&rc, "# original\n").unwrap(); }
            let bin = scratch("interleaved-bin");
            let shell = bin.join("bash");
            std::fs::write(&shell,
                "#!/bin/sh\nprintf '# inserted\\n' > \"$HOME/incoming\"\nmv \"$HOME/incoming\" \"$HOME/.bashrc\"\n").unwrap();
            std::fs::set_permissions(&shell, std::fs::Permissions::from_mode(0o700)).unwrap();
            let req = json!({"items":[{"name":"cc2","alias_line":"alias cc2='claude'","dirs":[]}]}).to_string();
            let path = format!("{}:/usr/bin:/bin", bin.display());
            let result: Value = serde_json::from_str(&run_helper_with_path(&home, "/bin/bash", &path, &req)).unwrap();
            assert_eq!(result["error"], "rc_changed");
            assert_eq!(std::fs::read_to_string(&rc).unwrap(), "# inserted\n");
            std::fs::remove_dir_all(&bin).unwrap();
            std::fs::remove_dir_all(&home).unwrap();
        }
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn apply_rechecks_the_destination_after_helper_success() {
        for change_host in [false, true] {
            let e = crate::testing::env().await;
            let host = format!("identity-fixture-{}", crate::db::ulid());
            let target = crate::config::HostCfg { name: host.clone(), ssh: "unused".into(), ..Default::default() };
            e.app.hosts.insert_remote_for_test(target.clone()).await;
            let identity = IdentityCfg { name: "fixture".into(), kind: "claude".into(),
                host: Some("local".into()), env: BTreeMap::new(), args: vec![] };
            e.app.cfg.update(|cfg| { cfg.identities.push(identity.clone()); Ok(()) }).await.unwrap();
            let app = e.app.clone();
            am_base::hosts::set_ssh_fake_io(&host, move |_, stdin| {
                if stdin.is_empty() {
                    return Ok(b"AM_SYNC home /home/fixture\nAM_SYNC shell bash\nAM_SYNC end\n".to_vec());
                }
                tokio::task::block_in_place(|| tokio::runtime::Handle::current().block_on(async {
                    if change_host {
                        let mut next = target.clone();
                        next.ssh = "different-unused".into();
                        app.hosts.insert_remote_for_test(next).await;
                    } else {
                        app.cfg.update(|cfg| {
                            let mut existing = identity.clone();
                            existing.host = Some(target.name.clone());
                            existing.env.insert("TOKEN".into(), "FAKE_VALUE".into());
                            cfg.identities.push(existing);
                            Ok(())
                        }).await.unwrap();
                    }
                }));
                Ok(br#"{"results":[{"name":"fixture","status":"created"}]}"#.to_vec())
            });
            let response = apply_sync(State(e.app.clone()), Path(host.clone()), Extension(RequestPrincipal::User),
                Json(SyncBody { names: vec!["fixture".into()], dry_run: false })).await.unwrap();
            am_base::hosts::set_ssh_fake_io(&host, |_, _| Err(anyhow::anyhow!("finished")));
            let bytes = axum::body::to_bytes(response.into_body(), 65536).await.unwrap();
            let body: Value = serde_json::from_slice(&bytes).unwrap();
            assert_eq!(body["results"][0]["status"], "skipped");
            assert_eq!(body["results"][0]["reason"], if change_host { "host_changed" } else { policy::BLOCKED });
            assert!(!body.to_string().contains("FAKE_VALUE"));
            assert!(!e.app.tools.lock().await.contains_key(&host));
        }
    }

}
