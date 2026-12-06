//! agy quota polling, login and logout runner.

use crate::quota::Quota;
use crate::quota_agy::*;
use crate::state::App;
use anyhow::{anyhow, Result};
use std::collections::BTreeMap;
use std::sync::Arc;
use std::time::Duration;

const RETRY_AFTER_FAILURE: Duration = Duration::from_secs(15 * 60);
/// 偵測被搶先時的短重試（最多約一分鐘），不套 `RETRY_AFTER_FAILURE`。
const SUPERSEDED_RETRY_AFTER: Duration = Duration::from_secs(15);
const SUPERSEDED_RETRIES: usize = 4;

/// `env`＝身份的 HOME 等（已展開）；預設帳號傳空的。
async fn pane_probe(app: &Arc<App>, host: &str, fence: &crate::hosts::HostFence, exe: &str, env: &BTreeMap<String, String>) -> Result<Vec<(&'static str, Quota)>, ProbeFail> {
    let client = crate::quota_claude::client_for_fence(host, fence).await.map_err(|e| ProbeFail::other("not_connected", format!("{e:#}")))?;
    let home = crate::hosts::home_for_fence(fence).await.map_err(|e| ProbeFail::other("pane", format!("{e:#}")))?;
    if !app.hosts.is_current(fence).await {
        return Err(ProbeFail::other("superseded", format!("host `{host}` changed before its agy quota probe")));
    }
    let label = crate::quota_claude::tagged_probe_label(app, host, PROBE_LABEL_PREFIX.to_string()).await;
    let cmd = pane_probe_command_with_env(Some(exe), env);
    let run = crate::quota_claude::run_marked_pane(
        &client,
        &home,
        &label,
        serde_json::json!({}),
        &cmd,
        PROBE_TIMEOUT,
        PANE_BEGIN,
        is_probe_label,
        pane_done,
        |screen| auth_required(after_begin(screen)),
    )
    .await
    .map_err(|e| ProbeFail::other("pane", format!("could not run the agy quota probe pane on {host}: {e:#}")))?;
    if !app.hosts.is_current(fence).await {
        return Err(ProbeFail::other("superseded", format!("host `{host}` was reconnected/reconfigured during the agy quota probe; stale result discarded")));
    }
    use crate::quota_claude::MarkedRun;
    match run {
        MarkedRun::Done((rc, text)) => read_usage(host, Some(rc), &text),
        MarkedRun::Early(_) => Err(ProbeFail::AuthRequired),
        MarkedRun::TimedOut(screen) => Err(probe_timeout_failure(host, PROBE_TIMEOUT.as_secs(), after_begin(&screen))),
    }
}

/// agy 明說沒憑證之後，登入偵測（[`login_watch_once`]）暫時不要又因為 Keychain 裡有項目而把旗標翻回已登入、再開一次 pane。
pub(crate) const AUTH_DENIED_COOLDOWN: Duration = Duration::from_secs(5 * 60);

/// 授權冷卻綁著記下它的主機世代（#1023）：同名改指到別台或重連之後，舊世代的冷卻不能壓住新主機。
pub(crate) struct AuthDeniedEntry {
    pub until: std::time::Instant,
    pub authority: crate::hosts::HostAuthorityKey,
}

pub(crate) fn auth_denied() -> &'static std::sync::Mutex<std::collections::HashMap<String, AuthDeniedEntry>> {
    static M: std::sync::OnceLock<std::sync::Mutex<std::collections::HashMap<String, AuthDeniedEntry>>> = std::sync::OnceLock::new();
    M.get_or_init(Default::default)
}

/// 這個世代還在冷卻嗎？世代對不上的紀錄屬於舊主機，順手丟掉。
pub(crate) fn auth_denied_active(key: &str, fence: &crate::hosts::HostFence) -> bool {
    let mut map = auth_denied().lock().unwrap();
    match map.get(key) {
        Some(entry) if entry.authority.matches(fence) => entry.until > std::time::Instant::now(),
        Some(_) => {
            map.remove(key);
            false
        }
        None => false,
    }
}

/// 記下授權冷卻。**呼叫端必須已在 `run_if_current(fence)` 裡**（#1023）：換代之後的結果不能寫進來。
pub(crate) fn note_auth_denied(key: String, fence: &crate::hosts::HostFence) {
    auth_denied().lock().unwrap().insert(key, AuthDeniedEntry { until: std::time::Instant::now() + AUTH_DENIED_COOLDOWN, authority: fence.authority_key() });
}

