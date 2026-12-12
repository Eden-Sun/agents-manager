//! TOML -> SQLite projection (SPEC §3.1).
//!
//! config.toml is the authority for the desired Project / Bot set. Rows removed from
//! the TOML are soft-deleted so their conversation history survives.

use crate::config::{projected_path, valid_bot_name, valid_host_name, valid_id, ConfigStore, ID_RE, LOCAL_HOST};
use crate::db;
use anyhow::{bail, Result};
use rand::Rng;
use sqlx::SqlitePool;
use std::collections::{HashMap, HashSet};
use std::panic::Location;

pub use am_lifecycle::projection::Owned;

/// Daemon composition's access to supervisor ownership projection and alerts.
#[allow(async_fn_in_trait)]
pub trait SupervisorOwnedSource {
    async fn load_owned(&self) -> anyhow::Result<Owned>;
    async fn ops_alert(&self, reason: &str, subject: &str, detail: &str);
}

pub fn new_token() -> String {
    let mut rng = rand::thread_rng();
    (0..32).map(|_| std::char::from_digit(rng.gen_range(0..16), 16).unwrap()).collect()
}

/// 投影與刪除共用的臨界區：「讀 config → 算 diff → guard → 寫 config → 投影」之間不能插進另一次投影或刪除，
/// 否則 A 會讀到 B 剛寫的 config、把 B 的刪除當成自己沒授權的 removal，或反過來替 B 放行（sol 三輪）。
static PROJECTION: tokio::sync::Mutex<()> = tokio::sync::Mutex::const_new(());

/// Fill in missing ids (writing them back to the TOML) and upsert everything into SQLite.
///
/// 帶大量軟刪的閘門：啟動與 runtime 的每一次重投都走這條。`ConfigStore::update` 每次都從磁碟重讀，
/// 所以「外面把 TOML 換掉／清空，再由 API 或總管觸發重投」也是事故路徑，不能只擋啟動。
#[cfg(test)]
#[track_caller]
pub fn project_config<'a>(store: &'a ConfigStore, pool: &'a SqlitePool) -> impl std::future::Future<Output = Result<()>> + 'a {
    let at = Location::caller();
    async move {
        let _g = PROJECTION.lock().await;
        project_file(at, store, pool, false).await
    }
}

/// 啟動時那一次投影。`allow_bulk`＝使用者帶 `AM_ALLOW_BULK_DELETE=1` 重啟 daemon（`serve` 啟動時讀一次 env）：
/// **只放行這一次**。之後 runtime 的每次重投都不吃這個 env——閘門下沉到每次投影之後，env 一直留在行程裡，
/// 「放行一次」就變成整個行程期間放行，config 再被外部換掉時只記 warn 就照刪（review3 c3 L7）。
#[track_caller]
pub fn project_config_at_startup<'a>(
    store: &'a ConfigStore,
    pool: &'a SqlitePool,
    allow_bulk: bool,
) -> impl std::future::Future<Output = Result<()>> + 'a {
    let at = Location::caller();
    async move {
        let _g = PROJECTION.lock().await;
        project_file(at, store, pool, allow_bulk).await
    }
}

/// `serve` 啟動時讀一次；其他地方不讀。
pub fn bulk_delete_allowed_by_env() -> bool {
    bulk_delete_allowed(std::env::var(ALLOW_BULK_ENV).ok().as_deref())
}

fn bulk_delete_allowed(value: Option<&str>) -> bool {
    value == Some("1")
}

/// 刪除 API 這一次**實際從 config.toml 拿掉**的 id。只由 `delete_from_config` 在臨界區內從當下的 TOML 算出來，
/// 不從 DB 猜：TOML 被外部清空時 DB 還記得的 project／bot 不能因為有人按了刪除就被一併放行。
#[derive(Debug, Default, Clone, PartialEq)]
pub struct Deleting {
    pub projects: HashSet<String>,
    pub bots: HashSet<String>,
}

pub enum DeleteTarget<'a> {
    /// `held`：呼叫端已經拿著這些 bot 的 per-bot 鎖並確認都停了。TOML 裡這個專案只要多出一顆不在名單上的
    /// bot（例如剛建立、可能正要啟動）就拒絕——不能刪掉一顆沒被鎖住、可能正在跑的 bot（sol 四輪）。
    Project { id: &'a str, held: &'a HashSet<String> },
    Bot(&'a str),
    PromoteRollbackBot(&'a str),
}

/// 目標此刻不在 config.toml（被外部改寫過，或本來就不是 config 管的列）：拒絕，什麼都不動。
#[derive(Debug, thiserror::Error)]
#[error("{0} 此刻不在 config.toml（可能被外部改寫過）：拒絕刪除，什麼都沒動")]
pub struct NotInConfig(pub String);

/// 刪除模式的閘門：除了這次實際拿掉的 id，只要還有別的列會不見就拒絕（不套一般的小量刪除門檻）。
#[derive(Debug, thiserror::Error)]
#[error("拒絕刪除：{0}")]
pub struct DeleteRefused(pub String);

/// 投影被大量軟刪閘門擋下來。**不是上游壞掉**：呼叫端（UI、AGM、其他 bot）要分得出
/// 「你的設定沒被套用，因為 config.toml 看起來被外部改過」跟「ssh 斷了」，否則只會看到一個
/// 沒有線索的 502，而且之後每一次寫設定都會再撞一次（review 2026-09-16）。
#[derive(Debug, thiserror::Error)]
#[error("{detail}")]
pub struct ProjectionRefused {
    pub detail: String,
    /// 這次會被軟刪掉的 bot／專案名字，讓人知道要去 config.toml 補回哪幾列。
    pub bots: Vec<String>,
    pub projects: Vec<String>,
    /// Supervisor-owned child bot names: these can never be removed by an implicit projection.
    pub supervisor_children: Vec<String>,
    /// Bot-count limit violations are never waived by AM_ALLOW_BULK_DELETE.
    pub bot_limit_exceeded: bool,
}

/// 刪除的單一臨界區：重讀 config → 確認目標此刻在 TOML → 算出實際要拿掉的 id → 閘門（寫入前）→
/// 寫 config → 投影。呼叫端（API）在這之前拿好 per-bot 鎖、在這之後才停機，所以拒絕一定發生在任何東西被停之前。
#[track_caller]
pub fn delete_from_config<'a>(
    store: &'a ConfigStore,
    pool: &'a SqlitePool,
    target: DeleteTarget<'a>,
) -> impl std::future::Future<Output = Result<Deleting>> + 'a {
    let at = Location::caller();
    async move { delete_from_config_at(at, store, pool, target).await }
}

async fn delete_from_config_at(at: &'static Location<'static>, store: &ConfigStore, pool: &SqlitePool, target: DeleteTarget<'_>) -> Result<Deleting> {
    let _g = PROJECTION.lock().await;
    let promote_rollback_id = match &target {
        DeleteTarget::PromoteRollbackBot(id) => Some(*id),
        _ => None,
    };
    let db_bots: Vec<db::Bot> =
        db::live_bots(pool).await?.into_iter().filter(|b| b.managed_by == "user").collect();
    let db_projects = db::live_projects(pool).await?;
    let result = write_then_project(
        at,
        store,
        pool,
        |cfg| {
            let allow = match target {
                DeleteTarget::Project { id, held } => {
                    let p = cfg
                        .projects
                        .iter()
                        .find(|p| p.id.as_deref() == Some(id))
                        .ok_or_else(|| anyhow::Error::new(NotInConfig(format!("專案 `{id}`"))))?;
                    let bots: HashSet<String> = p.bots.iter().filter_map(|b| b.id.clone()).collect();
                    let unheld: Vec<String> = bots.iter().filter(|b| !held.contains(*b)).cloned().collect();
                    if !unheld.is_empty() {
                        return Err(anyhow::Error::new(DeleteRefused(format!(
                            "專案 `{id}` 在刪除途中多了沒鎖住的 bot（{}），可能正要啟動；請重試",
                            some_names(&unheld)
                        ))));
                    }
                    Deleting { projects: HashSet::from([id.to_string()]), bots }
                }
                DeleteTarget::Bot(id) | DeleteTarget::PromoteRollbackBot(id) => {
                    if !cfg.projects.iter().any(|p| p.bots.iter().any(|b| b.id.as_deref() == Some(id))) {
                        return Err(anyhow::Error::new(NotInConfig(format!("bot `{id}`"))));
                    }
                    Deleting { projects: HashSet::new(), bots: HashSet::from([id.to_string()]) }
                }
            };
            let mut next = cfg.clone();
            next.projects.retain(|p| !p.id.as_ref().is_some_and(|id| allow.projects.contains(id)));
            for p in next.projects.iter_mut() {
                p.bots.retain(|b| !b.id.as_ref().is_some_and(|id| allow.bots.contains(id)));
                p.clear_invalid_deputy();
            }
            let (live_projects, live_bots) = live_ids(&next);
            let (gone_bots, gone_projects) = removals(&db_bots, &db_projects, &live_projects, &live_bots, Some(&allow));
            if !gone_bots.is_empty() || !gone_projects.is_empty() {
                return Err(anyhow::Error::new(DeleteRefused(format!(
                    "這次只該拿掉 {} 顆 bot／{} 個專案，但 config.toml 還少了 {} 顆 bot（{}）與 {} 個專案（{}）；先確認設定檔沒被外部改寫",
                    allow.bots.len(),
                    allow.projects.len(),
                    gone_bots.len(),
                    some_names(&gone_bots),
                    gone_projects.len(),
                    some_names(&gone_projects),
                ))));
            }
            *cfg = next;
            Ok(allow)
        },
        |_| Ok(()),
        |deleting| Some(deleting),
        false,
    )
    .await;
    if let Some(id) = promote_rollback_id.filter(|_| matches!(&result, Err(e) if e.is::<NotInConfig>())) {
        let mut tx = db::begin_write(pool).await?;
        let bot = sqlx::query_as::<_, db::Bot>("SELECT * FROM bots WHERE id=? AND deleted_at IS NULL")
            .bind(id)
            .fetch_optional(&mut *tx)
            .await?;
        if let Some(bot) = bot {
            let active: bool = sqlx::query_scalar(
                "SELECT EXISTS(SELECT 1 FROM runs WHERE bot_id=? AND state IN ('starting','running','stopping'))",
            )
            .bind(id)
            .fetch_one(&mut *tx)
            .await?;
            if bot.managed_by != "user" || active {
                bail!("cannot finish promote rollback for a live run or a non-user bot");
            }
            retire_bot(&mut tx, at, &bot, &db::now()).await?;
        }
        tx.commit().await?;
        return Ok(Deleting { projects: HashSet::new(), bots: HashSet::from([id.to_string()]) });
    }
    result
}

fn live_ids(cfg: &crate::config::ConfigFile) -> (HashSet<String>, HashSet<String>) {
    let projects = cfg.projects.iter().filter_map(|p| p.id.clone()).collect();
    let bots = cfg.projects.iter().flat_map(|p| p.bots.iter()).filter_map(|b| b.id.clone()).collect();
    (projects, bots)
}

/// DB 裡還活著、config 裡卻沒有、也不在授權名單上的 user bot 與專案（回傳名字，給錯誤訊息用）。
fn removals(
    db_bots: &[db::Bot],
    db_projects: &[db::Project],
    live_projects: &HashSet<String>,
    live_bots: &HashSet<String>,
    allow: Option<&Deleting>,
) -> (Vec<String>, Vec<String>) {
    let ok_bots = allow.map(|a| &a.bots);
    let ok_projects = allow.map(|a| &a.projects);
    let bots = db_bots
        .iter()
        .filter(|b| !live_bots.contains(&b.id) && !ok_bots.is_some_and(|ids| ids.contains(&b.id)))
        .map(|b| b.name.clone())
        .collect();
    let projects = db_projects
        .iter()
        .filter(|p| !live_projects.contains(&p.id) && !ok_projects.is_some_and(|ids| ids.contains(&p.id)))
        .map(|p| p.label.clone())
        .collect();
    (bots, projects)
}

/// 投影的乾跑：**這份 config 投出去會不會被擋？** 純函式，不碰 DB、不碰檔案。
///
/// `ConfigStore::update` 在 `write_atomic` 之前對「改完之後」的整份 config 跑這支（issue #73）。
/// 以前只在投影當下查，而投影是在 config 已經落盤之後才跑的：一筆會被擋下的修改先把 TOML 改壞，
/// API 回錯誤，現場卻已經變了，daemon 下次啟動才爆（以前投影裡那句「而那時 config 已經落盤、
/// 之後 daemon 起不來」講的就是這個）。搬到落盤前，錯誤照樣回，但檔案一個字都不會動。
///
/// 只查**投影自己會擋**的事。需要 DB 才判得出來的安全閘（大量軟刪）不在這裡：那條路是刪除
/// （`delete_from_config`），它本來就是先在記憶體算出 `next`、對著 DB 快照驗過才 `*cfg = next`。
pub fn validate(cfg: &crate::config::ConfigFile) -> Result<()> {
    check(cfg).map_err(|e| anyhow::Error::new(ConfigInvalid(format!("{e:#}"))))
}

/// 設定本身不合法。**看到它就代表 config.toml 沒有被動過**（`ConfigStore::update` 在落盤前擋下來）。
#[derive(Debug, thiserror::Error)]
#[error("{0}（config.toml 未變更）")]
pub struct ConfigInvalid(pub String);

