//! `quota_muse` runner：`muse usage --json`（不耗模型回合），預設帳號與每個有自己 `XDG_CONFIG_HOME` 的身份各問一次。

use crate::quota::{for_each_host, pollable_hosts, quota_base_for_host, set_fenced};
use crate::state::App;
use anyhow::{anyhow, bail, Result};
use std::sync::Arc;
use std::time::Duration;

pub const MUSE_POLL: Duration = Duration::from_secs(5 * 60);
pub const RETRY_AFTER_FAILURE: Duration = Duration::from_secs(15 * 60);

fn parks() -> &'static std::sync::Mutex<std::collections::HashMap<String, std::time::Instant>> {
    static PARKS: std::sync::OnceLock<std::sync::Mutex<std::collections::HashMap<String, std::time::Instant>>> = std::sync::OnceLock::new();
    PARKS.get_or_init(Default::default)
}

pub(crate) fn park_key(app: &App, host: &str) -> String {
    format!("{}|{host}", app.data_dir.display())
}

pub(crate) fn park(key: &str) {
    parks().lock().unwrap_or_else(|e| e.into_inner()).insert(key.to_string(), std::time::Instant::now() + RETRY_AFTER_FAILURE);
}

pub(crate) fn unpark(key: &str) {
    parks().lock().unwrap_or_else(|e| e.into_inner()).remove(key);
}

pub(crate) fn parked(key: &str) -> bool {
    parks().lock().unwrap_or_else(|e| e.into_inner()).get(key).is_some_and(|until| std::time::Instant::now() < *until)
}

/// `None` = skipped this cycle (parked after a failure). `GET /api/quota?refresh=1` bypasses this.
pub async fn refresh_muse_if_due(app: &Arc<App>, host: &str) -> Result<Option<bool>> {
    let key = park_key(app, host);
    if parked(&key) {
        return Ok(None);
    }
    match refresh_muse(app, host).await {
        Ok(v) => Ok(Some(v)),
        Err(e) => {
            park(&key);
            Err(e)
        }
    }
}

async fn read_usage(app: &Arc<App>, host: &str, config_home: Option<&str>) -> Result<crate::quota::Quota> {
    let text = crate::runners::models::muse_cli(app, host, config_home, "usage --json").await?;
    match crate::muse::quota_from_usage(&text) {
        Some(q) => Ok(q),
        None if crate::muse::not_logged_in(&text) => bail!("muse is not logged in"),
        None => bail!("unexpected `muse usage --json` output: {}", text.trim()),
    }
}

/// `Ok(false)` = muse is disabled or not installed there (quota stays null).
pub async fn refresh_muse(app: &Arc<App>, host: &str) -> Result<bool> {
    if crate::identity_prefs::kind_disabled(&app.db, host, "muse").await {
        return Ok(false);
    }
    let fence = app.hosts.fence(host).await.ok_or_else(|| anyhow!("unknown host `{host}`"))?;
    if !app.tools.lock().await.contains_key(host) {
        crate::tools::detect(app, host).await?;
    }
    if !app.hosts.is_current(&fence).await {
        bail!("host `{host}` changed before its muse quota probe");
    }
    if crate::tools::cached_path(app, host, "muse").await.is_none() {
        return Ok(false);
    }
    for idn in crate::tools::identities_for_host_ref(&**app, host).await {
        if idn.kind != "muse" {
            continue;
        }
        let home = match crate::models::identity_home_dir(app, host, Some(&idn.name), "muse", crate::muse::CONFIG_HOME_VAR).await {
            Ok(Some(home)) => home,
            Ok(None) => continue,
            Err(e) => {
                tracing::warn!(host, identity = %idn.name, error = %e, "muse identity quota: XDG_CONFIG_HOME not resolved");
                continue;
            }
        };
        let q = match read_usage(app, host, Some(&home)).await {
            Ok(q) => q,
            Err(e) => {
                tracing::warn!(host, identity = %idn.name, error = %e, "muse identity quota refresh failed");
                continue;
            }
        };
        let base = quota_base_for_host(&**app, host, "muse", Some(&idn.name)).await;
        set_fenced(app, host, &base, q, &fence).await?;
    }
    let q = read_usage(app, host, None).await?;
    set_fenced(app, host, "muse", q, &fence).await?;
    Ok(true)
}

pub fn spawn_muse_poller(app: Arc<App>) {
    crate::background_loop::spawn_restartable(&app, "muse quota poller", {
        let app = app.clone();
        move || {
            let app = app.clone();
            async move {
                let shutdown = app.shutdown.clone();
                loop {
                    for_each_host(pollable_hosts(&app).await, |host| {
                        let app = app.clone();
                        async move {
                            match refresh_muse_if_due(&app, &host).await {
                                Ok(Some(true)) => {}
                                Ok(Some(false)) => tracing::debug!(host = %host, "muse not installed or disabled; muse quota stays null"),
                                Ok(None) => tracing::debug!(host = %host, "muse quota probe skipped (parked after a failure)"),
                                Err(e) => tracing::warn!(host = %host, error = %e, retry_in_s = RETRY_AFTER_FAILURE.as_secs(), "muse quota refresh failed; parking this host"),
                            }
                        }
                    })
                    .await;
                    tokio::select! {
                        _ = shutdown.cancelled() => return,
                        _ = tokio::time::sleep(MUSE_POLL) => {}
                    }
                }
            }
        }
    });
}