/// 把這一輪的結果記下來：成功清掉失敗、未登入翻旗標、其他失敗留下原因；有變就推 `host_changed`。
/// 整段寫入在 `run_if_current(fence)` 裡（#1023）：探測途中換了主機或重連，這份結果就不寫任何一格
/// （冷卻、探測錯誤、登入旗標都一樣），推播放到圍籬外面（`emit_host_changed` 自己也走圍籬）。
pub(crate) async fn record_probe_result(app: &Arc<App>, host: &str, fence: &crate::hosts::HostFence, result: &Result<(), ProbeFail>) {
    let key = crate::quota::quota_key(host, "agy");
    let changed = app
        .hosts
        .run_if_current(fence, async {
            let mut changed = false;
            match result {
                Ok(()) => {
                    clear_auth_denied(&key);
                    changed |= set_probe_error(host, None);
                    changed |= set_logged_in_quiet(app, host, fence, true).await;
                }
                Err(ProbeFail::AuthRequired) => {
                    note_auth_denied(key.clone(), fence);
                    changed |= set_probe_error(host, None);
                    changed |= set_logged_in_quiet(app, host, fence, false).await;
                }
                Err(ProbeFail::Other { reason, message }) => {
                    changed |= set_probe_error(host, Some(ProbeError { reason, message: message.clone(), at: crate::db::now() }));
                }
            }
            changed
        })
        .await
        .unwrap_or(false);
    if changed {
        crate::state::emit_host_changed(app, fence).await;
    }
}

/// 成功探測／其他 auth 結果清掉冷卻。呼叫端必須已在 `run_if_current(fence)` 裡。
pub(crate) fn clear_auth_denied(key: &str) {
    auth_denied().lock().unwrap().remove(key);
}

/// 一輪探測失敗的原因。`superseded`＝主機在途中換了主機或重連（這個失敗不屬於現在這台，不該記冷卻）。
pub(crate) struct RefreshFail {
    pub error: anyhow::Error,
    pub superseded: bool,
}

impl From<anyhow::Error> for RefreshFail {
    fn from(error: anyhow::Error) -> Self {
        Self { error, superseded: false }
    }
}

/// `Ok(false)` ＝這台主機沒裝 agy（不探測、不報錯）。失敗時錯誤訊息就是原因（同時記在 [`tools_json`] 的 `quota_error`）。
pub async fn refresh_agy(app: &Arc<App>, host: &str) -> Result<bool> {
    let out = refresh_agy_fenced(app, host).await.1.map_err(|f| f.error);
    refresh_agy_identities(app, host).await;
    out
}

/// agy 身份（`[[identities]] kind = "agy"`，每個有自己的 `HOME`）的額度探測。跟預設帳號同一個鎖、同一個探測指令與 pane，
/// 只是 `HOME` 換成身份的目錄（[`crate::config::expand_home`] 展開，與登入、重驗同一套）。
/// 結果寫進 `agy:<名>`（共用預設帳號的身份寫裸 `agy`，同 claude 那套），網頁額度列每個身份一格。
/// 節奏與預設帳號相同（[`spawn_agy_poller`]）；失敗只記 debug 與 15 分鐘冷卻、保留上次讀數，不推錯誤、不洗版。
/// 略過：停用的身份、停用的 kind、登入答案是未登入（那一格的舊讀數同時清掉）、主機沒裝 agy。
pub async fn refresh_agy_identities(app: &Arc<App>, host: &str) {
    let _guard = crate::quota::probe_lock(&format!("{host}#agy")).await;
    let Some(fence) = app.hosts.fence(host).await else { return };
    if crate::identity_prefs::kind_disabled(&app.db, host, "agy").await {
        return;
    }
    let Some(exe) = crate::tools::cached_path(app, host, "agy").await else { return };
    let Ok(home) = crate::hosts::home_for_fence(&fence).await else { return };
    let off = crate::db::disabled_identities(&app.db, host, "agy").await.unwrap_or_default();
    let logins = app.tools.lock().await.get(host).map(|t| t.identities.clone()).unwrap_or_default();
    let identities = crate::tools::identities_for_host(app, host).await;
    for idn in identities.iter().filter(|i| i.kind == "agy") {
        if !app.hosts.is_current(&fence).await {
            return;
        }
        if off.contains(&idn.name) {
            continue;
        }
        let shares = crate::quota::identity_shares_default("agy", &idn.env);
        if shares {
            continue;
        }
        let base = crate::quota::quota_base_default_aware("agy", Some(&idn.name), shares);
        let full = crate::quota::quota_key(host, &base);
        if logins.get(&idn.name).and_then(|i| i.logged_in) == Some(false) {
            crate::quota::forget(app, &full).await;
            continue;
        }
        let backoff_key = format!("{host}#{base}");
        if backoff_active(&backoff_key, &fence) {
            continue;
        }
        if !probe_identity(app, host, &fence, &exe, &home, idn, &base, &backoff_key).await {
            return;
        }
    }
}