fn check(cfg: &crate::config::ConfigFile) -> Result<()> {
    for project in &cfg.projects {
        if !matches!(project.mode.as_str(), "parent_child" | "expert") { bail!("invalid project mode"); }
        if project.bots.iter().any(|b| !matches!(b.role.as_deref(), None | Some("manager" | "executor" | "advisor" | "specialist" | "scheduler"))) { bail!("invalid bot role"); }
        if project.bots.iter().any(|b| b.role.as_deref() == Some("specialist") && b.track.as_deref().map(str::trim).unwrap_or("").is_empty()) {
            bail!("track_required");
        }
        if project.mode == "expert" && project.bots.iter().filter(|b| b.role.as_deref() == Some("manager")).count() != 1 { bail!("expert project requires exactly one manager"); }
    }
    crate::config::checked_build_lease_ttl(cfg.build.lease_ttl_secs).map_err(anyhow::Error::msg)?;
    let mut seen_hosts: HashSet<&str> = HashSet::new();
    for h in &cfg.hosts {
        if let Some(raw) = &h.daemon_url {
            let url = reqwest::Url::parse(raw).map_err(|_| anyhow::anyhow!("invalid host daemon_url"))?;
            if !matches!(url.scheme(), "http" | "https") || url.host_str().is_none() || !url.username().is_empty() || url.password().is_some() || url.path() != "/" || url.query().is_some() || url.fragment().is_some() { bail!("invalid host daemon_url"); }
        }
        if h.name == LOCAL_HOST {
            bail!("`{LOCAL_HOST}` is reserved for this machine; remove the [[hosts]] entry named `{LOCAL_HOST}`");
        }
        if !valid_host_name(&h.name) {
            bail!("invalid host name `{}` (must match {})", h.name, crate::config::SLUG_NAME_RE);
        }
        if h.ssh.trim().is_empty() {
            bail!("host `{}` has an empty ssh target", h.name);
        }
        if h.herdr_session.trim().is_empty() {
            bail!("host `{}` has an empty herdr_session", h.name);
        }
        if let Some(why) = crate::config::host_target_problem(h.ssh.trim(), h.herdr_session.trim()) {
            bail!("host `{}`: {why}", h.name);
        }
        if let Some(why) = crate::config::ssh_opts_problem(&h.ssh_opts) {
            bail!("host `{}`: {why}", h.name);
        }
        if h.ssh_port == 0 {
            bail!("host `{}`: ssh_port must be 1..65535", h.name);
        }
        if !seen_hosts.insert(h.name.as_str()) {
            bail!("duplicate [[hosts]] entry named `{}`", h.name);
        }
    }
    if cfg.build.remote.ssh_port == 0 {
        bail!("[build.remote] ssh_port must be 1..65535");
    }
    for i in &cfg.identities {
        if !crate::config::valid_identity_name(&i.name) {
            bail!("invalid identity name `{}` (must match {})", i.name, crate::config::SLUG_NAME_RE);
        }
        if !crate::config::valid_kind(&i.kind) {
            bail!("invalid identity kind `{}` (must be {})", i.kind, crate::config::kinds_list());
        }
        crate::bot_input::check_env(&i.env).map_err(|e| anyhow::Error::msg(format!("identity `{}`: {e:?}", i.name)))?;
        crate::bot_input::check_args(&i.args).map_err(|e| anyhow::Error::msg(format!("identity `{}`: {e:?}", i.name)))?;
    }
    let mut seen_projects: HashSet<&str> = HashSet::new();
    let mut seen_bots: HashSet<&str> = HashSet::new();
    for p in &cfg.projects {
        if let Some(id) = p.id.as_deref() {
            if !valid_id(id) {
                bail!("invalid project id `{id}` for project `{}` (must match {})", p.label, ID_RE);
            }
            if !seen_projects.insert(id) {
                bail!("duplicate project id `{id}` (project `{}`); remove the copied `id` line so a new one is generated", p.label);
            }
        }
        if p.handed_off_to.as_deref().is_some_and(|h| h.trim().is_empty()) {
            bail!("project `{}` has an empty handed_off_to (remove the key to manage it here)", p.label);
        }
        let mut seen_names: HashSet<&str> = HashSet::new();
        for b in &p.bots {
            if let Some(id) = b.id.as_deref() {
                if !valid_id(id) {
                    bail!("invalid bot id `{id}` for bot `{}` in project `{}` (must match {})", b.name, p.label, ID_RE);
                }
                if !seen_bots.insert(id) {
                    bail!("duplicate bot id `{id}` (bot `{}` in project `{}`); remove the copied `id` line so a new one is generated", b.name, p.label);
                }
            }
            if !valid_bot_name(&b.name) {
                bail!("invalid bot name `{}` ({})", b.name, crate::config::BOT_NAME_RE);
            }
            if !seen_names.insert(b.name.as_str()) {
                bail!("duplicate bot name `{}` in project `{}`", b.name, p.label);
            }
            if !crate::config::valid_bot_kind(&b.kind) {
                bail!("invalid bot kind `{}` (must be {})", b.kind, crate::config::bot_kinds_list());
            }
            crate::bot_input::check_env(&b.env).map_err(|e| anyhow::Error::msg(format!("bot `{}`: {e:?}", b.name)))?;
            crate::bot_input::check_args(&b.args).map_err(|e| anyhow::Error::msg(format!("bot `{}`: {e:?}", b.name)))?;
            if let Some(idn) = b.identity.as_deref().filter(|s| !s.is_empty()) {
                let merged = crate::tools::merge_identities(&cfg.identities, &p.host, None);
                match merged.iter().map(|(i, _)| i).find(|i| i.name == idn) {
                    None if crate::tools::SHELL_IDENTITY_NAMES.contains(&idn) => {}
                    None if crate::tools::is_builtin_default_identity(&b.kind, idn) => {}
                    None => bail!("bot `{}` references unknown identity `{idn}`", b.name),
                    Some(i) if i.kind != b.kind => {
                        bail!("identity `{idn}` is for {} but bot `{}` is {}", i.kind, b.name, b.kind)
                    }
                    Some(_) => {}
                }
            }
        }
    }
    Ok(())
}

/// 統一 commit boundary（issue #73 reopen）：mutation 的「套用 → 純驗證 → DB-backed 大量軟刪閘門」在
/// **同一個 `PROJECTION` 臨界區內、寫入 TOML 之前**做完，全部過了才寫檔、才投影進 SQLite。
///
/// 取代「呼叫端先 `ConfigStore::update` 落盤、再另外呼叫 `project_config` 投影」那個兩段式：中間那個縫隙
/// 會讓一筆會被大量軟刪閘門擋下的修改先把 TOML 改壞（`config_written: true`），DB 卻沒套用——閘門本身
/// 需要 DB 快照才判得出來，以前只能等寫完檔、真正投影時才問。這裡在寫檔前用同一把 `PROJECTION` 鎖把
/// DB 快照查出來，交給 [`ConfigStore::update_guarded_at`] 的 `guard` 做同步比對；驗不過就直接回錯誤，
/// `next` 被丟掉、檔案與 DB 都不動。
///
/// 只給「這次呼叫本身就是一筆 mutation」的呼叫端用（目前是 API 的 Project／Bot 寫入端點）。
/// 沒有伴隨 mutation 的重投（啟動時的 `project_config_at_startup`、背景巡邏的定期 reproject）不走這裡：
/// 那些是把既有 config 套進 DB，不是「這次要不要寫」的判斷，繼續用 `project_config`。
#[track_caller]
pub fn update_and_project<'a, F, T>(
    store: &'a ConfigStore,
    pool: &'a SqlitePool,
    f: F,
) -> impl std::future::Future<Output = Result<T>> + Send + 'a
where
    F: FnOnce(&mut crate::config::ConfigFile) -> Result<T> + Send + 'a,
    T: Send + 'a,
{
    let at = Location::caller();
    async move { update_and_project_at(at, store, pool, f).await }
}

async fn update_and_project_at<F, T>(at: &'static Location<'static>, store: &ConfigStore, pool: &SqlitePool, f: F) -> Result<T>
where
    F: FnOnce(&mut crate::config::ConfigFile) -> Result<T>,
{
    let _g = PROJECTION.lock().await;
    let db_bots: Vec<db::Bot> =
        db::live_bots(pool).await?.into_iter().filter(|b| b.managed_by == "user").collect();
    let db_projects = db::live_projects(pool).await?;
    let owned = pool.load_owned().await?;
    let recent = recently_removed_bots(pool).await?;
    write_then_project(
        at,
        store,
        pool,
        move |cfg| {
            let out = f(cfg)?;
            for p in &mut cfg.projects { p.clear_invalid_deputy(); }
            Ok(out)
        },
        |next| {
            let (live_projects, live_bots) = live_ids(next);
            match bulk_removal_check(&db_bots, &db_projects, &live_projects, &live_bots, &owned, recent) {
                Ok(()) => Ok(()),
                Err(refused) => {
                    tracing::warn!(caller = %at, http = %crate::config_audit::http_caller(), "拒絕投影 config.toml；本次不執行軟刪：{}", refused.detail);
                    Err(anyhow::Error::new(refused))
                }
            }
        },
        |_| None,
        false,
    )
    .await
}

/// 把既有的檔案套進 DB（啟動）。
async fn project_file(at: &'static Location<'static>, store: &ConfigStore, pool: &SqlitePool, allow_bulk: bool) -> Result<()> {
    let db_bots: Vec<db::Bot> =
        db::live_bots(pool).await?.into_iter().filter(|b| b.managed_by == "user").collect();
    let db_projects = db::live_projects(pool).await?;
    let owned = pool.load_owned().await?;
    let recent = recently_removed_bots(pool).await?;
    write_then_project(
        at,
        store,
        pool,
        |_| Ok(()),
        |next| {
            let (live_projects, live_bots) = live_ids(next);
            implicit_gate(at, bulk_removal_check(&db_bots, &db_projects, &live_projects, &live_bots, &owned, recent), allow_bulk)
        },
        |_| None,
        allow_bulk,
    )
    .await
}

/// 啟動、一般更新與明確刪除共用（呼叫端拿著 `PROJECTION`）：套用＋正規化 → 判重與 `guard` → 落盤一次 → 投影，投影失敗就撤銷落盤。
/// 落盤前的拒絕不動檔案。補出的 id 先落盤才進 DB，所以中間當機時下次啟動照檔案投影就對齊。`allow` 從 `f` 的結果取出刪除授權。
async fn write_then_project<T>(
    at: &'static Location<'static>,
    store: &ConfigStore,
    pool: &SqlitePool,
    f: impl FnOnce(&mut crate::config::ConfigFile) -> Result<T>,
    guard: impl FnOnce(&crate::config::ConfigFile) -> Result<()>,
    allow: fn(&T) -> Option<&Deleting>,
    allow_bulk: bool,
) -> Result<T> {
    let written = store
        .change_at(
            at,
            |cfg| {
                let out = f(cfg)?;
                normalize(cfg);
                Ok(out)
            },
            |next| {
                ensure_distinct_locations(next)?;
                guard(next)
            },
        )
        .await;
    let (change, out) = match written {
        Ok(v) => v,
        Err(e) => {
            alert_on_refusal(pool, &e).await;
            return Err(e);
        }
    };
    if let Err(e) = project_rows(at, pool, change.next(), allow(&out), allow_bulk).await {
        match store.undo_at(at, change).await {
            Ok(()) => tracing::warn!(caller = %at, "投影失敗，config.toml 已退回這次寫入之前"),
            Err(restore) => {
                tracing::error!(caller = %at, error = %restore, "投影失敗，而且 config.toml 退不回去");
                return Err(e.context(format!("config rollback failed: {restore:#}")));
            }
        }
        return Err(e);
    }
    Ok(out)
}

/// 落盤的標準形：補 id、路徑取 `projected_path`、主機欄位去空白並補預設 session。
fn normalize(cfg: &mut crate::config::ConfigFile) {
    for h in &mut cfg.hosts {
        h.ssh = h.ssh.trim().to_string();
        h.herdr_session = match h.herdr_session.trim() {
            "" => crate::config::DEFAULT_HERDR_SESSION.to_string(),
            session => session.to_string(),
        };
    }
    for p in &mut cfg.projects {
        p.id.get_or_insert_with(db::ulid);
        p.path = projected_path(&p.host, &p.path);
        for b in &mut p.bots {
            b.id.get_or_insert_with(db::ulid);
        }
    }
}

/// 大量軟刪閘門 → 一個 SQLite 交易。`cfg` 已經正規化、判過重。
async fn project_rows(
    at: &'static Location<'static>,
    pool: &SqlitePool,
    cfg: &crate::config::ConfigFile,
    allow: Option<&Deleting>,
    allow_bulk: bool,
) -> Result<()> {
    let now = db::now();
    let live_projects: HashSet<String> = cfg.projects.iter().filter_map(|p| p.id.clone()).collect();
    let live_bots: HashSet<String> =
        cfg.projects.iter().flat_map(|p| p.bots.iter()).filter_map(|b| b.id.clone()).collect();

    if let Err(e) = guard_removals(at, pool, &live_projects, &live_bots, allow, allow_bulk).await {
        alert_on_refusal(pool, &e).await;
        return Err(e);
    }

    let removed_bots: Vec<db::Bot> =
        db::live_bots(pool).await?.into_iter().filter(|b| b.managed_by == "user" && !live_bots.contains(&b.id)).collect();
    let removed_projects: Vec<db::Project> =
        db::live_projects(pool).await?.into_iter().filter(|p| !live_projects.contains(&p.id)).collect();
    let mut tx = db::begin_write(pool).await?;
    vacate_locations(&mut tx, cfg, &removed_projects).await?;
    vacate_bot_names(&mut tx, cfg).await?;
    for (p_at, p) in cfg.projects.iter().enumerate() {
        let pid = p.id.clone().unwrap();
        for b in removed_bots.iter().filter(|b| b.project_id == pid) {
            retire_bot(&mut tx, at, b, &now).await?;
        }
        let role_policy_json = serde_json::to_string(&p.role_policy)?;
                sqlx::query(
            "INSERT INTO projects (id, path, label, host, position, handed_off_to, mode, role_policy_json, deputy_bot_id, deputy_after_sec, specialist_dispatch, created_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)
             ON CONFLICT(id) DO UPDATE SET path=excluded.path, label=excluded.label,
               host=excluded.host, position=excluded.position, handed_off_to=excluded.handed_off_to, mode=excluded.mode,
               role_policy_json=excluded.role_policy_json,
               deputy_bot_id=excluded.deputy_bot_id, deputy_after_sec=excluded.deputy_after_sec, specialist_dispatch=excluded.specialist_dispatch, deleted_at=NULL",
        )
        .bind(&pid)
        .bind(&p.path)
        .bind(&p.label)
        .bind(&p.host)
        .bind(p_at as i64)
        .bind(p.handed_off_to.as_deref().map(str::trim))
        .bind(&p.mode)
        .bind(&role_policy_json)
        .bind(p.deputy.as_ref().map(|d| d.bot_id.as_str()))
        .bind(p.deputy.as_ref().map(|d| d.after_sec as i64))
        .bind(p.specialist_dispatch)
        .bind(&now)
        .execute(&mut *tx)
        .await?;

        for (b_at, b) in p.bots.iter().enumerate() {
            let bid = b.id.clone().unwrap();
            let args_json = serde_json::to_string(&b.args)?;
            let env_json = serde_json::to_string(&b.env)?;
            let runtime_override_json = b.runtime_override.as_ref().map(serde_json::to_string).transpose()?;
            let token = new_token();
            sqlx::query(
                "INSERT INTO bots (id, project_id, name, kind, model, role, effort, fast, persona, args_json, autostart, inject_hooks, auto_approve, identity, env_json, herdr_session, position, manager_use, track, runtime_override_json, hook_token, created_at)
                 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
                 ON CONFLICT(id) DO UPDATE SET project_id=excluded.project_id, name=excluded.name, kind=excluded.kind,
                   model=excluded.model, role=excluded.role, effort=excluded.effort, fast=excluded.fast, persona=excluded.persona, args_json=excluded.args_json, autostart=excluded.autostart, inject_hooks=excluded.inject_hooks,
                   auto_approve=excluded.auto_approve, identity=excluded.identity, env_json=excluded.env_json, herdr_session=excluded.herdr_session, position=excluded.position, manager_use=excluded.manager_use,
                   track=excluded.track, runtime_override_json=excluded.runtime_override_json, deleted_at=NULL",
            )
            .bind(&bid)
            .bind(&pid)
            .bind(&b.name)
            .bind(&b.kind)
            .bind(b.model.as_deref().filter(|s| !s.trim().is_empty()).map(|m| crate::models::canonical_model(&b.kind, m.trim())))
            .bind(&b.role)
            .bind(crate::config::normalize_effort(&b.kind, b.effort.as_deref()).unwrap_or(None))
            .bind(b.fast as i64)
            .bind(b.persona.as_deref().filter(|s| !s.trim().is_empty()))
            .bind(&args_json)
            .bind(b.autostart as i64)
            .bind(b.inject_hooks as i64)
            .bind(b.auto_approve as i64)
            .bind(&b.identity)
            .bind(&env_json)
            .bind(&b.herdr_session)
            .bind(b_at as i64)
            .bind(b.manager_use as i64)
            .bind(b.track.as_deref().map(str::trim).filter(|s| !s.is_empty()))
            .bind(&runtime_override_json)
            .bind(&token)
            .bind(&now)
            .execute(&mut *tx)
            .await?;
            sqlx::query("INSERT INTO conversations (id, bot_id, created_at) VALUES (?,?,?) ON CONFLICT(bot_id) DO NOTHING")
                .bind(db::ulid())
                .bind(&bid)
                .bind(&now)
                .execute(&mut *tx)
                .await?;
        }
    }

    for b in removed_bots.iter().filter(|b| !live_projects.contains(&b.project_id)) {
        retire_bot(&mut tx, at, b, &now).await?;
    }
    for p in removed_projects {
        sqlx::query("UPDATE projects SET deleted_at=?, path=? WHERE id=?").bind(&now).bind(&p.path).bind(&p.id).execute(&mut *tx).await?;
    }
    tx.commit().await?;
    Ok(())
}