/// 身份出現「剛登入」的訊號（重驗翻成已登入）時呼叫：清掉它的探測冷卻（同世代），並立刻探測這一個身份，不等下一輪輪詢。
pub async fn on_identity_logged_in(app: &Arc<App>, host: &str, name: &str) {
    let _guard = crate::quota::probe_lock(&format!("{host}#agy")).await;
    let Some(fence) = app.hosts.fence(host).await else { return };
    if crate::identity_prefs::kind_disabled(&app.db, host, "agy").await {
        return;
    }
    if crate::db::disabled_identities(&app.db, host, "agy").await.unwrap_or_default().iter().any(|n| n == name) {
        return;
    }
    let Some(exe) = crate::tools::cached_path(app, host, "agy").await else { return };
    let Ok(home) = crate::hosts::home_for_fence(&fence).await else { return };
    let identities = crate::tools::identities_for_host(app, host).await;
    let Some(idn) = identities.iter().find(|i| i.kind == "agy" && i.name == name) else { return };
    let shares = crate::quota::identity_shares_default("agy", &idn.env);
    if shares {
        return;
    }
    let base = crate::quota::quota_base_default_aware("agy", Some(&idn.name), shares);
    let backoff_key = format!("{host}#{base}");
    clear_identity_backoff(&backoff_key, &fence);
    probe_identity(app, host, &fence, &exe, &home, idn, &base, &backoff_key).await;
}

/// 清掉身份的探測冷卻：只清記下它的同一個主機世代（換代的舊冷卻不能壓住新主機）。
pub(crate) fn clear_identity_backoff(key: &str, fence: &crate::hosts::HostFence) {
    let mut map = backoff().lock().unwrap();
    if map.get(key).is_some_and(|entry| entry.authority.matches(fence)) {
        map.remove(key);
    }
}

/// 一個身份的探測結果怎麼記：明確未登入＝只翻旗標（不冷卻，登入後才能立刻再探）；其他失敗＝15 分鐘冷卻、保留上次讀數。
#[derive(Debug, PartialEq, Eq)]
pub(crate) enum IdentityFailPlan {
    MarkLoggedOut,
    Cooldown,
}

pub(crate) fn identity_fail_plan(fail: &ProbeFail) -> IdentityFailPlan {
    match fail {
        ProbeFail::AuthRequired => IdentityFailPlan::MarkLoggedOut,
        ProbeFail::Other { .. } => IdentityFailPlan::Cooldown,
    }
}

/// 探測單一身份並記結果。回 `false` ＝主機已換代，呼叫端應停止這一輪。
#[allow(clippy::too_many_arguments)]
pub(crate) fn identity_env(idn: &crate::config::IdentityCfg, home: &str) -> BTreeMap<String, String> {
    idn.env
        .iter()
        .filter(|(k, _)| crate::tools::valid_env_name(k))
        .map(|(k, v)| (k.clone(), crate::config::expand_home(v, home)))
        .collect()
}

pub(crate) async fn identity_probe(app: &Arc<App>, host: &str, fence: &crate::hosts::HostFence, exe: &str, home: &str, idn: &crate::config::IdentityCfg) -> Result<Vec<(&'static str, Quota)>, ProbeFail> {
    let env = identity_env(idn, home);
    if fence.conn().is_local() {
        match crate::hosts::sh_local_capture(&probe_script_with_env(Some(exe), &env), PROBE_TIMEOUT).await {
            Ok(run) => read_local_run(host, run.timed_out, &String::from_utf8_lossy(&run.stdout), &String::from_utf8_lossy(&run.stderr), PROBE_TIMEOUT.as_secs()),
            Err(e) => Err(ProbeFail::other("timeout", format!("{e:#}"))),
        }
    } else {
        pane_probe(app, host, fence, exe, &env).await
    }
}

async fn probe_identity(app: &Arc<App>, host: &str, fence: &crate::hosts::HostFence, exe: &str, home: &str, idn: &crate::config::IdentityCfg, base: &str, backoff_key: &str) -> bool {
    match identity_probe(app, host, fence, exe, home, idn).await {
        Ok(rows) => {
            if let Some((_, q)) = rows.into_iter().next() {
                if crate::quota::set_fenced(app, host, base, q, fence).await.is_err() {
                    return false;
                }
            }
            backoff().lock().unwrap().remove(backoff_key);
        }
        Err(fail) => match identity_fail_plan(&fail) {
            IdentityFailPlan::MarkLoggedOut => {
                tracing::info!(host, identity = %idn.name, "agy identity probe reports authentication required; marking it logged out");
                if crate::tools::record_identity_login_fenced(app, host, &idn.name, fence, Some(false), None, None).await {
                    crate::state::emit_host_changed(app, fence).await;
                }
                backoff().lock().unwrap().remove(backoff_key);
            }
            IdentityFailPlan::Cooldown => {
                tracing::debug!(host, identity = %idn.name, reason = ?fail, "agy identity quota probe failed; keeping the last reading");
                backoff().lock().unwrap().insert(backoff_key.to_string(), BackoffEntry { until: std::time::Instant::now() + RETRY_AFTER_FAILURE, authority: fence.authority_key() });
            }
        },
    }
    true
}

/// 同 [`refresh_agy`]，另外回傳這一輪真正用到的 fence（`None` ＝主機不存在），讓呼叫端把冷卻綁在同一個世代上（#873）。
pub(crate) async fn refresh_agy_fenced(app: &Arc<App>, host: &str) -> (Option<crate::hosts::HostFence>, Result<bool, RefreshFail>) {
    let _guard = crate::quota::probe_lock(&format!("{host}#agy")).await;
    let Some(fence) = app.hosts.fence(host).await else { return (None, Err(anyhow!("unknown host `{host}`").into())) };
    let result = refresh_with_fence(app, host, &fence).await;
    (Some(fence), result)
}

/// 偵測被搶先（主機重連、或另一個較新的偵測先發布）時的下一步。
pub(crate) enum SupersededNext {
    Reuse,
    Retry,
    GiveUp,
}

/// `Superseded` 不是探測失敗（2026-11-21 ag0 一直 stale 的根因）：快取已有這台就沿用；還沒有就短重試，用完次數才放棄。
/// 放棄也不記 900 秒退避，交給下一輪輪詢。
pub(crate) fn superseded_next(retries_used: usize, cache_has_host: bool) -> SupersededNext {
    if cache_has_host {
        SupersededNext::Reuse
    } else if retries_used < SUPERSEDED_RETRIES {
        SupersededNext::Retry
    } else {
        SupersededNext::GiveUp
    }
}

async fn refresh_with_fence(app: &Arc<App>, host: &str, fence: &crate::hosts::HostFence) -> Result<bool, RefreshFail> {
    let cached = app.tools.lock().await.contains_key(host);
    tracing::debug!(host, cached, "agy quota refresh started");
    if !cached {
        tracing::info!(host, "agy quota refresh: no cached tools for this host; running detection");
        let mut retries = 0;
        loop {
            let outcome = crate::tools::detect(app, host).await;
            let cache_has_host = app.tools.lock().await.contains_key(host);
            match outcome {
                Ok(_) => break,
                Err(e) if e.is::<crate::tools::Superseded>() => match superseded_next(retries, cache_has_host) {
                    SupersededNext::Reuse => {
                        tracing::info!(host, "agy quota refresh: a concurrent detection published first; reusing its cached tools");
                        break;
                    }
                    SupersededNext::Retry => {
                        retries += 1;
                        tracing::info!(host, attempt = retries, retry_in_s = SUPERSEDED_RETRY_AFTER.as_secs(), "agy quota refresh: detection superseded before its tools were published; retrying shortly");
                        tokio::time::sleep(SUPERSEDED_RETRY_AFTER).await;
                    }
                    SupersededNext::GiveUp => return Err(RefreshFail { error: e, superseded: true }),
                },
                Err(e) => return Err(e.into()),
            }
        }
    }
    if !app.hosts.is_current(fence).await {
        return Err(RefreshFail { error: anyhow!("host `{host}` changed before its agy quota probe"), superseded: true });
    }
    let Some(exe) = crate::tools::cached_path(app, host, "agy").await else { return Ok(false) };
    let parsed = if fence.conn().is_local() {
        match crate::hosts::sh_local_capture(&probe_script(Some(&exe)), PROBE_TIMEOUT).await {
            Ok(run) => read_local_run(
                host,
                run.timed_out,
                &String::from_utf8_lossy(&run.stdout),
                &String::from_utf8_lossy(&run.stderr),
                PROBE_TIMEOUT.as_secs(),
            ),
            Err(e) => Err(ProbeFail::other("timeout", format!("{e:#}"))),
        }
    } else {
        pane_probe(app, host, fence, &exe, &BTreeMap::new()).await
    };
    let buckets = match parsed {
        Ok(b) => b,
        Err(fail) => {
            let superseded = matches!(&fail, ProbeFail::Other { reason: "superseded", .. });
            if !superseded {
                record_probe_result(app, host, fence, &Err(fail.clone())).await;
            }
            let error = match fail {
                ProbeFail::AuthRequired => anyhow!("agy on {host} is not logged in (`agy -p /usage` printed `Authentication required`)"),
                ProbeFail::Other { message, .. } => anyhow!(message),
            };
            return Err(RefreshFail { error, superseded });
        }
    };
    for (key, q) in buckets {
        crate::quota::set_fenced(app, host, key, q, fence).await.map_err(|error| RefreshFail { error, superseded: true })?;
    }
    record_probe_result(app, host, fence, &Ok(())).await;
    Ok(true)
}

pub(crate) const REMOTE_LOGOUT_SCRIPT: &str = "f=\"$HOME/.gemini/antigravity-cli/antigravity-oauth-token\"; r=0; \
if [ -e \"$f\" ] || [ -L \"$f\" ]; then rm -f \"$f\" && r=1 || { echo AM_FAILED; exit 0; }; fi; \
if command -v security >/dev/null 2>&1 && security find-generic-password -s gemini -a antigravity >/dev/null 2>&1; then \
security delete-generic-password -s gemini -a antigravity >/dev/null 2>&1 && r=1 || { echo AM_FAILED; exit 0; }; fi; \
[ $r = 1 ] && echo AM_REMOVED || echo AM_ABSENT";