async fn retire_bot(tx: &mut sqlx::SqliteConnection, at: &'static Location<'static>, b: &db::Bot, now: &str) -> Result<()> {
    sqlx::query("UPDATE bots SET deleted_at=? WHERE id=?").bind(now).bind(&b.id).execute(tx).await?;
    tracing::info!(bot = %b.name, bot_id = %b.id, caller = %at, http = %crate::config_audit::http_caller(), "bot removed from config.toml; soft-deleted");
    Ok(())
}

/// 最終狀態真的有兩個專案在同一個 `(host, path)`：落盤與投影之前就拒絕並指名，不讓 SQLite 只回一句 UNIQUE。`cfg` 要先正規化。
fn ensure_distinct_locations(cfg: &crate::config::ConfigFile) -> Result<()> {
    let mut seen: HashMap<(&str, &str), &crate::config::ProjectCfg> = HashMap::new();
    for p in &cfg.projects {
        if let Some(first) = seen.insert((&p.host, &p.path), p) {
            let name = |p: &crate::config::ProjectCfg| format!("`{}`（{}）", p.label, p.id.as_deref().unwrap_or("沒有 id"));
            return Err(anyhow::Error::new(ConfigInvalid(format!(
                "專案 {} 與 {} 都在主機 `{}` 的 `{}`；把其中一個改到別的路徑或移除",
                name(first),
                name(p),
                p.host,
                p.path
            ))));
        }
    }
    Ok(())
}

/// `projects_host_path_live` 逐句檢查：位置有變與要移除的專案先讓出舊路徑，互換、輪換、同路徑換 id 才不會在中途相撞（#2264）。
/// 只動 `path`，`host` 與 `deleted_at` 的 trigger 看到的順序與值都不變；暫時值在同一交易內就被 upsert 或軟刪蓋掉。
async fn vacate_locations(tx: &mut sqlx::SqliteConnection, cfg: &crate::config::ConfigFile, removed: &[db::Project]) -> Result<()> {
    let moved = cfg.projects.iter().map(|p| (p.id.as_deref(), p.host.as_str(), p.path.as_str()));
    for (id, host, path) in moved.chain(removed.iter().map(|p| (Some(p.id.as_str()), "", ""))) {
        sqlx::query("UPDATE projects SET path=? WHERE id=? AND deleted_at IS NULL AND (host<>? OR path<>?)")
            .bind(format!("vacated:{}", db::ulid()))
            .bind(id)
            .bind(host)
            .bind(path)
            .execute(&mut *tx)
            .await?;
    }
    Ok(())
}

/// 名字有變的 bot 先讓出名字（#2272）：同專案互換、輪換時，後面那顆 upsert 會撞到還沒改名的舊列（`bots_name_project_live`）。
/// 暫名只在同一交易內存在，之後的 upsert 就蓋掉；沒有 trigger 監看 `bots.name`，也不經過 herdr 改名流程。
async fn vacate_bot_names(tx: &mut sqlx::SqliteConnection, cfg: &crate::config::ConfigFile) -> Result<()> {
    for b in cfg.projects.iter().flat_map(|p| p.bots.iter()) {
        let Some(id) = b.id.as_deref() else { continue };
        sqlx::query("UPDATE bots SET name=? WHERE id=? AND deleted_at IS NULL AND name<>?")
            .bind(format!("vacated:{}", db::ulid()))
            .bind(id)
            .bind(&b.name)
            .execute(&mut *tx)
            .await?;
    }
    Ok(())
}

/// Implicit projection may retire at most one user bot at a time; explicit DELETE has its own authorization.
const MAX_REMOVED_BOTS: usize = 1;
/// Projects retain the previous count limit. The ratio also catches large drops from larger configurations.
const MAX_REMOVED_PROJECTS: usize = 3;
/// A drop above thirty percent is suspicious; single-row changes are allowed by the ratio rule.
const MAX_REMOVED_RATIO: f64 = 0.30;
/// 真的要刪這麼多（人已確認）時，帶這個 env 重啟 daemon：只放行啟動那一次投影。
pub const ALLOW_BULK_ENV: &str = "AM_ALLOW_BULK_DELETE";

fn too_many(gone: usize, total: usize, max_removed: usize) -> bool {
    gone > max_removed || (gone > 1 && gone as f64 > total as f64 * MAX_REMOVED_RATIO)
}

fn some_names(names: &[String]) -> String {
    let head: Vec<&str> = names.iter().take(5).map(String::as_str).collect();
    if names.len() > head.len() {
        format!("{}…", head.join("、"))
    } else {
        head.join("、")
    }
}

fn refusal_with_guidance(mut refused: ProjectionRefused) -> ProjectionRefused {
    let hint = if !refused.supervisor_children.is_empty() {
        "補回 supervisor child 的設定列或先由人工確認處理；AM_ALLOW_BULK_DELETE 不會放行 supervisor child.".to_string()
    } else if refused.bot_limit_exceeded {
        "本次 bot 軟刪數超過隱式投影上限；請把漏掉的 bot 補回 config.toml 後重啟。確定要刪，就先補回 config.toml 再用網頁或 API 的刪除 bot（自帶授權，不經這道閘）；AM_ALLOW_BULK_DELETE 不會放行 bot 刪除.".to_string()
    } else {
        format!(
            "確認過真的要刪，就帶 {ALLOW_BULK_ENV}=1 重啟 daemon（只放行啟動時那一次投影，之後的重投照樣擋）。"
        )
    };
    refused.detail = format!(
        "拒絕投影 config.toml：{}。這通常是 daemon 開錯資料目錄或 config.toml 被外部改寫；\
         先確認 --config 與資料目錄（見 startup.rs）。{}",
        refused.detail, hint
    );
    refused
}

/// 「一次最多軟刪 1 顆」的計數窗口（issue #406）：只看單次投影的話，config 被連續改兩次、兩次投影各少 1 顆就繞過去了。
/// 窗口內已經軟刪過的 user bot（不論是投影還是刪除 API 刪的）都算進這一次的額度。
pub const REMOVAL_WINDOW_SECS: i64 = 60;

/// 窗口內軟刪的 user bot 數。直接讀 DB 的 `deleted_at`：跨重啟、跨呼叫端都是同一份帳，也不需要另外記。
async fn recently_removed_bots(pool: &SqlitePool) -> Result<usize> {
    let n: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM bots WHERE managed_by = 'user' AND deleted_at IS NOT NULL AND deleted_at >= ?")
        .bind(db::iso_in(-REMOVAL_WINDOW_SECS))
        .fetch_one(pool)
        .await?;
    Ok(n as usize)
}

/// 投影被擋下來＝有東西想刪 bot 而 daemon 沒照做：推 `ops_alert` 給巡檢，不能只留一行 log（issue #406）。
async fn alert_on_refusal(pool: &SqlitePool, e: &anyhow::Error) {
    let Some(r) = e.downcast_ref::<ProjectionRefused>() else { return };
    let reason = if r.supervisor_children.is_empty() { "projection_removal_refused" } else { "supervisor_bot_removal_refused" };
    let subject = if r.supervisor_children.is_empty() { r.bots.join("+") } else { r.supervisor_children.join("+") };
    pool.ops_alert(reason, &subject, &format!("{}（呼叫端：{}）", r.detail, crate::config_audit::http_caller())).await;
}

/// 大量軟刪閘門的純判斷（2026-09-14 事故）：`next` 的活列相對於 DB 快照，是不是「config 空了但 DB 還有列」
/// 或「一次少掉太多列」。不碰 DB／檔案，只比對兩份已經算好的集合——commit 前（`update_and_project`）與
/// 投影當下（`guard_removals`）共用同一份規則，兩邊差在「什麼時候問」，不是「怎麼判」。
fn bulk_removal_check(
    db_bots: &[db::Bot],
    db_projects: &[db::Project],
    live_projects: &HashSet<String>,
    live_bots: &HashSet<String>,
    owned: &Owned,
    recently_removed: usize,
) -> Result<(), ProjectionRefused> {
    let (gone_bots, gone_projects) = removals(db_bots, db_projects, live_projects, live_bots, None);
    let supervisor_children: Vec<String> =
        db_bots.iter().filter(|b| !live_bots.contains(&b.id) && owned.owns(b)).map(|b| b.name.clone()).collect();
    if gone_bots.is_empty() && gone_projects.is_empty() {
        return Ok(());
    }
    let empty_config = live_projects.is_empty();
    let bots_in_window = if gone_bots.is_empty() { 0 } else { gone_bots.len() + recently_removed };
    let bot_limit_exceeded = bots_in_window > MAX_REMOVED_BOTS;
    let bulk = too_many(bots_in_window, db_bots.len() + recently_removed, MAX_REMOVED_BOTS)
        || too_many(gone_projects.len(), db_projects.len(), MAX_REMOVED_PROJECTS);
    if !empty_config && !bulk && supervisor_children.is_empty() {
        return Ok(());
    }
    let why = if !supervisor_children.is_empty() {
        "config.toml 遺漏 AGM 的 bot"
    } else if empty_config {
        "config.toml 沒有任何專案"
    } else if recently_removed > 0 && gone_bots.len() <= MAX_REMOVED_BOTS {
        "前 60 秒內已經軟刪過 bot，這次又要再刪"
    } else {
        "一次少掉太多列"
    };
    Err(ProjectionRefused {
        detail: format!(
            "{why}，但 DB 裡有 {} 顆 bot／{} 個專案：會軟刪 {} 顆 bot（{}）與 {} 個專案（{}）；前 {REMOVAL_WINDOW_SECS} 秒內已軟刪 {recently_removed} 顆；AGM 的 bot：{}",
            db_bots.len(),
            db_projects.len(),
            gone_bots.len(),
            some_names(&gone_bots),
            gone_projects.len(),
            some_names(&gone_projects),
            some_names(&supervisor_children),
        ),
        bots: gone_bots,
        projects: gone_projects,
        supervisor_children,
        bot_limit_exceeded,
    })
}

/// 大量軟刪的閘門（2026-09-14 事故）：第二顆 daemon 用 /tmp 的空 config 開到正式 DB，
/// 8 秒內把 15 顆 bot、6 個專案標成 `deleted_at`。DB 的活列＝上一次投影的結果，所以
/// 「config 空了但 DB 還有列」必然是拿錯 config／被換掉的檔案，不是使用者剛刪完——
/// 真的刪走的是刪除 API，那條路自己帶授權（`project_config_after_delete`）。
async fn guard_removals(
    at: &'static Location<'static>,
    pool: &SqlitePool,
    live_projects: &HashSet<String>,
    live_bots: &HashSet<String>,
    allow: Option<&Deleting>,
    allow_bulk: bool,
) -> Result<()> {
    let db_bots: Vec<db::Bot> =
        db::live_bots(pool).await?.into_iter().filter(|b| b.managed_by == "user").collect();
    let db_projects = db::live_projects(pool).await?;

    if let Some(allow) = allow {
        let (gone_bots, gone_projects) = removals(&db_bots, &db_projects, live_projects, live_bots, Some(allow));
        if gone_bots.is_empty() && gone_projects.is_empty() {
            return Ok(());
        }
        let detail = format!(
            "投影時發現授權以外的 removals：{} 顆 bot（{}）與 {} 個專案（{}）",
            gone_bots.len(),
            some_names(&gone_bots),
            gone_projects.len(),
            some_names(&gone_projects),
        );
        tracing::error!("{detail}");
        return Err(anyhow::Error::new(DeleteRefused(detail)));
    }

    let owned = pool.load_owned().await?;
    let recent = recently_removed_bots(pool).await?;
    implicit_gate(at, bulk_removal_check(&db_bots, &db_projects, live_projects, live_bots, &owned, recent), allow_bulk)
}