/// 本機 macOS 的 Keychain 項目在不在／刪掉。測試的假 HOME 不會換 Keychain，所以 `cfg(test)` 一律當不存在、不碰——不然測試會讀到（甚至刪掉）真的登入。
#[cfg(all(target_os = "macos", not(test)))]
async fn local_keychain(args: &[&str]) -> bool {
    let run = tokio::process::Command::new("security").args(args).args(["-s", "gemini", "-a", "antigravity"]).stdin(std::process::Stdio::null()).stdout(std::process::Stdio::null()).stderr(std::process::Stdio::null()).status();
    matches!(tokio::time::timeout(Duration::from_secs(10), run).await, Ok(Ok(s)) if s.success())
}
#[cfg(not(all(target_os = "macos", not(test))))]
async fn local_keychain(_args: &[&str]) -> bool {
    false
}

/// 憑證在不在：檔案（非空）或 macOS 的 Keychain 項目。遠端跑一小段 sh，本機直接 stat（macOS 再問 `security`）；問不出來是 `None`（不改現有的判斷）。
async fn token_present(fence: &crate::hosts::HostFence) -> Option<bool> {
    if fence.conn().is_local() {
        let home = crate::home::dir()?;
        if std::fs::metadata(home.join(TOKEN_FILE)).map(|m| m.len() > 0).unwrap_or(false) {
            return Some(true);
        }
        return Some(local_keychain(&["find-generic-password"]).await);
    }
    if !fence.conn().is_connected() {
        return None;
    }
    let out = fence.conn().ssh_exec_path_timeout(REMOTE_PRESENT_SCRIPT, Duration::from_secs(10)).await.ok()?;
    match out.trim() {
        "AM_YES" => Some(true),
        "AM_NO" => Some(false),
        _ => None,
    }
}

pub(crate) const REMOTE_PRESENT_SCRIPT: &str = "if [ -s \"$HOME/.gemini/antigravity-cli/antigravity-oauth-token\" ] || { command -v security >/dev/null 2>&1 && security find-generic-password -s gemini -a antigravity >/dev/null 2>&1; }; then echo AM_YES; else echo AM_NO; fi";

/// 同上但不推：呼叫端還有別的東西要一起變（[`record_probe_result`] 一輪只推一次）。
pub(crate) async fn set_logged_in_quiet(app: &Arc<App>, host: &str, fence: &crate::hosts::HostFence, logged_in: bool) -> bool {
    let mut all = app.tools.lock().await;
    if !app.hosts.is_current(fence).await {
        return false;
    }
    match all.get_mut(host).and_then(|h| h.tools.get_mut("agy")) {
        Some(t) if t.installed && t.logged_in != Some(logged_in) => {
            t.logged_in = Some(logged_in);
            if logged_in {
                crate::webpush::clear_auth_push(host, "agy", "");
            }
            true
        }
        _ => false,
    }
}

async fn agy_state(app: &impl crate::tools::ToolsTable, host: &str) -> Option<(bool, Option<bool>)> {
    app.tools().lock().await.get(host).and_then(|h| h.tools.get("agy")).map(|t| (t.installed, t.logged_in))
}