fn implicit_gate(at: &'static Location<'static>, verdict: Result<(), ProjectionRefused>, allow_bulk: bool) -> Result<()> {
    match verdict {
        Ok(()) => Ok(()),
        Err(refused) if allow_bulk && refused.supervisor_children.is_empty() && !refused.bot_limit_exceeded => {
            tracing::warn!("{ALLOW_BULK_ENV}=1：照使用者確認的做大量軟刪（{}）", refused.detail);
            Ok(())
        }
        Err(refused) => {
            tracing::warn!(caller = %at, http = %crate::config_audit::http_caller(), "拒絕投影 config.toml；本次不執行軟刪：{}", refused.detail);
            Err(anyhow::Error::new(refusal_with_guidance(refused)))
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    async fn projection_error(project_id: &str, bot_id: &str) -> String {
        let dir = crate::testing::track(std::env::temp_dir().join(format!("am-projection-id-{}", db::ulid())));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("config.toml");
        let text = format!(
            "[server]\nlisten = '127.0.0.1:7788'\n\n[[projects]]\nid = '{project_id}'\npath = '/tmp'\nlabel = 'demo'\nhost = 'remote'\n\n[[projects.bots]]\nid = '{bot_id}'\nname = 'worker'\nkind = 'claude'\n"
        );
        std::fs::write(&path, text).unwrap();
        let store = crate::runners::app_ports_p2::load_config(path).await.unwrap();
        let pool = crate::app_ports_p1::open(&dir.join("db.sqlite3")).await.unwrap();
        let error = project_config(&store, &pool).await.unwrap_err().to_string();
        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
        error
    }

    /// issue #73：會被投影擋下的修改，**連 config.toml 都不准動**。
    ///
    /// 以前的順序是「寫檔 → 投影 → 投影拒絕 → 回錯誤」：API 是回了錯沒錯，但現場已經被改掉，
    /// daemon 下次啟動才爆，而且爆在一個使用者沒同意過的狀態上。
    #[tokio::test]
    async fn a_mutation_the_projection_would_reject_leaves_the_file_and_the_db_untouched() {
        let dir = crate::testing::track(std::env::temp_dir().join(format!("am-cfg-validate-{}", db::ulid())));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("config.toml");
        std::fs::write(
            &path,
            "[server]\nlisten = '127.0.0.1:7788'\n\n             [[identities]]\nname = 'work'\nkind = 'claude'\n\n             [[projects]]\nid = 'p1'\npath = '/tmp'\nlabel = 'demo'\nhost = 'remote'\n\n             [[projects.bots]]\nid = 'b1'\nname = 'worker'\nkind = 'claude'\nidentity = 'work'\n",
        )
        .unwrap();
        let store = crate::runners::app_ports_p2::load_config(path.clone()).await.unwrap();
        let pool = crate::app_ports_p1::open(&dir.join("db.sqlite3")).await.unwrap();
        project_config(&store, &pool).await.unwrap();

        let before_text = std::fs::read_to_string(&path).unwrap();
        let before_cfg = store.get().await;
        let before_bots: Vec<(String, String)> =
            sqlx::query_as("SELECT id, kind FROM bots ORDER BY rowid").fetch_all(&pool).await.unwrap();
        assert_eq!(before_bots.len(), 1, "投影過了，DB 有那顆 bot");

        let cases: Vec<(&str, Box<dyn Fn(&mut crate::config::ConfigFile)>)> = vec![
            (
                "unknown identity",
                Box::new(|cfg: &mut crate::config::ConfigFile| {
                    cfg.projects[0].bots[0].identity = Some("nobody".into());
                }),
            ),
            (
                "kind mismatch",
                Box::new(|cfg: &mut crate::config::ConfigFile| {
                    cfg.projects[0].bots[0].kind = "codex".into();
                }),
            ),
            (
                "invalid bot name",
                Box::new(|cfg: &mut crate::config::ConfigFile| {
                    cfg.projects[0].bots[0].name = "not@valid".into();
                }),
            ),
        ];
        for (what, mutate) in cases {
            let err = store
                .update(|cfg| {
                    mutate(cfg);
                    Ok(())
                })
                .await
                .expect_err(&format!("{what} 應該被擋下來"))
                .to_string();
            assert!(err.contains("config.toml 未變更"), "{what}: 錯誤要說清楚什麼都沒動：{err}");
            assert_eq!(std::fs::read_to_string(&path).unwrap(), before_text, "{what}: 檔案被動過了");
            assert_eq!(store.get().await, before_cfg, "{what}: 記憶體裡那份也不能變");
        }

        let after_bots: Vec<(String, String)> =
            sqlx::query_as("SELECT id, kind FROM bots ORDER BY rowid").fetch_all(&pool).await.unwrap();
        assert_eq!(after_bots, before_bots, "DB 不該被動到");
        store.update(|cfg| { cfg.projects[0].label = "renamed".into(); Ok(()) }).await.expect("合法的改動要過");
        assert!(std::fs::read_to_string(&path).unwrap().contains("renamed"), "合法的改動要真的落盤");

        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// issue #506：`[[hosts]]` 以前一條都沒驗。`create_host` 擋的四件事只擋得住 API，
    /// 手改 TOML 全部放行，而 `name = "local"` 會讓 `hosts::apply_config` 把本機那顆
    /// `HostConn` 換成 `HostConn::remote`（socket 指到沒人在聽的 `<instance>/local.sock`、
    /// `is_local()` 翻面），開機時就發生，log 只留一行 `host configured`。
    #[test]
    fn hand_edited_hosts_are_validated_like_the_api_validates_them() {
        use crate::config::{ConfigFile, HostCfg};
        let host = |name: &str, ssh: &str| HostCfg { name: name.into(), ssh: ssh.into(), herdr_session: "agents-manager".into(), ..Default::default() };
        let with = |hosts: Vec<HostCfg>| ConfigFile { hosts, ..Default::default() };
        let blank_session = |s: &str| HostCfg { daemon_url: None, herdr_session: s.into(), ..host("mac_builder", "me@10.0.0.2") };

        validate(&with(vec![host("mac_builder", "me@10.0.0.2")])).expect("一台正常的遠端要過");
        validate(&with(vec![host("mac_builder", " me@10.0.0.2 ")])).expect("空白是正規化的事，不是拒絕的事");

        for (what, cfg, needle) in [
            ("保留字 local", with(vec![host("local", "me@10.0.0.2")]), "reserved"),
            ("名字不合 slug", with(vec![host("MAC_BUILDER", "me@10.0.0.2")]), "invalid host name"),
            ("名字帶斜線（會進檔名與 launchd label）", with(vec![host("a/b", "me@10.0.0.2")]), "invalid host name"),
            ("空的 ssh", with(vec![host("mac_builder", "   ")]), "empty ssh target"),
            ("同名兩列", with(vec![host("mac_builder", "a@1"), host("mac_builder", "b@2")]), "duplicate"),
            ("空的 herdr_session", with(vec![blank_session("")]), "empty herdr_session"),
            ("herdr_session 只有空白", with(vec![blank_session("  ")]), "empty herdr_session"),
            ("ssh 以 - 開頭（會被 ssh 當成選項）", with(vec![host("mac_builder", "-oProxyCommand=true")]), "ssh target"),
            ("ssh 帶空白", with(vec![host("mac_builder", "me@host extra")]), "ssh target"),
            ("herdr_session 帶斜線（會進遠端路徑）", with(vec![blank_session("../../x")]), "herdr_session"),
            ("herdr_session 帶引號（會進 plist）", with(vec![blank_session("a\"b")]), "herdr_session"),
            ("ssh_opts 帶 ProxyCommand（會在本機執行）", with(vec![HostCfg { daemon_url: None, ssh_opts: vec!["-o".into(), "ProxyCommand=true".into()], ..host("mac_builder", "me@10.0.0.2") }]), "ssh_opts"),
        ] {
            let err = validate(&cfg).expect_err(what).to_string();
            assert!(err.contains(needle), "{what}: {err}");
            assert!(err.contains("config.toml 未變更"), "{what}: 要是 ConfigInvalid（不是上游壞掉）：{err}");
        }
    }

    /// #1351：id 與 bot 名字不能重複。以前兩列同 id 會靜默合成一顆（後面那列蓋掉前面那列），同專案同名的會在投影途中
    /// 才撞唯一索引（前面幾列已經寫進 DB）。只擋手改的檔；沒有 id 的列不算重複（投影會各補一個新的）。
    #[test]
    fn duplicate_ids_and_names_are_refused_before_they_merge_into_one_row() {
        fn bot(id: Option<&str>, name: &str) -> crate::config::BotCfg {
            crate::config::BotCfg { role: None, manager_use: true, track: None, runtime_override: None, fork_from: None,
                id: id.map(str::to_string),
                name: name.into(),
                kind: "claude".into(),
                model: None,
                effort: None,
                fast: false,
                persona: None,
                args: vec![],
                autostart: false,
                inject_hooks: true,
                auto_approve: true,
                identity: None,
                env: Default::default(),
                herdr_session: None,
                create_request_id: None,
                create_fingerprint: None,
                ..Default::default()
            }
        }
        fn proj(id: Option<&str>, label: &str, bots: Vec<crate::config::BotCfg>) -> crate::config::ProjectCfg {
            crate::config::ProjectCfg { mode: "parent_child".into(), role_policy: Default::default(), deputy: None, specialist_dispatch: true,
                id: id.map(str::to_string),
                path: "/tmp".into(),
                label: label.into(),
                host: "local".into(),
                bots,
                handed_off_to: None,
            }
        }
        let with = |projects: Vec<crate::config::ProjectCfg>| crate::config::ConfigFile { projects, ..Default::default() };

        validate(&with(vec![proj(Some("p1"), "a", vec![bot(Some("b1"), "worker")]), proj(Some("p2"), "b", vec![bot(Some("b2"), "worker")])]))
            .expect("不同專案各有一顆同名的 worker（id 不同）要過");
        validate(&with(vec![proj(Some("p1"), "a", vec![bot(None, "one"), bot(None, "two")])])).expect("沒有 id 的兩顆不同名要過");

        for (what, cfg, needle) in [
            ("兩個專案同 id", with(vec![proj(Some("p1"), "a", vec![]), proj(Some("p1"), "b", vec![])]), "duplicate project id"),
            (
                "同一專案兩顆 bot 同 id",
                with(vec![proj(Some("p1"), "a", vec![bot(Some("b1"), "one"), bot(Some("b1"), "two")])]),
                "duplicate bot id",
            ),
            (
                "不同專案各一顆 bot 同 id",
                with(vec![proj(Some("p1"), "a", vec![bot(Some("b1"), "one")]), proj(Some("p2"), "b", vec![bot(Some("b1"), "two")])]),
                "duplicate bot id",
            ),
            (
                "同一專案兩顆 bot 同名（id 不同）",
                with(vec![proj(Some("p1"), "a", vec![bot(Some("b1"), "worker"), bot(Some("b2"), "worker")])]),
                "duplicate bot name",
            ),
        ] {
            let err = validate(&cfg).expect_err(what).to_string();
            assert!(err.contains(needle), "{what}: {err}");
            assert!(err.contains("config.toml 未變更"), "{what}: 要是 ConfigInvalid（不是上游壞掉）：{err}");
        }
    }

    /// 同一條規則在**開機**那一次投影也要生效：手改成 `name = "local"` 的設定檔不該安靜地跑起來。
    #[tokio::test]
    async fn a_host_named_local_refuses_to_project_instead_of_hijacking_the_local_host() {
        let dir = crate::testing::track(std::env::temp_dir().join(format!("am-hosts-local-{}", db::ulid())));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("config.toml");
        let text = "[server]\nlisten = '127.0.0.1:7788'\n\n[[hosts]]\nname = 'local'\nssh = 'me@10.0.0.2'\n";
        std::fs::write(&path, text).unwrap();
        let store = crate::runners::app_ports_p2::load_config(path.clone()).await.unwrap();
        let pool = crate::app_ports_p1::open(&dir.join("db.sqlite3")).await.unwrap();

        let err = project_config_at_startup(&store, &pool, false).await.unwrap_err().to_string();
        assert!(err.contains("reserved"), "{err}");
        assert_eq!(std::fs::read_to_string(&path).unwrap(), text, "拒絕時檔案一個字都不能動");

        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// 手改 `config.toml` 寫進 `ssh = '-oProxyCommand=…'`：開機投影拒絕、檔案不動（跟 `name = "local"` 同一條語意）。
    #[tokio::test]
    async fn a_hand_edited_option_looking_ssh_target_refuses_to_project() {
        let dir = crate::testing::track(std::env::temp_dir().join(format!("am-hosts-opt-{}", db::ulid())));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("config.toml");
        let text = "[server]\nlisten = '127.0.0.1:7788'\n\n[[hosts]]\nname = 'mac_builder'\nssh = '-oProxyCommand=true'\n";
        std::fs::write(&path, text).unwrap();
        let store = crate::runners::app_ports_p2::load_config(path.clone()).await.unwrap();
        let pool = crate::app_ports_p1::open(&dir.join("db.sqlite3")).await.unwrap();

        let err = project_config_at_startup(&store, &pool, false).await.unwrap_err().to_string();
        assert!(err.contains("ssh target"), "{err}");
        assert_eq!(std::fs::read_to_string(&path).unwrap(), text, "拒絕時檔案一個字都不能動");

        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// i92b review：前後空白與空的 `herdr_session` 不擋開機，但也不能原樣留著——
    /// `ssh " me@host "` 會原樣帶到 ssh 指令上。跟補 id／canonical path 同一條路，正規化後寫回。
    #[tokio::test]
    async fn host_ssh_and_session_are_trimmed_back_into_the_file() {
        let dir = crate::testing::track(std::env::temp_dir().join(format!("am-hosts-trim-{}", db::ulid())));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("config.toml");
        std::fs::write(
            &path,
            "[server]\nlisten = '127.0.0.1:7788'\n\n[[hosts]]\nname = 'mac_builder'\nssh = '  me@10.0.0.2  '\nherdr_session = '  '\n",
        )
        .unwrap();
        let store = crate::runners::app_ports_p2::load_config(path.clone()).await.unwrap();
        let pool = crate::app_ports_p1::open(&dir.join("db.sqlite3")).await.unwrap();

        project_config_at_startup(&store, &pool, false).await.expect("空白不該擋開機");

        let cfg = store.get().await;
        assert_eq!(cfg.hosts[0].ssh, "me@10.0.0.2");
        assert_eq!(cfg.hosts[0].herdr_session, crate::config::DEFAULT_HERDR_SESSION, "空的 session 補回預設");
        let text = std::fs::read_to_string(&path).unwrap();
        assert!(text.contains("ssh = \"me@10.0.0.2\""), "要真的寫回檔案：{text}");

        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    fn config_text(bots: &[&str]) -> String {
        let mut text = String::from(
            "[server]\nlisten = '127.0.0.1:7788'\n\n[[projects]]\nid = 'p1'\npath = '/tmp'\nlabel = 'demo'\nhost = 'remote'\n",
        );
        for b in bots {
            text.push_str(&format!("\n[[projects.bots]]\nid = '{b}'\nname = '{b}'\nkind = 'claude'\n"));
        }
        text
    }

    async fn project_text(path: &std::path::Path, pool: &SqlitePool, text: &str) -> Result<()> {
        std::fs::write(path, text).unwrap();
        project_config(&crate::runners::app_ports_p2::load_config(path.to_path_buf()).await.unwrap(), pool).await
    }

    #[tokio::test]
    async fn projection_canonicalizes_retired_config_models_but_preserves_explicit_versions() {
        let dir = crate::testing::track(std::env::temp_dir().join(format!("am-projection-models-{}", db::ulid())));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("config.toml");
        let text = "[server]\nlisten='127.0.0.1:7788'\n[[projects]]\nid='p1'\npath='/tmp'\nlabel='p'\nhost='local'\n[[projects.bots]]\nid='c'\nname='c'\nkind='codex'\nmodel='gpt-5.6-luna'\n[[projects.bots]]\nid='a'\nname='a'\nkind='claude'\nmodel='claude-opus-4-1'\n[[projects.bots]]\nid='alias'\nname='alias'\nkind='claude'\nmodel='opus'\n";
        let pool = crate::app_ports_p1::open(&dir.join("db.sqlite3")).await.unwrap();
        project_text(&path, &pool, text).await.unwrap();
        let models: Vec<(String, Option<String>)> = sqlx::query_as("SELECT id,model FROM bots ORDER BY id").fetch_all(&pool).await.unwrap();
        assert_eq!(models, vec![("a".into(), Some("claude-opus-4-1".into())), ("alias".into(), Some("claude-opus-5-5".into())), ("c".into(), Some("gpt-6-luna".into()))]);
        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// review 2026-09-16 core 6：跨主機同名、不同 kind 的身份。API 分主機放行並寫進 config，投影卻只看名字、
    /// 拿到本機那份 claude 判成 kind 不符——之後每支寫設定的 API 都 502，重啟時 daemon 起不來。
    #[tokio::test]
    async fn an_identity_name_is_resolved_on_the_bots_own_host() {
        let dir = crate::testing::track(std::env::temp_dir().join(format!("am-projection-identity-{}", db::ulid())));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("config.toml");
        let text = |bot_kind: &str| {
            format!(
                "[server]\nlisten = '127.0.0.1:7788'\n\n\
                 [[identities]]\nname = 'work'\nkind = 'claude'\n\n\
                 [[identities]]\nname = 'work'\nkind = 'codex'\nhost = 'mac_builder'\n\n\
                 [[projects]]\nid = 'p1'\npath = '/Users/me/wt'\nlabel = 'wt'\nhost = 'mac_builder'\n\n\
                 [[projects.bots]]\nid = 'b1'\nname = 'worker'\nkind = '{bot_kind}'\nidentity = 'work'\n"
            )
        };
        std::fs::write(&path, text("codex")).unwrap();
        let store = crate::runners::app_ports_p2::load_config(path.clone()).await.unwrap();
        let pool = crate::app_ports_p1::open(&dir.join("db.sqlite3")).await.unwrap();
        project_config(&store, &pool).await.expect("mac_builder 的 work 是 codex，跟 bot 一致");

        std::fs::write(&path, text("claude")).unwrap();
        let err = project_config(&store, &pool).await.unwrap_err().to_string();
        assert!(err.contains("is for codex"), "{err}");
        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// 2026-09-14：第二顆 daemon 用 /tmp 的空 config 開到正式 DB，曾經軟刪 15 顆 bot／6 個專案。
    #[tokio::test]
    async fn bulk_override_never_bypasses_the_bot_count_limit() {
        let dir = crate::testing::track(std::env::temp_dir().join(format!("am-projection-bulk-{}", db::ulid())));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("config.toml");
        let pool = crate::app_ports_p1::open(&dir.join("db.sqlite3")).await.unwrap();

        project_text(&path, &pool, &config_text(&["b1", "b2", "b3", "b4"])).await.unwrap();
        assert_eq!(db::live_bots(&pool).await.unwrap().len(), 4);

        let err = project_text(&path, &pool, "[server]\nlisten = '127.0.0.1:7788'\n")
            .await
            .unwrap_err()
            .to_string();
        assert!(err.contains("拒絕投影"), "{err}");
        assert_eq!(db::live_bots(&pool).await.unwrap().len(), 4, "拒絕投影時一列都不能動");
        assert_eq!(db::live_projects(&pool).await.unwrap().len(), 1);

        let err = project_config_at_startup(&crate::runners::app_ports_p2::load_config(path.clone()).await.unwrap(), &pool, true)
            .await
            .unwrap_err()
            .to_string();
        assert!(err.contains("不會放行 bot 刪除"), "{err}");
        assert_eq!(db::live_bots(&pool).await.unwrap().len(), 4);
        assert_eq!(db::live_projects(&pool).await.unwrap().len(), 1);

        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// 只有精確的 `1` 放行（原本 `bulk_delete_allowed_by_env` 的判斷，拆成吃值的純函式後由這裡驗）。
    #[test]
    fn only_the_exact_value_1_allows_a_bulk_delete() {
        assert!(bulk_delete_allowed(Some("1")));
        for v in [None, Some(""), Some("0"), Some("true"), Some(" 1"), Some("11")] {
            assert!(!bulk_delete_allowed(v), "{v:?}");
        }
    }

    /// `AM_ALLOW_BULK_DELETE=1` 只放行啟動那一次的空 config（單 bot）；runtime 重投照樣要擋。
    #[tokio::test]
    async fn the_bulk_allowance_does_not_outlive_the_startup_projection() {
        let dir = crate::testing::track(std::env::temp_dir().join(format!("am-projection-once-{}", db::ulid())));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("config.toml");
        let pool = crate::app_ports_p1::open(&dir.join("db.sqlite3")).await.unwrap();
        std::fs::write(&path, config_text(&["b1"])).unwrap();
        let store = crate::runners::app_ports_p2::load_config(path.clone()).await.unwrap();
        project_config(&store, &pool).await.unwrap();

        std::fs::write(&path, "[server]\nlisten = '127.0.0.1:7788'\n").unwrap();
        let store = crate::runners::app_ports_p2::load_config(path.clone()).await.unwrap();
        let started = project_config_at_startup(&store, &pool, true).await;
        started.unwrap();
        assert_eq!(db::live_bots(&pool).await.unwrap().len(), 0);

        std::fs::write(&path, config_text(&["b1"])).unwrap();
        project_config_at_startup(&crate::runners::app_ports_p2::load_config(path.clone()).await.unwrap(), &pool, false).await.unwrap();
        std::fs::write(&path, "[server]\nlisten = '127.0.0.1:7788'\n").unwrap();
        store.update(|_| Ok(())).await.unwrap();
        let out = project_config(&store, &pool).await;
        let err = out.unwrap_err().to_string();
        assert!(err.contains("拒絕投影") && err.contains("重啟 daemon"), "{err}");
        assert_eq!(db::live_projects(&pool).await.unwrap().len(), 1, "一列都不能動");
        assert_eq!(db::live_bots(&pool).await.unwrap().len(), 1, "一列都不能動");

        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// runtime 也要擋：外面把 TOML 換掉／清空，`ConfigStore::update` 每次都重讀，
    /// 再由 API／總管觸發重投——不擋的話事故路徑只是換個入口（sol 複審 2026-09-14）。
    #[tokio::test]
    async fn a_config_swapped_under_a_running_daemon_is_refused() {
        let dir = crate::testing::track(std::env::temp_dir().join(format!("am-projection-reload-{}", db::ulid())));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("config.toml");
        let pool = crate::app_ports_p1::open(&dir.join("db.sqlite3")).await.unwrap();

        std::fs::write(&path, config_text(&["b1", "b2", "b3", "b4"])).unwrap();
        let store = crate::runners::app_ports_p2::load_config(path.clone()).await.unwrap();
        project_config(&store, &pool).await.unwrap();

        std::fs::write(&path, "[server]\nlisten = '127.0.0.1:7788'\n").unwrap();
        store.update(|_| Ok(())).await.unwrap();
        let err = project_config(&store, &pool).await.unwrap_err().to_string();
        assert!(err.contains("拒絕投影"), "{err}");
        assert_eq!(db::live_bots(&pool).await.unwrap().len(), 4, "一列都不能動");

        let err = delete_from_config(&store, &pool, DeleteTarget::Bot("b1")).await.unwrap_err();
        assert!(err.downcast_ref::<NotInConfig>().is_some(), "{err}");
        assert_eq!(db::live_bots(&pool).await.unwrap().len(), 4, "一列都不能動");

        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// issue #73 reopen：`update_and_project` 把 DB-backed 的大量軟刪閘門搬到落盤之前。以前只有
    /// `project_rows`（投影當下）會問，這裡驗的是「commit 之前就先問」這件事本身——`f` 只是把 bot 列表
    /// 換成一份會踩到閘門的（相對 DB 少了 3 顆），不代表任何一支真的存在的 API：目的是釘住
    /// `ConfigStore::update_guarded_at` 的 `guard` 真的接在寫檔前，不是形式上傳進去卻沒生效。
    #[tokio::test]
    async fn update_and_project_refuses_a_bulk_removal_before_writing() {
        let dir = crate::testing::track(std::env::temp_dir().join(format!("am-uap-refuse-{}", db::ulid())));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("config.toml");
        let pool = crate::app_ports_p1::open(&dir.join("db.sqlite3")).await.unwrap();
        project_text(&path, &pool, &config_text(&["b1", "b2", "b3", "b4"])).await.unwrap();
        let store = crate::runners::app_ports_p2::load_config(path.clone()).await.unwrap();

        let before_text = std::fs::read_to_string(&path).unwrap();
        let err = update_and_project(&store, &pool, |cfg| {
            cfg.projects[0].bots.truncate(1);
            Ok(())
        })
        .await
        .unwrap_err();
        assert!(err.downcast_ref::<ProjectionRefused>().is_some(), "{err}");
        assert_eq!(std::fs::read_to_string(&path).unwrap(), before_text, "TOML 一個字都不能動");
        assert_eq!(store.get().await.projects[0].bots.len(), 4, "記憶體裡那份也不能變");
        assert_eq!(db::live_bots(&pool).await.unwrap().len(), 4, "DB 不該被動到");

        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    #[tokio::test]
    async fn refuses_two_missing_bots_even_when_the_ratio_is_below_thirty_percent() {
        let dir = crate::testing::track(std::env::temp_dir().join(format!("am-projection-two-missing-{}", db::ulid())));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("config.toml");
        let pool = crate::app_ports_p1::open(&dir.join("db.sqlite3")).await.unwrap();
        let all = ["b1", "b2", "b3", "b4", "b5", "b6", "b7", "b8", "b9", "b10"];
        project_text(&path, &pool, &config_text(&all)).await.unwrap();

        let err = project_text(&path, &pool, &config_text(&all[..8])).await.unwrap_err().to_string();
        assert!(err.contains("拒絕投影") && err.contains("2 顆 bot"), "{err}");
        assert_eq!(db::live_bots(&pool).await.unwrap().len(), 10, "一次少兩顆也不可軟刪");

        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    #[tokio::test]
    async fn refuses_to_soft_delete_a_supervisor_child_even_with_startup_bulk_override() {
        let dir = crate::testing::track(std::env::temp_dir().join(format!("am-projection-supervisor-child-{}", db::ulid())));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("config.toml");
        let pool = crate::app_ports_p1::open(&dir.join("db.sqlite3")).await.unwrap();
        project_text(&path, &pool, &config_text(&["supervisor", "build"])).await.unwrap();
        sqlx::query("UPDATE bots SET parent_bot_id = 'supervisor' WHERE id = 'build'").execute(&pool).await.unwrap();
        sqlx::query("INSERT INTO supervisors (id, bot_id, created_at, updated_at) VALUES ('sup', 'supervisor', 't', 't')")
            .execute(&pool)
            .await
            .unwrap();

        std::fs::write(&path, config_text(&["supervisor"])).unwrap();
        let store = crate::runners::app_ports_p2::load_config(path.clone()).await.unwrap();
        let err = project_config_at_startup(&store, &pool, true).await.unwrap_err().to_string();
        assert!(err.contains("supervisor child") && err.contains("build"), "{err}");
        assert_eq!(db::live_bots(&pool).await.unwrap().len(), 2, "明確 bulk override 也不能刪 supervisor child");

        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// 正常路徑不變：小改動一樣寫檔、一樣投影（`update_and_project` 不是把 Project／Bot mutation
    /// 整條路堵死，只是把 guard 提前到落盤前）。
    #[tokio::test]
    async fn update_and_project_writes_and_projects_a_legitimate_change() {
        let dir = crate::testing::track(std::env::temp_dir().join(format!("am-uap-ok-{}", db::ulid())));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("config.toml");
        let pool = crate::app_ports_p1::open(&dir.join("db.sqlite3")).await.unwrap();
        project_text(&path, &pool, &config_text(&["b1", "b2"])).await.unwrap();
        let store = crate::runners::app_ports_p2::load_config(path.clone()).await.unwrap();

        update_and_project(&store, &pool, |cfg| {
            cfg.projects[0].label = "renamed".into();
            Ok(())
        })
        .await
        .unwrap();
        assert!(std::fs::read_to_string(&path).unwrap().contains("renamed"), "合法的改動要真的落盤");
        let projects = db::live_projects(&pool).await.unwrap();
        assert_eq!(projects[0].label, "renamed", "也要真的投影進 DB");

        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// 外部手改 config.toml（記憶體還是舊的）之後，下一次投影失敗：退回不能把那次手改蓋掉。
    /// 以前快照在重讀磁碟之前取，`restore_config` 寫回的是舊記憶體，手改的內容整段消失（交易範圍）。
    #[tokio::test]
    async fn a_rollback_keeps_an_external_edit_made_before_the_failed_projection() {
        let dir = crate::testing::track(std::env::temp_dir().join(format!("am-uap-external-{}", db::ulid())));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("config.toml");
        let pool = crate::app_ports_p1::open(&dir.join("db.sqlite3")).await.unwrap();
        project_text(&path, &pool, &config_text(&["alfa"])).await.unwrap();
        sqlx::query(
            "INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, managed_by, created_at)
             VALUES ('child-review','p1','review','claude','[]',0,1,'tok','child',?)",
        )
        .bind(db::now())
        .execute(&pool)
        .await
        .unwrap();
        let store = crate::runners::app_ports_p2::load_config(path.clone()).await.unwrap();

        let edited = config_text(&["alfa"])
            .replacen("[server]\nlisten = '127.0.0.1:7788'\n", "[server]\nlisten = '127.0.0.1:7788'\nherdr_session = 'hand-edited'\n", 1)
            .replacen("name = 'alfa'", "name = 'bad@name'", 1);
        std::fs::write(&path, &edited).unwrap();

        let err = update_and_project(&store, &pool, |cfg| {
            cfg.projects[0].bots[0].name = "alfa".into();
            let mut bot = cfg.projects[0].bots[0].clone();
            bot.id = Some("user-review".into());
            bot.name = "review".into();
            cfg.projects[0].bots.push(bot);
            Ok(())
        })
        .await
        .unwrap_err();
        assert!(err.to_string().contains("UNIQUE"), "{err}");
        let restored = std::fs::read_to_string(&path).unwrap();
        assert!(restored.contains("hand-edited"), "投影失敗的退回不能把使用者的手改蓋掉");
        assert!(restored.contains("bad@name"), "rollback 要能還原原本語意不合法的外部設定");
        let in_memory = store.get().await;
        assert_eq!(in_memory.server.herdr_session, "hand-edited", "記憶體也要是手改後的內容");
        assert_eq!(in_memory.projects[0].bots[0].name, "bad@name", "記憶體要回到更新前快照");

        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    type Located = (&'static str, &'static str, &'static str);

    struct Placement {
        dir: std::path::PathBuf,
        config: std::path::PathBuf,
        pool: SqlitePool,
    }

    impl Placement {
        async fn new(before: &[Located]) -> Self {
            let dir = crate::testing::scratch_dir("projection-order");
            let pool = crate::app_ports_p1::open(&dir.join("db.sqlite3")).await.unwrap();
            let this = Self { config: dir.join("config.toml"), dir, pool };
            project_text(&this.config, &this.pool, &this.text(before)).await.unwrap();
            assert_eq!(this.live().await, this.expected(before));
            this
        }

        fn path(&self, sub: &str) -> String {
            let d = self.dir.join(sub);
            std::fs::create_dir_all(&d).unwrap();
            d.to_string_lossy().into_owned()
        }

        fn text(&self, projects: &[Located]) -> String {
            let rows = projects.iter().map(|(id, host, sub)| {
                format!("\n# 手寫備註 {id}\n[[projects]]\nid = '{id}'\nlabel = 'label-{id}'  # 行尾備註\nfuture_key = 'keep-{id}'\nhost = '{host}'\npath = '{}'\n", self.path(sub))
            });
            format!("[server]\nlisten = '127.0.0.1:7788'\n{}", rows.collect::<String>())
        }

        fn expected(&self, projects: &[Located]) -> Vec<(String, String, String)> {
            projects.iter().map(|(id, host, sub)| (id.to_string(), host.to_string(), self.path(sub))).collect()
        }

        async fn live(&self) -> Vec<(String, String, String)> {
            db::live_projects(&self.pool).await.unwrap().into_iter().map(|p| (p.id, p.host, p.path)).collect()
        }

        async fn all(&self) -> Vec<(String, String, String, Option<String>)> {
            sqlx::query_as("SELECT id, host, path, deleted_at FROM projects ORDER BY id").fetch_all(&self.pool).await.unwrap()
        }

        /// 內容與 inode：落盤是 rename，寫過再還原的檔 inode 會變。
        fn file(&self) -> (String, u64) {
            #[cfg(unix)]
            let inode = std::os::unix::fs::MetadataExt::ino(&std::fs::metadata(&self.config).unwrap());
            #[cfg(not(unix))]
            let inode = 0;
            (std::fs::read_to_string(&self.config).unwrap(), inode)
        }

        async fn load(&self) -> ConfigStore {
            crate::runners::app_ports_p2::load_config(self.config.clone()).await.unwrap()
        }

        async fn project(&self, after: &[Located], startup: bool) -> Result<()> {
            if startup {
                std::fs::write(&self.config, self.text(after)).unwrap();
                return project_config_at_startup(&self.load().await, &self.pool, false).await;
            }
            let next: crate::config::ConfigFile = toml::from_str(&self.text(after)).unwrap();
            update_and_project(&self.load().await, &self.pool, move |cfg| {
                cfg.projects = next.projects;
                Ok(())
            })
            .await
        }
    }

    /// #2264：最終狀態合法就要投得進去，不管檔案裡的順序，也不管是開機或執行中。
    #[tokio::test]
    async fn projects_can_trade_places_at_startup_and_at_runtime() {
        let cases: [(&str, &[Located], &[Located]); 8] = [
            ("互換", &[("p1", "local", "a"), ("p2", "local", "b")], &[("p1", "local", "b"), ("p2", "local", "a")]),
            ("在前的接手在後的", &[("p1", "local", "a"), ("p2", "local", "b")], &[("p1", "local", "b"), ("p2", "local", "c")]),
            ("在後的接手在前的", &[("p1", "local", "a"), ("p2", "local", "b")], &[("p1", "local", "c"), ("p2", "local", "a")]),
            ("同路徑換 id", &[("p1", "local", "a"), ("p2", "local", "b")], &[("p1", "local", "a"), ("p3", "local", "b")]),
            (
                "三個輪換",
                &[("p1", "local", "a"), ("p2", "local", "b"), ("p3", "local", "c")],
                &[("p1", "local", "b"), ("p2", "local", "c"), ("p3", "local", "a")],
            ),
            ("只換 host", &[("p1", "h1", "a"), ("p2", "h2", "a")], &[("p1", "h2", "a"), ("p2", "h1", "a")]),
            (
                "host 與路徑一起輪換",
                &[("p1", "local", "a"), ("p2", "h1", "b"), ("p3", "h2", "a")],
                &[("p1", "h1", "b"), ("p2", "h2", "a"), ("p3", "local", "a")],
            ),
            ("接手被移除專案的位置並換 host", &[("p1", "h1", "a"), ("p2", "h2", "b")], &[("p1", "h2", "b")]),
        ];
        for (what, before, after) in cases {
            for startup in [true, false] {
                let env = Placement::new(before).await;
                env.project(after, startup).await.unwrap_or_else(|e| panic!("{what}（startup={startup}）：{e:#}"));
                assert_eq!(env.live().await, env.expected(after), "{what}（startup={startup}）");
                for (id, host, path, deleted_at) in env.all().await {
                    if let Some(old) = env.expected(before).into_iter().find(|p| p.0 == id).filter(|_| deleted_at.is_some()) {
                        assert_eq!((id, host, path), old, "{what}：軟刪的專案保留原本的位置");
                    }
                }
                env.pool.close().await;
            }
        }
    }

    /// #2272：同一專案裡兩顆 bot 互換名字、或三顆輪換，最終名字不重複就要投得進去，開機與執行中都一樣。
    #[tokio::test]
    async fn bots_can_trade_names_within_a_project() {
        let cases: [(&str, &[(&str, &str)], &[(&str, &str)]); 3] = [
            ("互換", &[("b1", "x"), ("b2", "y")], &[("b1", "y"), ("b2", "x")]),
            ("三個輪換", &[("b1", "x"), ("b2", "y"), ("b3", "z")], &[("b1", "y"), ("b2", "z"), ("b3", "x")]),
            ("改名並讓出", &[("b1", "x"), ("b2", "y")], &[("b1", "z"), ("b2", "x")]),
        ];
        let text = |bots: &[(&str, &str)]| {
            let rows: String = bots.iter().map(|(id, name)| format!("[[projects.bots]]\nid = '{id}'\nname = '{name}'\nkind = 'claude'\n")).collect();
            format!("[server]\nlisten = '127.0.0.1:7788'\n[[projects]]\nid = 'p1'\npath = '/tmp'\nlabel = 'demo'\nhost = 'local'\n{rows}")
        };
        for (what, before, after) in cases {
            for startup in [true, false] {
                let dir = crate::testing::track(std::env::temp_dir().join(format!("am-projection-bot-names-{}", db::ulid())));
                std::fs::create_dir_all(&dir).unwrap();
                let path = dir.join("config.toml");
                let pool = crate::app_ports_p1::open(&dir.join("db.sqlite3")).await.unwrap();
                project_text(&path, &pool, &text(before)).await.unwrap();
                let store = crate::runners::app_ports_p2::load_config(path.clone()).await.unwrap();
                if startup {
                    std::fs::write(&path, text(after)).unwrap();
                    let store = crate::runners::app_ports_p2::load_config(path.clone()).await.unwrap();
                    project_config_at_startup(&store, &pool, false).await.unwrap_or_else(|e| panic!("{what}（startup）：{e:#}"));
                } else {
                    let next: crate::config::ConfigFile = toml::from_str(&text(after)).unwrap();
                    update_and_project(&store, &pool, move |cfg| {
                        cfg.projects = next.projects;
                        Ok(())
                    })
                    .await
                    .unwrap_or_else(|e| panic!("{what}（runtime）：{e:#}"));
                }
                let names: Vec<(String, String)> = sqlx::query_as("SELECT id, name FROM bots WHERE deleted_at IS NULL ORDER BY id").fetch_all(&pool).await.unwrap();
                let expect: Vec<(String, String)> = after.iter().map(|(id, name)| (id.to_string(), name.to_string())).collect();
                assert_eq!(names, expect, "{what}（startup={startup}）");
                let leftover: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM bots WHERE name LIKE 'vacated:%'").fetch_one(&pool).await.unwrap();
                assert_eq!(leftover, 0, "{what}：暫名不落地");
                pool.close().await;
                std::fs::remove_dir_all(&dir).unwrap();
            }
        }
    }

    /// 真的重複：指名兩個專案，軟刪與搬家都不留下；執行中那條連 config.toml 也退回。
    #[tokio::test]
    async fn a_real_duplicate_names_both_projects_and_changes_nothing() {
        let before: &[Located] = &[("p1", "local", "a"), ("p2", "local", "b"), ("p3", "local", "c")];
        let after: &[Located] = &[("p1", "local", "d"), ("p2", "local", "d")];
        for startup in [true, false] {
            let env = Placement::new(before).await;
            let rows = env.all().await;
            let written = env.file();
            let error = format!("{:#}", env.project(after, startup).await.unwrap_err());
            for part in ["label-p1", "p1", "label-p2", "p2", &env.path("d")] {
                assert!(error.contains(part), "startup={startup}：{part} 不在 {error}");
            }
            assert_eq!(env.all().await, rows, "startup={startup}");
            if startup {
                assert_eq!(env.file().0, env.text(after), "開機拒絕時手編檔不變");
            } else {
                assert_eq!(env.file(), written, "判重在第一次落盤之前：同一個檔、逐位元組不變");
            }
            env.pool.close().await;
        }
    }

    /// 讓出路徑、軟刪都做完之後才失敗：整筆回滾，暫時值不落地。
    #[tokio::test]
    async fn a_failure_after_vacating_rolls_everything_back() {
        let env = Placement::new(&[("p1", "h1", "a"), ("p2", "h2", "b"), ("p3", "h1", "c")]).await;
        let rows = env.all().await;
        sqlx::query(
            "CREATE TRIGGER last_write_fails BEFORE UPDATE OF deleted_at ON projects
             WHEN NEW.id='p3' AND EXISTS (SELECT 1 FROM projects WHERE id='p1' AND host='h2')
             BEGIN SELECT RAISE(ABORT, 'injected after vacating'); END",
        )
        .execute(&env.pool)
        .await
        .unwrap();
        let error = env.project(&[("p1", "h2", "b"), ("p2", "h1", "a")], true).await.unwrap_err().to_string();
        assert!(error.contains("injected after vacating"), "{error}");
        assert_eq!(env.all().await, rows);
        env.pool.close().await;
    }

    /// 暫時值只經過 `path`：schema 裡沒有 trigger 會在 `projects.path` 改變時執行，host 的 trigger 只看到真正的舊主機。
    #[tokio::test]
    async fn the_temporary_path_is_invisible_to_triggers_and_host_moves_are_recorded_once() {
        let env = Placement::new(&[("p1", "h1", "a"), ("p2", "h2", "a")]).await;
        let triggers: Vec<String> =
            sqlx::query_scalar("SELECT sql FROM sqlite_master WHERE type='trigger' AND tbl_name='projects'").fetch_all(&env.pool).await.unwrap();
        assert!(triggers.is_empty(), "projects 上沒有 trigger（#2269 之後義務記在 bots 上），就不會有東西看到讓出路徑的暫時值：{triggers:?}");
        for (bot, project) in [("gone1", "p1"), ("gone2", "p2")] {
            insert_deleted_bot(&env.pool, bot, project).await;
        }
        env.project(&[("p1", "h2", "a"), ("p2", "h1", "a")], true).await.unwrap();
        assert_eq!(owed(&env.pool).await, [("gone1".to_string(), "h1".to_string()), ("gone2".to_string(), "h2".to_string())]);
        env.pool.close().await;
    }

    async fn insert_deleted_bot(pool: &SqlitePool, id: &str, project: &str) {
        sqlx::query("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES (?, ?, ?, 'claude', ?, 't')")
            .bind(id)
            .bind(project)
            .bind(id)
            .bind(id)
            .execute(pool)
            .await
            .unwrap();
        sqlx::query("UPDATE bots SET deleted_at = '2026-01-01T00:00:00.000Z' WHERE id = ?").bind(id).execute(pool).await.unwrap();
    }

    async fn owed(pool: &SqlitePool) -> Vec<(String, String)> {
        sqlx::query_as("SELECT bot_id, host FROM remote_bot_dir_purges ORDER BY bot_id").fetch_all(pool).await.unwrap()
    }

    const BOT_BACK: &str = "\n[[projects.bots]]\nid = 'back'\nname = 'back'\nkind = 'claude'\n";

    async fn fail_project_updates(pool: &SqlitePool) {
        sqlx::query("CREATE TRIGGER db_fails BEFORE UPDATE OF position ON projects BEGIN SELECT RAISE(ABORT, 'injected'); END").execute(pool).await.unwrap();
    }

    /// 只有 DB 才會發現的失敗：沒有別人改過檔案，就還原原始全文（註解與未知鍵都在），三條入口都一樣。
    #[tokio::test]
    async fn a_database_failure_restores_the_original_text() {
        let env = Placement::new(&[("p1", "local", "a"), ("p2", "local", "b"), ("p3", "local", "c")]).await;
        std::fs::write(&env.config, env.text(&[("p1", "local", "a"), ("p2", "local", "b"), ("p3", "local", "c")]) + BOT_BACK).unwrap();
        project_config_at_startup(&env.load().await, &env.pool, false).await.unwrap();
        let (text, rows) = (env.file().0, env.all().await);
        fail_project_updates(&env.pool).await;

        let error = env.project(&[("p1", "local", "a"), ("p2", "local", "d")], false).await.unwrap_err().to_string();
        assert!(error.contains("injected"), "{error}");
        assert_eq!(env.file().0, text, "一般更新");

        let held = HashSet::from(["back".to_string()]);
        for target in [DeleteTarget::Bot("back"), DeleteTarget::Project { id: "p3", held: &held }] {
            let store = env.load().await;
            let error = delete_from_config(&store, &env.pool, target).await.unwrap_err().to_string();
            assert!(error.contains("injected"), "{error}");
            assert_eq!(env.file().0, text, "明確刪除");
            assert_eq!(store.get().await, env.load().await.get().await, "記憶體那份也要退回");
            assert_eq!(env.all().await, rows);
            assert_eq!(db::live_bots(&env.pool).await.unwrap().len(), 1);
        }

        sqlx::query("DROP TRIGGER db_fails").execute(&env.pool).await.unwrap();
        delete_from_config(&env.load().await, &env.pool, DeleteTarget::Project { id: "p3", held: &held }).await.expect("修好之後刪得掉");
        env.pool.close().await;
    }

    /// 手編檔裡別的專案重複：刪除不相干的目標要先被擋，目標在檔案與 DB 都還在；刪掉重複的其中一個則是修復，要過。
    #[tokio::test]
    async fn deleting_is_refused_before_writing_when_other_projects_collide() {
        let env = Placement::new(&[("p1", "local", "a"), ("p2", "local", "b"), ("p3", "local", "c")]).await;
        std::fs::write(&env.config, env.text(&[("p1", "local", "a"), ("p2", "local", "a"), ("p3", "local", "c")])).unwrap();
        let (file, rows, held) = (env.file(), env.all().await, HashSet::new());
        let error = delete_from_config(&env.load().await, &env.pool, DeleteTarget::Project { id: "p3", held: &held }).await.unwrap_err().to_string();
        assert!(error.contains("label-p1") && error.contains("label-p2"), "{error}");
        assert_eq!(env.file(), file);
        assert_eq!(env.all().await, rows);
        delete_from_config(&env.load().await, &env.pool, DeleteTarget::Project { id: "p2", held: &held }).await.expect("刪掉重複的那個");
        env.pool.close().await;
    }

    /// 刪除落盤後、投影失敗前有人改了檔案：他的改動留著，被刪的目標照樣退回來。
    #[tokio::test]
    async fn a_failed_delete_keeps_a_concurrent_edit() {
        let env = Placement::new(&[("p1", "local", "a"), ("p2", "local", "b"), ("p3", "local", "c")]).await;
        fail_project_updates(&env.pool).await;
        let store = env.load().await;
        let held = HashSet::new();
        let blocker = db::begin_write(&env.pool).await.unwrap();
        let delete = delete_from_config(&store, &env.pool, DeleteTarget::Project { id: "p3", held: &held });
        let edit = async {
            let saved = tokio::time::timeout(std::time::Duration::from_secs(5), async {
                while store.get().await.projects.len() != 2 {
                    tokio::task::yield_now().await;
                }
            })
            .await;
            std::fs::write(&env.config, env.file().0.replace("label-p1", "renamed-p1")).unwrap();
            blocker.rollback().await.unwrap();
            saved.unwrap();
        };
        let (result, ()) = tokio::join!(delete, edit);
        assert!(result.unwrap_err().to_string().contains("injected"));
        let labels: Vec<String> = env.load().await.get().await.projects.into_iter().map(|p| p.label).collect();
        assert_eq!(labels, ["renamed-p1", "label-p2", "label-p3"]);
        for kept in ["手寫備註 p1", "# 手寫備註 p3", "label = 'label-p3'  # 行尾備註", "future_key = 'keep-p3'"] {
            assert!(env.file().0.contains(kept), "{kept} 不見了：{}", env.file().0);
        }
        env.pool.close().await;
    }

    type WithBots<'a> = (Located, &'a [&'a str]);

    fn with_bots(env: &Placement, projects: &[WithBots<'_>]) -> String {
        let mut text = env.text(&[]);
        for (project, bots) in projects {
            text += env.text(&[*project]).split_once("7788'\n").unwrap().1;
            for bot in *bots {
                text += &BOT_BACK.replace("back", bot);
            }
        }
        text
    }

    /// p1 有一顆活的 `live`、兩顆已刪的 `back`／`gone`，p2 在 h3；投影成 `after` 之後的清理記號與各主機的待清。
    async fn cleanup_after(start: &'static str, mark: Option<Option<&str>>, after: &[WithBots<'_>]) -> String {
        let env = Placement::new(&[("p1", start, "a"), ("p2", "h3", "b")]).await;
        project_text(&env.config, &env.pool, &with_bots(&env, &[(("p1", start, "a"), &["live"]), (("p2", "h3", "b"), &[])])).await.unwrap();
        for bot in ["back", "gone"] {
            insert_deleted_bot(&env.pool, bot, "p1").await;
        }
        if let Some(purged_at) = mark {
            sqlx::query("INSERT INTO remote_bot_dir_purges (bot_id, host, purged_at, updated_at) SELECT id, 'h0', ?, 't' FROM bots WHERE id IN ('back', 'live')")
                .bind(purged_at)
                .execute(&env.pool)
                .await
                .unwrap();
        }
        project_text(&env.config, &env.pool, &with_bots(&env, after)).await.unwrap();
        let marks: Vec<String> = sqlx::query_scalar("SELECT bot_id || '@' || host || iif(purged_at IS NULL, '', ' done') FROM remote_bot_dir_purges ORDER BY bot_id")
            .fetch_all(&env.pool)
            .await
            .unwrap();
        let mut out = format!("marks={}", marks.join(","));
        for host in ["h1", "h2", "h3"] {
            out += &format!(" {host}={}", am_base::remote_purge::pending(&env.pool, host, false).await.unwrap().join(","));
        }
        env.pool.close().await;
        out
    }

    /// 清理的帳：讓出路徑不可以改變記帳的順序（#2264）；欠債記在刪除當下的主機（#2269）。復活的舊列保留在舊主機，本機刪的不欠遠端。
    #[tokio::test]
    async fn freeing_locations_does_not_change_cleanup_records() {
        let (p1, p2): (Located, Located) = (("p1", "h2", "a"), ("p2", "h3", "b"));
        let cases: [(&str, &str, &[WithBots<'_>], &str); 7] = [
            ("搬主機", "h1", &[(p1, &["live"]), (p2, &[])], "marks=back@h1,gone@h1 h1=back,gone h2= h3="),
            ("搬主機並移除 bot", "h1", &[(p1, &[]), (p2, &[])], "marks=back@h1,gone@h1,live@h1 h1=back,gone,live h2= h3="),
            ("復活在後面的專案", "h1", &[(p1, &["live"]), (p2, &["back"])], "marks=back@h1,gone@h1 h1=gone h2= h3="),
            ("復活在前面的專案", "h1", &[(p2, &["back"]), (p1, &["live"])], "marks=back@h1,gone@h1 h1=gone h2= h3="),
            ("刪專案", "h1", &[(p2, &["live"])], "marks=back@h1,gone@h1 h1=back,gone h2= h3="),
            ("刪專案並復活", "h1", &[(p2, &["back"])], "marks=back@h1,gone@h1,live@h1 h1=gone,live h2= h3="),
            ("從本機搬走", "local", &[(p1, &["live"]), (p2, &[])], "marks=back@local done,gone@local done h1= h2= h3="),
        ];
        let mut diffs = Vec::new();
        for (what, start, after, expected) in cases {
            let actual = cleanup_after(start, None, after).await;
            if actual != expected {
                diffs.push(format!("{what}\n  舊: {expected}\n  新: {actual}"));
            }
        }
        assert!(diffs.is_empty(), "{}", diffs.join("\n"));
    }

    async fn identity(pool: &SqlitePool, project: &str) -> Vec<(String, String, String)> {
        sqlx::query_as("SELECT b.id, b.hook_token, c.id FROM bots b JOIN conversations c ON c.bot_id = b.id WHERE b.project_id = ? AND b.deleted_at IS NULL")
            .bind(project)
            .fetch_all(pool)
            .await
            .unwrap()
    }

    /// 沒有 id 就是新的：路徑、名字、kind 都一樣也不接舊 bot 的對話與 token；舊 id 的刪除請求不會刪到新列。
    #[tokio::test]
    async fn rows_without_an_id_never_take_over_an_existing_identity() {
        for drop_project_id in [false, true] {
            let env = Placement::new(&[("p1", "h1", "a")]).await;
            let old_text = with_bots(&env, &[(("p1", "h1", "a"), &["old"])]);
            project_text(&env.config, &env.pool, &old_text).await.unwrap();
            let old = identity(&env.pool, "p1").await;
            let text = old_text.replace("id = 'old'\n", "");
            let text = if drop_project_id { text.replace("id = 'p1'\n", "") } else { text };
            std::fs::write(&env.config, &text).unwrap();

            let held = HashSet::from(["old".to_string()]);
            let mut targets = vec![DeleteTarget::Bot("old")];
            if drop_project_id {
                targets.push(DeleteTarget::Project { id: "p1", held: &held });
            }
            for target in targets {
                let error = delete_from_config(&env.load().await, &env.pool, target).await.unwrap_err();
                assert!(error.downcast_ref::<NotInConfig>().is_some(), "{error:#}");
                assert_eq!(env.file().0, text);
            }

            project_config_at_startup(&env.load().await, &env.pool, false).await.unwrap();
            let project = env.load().await.get().await.projects[0].id.clone().unwrap();
            assert_eq!(project != "p1", drop_project_id);
            let new = identity(&env.pool, &project).await;
            assert_eq!(new.len(), 1);
            assert!(new[0].0 != old[0].0 && new[0].1 != old[0].1 && new[0].2 != old[0].2, "{old:?} → {new:?}");
            assert!(db::bot(&env.pool, "old").await.unwrap().unwrap().deleted_at.is_some());
            env.pool.close().await;
        }
    }

    /// 啟動：真重複不寫檔；落盤後 DB 才失敗就還原手編全文；落盤後、投影前當機，下次照檔案裡的 id 對齊。
    #[tokio::test]
    async fn startup_keeps_or_restores_the_hand_edited_file_and_recovers_from_a_crash() {
        let env = Placement::new(&[("p1", "local", "a")]).await;
        let text = format!(
            "{}\n# 新加的\n[[projects]]\nlabel = 'fresh'\npath = '{}/../fresh'\n\n[[projects.bots]]\nname = 'worker'\nkind = 'claude'\n",
            env.text(&[("p1", "local", "a")]),
            env.path("fresh"),
        );
        std::fs::write(&env.config, format!("{text}\n[[projects]]\nlabel = 'again'\npath = '{}/../a'\n", env.path("a"))).unwrap();
        let file = env.file();
        let error = project_config_at_startup(&env.load().await, &env.pool, false).await.unwrap_err().to_string();
        assert!(error.contains("label-p1") && error.contains("again"), "{error}");
        assert_eq!(env.file(), file, "真重複");

        std::fs::write(&env.config, &text).unwrap();
        fail_project_updates(&env.pool).await;
        let error = project_config_at_startup(&env.load().await, &env.pool, false).await.unwrap_err().to_string();
        assert!(error.contains("injected"), "{error}");
        assert_eq!(env.file().0, text, "DB 失敗");
        sqlx::query("DROP TRIGGER db_fails").execute(&env.pool).await.unwrap();

        env.load().await.update(|cfg| { normalize(cfg); Ok(()) }).await.unwrap();
        let written = env.file();
        project_config_at_startup(&env.load().await, &env.pool, false).await.unwrap();
        assert_eq!(env.file(), written, "當機前已落盤的 id 直接沿用");
        let cfg = env.load().await.get().await;
        assert_eq!(env.live().await[1], (cfg.projects[1].id.clone().unwrap(), "local".to_string(), env.path("fresh")));
        assert_eq!(identity(&env.pool, &env.live().await[1].0).await[0].0, cfg.projects[1].bots[0].id.clone().unwrap());
        env.pool.close().await;
    }

    /// A 從 alpha 搬到 moved 已落盤、投影還沒完成時，有人在檔案裡新增同主機、路徑 alpha 的 B：回滾不能把 A 放回 alpha，
    /// 否則 `projects_host_path_live` 讓之後每次投影（含開機）都失敗。
    #[tokio::test]
    async fn a_rollback_that_would_put_two_projects_on_one_path_is_refused_and_the_file_stays_projectable() {
        let dir = crate::testing::scratch_dir("projection-path-collision");
        let (alpha, moved) = (dir.join("alpha"), dir.join("moved"));
        std::fs::create_dir_all(&alpha).unwrap();
        std::fs::create_dir_all(&moved).unwrap();
        let alpha_s = alpha.to_string_lossy().into_owned();
        let moved_s = moved.to_string_lossy().into_owned();
        let path = dir.join("config.toml");
        let pool = crate::app_ports_p1::open(&dir.join("db.sqlite3")).await.unwrap();
        project_text(&path, &pool, &config_text(&["alfa"])).await.unwrap();
        let store = crate::runners::app_ports_p2::load_config(path.clone()).await.unwrap();
        update_and_project(&store, &pool, |cfg| {
            cfg.projects[0].host = crate::config::LOCAL_HOST.into();
            cfg.projects[0].path = alpha_s.clone();
            Ok(())
        })
        .await
        .unwrap();
        sqlx::query("CREATE TRIGGER projection_fails BEFORE UPDATE ON projects BEGIN SELECT RAISE(ABORT, 'injected'); END").execute(&pool).await.unwrap();

        let blocker = db::begin_write(&pool).await.unwrap();
        let project = update_and_project(&store, &pool, |cfg| {
            cfg.projects[0].path = moved_s.clone();
            Ok(())
        });
        let external_edit = async {
            let saved = tokio::time::timeout(std::time::Duration::from_secs(5), async {
                while store.get().await.projects[0].path != moved_s {
                    tokio::task::yield_now().await;
                }
            })
            .await;
            let text = std::fs::read_to_string(&path).unwrap();
            std::fs::write(&path, format!("{text}\n[[projects]]\nid = 'p2'\npath = '{alpha_s}/../alpha'\nlabel = 'B'\n")).unwrap();
            blocker.rollback().await.unwrap();
            saved.unwrap();
        };
        let (result, ()) = tokio::join!(project, external_edit);
        let error = format!("{:#}", result.unwrap_err());
        assert!(error.contains("injected") && error.contains("config rollback would duplicate a project path"), "{error}");

        sqlx::query("DROP TRIGGER projection_fails").execute(&pool).await.unwrap();
        let reloaded = crate::runners::app_ports_p2::load_config(path.clone()).await.unwrap();
        project_config(&reloaded, &pool).await.unwrap();
        let mut paths: Vec<(String, String)> = db::live_projects(&pool).await.unwrap().into_iter().map(|p| (p.id, p.path)).collect();
        paths.sort();
        assert_eq!(paths, [("p1".to_string(), moved_s), ("p2".to_string(), alpha_s)]);
        pool.close().await;
    }

    #[tokio::test]
    async fn failed_projection_preserves_a_concurrent_external_access_disable() {
        let dir = crate::testing::scratch_dir("projection-external-access");
        let path = dir.join("config.toml");
        let pool = crate::app_ports_p1::open(&dir.join("db.sqlite3")).await.unwrap();
        project_text(&path, &pool, &config_text(&["alfa"])).await.unwrap();
        let store = crate::runners::app_ports_p2::load_config(path.clone()).await.unwrap();
        let original_label = store.get().await.projects[0].label.clone();
        store.update(|cfg| {
            cfg.server.external_access = Some(true);
            Ok(())
        }).await.unwrap();
        sqlx::query(
            "INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, managed_by, created_at)
             VALUES ('child-review','p1','review','claude','[]',0,1,'tok','child',?)",
        ).bind(db::now()).execute(&pool).await.unwrap();

        let blocker = db::begin_write(&pool).await.unwrap();
        let project = update_and_project(&store, &pool, |cfg| {
            cfg.server.herdr_session = "projector".into();
            cfg.projects[0].label = "after".into();
            let mut bot = cfg.projects[0].bots[0].clone();
            bot.id = None;
            bot.name = "review".into();
            cfg.projects[0].bots.push(bot);
            Ok(())
        });
        let disable = async {
            let saved = tokio::time::timeout(std::time::Duration::from_secs(5), async {
                loop {
                    let cfg = store.get().await;
                    if cfg.projects[0].bots.get(1).is_some_and(|bot| bot.id.is_some()) {
                        break;
                    }
                    tokio::task::yield_now().await;
                }
            }).await;
            if saved.is_ok() {
                store.update(|cfg| {
                    cfg.server.external_access = Some(false);
                    cfg.server.push_subject = Some("mailto:concurrent@example.test".into());
                    cfg.projects[0].bots[0].name = "bravo".into();
                    Ok(())
                }).await.unwrap();
            }
            blocker.rollback().await.unwrap();
            saved.unwrap();
        };
        let (result, ()) = tokio::join!(project, disable);
        let error = result.unwrap_err();
        assert!(error.to_string().contains("UNIQUE"), "{error:#}");
        let reloaded = crate::runners::app_ports_p2::load_config(path).await.unwrap();
        let cfg = reloaded.get().await;
        assert_eq!(cfg.server.external_access, Some(false));
        assert_eq!(cfg.server.push_subject.as_deref(), Some("mailto:concurrent@example.test"));
        assert_ne!(cfg.server.herdr_session, "projector");
        assert_eq!(cfg.projects[0].bots.len(), 1);
        assert_eq!(cfg.projects[0].label, original_label);
        assert_eq!(cfg.projects[0].bots[0].name, "bravo");
    }

    /// 投影到一半失敗（後面那顆撞名）：config 會退回，DB 也得退回；以前前面那顆已經寫進 DB 的 bot 會留下來，
    /// config 裡卻沒有它，下一次投影就把它當成「被移出 config」軟刪（交易範圍）。
    #[tokio::test]
    async fn a_failed_projection_does_not_leave_earlier_bots_in_the_db() {
        let dir = crate::testing::track(std::env::temp_dir().join(format!("am-uap-partial-{}", db::ulid())));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("config.toml");
        let pool = crate::app_ports_p1::open(&dir.join("db.sqlite3")).await.unwrap();
        project_text(&path, &pool, &config_text(&["alfa"])).await.unwrap();
        sqlx::query(
            "INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, managed_by, created_at)
             VALUES ('child-review','p1','review','claude','[]',0,1,'tok','child',?)",
        )
        .bind(db::now())
        .execute(&pool)
        .await
        .unwrap();
        let store = crate::runners::app_ports_p2::load_config(path.clone()).await.unwrap();

        let err = update_and_project(&store, &pool, |cfg| {
            for (id, name) in [("user-bravo", "bravo"), ("user-review", "review")] {
                let mut bot = cfg.projects[0].bots[0].clone();
                bot.id = Some(id.into());
                bot.name = name.into();
                cfg.projects[0].bots.push(bot);
            }
            Ok(())
        })
        .await
        .unwrap_err();
        assert!(err.to_string().contains("UNIQUE"), "{err}");
        let names: Vec<String> = sqlx::query_scalar("SELECT name FROM bots WHERE project_id = 'p1' AND deleted_at IS NULL AND managed_by = 'user' ORDER BY name")
            .fetch_all(&pool)
            .await
            .unwrap();
        assert_eq!(names, vec!["alfa".to_string()], "失敗的投影不能在 DB 留下 config 已經退回的 bravo");

        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// #654：config 寫進一個跟 child 同名的 bot 時，DB 唯一約束會失敗。檔要退回，下一筆無關的修改才寫得進去。
    #[tokio::test]
    async fn a_name_collision_with_a_child_rolls_the_config_back() {
        let dir = crate::testing::track(std::env::temp_dir().join(format!("am-uap-child-{}", db::ulid())));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("config.toml");
        let pool = crate::app_ports_p1::open(&dir.join("db.sqlite3")).await.unwrap();
        project_text(&path, &pool, &config_text(&["alfa"])).await.unwrap();
        sqlx::query(
            "INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, managed_by, created_at)
             VALUES ('child-review','p1','review','claude','[]',0,1,'tok','child',?)",
        )
        .bind(db::now())
        .execute(&pool)
        .await
        .unwrap();
        let store = crate::runners::app_ports_p2::load_config(path.clone()).await.unwrap();

        let err = update_and_project(&store, &pool, |cfg| {
            let mut bot = cfg.projects[0].bots[0].clone();
            bot.id = Some("user-review".into());
            bot.name = "review".into();
            cfg.projects[0].bots.push(bot);
            Ok(())
        })
        .await
        .unwrap_err();
        assert!(err.to_string().contains("UNIQUE"), "{err}");
        let cfg_names: Vec<String> = store.get().await.projects[0].bots.iter().map(|b| b.name.clone()).collect();
        assert_eq!(cfg_names, vec!["alfa".to_string()], "撞名之後 config 不能留下 review");
        assert!(!std::fs::read_to_string(&path).unwrap().contains("name = \"review\""), "磁碟上的 TOML 也不能留下 review");
        let names: Vec<String> = sqlx::query_scalar("SELECT name FROM bots WHERE project_id = 'p1' AND deleted_at IS NULL ORDER BY name")
            .fetch_all(&pool)
            .await
            .unwrap();
        assert_eq!(names, vec!["alfa".to_string(), "review".to_string()], "child 還在，使用者那顆沒寫進 DB");

        update_and_project(&store, &pool, |cfg| {
            let mut bot = cfg.projects[0].bots[0].clone();
            bot.id = Some("user-bravo".into());
            bot.name = "bravo".into();
            cfg.projects[0].bots.push(bot);
            Ok(())
        })
        .await
        .expect("退回之後，無關的新增要投影得成");
        let names: Vec<String> = sqlx::query_scalar("SELECT name FROM bots WHERE project_id = 'p1' AND deleted_at IS NULL AND managed_by = 'user' ORDER BY name")
            .fetch_all(&pool)
            .await
            .unwrap();
        assert_eq!(names, vec!["alfa".to_string(), "bravo".to_string()]);

        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    async fn seeded(name: &str, bots: &[&str]) -> (std::path::PathBuf, ConfigStore, SqlitePool) {
        let dir = crate::testing::track(std::env::temp_dir().join(format!("am-projection-{name}-{}", db::ulid())));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("config.toml");
        let pool = crate::app_ports_p1::open(&dir.join("db.sqlite3")).await.unwrap();
        project_text(&path, &pool, &config_text(bots)).await.unwrap();
        (dir, crate::runners::app_ports_p2::load_config(path).await.unwrap(), pool)
    }

    /// 刪掉一個含多顆 bot 的專案仍是正常操作：授權範圍從當下的 TOML 算出來。
    #[tokio::test]
    async fn deleting_a_project_removes_it_and_its_bots() {
        let (dir, store, pool) = seeded("del-project", &["b1", "b2", "b3", "b4"]).await;
        let held: HashSet<String> = ["b1", "b2", "b3", "b4"].map(String::from).into();
        let allow = delete_from_config(&store, &pool, DeleteTarget::Project { id: "p1", held: &held }).await.unwrap();
        assert_eq!(allow.bots.len(), 4);
        assert_eq!(db::live_bots(&pool).await.unwrap().len(), 0);
        assert_eq!(db::live_projects(&pool).await.unwrap().len(), 0);
        assert!(store.get().await.projects.is_empty());
        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// 1 個專案／1 顆 bot 的 TOML 被外部清空：刪專案、刪 bot 都找不到目標 → 拒絕、不寫、不投影。
    #[tokio::test]
    async fn a_cleared_toml_turns_every_delete_into_a_refusal() {
        let (dir, store, pool) = seeded("del-cleared", &["b1"]).await;
        std::fs::write(&store.path, "[server]\nlisten = '127.0.0.1:7788'\n").unwrap();
        let held: HashSet<String> = ["b1".to_string()].into();
        for target in [DeleteTarget::Project { id: "p1", held: &held }, DeleteTarget::Bot("b1")] {
            let err = delete_from_config(&store, &pool, target).await.unwrap_err();
            assert!(err.downcast_ref::<NotInConfig>().is_some(), "{err}");
        }
        assert_eq!(db::live_bots(&pool).await.unwrap().len(), 1);
        assert_eq!(db::live_projects(&pool).await.unwrap().len(), 1);
        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// 1 個專案／2 顆 bot，外部拿掉 b2 之後刪 b1：只要授權以外還有一列會不見就拒絕，
    /// 不套一般的小量刪除門檻；config 也不寫（b1 還在）。
    #[tokio::test]
    async fn a_delete_refuses_any_removal_it_did_not_ask_for() {
        let (dir, store, pool) = seeded("del-extra", &["b1", "b2"]).await;
        std::fs::write(&store.path, config_text(&["b1"])).unwrap();
        let err = delete_from_config(&store, &pool, DeleteTarget::Bot("b1")).await.unwrap_err();
        assert!(err.downcast_ref::<DeleteRefused>().is_some(), "{err}");
        assert_eq!(db::live_bots(&pool).await.unwrap().len(), 2);
        let on_disk = std::fs::read_to_string(&store.path).unwrap();
        assert!(on_disk.contains("b1"), "拒絕時 config 不能寫：{on_disk}");
        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// 刪專案時 TOML 裡多了一顆呼叫端沒鎖住的 bot（剛建立、可能正要啟動）→ 拒絕，一列都不動。
    #[tokio::test]
    async fn a_project_delete_refuses_bots_it_does_not_hold() {
        let (dir, store, pool) = seeded("del-unheld", &["b1", "b2"]).await;
        let held: HashSet<String> = ["b1".to_string()].into();
        let err = delete_from_config(&store, &pool, DeleteTarget::Project { id: "p1", held: &held }).await.unwrap_err();
        assert!(err.downcast_ref::<DeleteRefused>().is_some(), "{err}");
        assert_eq!(db::live_bots(&pool).await.unwrap().len(), 2);
        assert_eq!(store.get().await.projects.len(), 1);
        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// 兩個不同的刪除真的同時跑（多執行緒＋Barrier）：各刪各的，都成功。沒有共用臨界區時，
    /// 後投影的那一邊會把對方剛寫進 config 的刪除當成未授權而拒絕。
    #[tokio::test(flavor = "multi_thread", worker_threads = 4)]
    async fn concurrent_deletes_are_serialized_not_mixed() {
        for round in 0..5 {
            let (dir, store, pool) = seeded(&format!("del-race-{round}"), &["b1", "b2", "b3", "b4"]).await;
            let (store, pool) = (std::sync::Arc::new(store), pool);
            let gate = std::sync::Arc::new(tokio::sync::Barrier::new(2));
            let run = |id: &'static str| {
                let (store, pool, gate) = (store.clone(), pool.clone(), gate.clone());
                tokio::spawn(async move {
                    gate.wait().await;
                    delete_from_config(&store, &pool, DeleteTarget::Bot(id)).await.map(|_| ()).map_err(|e| e.to_string())
                })
            };
            let (a, b) = (run("b1"), run("b2"));
            assert_eq!(a.await.unwrap(), Ok(()), "round {round}");
            assert_eq!(b.await.unwrap(), Ok(()), "round {round}");
            let live: Vec<String> = db::live_bots(&pool).await.unwrap().into_iter().map(|b| b.id).collect();
            assert_eq!(live, vec!["b3", "b4"], "round {round}");
            pool.close().await;
            std::fs::remove_dir_all(&dir).unwrap();
        }
    }

    /// 正常路徑不變：刪一顆還是刪一顆。
    #[tokio::test]
    async fn a_single_removal_still_projects() {
        let dir = crate::testing::track(std::env::temp_dir().join(format!("am-projection-one-{}", db::ulid())));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("config.toml");
        let pool = crate::app_ports_p1::open(&dir.join("db.sqlite3")).await.unwrap();

        project_text(&path, &pool, &config_text(&["b1", "b2", "b3", "b4"])).await.unwrap();
        project_text(&path, &pool, &config_text(&["b1", "b2", "b3"])).await.unwrap();
        let live: Vec<String> = db::live_bots(&pool).await.unwrap().into_iter().map(|b| b.id).collect();
        assert_eq!(live, vec!["b1", "b2", "b3"]);

        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    #[test]
    fn the_threshold_lets_normal_deletes_through() {
        assert!(!too_many(1, 20, MAX_REMOVED_BOTS));
        assert!(too_many(2, 20, MAX_REMOVED_BOTS));
        assert!(!too_many(1, 1, MAX_REMOVED_PROJECTS));
        assert!(!too_many(3, 20, MAX_REMOVED_PROJECTS));
        assert!(too_many(4, 20, MAX_REMOVED_PROJECTS));
        assert!(too_many(2, 4, MAX_REMOVED_PROJECTS));
        assert!(too_many(15, 15, MAX_REMOVED_PROJECTS));
    }

    #[tokio::test]
    async fn rejects_invalid_project_and_bot_ids() {
        for id in ["../..", "foo/bar", r"..\..", ""] {
            let error = projection_error(id, "bot-1").await;
            assert!(error.contains("invalid project id"), "{error}");
            assert!(error.contains(id), "{error}");
        }
        for id in ["../..", "foo/bar", r"..\..", ""] {
            let error = projection_error("project-1", id).await;
            assert!(error.contains("invalid bot id"), "{error}");
            assert!(error.contains("worker") && error.contains("demo"), "{error}");
        }
    }

    #[test]
    fn projection_rejects_reserved_env_and_nul_args_from_hand_edited_config() {
        let mut cfg = crate::config::ConfigFile::default();
        cfg.identities.push(crate::config::IdentityCfg {
            name: "cc1".into(),
            kind: "claude".into(),
            host: None,
            env: [("AM_RUN_ID".into(), "forged".into())].into(),
            args: vec![],
        });
        assert!(validate(&cfg).is_err(), "身份 env 不得藉由手改 TOML 覆蓋 daemon 的 AM_* 狀態");
        cfg.identities[0].env.clear();
        cfg.identities[0].args.push("--flag\0injected".into());
        assert!(validate(&cfg).is_err(), "身份 args 也不可把 NUL 帶進啟動 argv");

        cfg.identities.clear();
        cfg.projects.push(crate::config::ProjectCfg { mode: "parent_child".into(), role_policy: Default::default(), deputy: None, specialist_dispatch: true,
            id: Some("p1".into()),
            path: "/tmp".into(),
            label: "demo".into(),
            host: "local".into(),
            bots: vec![crate::config::BotCfg { role: None, manager_use: true, track: None, runtime_override: None, fork_from: None,
                id: Some("b1".into()),
                name: "worker".into(),
                kind: "claude".into(),
                model: None,
                effort: None,
                fast: false,
                persona: None,
                args: vec![],
                autostart: false,
                inject_hooks: true,
                auto_approve: true,
                identity: None,
                env: [("AM_RUN_ID".into(), "forged".into())].into(),
                herdr_session: None,
                create_request_id: None,
                create_fingerprint: None,
                ..Default::default()
            }],
            handed_off_to: None,
        });
        assert!(validate(&cfg).is_err(), "BotCfg env 也必須套用 API 的保留鍵驗證");
        cfg.projects[0].bots[0].env.clear();
        cfg.projects[0].bots[0].args.push("--flag\0injected".into());
        assert!(validate(&cfg).is_err(), "BotCfg args 也必須拒絕 NUL");
    }

    async fn ops_alerts(pool: &SqlitePool) -> Vec<String> {
        sqlx::query_scalar("SELECT payload_json FROM supervisor_inbox WHERE kind = 'ops_alert' ORDER BY created_at")
            .fetch_all(pool)
            .await
            .unwrap()
    }

    /// 13:28Z 那兩顆的形狀：`managed_by=user`、`parent_bot_id=NULL`，只是放在總管的專案裡。#398 的 parent 判斷認不出來。
    #[tokio::test]
    async fn a_bot_in_the_supervisor_project_is_never_soft_deleted_and_raises_an_ops_alert() {
        let (dir, store, pool) = seeded("agm-project-bot", &["agm", "build", "triage", "other"]).await;
        sqlx::query("INSERT INTO supervisors (id, bot_id, project_id, created_at, updated_at) VALUES ('AGM', 'agm', 'p1', 't', 't')")
            .execute(&pool)
            .await
            .unwrap();
        assert!(db::bot(&pool, "build").await.unwrap().unwrap().parent_bot_id.is_none(), "fixture：沒有 parent");

        std::fs::write(&store.path, config_text(&["agm", "triage", "other"])).unwrap();
        let err = project_config(&store, &pool).await.unwrap_err();
        let refused = err.downcast_ref::<ProjectionRefused>().expect("ProjectionRefused");
        assert_eq!(refused.supervisor_children, vec!["build".to_string()], "{err}");
        assert_eq!(db::live_bots(&pool).await.unwrap().len(), 4, "一顆都不能少");
        let alerts = ops_alerts(&pool).await;
        assert_eq!(alerts.len(), 1, "{alerts:?}");
        assert!(alerts[0].contains("supervisor_bot_removal_refused") && alerts[0].contains("build"), "{alerts:?}");

        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// 「一次最多 1 顆」要跨投影累計：config 被改兩次、兩次投影各少 1 顆，第 2 顆要被擋。
    #[tokio::test]
    async fn two_single_removals_inside_the_window_are_counted_together() {
        let (dir, store, pool) = seeded("window", &["b1", "b2", "b3", "b4", "b5", "b6"]).await;

        std::fs::write(&store.path, config_text(&["b2", "b3", "b4", "b5", "b6"])).unwrap();
        project_config(&store, &pool).await.expect("第 1 顆照刪");
        std::fs::write(&store.path, config_text(&["b3", "b4", "b5", "b6"])).unwrap();
        let err = project_config(&store, &pool).await.unwrap_err();
        let refused = err.downcast_ref::<ProjectionRefused>().expect("ProjectionRefused");
        assert!(refused.bot_limit_exceeded && refused.bots == vec!["b2".to_string()], "{err}");
        assert!(db::bot(&pool, "b2").await.unwrap().unwrap().deleted_at.is_none(), "第 2 顆不能刪");
        assert!(ops_alerts(&pool).await.iter().any(|a| a.contains("projection_removal_refused")));

        sqlx::query("UPDATE bots SET deleted_at = ? WHERE id = 'b1'").bind(db::iso_in(-(REMOVAL_WINDOW_SECS + 5))).execute(&pool).await.unwrap();
        project_config(&store, &pool).await.expect("窗口外");
        assert!(db::bot(&pool, "b2").await.unwrap().unwrap().deleted_at.is_some());

        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// 外面改掉 config.toml：重讀時要記 WARN 與被拿掉的 id；daemon 自己寫的要記呼叫位置與前後 bot 數。
    #[tokio::test(flavor = "current_thread")]
    async fn external_rewrites_and_own_writes_are_both_logged() {
        let (dir, store, pool) = seeded("audit", &["b1", "b2", "b3"]).await;
        let (logs, _guard) = crate::config_audit::capture::start();

        std::fs::write(&store.path, config_text(&["b1", "b3"])).unwrap();
        store.update(|cfg| {
            cfg.projects[0].label = "renamed".into();
            Ok(())
        })
        .await
        .unwrap();

        let text = logs.text();
        let external = text.lines().find(|l| l.contains("config.toml changed outside this daemon")).unwrap_or_else(|| panic!("{text}"));
        assert!(external.contains("WARN") && external.contains("b2(b2)") && external.contains("bots_before=3") && external.contains("bots_after=2"), "{external}");
        let written = text.lines().find(|l| l.contains("config.toml written")).unwrap_or_else(|| panic!("{text}"));
        assert!(written.contains("projection.rs:") && written.contains("bots_after=2") && written.contains("size="), "{written}");
        drop(pool);
        std::fs::remove_dir_all(&dir).unwrap();
    }
}