/// `POST /api/hosts/{name}/agy/logout`：刪掉那台主機的 agy 憑證檔，再清掉那台 agy 的額度快照（`agy`）並廣播，
/// 那一格立刻變成沒有讀數。回「檔案原本在不在」（不在不算錯）。不跑 agy、不動別的檔、不停正在跑的 agy bot（它們下次重啟才會停在登入畫面）。
/// 拿探測的鎖：正在跑的探測不能在清掉之後又把讀數寫回來。
pub async fn logout(app: &Arc<App>, host: &str) -> Result<bool, LogoutError> {
    let requested = app.hosts.fence(host).await.ok_or(LogoutError::UnknownHost)?;
    let _guard = crate::quota::probe_lock(&format!("{host}#agy")).await;
    let fence = app.hosts.fence(host).await.ok_or(LogoutError::UnknownHost)?;
    if !fence.same_authority(&requested) {
        return Err(LogoutError::Superseded);
    }
    let done = app
        .hosts
        .run_if_current(&fence, async {
            let removed = if fence.conn().is_local() {
                let home = crate::home::dir().ok_or_else(|| LogoutError::Failed("no home directory".into()))?;
                let file = match std::fs::remove_file(home.join(TOKEN_FILE)) {
                    Ok(()) => true,
                    Err(e) if e.kind() == std::io::ErrorKind::NotFound => false,
                    Err(e) => return Err(LogoutError::Failed(format!("cannot remove the agy credentials: {e}"))),
                };
                let keychain = local_keychain(&["find-generic-password"]).await;
                if keychain && !local_keychain(&["delete-generic-password"]).await {
                    return Err(LogoutError::Failed("cannot remove the agy credentials from the Keychain".into()));
                }
                file || keychain
            } else {
                if !fence.conn().is_connected() {
                    return Err(LogoutError::Failed(format!("host `{host}` is not connected")));
                }
                let out = fence.conn().ssh_exec_path_timeout(REMOTE_LOGOUT_SCRIPT, PROBE_TIMEOUT).await.map_err(|e| LogoutError::Failed(format!("{e:#}")))?;
                match out.trim() {
                    "AM_REMOVED" => true,
                    "AM_ABSENT" => false,
                    other => return Err(LogoutError::Failed(format!("remote agy logout did not confirm: {other}"))),
                }
            };
            let key = crate::quota::quota_key(host, "agy");
            let had = app.quotas.lock().await.contains_key(&key);
            crate::quota::forget(app, &key).await;
            let changed = set_logged_in_quiet(app, host, &fence, false).await;
            Ok::<_, LogoutError>((removed, had, changed))
        })
        .await
        .ok_or(LogoutError::Superseded)?;
    let (removed, had, changed) = done?;
    if had {
        let key = crate::quota::quota_key(host, "agy");
        app.emit("quota_updated", serde_json::json!({"kind": key, "host": host, "quota": null})).await;
    }
    if changed {
        crate::state::emit_host_changed(app, &fence).await;
    }
    tracing::info!(host, removed, "agy logged out: credentials removed and quota snapshots cleared");
    Ok(removed)
}

/// 探測失敗的冷卻。綁著失敗當下的主機世代（同 `update_watch::DiskVersionEntry`）：
/// 同名改指到別台或重連之後，舊世代的冷卻不能壓住新主機，舊世代的 watcher 也不能清掉新主機的冷卻（#873）。
pub(crate) struct BackoffEntry {
    pub until: std::time::Instant,
    pub authority: crate::hosts::HostAuthorityKey,
}

pub(crate) fn backoff() -> &'static std::sync::Mutex<std::collections::HashMap<String, BackoffEntry>> {
    static M: std::sync::OnceLock<std::sync::Mutex<std::collections::HashMap<String, BackoffEntry>>> = std::sync::OnceLock::new();
    M.get_or_init(Default::default)
}

/// 這個世代還在冷卻嗎？世代對不上的紀錄屬於舊主機，順手丟掉。
pub(crate) fn backoff_active(key: &str, fence: &crate::hosts::HostFence) -> bool {
    let mut map = backoff().lock().unwrap();
    match map.get(key) {
        Some(entry) if entry.authority.matches(fence) => entry.until > std::time::Instant::now(),
        Some(_) => {
            map.remove(key);
            false
        }
        None => false,
    }
}

/// 只有「主機還是這個世代」才記冷卻；換代的失敗（`superseded`）不記。回 true ＝寫進去了。
pub(crate) async fn note_failure(app: &Arc<App>, host: &str, fence: &crate::hosts::HostFence) -> bool {
    let key = crate::quota::quota_key(host, "agy");
    app.hosts
        .run_if_current(fence, async {
            backoff().lock().unwrap().insert(key, BackoffEntry { until: std::time::Instant::now() + RETRY_AFTER_FAILURE, authority: fence.authority_key() });
        })
        .await
        .is_some()
}

/// 登入偵測發現已登入時清冷卻：只清自己這個世代寫的那筆。
pub(crate) async fn clear_backoff(app: &Arc<App>, host: &str, fence: &crate::hosts::HostFence) {
    let key = crate::quota::quota_key(host, "agy");
    app.hosts
        .run_if_current(fence, async {
            let mut map = backoff().lock().unwrap();
            if map.get(&key).is_some_and(|entry| entry.authority.matches(fence)) {
                map.remove(&key);
            }
        })
        .await;
}

/// 這個失敗要不要開始冷卻：換代造成的失敗不算。
pub(crate) fn starts_backoff(fail: &RefreshFail) -> bool {
    !fail.superseded
}

/// `None` ＝這一輪跳過（上次失敗還在冷卻）。`GET /api/quota?refresh=1` 不走這裡，一律真的探測。
pub async fn refresh_agy_if_due(app: &Arc<App>, host: &str) -> Result<Option<bool>> {
    if matches!(agy_state(app, host).await, Some((true, Some(false)))) {
        return Ok(None);
    }
    refresh_agy_gated(app, host).await
}

/// 同上但**不看**已知未登入的旗標：登入偵測發現憑證檔出現時，就是要靠這一次探測決定旗標該不該翻（issue #870）。
/// 探測成功 [`record_probe_result`] 會把旗標翻成已登入並推 `host_changed`；明確 auth 失敗維持未登入並記 5 分鐘冷卻；
/// 其他失敗（網路、逾時、pane）旗標不動、只記探測錯誤，並進 15 分鐘失敗冷卻（不然每 20 秒就起一次 200 MB 的探測）。
async fn refresh_agy_gated(app: &Arc<App>, host: &str) -> Result<Option<bool>> {
    let key = crate::quota::quota_key(host, "agy");
    let Some(cur) = app.hosts.fence(host).await else { return Ok(None) };
    if backoff_active(&key, &cur) {
        return Ok(None);
    }
    let (fence, result) = refresh_agy_fenced(app, host).await;
    match result {
        Ok(v) => {
            if let Some(fence) = fence.as_ref() {
                clear_backoff(app, host, fence).await;
            }
            Ok(Some(v))
        }
        Err(fail) => {
            if let Some(fence) = fence.as_ref().filter(|_| starts_backoff(&fail)) {
                note_failure(app, host, fence).await;
            }
            Err(fail.error)
        }
    }
}

pub fn spawn_agy_poller(app: Arc<App>) {
    crate::background_loop::spawn_periodic(&app, "agy quota poller", AGY_POLL, std::time::Duration::ZERO, |app| async move {
        crate::quota::for_each_host(crate::quota::pollable_hosts(&app).await, |host| {
            let app = app.clone();
            async move {
                match refresh_agy_if_due(&app, &host).await {
                    Ok(Some(true) | None) => {}
                    Ok(Some(false)) => tracing::debug!(host = %host, "agy not installed; agy quota stays null"),
                    Err(e) if e.is::<crate::tools::Superseded>() => tracing::info!(host = %host, error = %e, "agy quota refresh superseded by a host reconnect or a newer detection; retrying on the next poll"),
                    Err(e) => tracing::warn!(host = %host, error = %e, retry_in_s = RETRY_AFTER_FAILURE.as_secs(), "agy quota refresh failed; keeping the last reading"),
                }
                refresh_agy_identities(&app, &host).await;
            }
        })
        .await;
    });
}

/// 登入偵測的間隔：只對「裝了 agy、目前記成未登入」的主機做一次 stat（遠端是一個很小的 ssh），或補一次還沒有讀數的探測。
pub const LOGIN_WATCH: Duration = Duration::from_secs(20);

/// 使用者在 shell 裡把 agy 登好之後，不重啟、不等下一輪輪詢：憑證檔一出現就**先探測** `/usage`，探測成功才把
/// `tools.agy.logged_in` 翻成已登入（兩條額度同時回到那一格）。憑證檔只證明有一份 credential，不證明 agy 還接受它
/// （過期、被撤銷時檔案還在），所以不能先翻再說（issue #870）：
/// - 明確 auth 失敗（`Authentication required`，含逾時前已印出的）：維持未登入，5 分鐘內不再因憑證檔還在而探測；
/// - 其他失敗（網路、逾時、pane）：旗標保持現值、記探測錯誤，15 分鐘後才再試；
/// - 探測成功：[`record_probe_result`] 翻旗標、清冷卻、推 `host_changed`。
/// 另外，已登入但還沒有任何讀數（例如手動「重新偵測」才翻成已登入）也補探一次。
///
/// **範圍只有預設帳號**（`HOME` 沒覆寫的那一組，`tools.agy` 這一格）：它只看預設家目錄的憑證檔、只探預設帳號的 `/usage`。
/// 有 `HOME` 覆寫的 agy 身份（`[[identities]] kind = "agy"`）各自的登入狀態不在這裡判，由身份的登入 watcher（剛登入）
/// 與 [`spawn_agy_identity_poller`]（每 10 分鐘）重驗；所以這一格「已登入」與身份列可以不同，網頁那一格標成「預設帳號」。
pub async fn login_watch_once(app: &Arc<App>, host: &str) {
    let Some((true, Some(logged_in))) = agy_state(app, host).await else { return };
    let Some(fence) = app.hosts.fence(host).await else { return };
    let key = crate::quota::quota_key(host, "agy");
    let probe = if !logged_in {
        if auth_denied_active(&key, &fence) || token_present(&fence).await != Some(true) {
            return;
        }
        refresh_agy_gated(app, host).await
    } else if app.quotas.lock().await.contains_key(&key) {
        return;
    } else {
        refresh_agy_if_due(app, host).await
    };
    if let Err(e) = probe {
        tracing::warn!(host, error = %e, "agy quota probe after login failed");
    }
}

pub fn spawn_agy_login_watcher(app: Arc<App>) {
    crate::background_loop::spawn_periodic(&app, "agy login watcher", LOGIN_WATCH, LOGIN_WATCH, |app| async move {
        for host in crate::quota::pollable_hosts(&app).await {
            login_watch_once(&app, &host).await;
        }
    });
}

/// agy 身份的定期重驗間隔（每台主機、每個 config 的 agy 身份各跑一次 `agy models`）。登入 watcher 只管「剛登入」那一次；
/// 身份在外面被登入／登出、或 watcher 沒跑到，就靠這個把快取拉回來。
pub const AGY_IDENTITY_RECHECK: Duration = Duration::from_secs(10 * 60);

/// 要重驗的 agy 身份名單（只取 kind 為 agy 的；輸入是 `(名字, kind)`）。純函式，方便測試。
pub fn agy_identity_names<'a>(identities: impl IntoIterator<Item = (&'a str, &'a str)>) -> Vec<String> {
    identities.into_iter().filter(|(_, kind)| *kind == "agy").map(|(name, _)| name.to_string()).collect()
}

/// 每 [`AGY_IDENTITY_RECHECK`] 對每台可達主機（離線跳過）的 agy 身份重驗一次。`spawn_periodic` 一輪跑完才排下一輪，所以不會重疊；
/// 重驗寫快取與推 `host_changed` 都只在狀態真的變了才發生（[`crate::tools::recheck_identity_login`] 內部判斷）。
pub fn spawn_agy_identity_poller(app: Arc<App>) {
    crate::background_loop::spawn_periodic(&app, "agy identity poller", AGY_IDENTITY_RECHECK, AGY_IDENTITY_RECHECK, |app| async move {
        for host in crate::quota::pollable_hosts(&app).await {
            let identities = crate::tools::identities_for_host(&app, &host).await;
            let names = agy_identity_names(identities.iter().filter(|i| !crate::quota::identity_shares_default(&i.kind, &i.env)).map(|i| (i.name.as_str(), i.kind.as_str())));
            for name in names {
                let _ = crate::tools::recheck_identity_login(&app, &host, &name).await;
            }
        }
    });
}

#[cfg(test)]
mod identity_recheck_tests {
    use super::*;

    /// 明確未登入只翻旗標、不進冷卻：登入後下一拍就能再探（不然要等 15 分鐘）；其他失敗才冷卻。
    #[test]
    fn an_auth_required_identity_is_marked_logged_out_without_a_cooldown() {
        assert_eq!(identity_fail_plan(&ProbeFail::AuthRequired), IdentityFailPlan::MarkLoggedOut);
        assert_eq!(identity_fail_plan(&ProbeFail::other("timeout", "slow")), IdentityFailPlan::Cooldown);
        assert_eq!(identity_fail_plan(&ProbeFail::other("pane", "gone")), IdentityFailPlan::Cooldown);
    }
}

#[cfg(test)]
mod agy_detect_race_tests {
    use super::*;

    /// 重現「並行偵測稍後才發布」：前兩次重試時快取仍沒有這台，第三次檢查時並行偵測已發布 → 沿用，不失敗，總等待遠低於 15 分鐘。
    #[test]
    fn a_superseded_detection_retries_briefly_then_reuses_the_concurrent_publish() {
        let mut retries = 0;
        let mut waited = Duration::ZERO;
        let reused = loop {
            let cache_has_host = retries >= 2;
            match superseded_next(retries, cache_has_host) {
                SupersededNext::Reuse => break true,
                SupersededNext::Retry => {
                    retries += 1;
                    waited += SUPERSEDED_RETRY_AFTER;
                }
                SupersededNext::GiveUp => break false,
            }
        };
        assert!(reused, "並行偵測發布後應沿用快取");
        assert_eq!(retries, 2);
        assert!(waited <= Duration::from_secs(60), "短時間內完成，不等 15 分鐘");
    }

    /// 偵測一直沒有發布：重試用完後放棄，且放棄是 superseded（不記退避）。
    #[test]
    fn a_superseded_detection_that_never_publishes_gives_up_without_backoff() {
        let mut retries = 0;
        let mut step = superseded_next(retries, false);
        while let SupersededNext::Retry = step {
            retries += 1;
            step = superseded_next(retries, false);
        }
        assert!(matches!(step, SupersededNext::GiveUp));
        assert_eq!(retries, SUPERSEDED_RETRIES);
        let fail = RefreshFail { error: anyhow!("superseded"), superseded: true };
        assert!(!starts_backoff(&fail), "換代不是失敗，不冷卻");
    }

    /// 真正的失敗維持 900 秒退避。
    #[test]
    fn a_real_failure_still_backs_off_for_fifteen_minutes() {
        let fail: RefreshFail = anyhow!("ssh timeout").into();
        assert!(starts_backoff(&fail));
        assert_eq!(RETRY_AFTER_FAILURE, Duration::from_secs(900));
    }
}

#[cfg(test)]
mod agy_identity_poller_tests {
    use super::*;

    #[test]
    fn only_agy_identities_are_rechecked_and_the_cadence_is_ten_minutes() {
        let ids = [("ag1", "agy"), ("cc1", "claude"), ("ag2", "agy"), ("cx1", "codex")];
        assert_eq!(agy_identity_names(ids), vec!["ag1".to_string(), "ag2".to_string()]);
        assert_eq!(AGY_IDENTITY_RECHECK, Duration::from_secs(600));
    }
}
