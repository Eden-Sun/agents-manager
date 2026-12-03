//! 啟動前的隔離（SPEC §3.1、§6.1）：資料目錄跟著 `--config` 走，同一個資料目錄只准一顆 daemon。
//!
//! 2026-09-14 的事故：有人用 `--config /tmp/am-iso/config.toml` 把第二顆 daemon 起在 7799 想隔離測試，
//! 但資料目錄仍是 `~/.config/agents-manager` → 它開的是**正式 DB**，再用那份幾乎空的 config 做投影，
//! 8 秒內把 15 顆 bot、6 個專案標成 `deleted_at`。所以：非預設的 `--config` 一律把資料目錄搬到設定檔旁邊
//! （或設定檔裡明寫 `[server] data_dir`），而且開 DB 之前先對資料目錄拿檔案鎖。

use anyhow::{bail, Context, Result};
use std::path::{Path, PathBuf};

/// Reserve the HTTP endpoint before handing the listener to the post-bind startup continuation.
/// A listener conflict must not start hosts, autostart bots, or install background pollers.
pub async fn bind_then<F, Fut, T>(addr: std::net::SocketAddr, work: F) -> Result<T>
where
    F: FnOnce(tokio::net::TcpListener) -> Fut,
    Fut: std::future::Future<Output = Result<T>>,
{
    let listener = tokio::net::TcpListener::bind(addr).await.with_context(|| format!("bind {addr}"))?;
    work(listener).await
}

pub use crate::home::{default_dir, env_dir};

/// 設定檔位置：`--config` 給了就用它，否則是資料目錄底下那一份。
pub fn config_path(config_arg: Option<PathBuf>, env_dir: Option<PathBuf>) -> Result<PathBuf> {
    match config_arg {
        Some(p) => normalize_config_file(&p).context("--config"),
        None => Ok(env_dir.unwrap_or_else(default_dir).join("config.toml")),
    }
}

/// `--config` 只解析**所在目錄**，檔名本身不跟 symlink：`config.toml` 常是指到 dotfiles 的 symlink，
/// 連最後一段都 canonicalize 的話，資料目錄會搬到 symlink 目標那個目錄——開出空 DB 與新的 ui-token、
/// 被當成隔離實例，而且什麼錯都不報（review3 c3 L6）。目錄段照舊逐段展開（`/tmp` 別名、`..`）。
/// 解析不了的 symlink（dangling、迴圈）照舊拒絕：`ConfigStore::load` 看不到檔案會寫一份預設 config 蓋掉它。
fn normalize_config_file(p: &Path) -> Result<PathBuf> {
    let (Some(parent), Some(name)) = (p.parent(), p.file_name()) else {
        return normalize(p);
    };
    let parent = if parent.as_os_str().is_empty() { Path::new(".") } else { parent };
    let file = normalize(parent)?.join(name);
    if std::fs::symlink_metadata(&file).is_ok() {
        if let Err(e) = am_config::canonicalize(&file) {
            bail!("{} 是解析不了的 symlink（{e}）：拒絕把它當成設定檔", file.display());
        }
    }
    Ok(file)
}

/// 資料目錄：`[server] data_dir` > `--config` 所在目錄 > `AM_DATA_DIR` > 預設。
///
/// `AM_DATA_DIR` 與算出來的不一致就拒絕啟動——那正是「以為在隔離、其實開到正式 DB」的形狀，
/// 與其挑一邊猜，不如讓人把話講清楚。
pub fn data_dir(
    cfg_path: &Path,
    config_arg_given: bool,
    cfg_data_dir: Option<&str>,
    env_dir: Option<PathBuf>,
) -> Result<PathBuf> {
    let beside_config = cfg_path
        .parent()
        .filter(|p| !p.as_os_str().is_empty())
        .map(Path::to_path_buf)
        .unwrap_or_else(|| PathBuf::from("."));
    let dir = match cfg_data_dir.map(str::trim).filter(|s| !s.is_empty()) {
        Some(d) => {
            let d = expand_tilde(d);
            if d.is_absolute() {
                d
            } else {
                beside_config.join(d)
            }
        }
        None if config_arg_given => beside_config,
        None => env_dir.clone().unwrap_or_else(default_dir),
    };
    let dir = normalize(&dir)?;
    if let Some(env) = env_dir {
        if !same_dir(&env, &dir)? {
            bail!(
                "AM_DATA_DIR={} 與設定檔 {} 算出來的資料目錄 {} 不一致：\
                 這正是「以為在隔離、其實開到正式 DB」的形狀，拒絕啟動。\
                 要隔離測試就讓兩者一致（或在設定檔寫 [server] data_dir），不要只換 --config 與 port。",
                env.display(),
                cfg_path.display(),
                dir.display()
            );
        }
    }
    Ok(dir)
}

/// 只讀出 `[server] data_dir`：**不** mkdir、**不**寫預設檔。設定檔的建立要等拿到鎖之後
/// （`ConfigStore::load` 會 mkdir 兼寫一份預設 config，第二顆程序不該先動到共用設定）。
/// 解析不出來就回 `None`：真正的解析錯誤留給拿鎖之後的 `ConfigStore::load` 報。
pub fn peek_data_dir(cfg_path: &Path) -> Option<String> {
    #[derive(serde::Deserialize)]
    struct Peek {
        server: Option<PeekServer>,
    }
    #[derive(serde::Deserialize)]
    struct PeekServer {
        data_dir: Option<String>,
    }
    let text = std::fs::read_to_string(cfg_path).ok()?;
    let peek: Peek = toml::from_str(&text).ok()?;
    peek.server?.data_dir
}

/// 啟動前的準備：唯讀算出資料目錄 → 建立**那個目錄**（鎖檔要有地方放）→ 拿鎖。
/// 回來之後才輪到會寫檔的事（`ConfigStore::load`、`ui-token`、DB）。
#[derive(Debug)]
pub struct Prepared {
    pub cfg_path: PathBuf,
    pub dir: PathBuf,
    /// 拿在手上，`serve` 期間不能放掉。
    pub lock: DirLock,
    /// 解析時用的 `AM_DATA_DIR`：拿鎖之後的確認要跟同一份比，不再讀一次行程 env。
    env_dir: Option<PathBuf>,
    pub(crate) existing_install: bool,
}

/// `env_dir` 由呼叫端傳（`serve` 傳 [`env_dir()`]）：本機 bot 的 pane 都被注入 `AM_DATA_DIR`，
/// 測試若自己讀行程 env，在 pane 裡跑 `cargo test` 就會被「AM_DATA_DIR 不一致」擋掉（review3 c3 L8）。
pub fn prepare(config_arg: Option<PathBuf>, env_dir: Option<PathBuf>, wait: std::time::Duration) -> Result<Prepared> {
    let config_given = config_arg.is_some();
    let cfg_path = config_path(config_arg, env_dir.clone())?;
    let dir = data_dir(&cfg_path, config_given, peek_data_dir(&cfg_path).as_deref(), env_dir.clone())?;
    create_data_dir(&dir)?;
    let lock = lock_dir(&dir, wait)?;
    let existing_install = cfg_path.is_file() && (dir.join("agents-manager.sqlite3").is_file() || dir.join("ui-token").is_file());
    Ok(Prepared { cfg_path, dir, lock, env_dir, existing_install })
}

#[cfg(unix)]
fn create_data_dir(dir: &Path) -> Result<()> {
    std::fs::create_dir_all(dir).with_context(|| format!("create data dir {}", dir.display()))
}

/// Files inside inherit this directory's ACL (SQLite creates its own), so a directory other accounts can reach is refused.
#[cfg(windows)]
fn create_data_dir(dir: &Path) -> Result<()> {
    am_config::windows_fs::create_data_dir(dir).with_context(|| {
        format!(
            "資料目錄 {0} 必須只有目前的 Windows 使用者（與 SYSTEM、Administrators）能存取。\
             請改用使用者設定檔底下的目錄，或先在 PowerShell 執行：icacls \"{0}\" /reset; icacls \"{0}\" /inheritance:r /grant:r \"${{env:USERNAME}}:(OI)(CI)F\"",
            dir.display()
        )
    })
}

/// `serve` 的前半段，原封不動：prepare（唯讀解析 → 建資料目錄 → 拿鎖）→ 載入設定 → 確認 →
/// 開 DB。測試走同一條，才驗得到「拿不到鎖時一個檔都沒生出來」這種順序性質。
pub struct Instance {
    pub dir: PathBuf,
    pub cfg_path: PathBuf,
    pub store: crate::config::ConfigStore,
    pub pool: sqlx::SqlitePool,
    pub lock: DirLock,
    /// `None` = 正式實例（預設資料目錄）。
    pub slug: Option<String>,
    pub exe: PathBuf,
    pub desired_external: bool,
}

pub async fn open_instance(
    config_arg: Option<PathBuf>,
    env_dir: Option<PathBuf>,
    wait: std::time::Duration,
) -> Result<Instance> {
    let config_given = config_arg.is_some();
    let prepared = prepare(config_arg, env_dir, wait)?;
    let store = crate::runners::app_ports_p2::load_config(prepared.cfg_path.clone()).await?;
    let data_dir_in_cfg = store.get().await.server.data_dir;
    confirm_data_dir(&prepared, data_dir_in_cfg.as_deref(), config_given)?;
    let slug = instance_slug(&prepared.dir)?;
    let exe = std::env::current_exe()?;
    let desired_external =
        crate::external_access::initialize_config(&store, prepared.existing_install, cfg!(windows), &exe).await?;
    let pool = crate::db::open_with(&prepared.dir.join("agents-manager.sqlite3"), crate::app_ports_p1::FEATURE_MIGRATIONS).await?;
    retire_legacy_sleep_markers(&pool).await?;
    let Prepared { cfg_path, dir, lock, .. } = prepared;
    Ok(Instance { dir, cfg_path, store, pool, lock, slug, exe, desired_external })
}

pub(crate) async fn retire_legacy_sleep_markers(pool: &sqlx::SqlitePool) -> sqlx::Result<()> {
    sqlx::query(
        "DELETE FROM bot_sleeps AS s WHERE EXISTS (
             SELECT 1 FROM runs r JOIN hook_events e ON e.bot_id=r.bot_id
             WHERE r.bot_id=s.bot_id AND julianday(r.started_at)>julianday(s.slept_at)
             AND e.provider='claude' AND CASE WHEN json_valid(e.body_json) THEN
             json_extract(e.body_json,'$.run_id')=r.id
             AND json_extract(e.body_json,'$.payload.hook_event_name')='SessionStart'
             AND json_extract(e.body_json,'$.payload.session_id')=r.native_session_id
             AND NULLIF(trim(r.native_session_id),'') IS NOT NULL
             AND COALESCE(json_extract(e.body_json,'$.payload.agent_id'),'')=''
             AND COALESCE(json_extract(e.body_json,'$.payload.agent_type'),'')=''
             AND COALESCE(json_extract(e.body_json,'$.truncated'),0)=0 END)",
    ).execute(pool).await?;
    Ok(())
}

/// 拿鎖之後載入的設定，`data_dir` 必須跟當初唯讀看到的同一個——不同就是有人在這中間改了檔案，
/// 這時繼續跑等於拿著 A 的鎖寫 B 的 DB。
pub fn confirm_data_dir(prepared: &Prepared, loaded: Option<&str>, config_given: bool) -> Result<()> {
    let again = data_dir(&prepared.cfg_path, config_given, loaded, prepared.env_dir.clone())?;
    if !same_dir(&again, &prepared.dir)? {
        bail!(
            "設定檔 {} 在拿鎖之後把資料目錄從 {} 改成 {}：拒絕啟動，請重跑。",
            prepared.cfg_path.display(),
            prepared.dir.display(),
            again.display()
        );
    }
    Ok(())
}

#[allow(unused_imports)]
pub use crate::hosts::{remote_root_for, REMOTE_ROOT};

/// 這顆 daemon 的「實例名」：預設資料目錄＝`None`（正式），其他＝資料目錄的短雜湊。
/// 遠端主機上只看得到 `$HOME`，兩顆 daemon 管同一台遠端、bot id 又相同時會共用 spool 檔，
/// 所以遠端的 bot 目錄要照這個名字分開（SPEC §11.4）。
pub fn instance_slug(data_dir: &Path) -> Result<Option<String>> {
    if same_dir(data_dir, &default_dir())? {
        return Ok(None);
    }
    let bytes = normalize(data_dir)?.to_string_lossy().into_owned();
    let mut hash: u64 = 0xcbf2_9ce4_8422_2325;
    for b in bytes.as_bytes() {
        hash ^= *b as u64;
        hash = hash.wrapping_mul(0x100_0000_01b3);
    }
    Ok(Some(format!("{hash:016x}")))
}

static INSTANCE: std::sync::OnceLock<Option<String>> = std::sync::OnceLock::new();

/// `serve` 開完 instance 後叫一次，之後 hook 安裝與遠端 drain 都讀同一個值
/// （同一個行程只有一顆 daemon；測試不叫它，所以一律當正式實例）。
pub fn set_instance(slug: Option<String>) {
    let _ = INSTANCE.set(slug);
}

/// 這顆行程的實例名。`serve` 之外（測試、hook 子命令）沒設過，一律當正式實例（`None`）。
pub fn instance() -> Option<String> {
    INSTANCE.get().cloned().flatten()
}

/// 資料目錄的獨佔鎖，活到行程結束為止（`flock` 綁在 fd 上，關檔／行程死掉就自動放開）。
#[derive(Debug)]
pub struct DirLock {
    #[cfg_attr(windows, allow(dead_code))]
    file: std::fs::File,
}

/// 重啟時前一顆可能還在收攤（ops 的重啟是 `kill` + `sleep 2`），等這麼久再判定失敗。
pub const LOCK_WAIT: std::time::Duration = std::time::Duration::from_secs(5);

/// 對 `<dir>/daemon.lock` 拿獨佔鎖。拿不到就回錯，呼叫端在**碰 DB 之前**就停住。
#[cfg(unix)]
pub fn lock_dir(dir: &Path, wait: std::time::Duration) -> Result<DirLock> {
    use std::io::{Seek, Write};
    use std::os::unix::io::AsRawFd;

    let path = dir.join("daemon.lock");
    let mut file = std::fs::OpenOptions::new()
        .create(true)
        .read(true)
        .write(true)
        .truncate(false)
        .open(&path)
        .with_context(|| format!("open {}", path.display()))?;
    let deadline = std::time::Instant::now() + wait;
    let mut taken = unsafe { libc::flock(file.as_raw_fd(), libc::LOCK_EX | libc::LOCK_NB) } == 0;
    while !taken && std::time::Instant::now() < deadline {
        std::thread::sleep(std::time::Duration::from_millis(200));
        taken = unsafe { libc::flock(file.as_raw_fd(), libc::LOCK_EX | libc::LOCK_NB) } == 0;
    }
    if !taken {
        let err = std::io::Error::last_os_error();
        let who = std::fs::read_to_string(&path)
            .ok()
            .map(|s| s.trim().to_string())
            .filter(|s| !s.is_empty())
            .unwrap_or_else(|| "pid 不明".to_string());
        bail!(
            "資料目錄 {} 已經有一顆 daemon 佔著（{}；{}）。\
             同一個資料目錄只能有一顆 daemon：要隔離測試請把 --config 指到另一個目錄，\
             資料目錄會跟著設定檔走。",
            dir.display(),
            who,
            err
        );
    }
    file.set_len(0)?;
    file.rewind()?;
    writeln!(file, "pid {}", std::process::id())?;
    file.flush()?;
    Ok(DirLock { file })
}

#[cfg(unix)]
impl Drop for DirLock {
    fn drop(&mut self) {
        use std::os::unix::io::AsRawFd;
        unsafe { libc::flock(self.file.as_raw_fd(), libc::LOCK_UN) };
    }
}

fn expand_tilde(s: &str) -> PathBuf {
    let home = || dirs::home_dir().unwrap_or_else(|| PathBuf::from("."));
    if s == "~" {
        return home();
    }
    match s.strip_prefix("~/") {
        Some(rest) => home().join(rest),
        None => PathBuf::from(s),
    }
}

/// 逐段解析：每走一段就 canonicalize（把途中的 symlink 展開），遇到 `..` 才在**已展開**的路徑上回退。
///
/// 不能先在字面上消掉 `..`：`/a/link/../state`（link → `/b/c`）真正指的是 `/b/state`。
/// 也不能吞掉 canonicalize 的錯：dangling symlink 或 symlink 迴圈若保留字面、下一個 `..` 又把它 pop 掉，
/// 本該 ENOENT／ELOOP 的路徑就被錯映成另一個能用的目錄，在那裡拿鎖開 DB。所以只有「這一段真的不存在」
/// （`symlink_metadata` 回 NotFound）才進入「尾段還沒建立」模式，其餘解析失敗一律回錯、拒絕啟動。
fn normalize(p: &Path) -> Result<PathBuf> {
    use std::path::Component;
    let abs = if p.is_absolute() {
        p.to_path_buf()
    } else {
        std::env::current_dir().context("current dir")?.join(p)
    };
    let mut out = PathBuf::from("/");
    let mut pending = 0usize;
    for comp in abs.components() {
        match comp {
            Component::Prefix(prefix) => out = PathBuf::from(prefix.as_os_str()),
            Component::RootDir => out.push(comp.as_os_str()),
            Component::CurDir => {}
            Component::ParentDir => {
                out.pop();
                pending = pending.saturating_sub(1);
            }
            Component::Normal(name) => {
                out.push(name);
                if pending > 0 {
                    pending += 1;
                    continue;
                }
                match std::fs::symlink_metadata(&out) {
                    Err(e) if e.kind() == std::io::ErrorKind::NotFound => pending = 1,
                    Err(e) => bail!("無法解析路徑 {}：{e}", out.display()),
                    Ok(_) => match am_config::canonicalize(&out) {
                        Ok(real) => out = real,
                        Err(e) => bail!(
                            "{} 是解析不了的 symlink（{e}）：拒絕把它當成資料目錄的一段",
                            out.display()
                        ),
                    },
                }
            }
        }
    }
    Ok(out)
}

/// symlink 別名（`/tmp` vs `/private/tmp`）、`..`、還不存在的目錄都要算同一個。
fn same_dir(a: &Path, b: &Path) -> Result<bool> {
    Ok(normalize(a)? == normalize(b)?)
}

#[cfg(test)]
mod tests {
    use super::*;

    /// 若 listen port 已被佔用，`serve` 必須在啟動 autostart、poller 與主機 supervisor 前失敗。
    /// 這個 future 代表 bind 後才允許執行的啟動副作用；bind 失敗時不得 poll 它。
    #[tokio::test]
    async fn occupied_listen_port_does_not_start_boot_side_effects() {
        use std::sync::{atomic::{AtomicBool, Ordering}, Arc};

        let reserved = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = reserved.local_addr().unwrap();
        let started = Arc::new(AtomicBool::new(false));
        let mark_started = started.clone();
        let result = bind_then(addr, move |_listener| async move {
            mark_started.store(true, Ordering::SeqCst);
            Ok::<_, anyhow::Error>(())
        }).await;
        assert!(result.is_err(), "occupied listener must fail startup");
        assert!(!started.load(Ordering::SeqCst), "background startup effects must not run when bind fails");
    }

    fn same(a: &Path, b: &Path) -> bool {
        same_dir(a, b).unwrap()
    }

    fn tmp(name: &str) -> PathBuf {
        let d = crate::testing::track(std::env::temp_dir().join(format!("am-startup-{name}-{}", crate::db::ulid())));
        std::fs::create_dir_all(&d).unwrap();
        d
    }

    #[test]
    fn config_in_another_dir_takes_its_db_with_it() {
        let dir = tmp("iso");
        let cfg = config_path(Some(dir.join("config.toml")), None).unwrap();
        let got = data_dir(&cfg, true, None, None).unwrap();
        assert!(same(&got, &dir), "{} != {}", got.display(), dir.display());
        assert!(!same(&got, &default_dir()), "不得沿用 ~/.config/agents-manager");
        std::fs::remove_dir_all(&dir).ok();
    }

    /// 目錄還不存在、`/tmp` 是 symlink、路徑裡有 `..`、寫成裸 `~`——都不能被當成「不一致」而拒絕啟動。
    #[test]
    fn aliases_and_missing_dirs_still_count_as_the_same_dir() {
        let dir = tmp("alias");
        let cfg = dir.join("config.toml");
        let missing = dir.join("state");
        assert!(same(&missing, &dir.join("sub/../state")), "`..` 要先摺疊");
        data_dir(&cfg, true, Some("state"), Some(dir.join("state"))).unwrap();
        data_dir(&cfg, true, Some("state"), Some(dir.join("sub/../state"))).unwrap();
        let slash_tmp = PathBuf::from("/tmp").join(dir.file_name().unwrap());
        if slash_tmp.exists() {
            assert!(same(&slash_tmp, &dir));
        }
        assert_eq!(expand_tilde("~"), dirs::home_dir().unwrap_or_else(|| PathBuf::from(".")));
        assert_eq!(data_dir(&cfg, true, Some("~"), None).unwrap(), normalize(&expand_tilde("~")).unwrap());
        std::fs::remove_dir_all(&dir).ok();
    }

    /// serve 的前半段：拿不到鎖時**一個檔都不能建**——`ConfigStore::load` 會寫一份預設 config，
    /// 那是共用設定，第二顆程序不該碰得到。
    #[test]
    fn prepare_touches_nothing_until_it_holds_the_lock() {
        let dir = tmp("prepare");
        let cfg = dir.join("config.toml");
        let held = lock_dir(&dir, std::time::Duration::ZERO).unwrap();

        let err = prepare(Some(cfg.clone()), None, std::time::Duration::ZERO).unwrap_err().to_string();
        assert!(err.contains("已經有一顆 daemon"), "{err}");
        assert!(!cfg.exists(), "拒絕啟動時不該寫出預設 config");
        let left: Vec<String> =
            std::fs::read_dir(&dir).unwrap().map(|e| e.unwrap().file_name().to_string_lossy().into()).collect();
        assert_eq!(left, vec!["daemon.lock".to_string()], "除了鎖檔什麼都不該產生");

        drop(held);
        let ready = prepare(Some(cfg.clone()), None, std::time::Duration::ZERO).unwrap();
        assert!(same(&ready.dir, &dir), "{} != {}", ready.dir.display(), dir.display());
        assert!(!cfg.exists(), "prepare 自己也不寫 config，那是拿鎖之後的事");
        let err = confirm_data_dir(&ready, Some("elsewhere"), true).unwrap_err().to_string();
        assert!(err.contains("拿鎖之後"), "{err}");
        confirm_data_dir(&ready, None, true).unwrap();
        std::fs::remove_dir_all(&dir).ok();
    }

    /// `~/.config/agents-manager/config.toml` 是指到 dotfiles 的 symlink，launchd 用 `--config` 指著它啟動：
    /// 資料目錄還是 symlink 所在的目錄，不能搬到 symlink 目標那邊開一顆空 DB（review3 c3 L6）。
    #[test]
    fn a_symlinked_config_file_keeps_the_data_dir_where_the_link_is() {
        let root = tmp("cfglink");
        let home = root.join("home");
        let dotfiles = root.join("dotfiles");
        std::fs::create_dir_all(&home).unwrap();
        std::fs::create_dir_all(&dotfiles).unwrap();
        std::fs::write(dotfiles.join("config.toml"), "[server]\nlisten = '127.0.0.1:7799'\n").unwrap();
        std::os::unix::fs::symlink(dotfiles.join("config.toml"), home.join("config.toml")).unwrap();

        let cfg = config_path(Some(home.join("config.toml")), None).unwrap();
        assert!(same(cfg.parent().unwrap(), &home), "設定檔路徑留在 symlink 那邊：{}", cfg.display());
        let dir = data_dir(&cfg, true, peek_data_dir(&cfg).as_deref(), None).unwrap();
        assert!(same(&dir, &home), "資料目錄 {} 應該是 symlink 所在的目錄", dir.display());
        assert!(!same(&dir, &dotfiles), "不能搬到 symlink 目標的目錄");
        data_dir(&cfg, true, None, Some(home.clone())).unwrap();
        std::os::unix::fs::symlink(&home, root.join("home-alias")).unwrap();
        let aliased = config_path(Some(root.join("home-alias/config.toml")), None).unwrap();
        assert!(same(&data_dir(&aliased, true, None, None).unwrap(), &home));
        std::os::unix::fs::symlink(root.join("nowhere.toml"), home.join("dangling.toml")).unwrap();
        let err = config_path(Some(home.join("dangling.toml")), None).unwrap_err();
        assert!(format!("{err:#}").contains("symlink"), "{err:#}");
        std::fs::remove_dir_all(&root).ok();
    }

    /// 先在字面上消 `..` 會錯解 symlink：`/a/link/../state`（link → `/b/c`）真正是 `/b/state`。
    #[test]
    fn parent_dir_after_a_symlink_resolves_to_the_link_target() {
        let root = tmp("symlink");
        let a = root.join("a");
        let bc = root.join("b/c");
        std::fs::create_dir_all(&a).unwrap();
        std::fs::create_dir_all(&bc).unwrap();
        std::os::unix::fs::symlink(&bc, a.join("link")).unwrap();

        let got = normalize(&a.join("link/../state")).unwrap();
        assert!(same(&got, &root.join("b/state")), "{} 應該落在 b/ 底下", got.display());
        assert!(!same(&got, &a.join("state")), "字面摺疊會算成 a/state，那會鎖錯 DB");
        data_dir(&a.join("link/config.toml"), true, None, Some(bc.clone())).unwrap();
        std::fs::remove_dir_all(&root).ok();
    }

    /// dangling symlink、symlink 迴圈不能被當成「尾段還沒建立」：保留字面再被 `..` pop 掉，
    /// 就會把本該 ENOENT／ELOOP 的路徑錯映成另一個能用的目錄（sol 三輪）。
    #[test]
    fn unresolvable_symlinks_are_refused_not_guessed() {
        let root = tmp("badlink");
        let real = root.join("real");
        std::fs::create_dir_all(&real).unwrap();

        std::os::unix::fs::symlink(root.join("nowhere"), root.join("dangling")).unwrap();
        std::os::unix::fs::symlink(root.join("self"), root.join("self")).unwrap();
        std::os::unix::fs::symlink(root.join("loop-b"), root.join("loop-a")).unwrap();
        std::os::unix::fs::symlink(root.join("loop-a"), root.join("loop-b")).unwrap();

        for bad in ["dangling/../real", "dangling", "self/../real", "loop-a/../real", "loop-b/state"] {
            let err = normalize(&root.join(bad)).unwrap_err().to_string();
            assert!(err.contains("symlink"), "{bad}: {err}");
            let cfg = root.join("config.toml");
            assert!(data_dir(&cfg, true, Some(&root.join(bad).to_string_lossy()), None).is_err(), "{bad}");
        }

        std::os::unix::fs::symlink(&real, root.join("good")).unwrap();
        let got = normalize(&root.join("good/../new/tail")).unwrap();
        assert_eq!(got, normalize(&root).unwrap().join("new/tail"));
        let back = normalize(&root.join("new/../good")).unwrap();
        assert_eq!(back, normalize(&real).unwrap());
        std::fs::remove_dir_all(&root).ok();
    }

    /// 真的走一次 serve 的前半段（prepare → 載入設定 → 確認 → 開 DB），順序性質才驗得到。
    #[tokio::test]
    async fn first_boot_persists_local_only_before_creating_the_database() {
        let dir = tmp("external-access-first-boot");
        let path = dir.join("config.toml");
        let instance = open_instance(Some(path.clone()), None, std::time::Duration::ZERO)
            .await
            .unwrap();
        instance.pool.close().await;
        drop(instance);

        let prepared = prepare(Some(path.clone()), None, std::time::Duration::ZERO).unwrap();
        assert!(prepared.existing_install, "the database is now evidence of an existing install");
        let loaded = crate::runners::app_ports_p2::load_config(path).await.unwrap();
        assert_eq!(loaded.get().await.server.external_access, Some(false));
    }

    #[tokio::test]
    async fn open_instance_writes_nothing_until_it_owns_the_dir() {
        let dir = tmp("open");
        let cfg = dir.join("config.toml");
        let held = lock_dir(&dir, std::time::Duration::ZERO).unwrap();

        let err = match open_instance(Some(cfg.clone()), None, std::time::Duration::ZERO).await {
            Err(e) => e.to_string(),
            Ok(_) => panic!("鎖被別人拿著時不該開得起來"),
        };
        assert!(err.contains("已經有一顆 daemon"), "{err}");
        let left: Vec<String> =
            std::fs::read_dir(&dir).unwrap().map(|e| e.unwrap().file_name().to_string_lossy().into()).collect();
        assert_eq!(left, vec!["daemon.lock".to_string()], "config、sqlite、ui-token 都不該生出來");

        drop(held);
        let inst = open_instance(Some(cfg.clone()), None, std::time::Duration::ZERO).await.unwrap();
        assert!(same(&inst.dir, &dir));
        assert!(dir.join("agents-manager.sqlite3").exists(), "DB 開在設定檔旁邊");
        assert!(!default_dir().join("agents-manager.sqlite3").starts_with(&dir));
        assert!(cfg.exists(), "拿到鎖之後才寫出預設 config");
        let slug = inst.slug.clone().expect("非預設資料目錄＝隔離實例");
        assert_eq!(remote_root_for(Some(&slug)), format!("{REMOTE_ROOT}/instances/{slug}"));
        assert_eq!(instance_slug(&default_dir()).unwrap(), None);
        assert_eq!(instance_slug(&dir).unwrap(), Some(slug), "同一個目錄每次都算出同一個名字");

        inst.pool.close().await;
        drop(inst.lock);
        std::fs::remove_dir_all(&dir).ok();
    }

    /// `AM_DATA_DIR` 是參數，不是行程 env：拿鎖前的解析與拿鎖後的確認用**同一份**。
    /// 行程 env 帶著 pane 注入的 `AM_DATA_DIR` 時，上面兩支測試照樣綠（review3 c3 L8）。
    #[test]
    fn prepare_uses_the_env_dir_it_was_given() {
        let dir = tmp("envarg");
        let cfg = dir.join("config.toml");
        let other = tmp("envarg-other");
        let err = prepare(Some(cfg.clone()), Some(other.clone()), std::time::Duration::ZERO).unwrap_err().to_string();
        assert!(err.contains("AM_DATA_DIR") && err.contains("拒絕啟動"), "{err}");
        assert!(!dir.join("daemon.lock").exists(), "不一致時連鎖檔都不該建");

        let ready = prepare(Some(cfg.clone()), Some(dir.clone()), std::time::Duration::ZERO).unwrap();
        assert!(same(&ready.dir, &dir));
        confirm_data_dir(&ready, None, true).expect("確認沿用傳進來的那份 AM_DATA_DIR");
        drop(ready);
        std::fs::remove_dir_all(&dir).ok();
        std::fs::remove_dir_all(&other).ok();
    }

    #[test]
    fn peek_reads_data_dir_without_creating_anything() {
        let dir = tmp("peek");
        let cfg = dir.join("config.toml");
        assert_eq!(peek_data_dir(&cfg), None, "檔案不存在就是 None，不是建一份");
        assert!(!cfg.exists());
        std::fs::write(&cfg, "[server]\nlisten = '127.0.0.1:7799'\ndata_dir = '/tmp/am-iso'\n").unwrap();
        assert_eq!(peek_data_dir(&cfg).as_deref(), Some("/tmp/am-iso"));
        std::fs::write(&cfg, "這不是 toml =\n").unwrap();
        assert_eq!(peek_data_dir(&cfg), None);
        std::fs::remove_dir_all(&dir).ok();
    }

    #[test]
    fn no_config_flag_keeps_the_default_dir() {
        let cfg = config_path(None, None).unwrap();
        assert_eq!(cfg, default_dir().join("config.toml"));
        assert!(same(&data_dir(&cfg, false, None, None).unwrap(), &default_dir()));
    }

    #[test]
    fn explicit_data_dir_in_the_config_wins() {
        let dir = tmp("explicit");
        let data = dir.join("state");
        let cfg = dir.join("config.toml");
        let got = data_dir(&cfg, true, Some(data.to_str().unwrap()), None).unwrap();
        assert!(same(&got, &data), "{} != {}", got.display(), data.display());
        assert!(same(&data_dir(&cfg, true, Some("state"), None).unwrap(), &data));
        std::fs::remove_dir_all(&dir).ok();
    }

    #[test]
    fn env_data_dir_that_disagrees_with_config_refuses() {
        let iso = tmp("env-iso");
        let cfg = iso.join("config.toml");
        let err = data_dir(&cfg, true, None, Some(default_dir())).unwrap_err().to_string();
        assert!(err.contains("AM_DATA_DIR"), "{err}");
        assert!(err.contains("拒絕啟動"), "{err}");
        data_dir(&cfg, true, None, Some(iso.clone())).unwrap();
        std::fs::remove_dir_all(&iso).ok();
    }

    #[test]
    fn a_second_daemon_on_the_same_dir_is_refused() {
        let dir = tmp("lock");
        let first = lock_dir(&dir, std::time::Duration::ZERO).unwrap();
        let err = lock_dir(&dir, std::time::Duration::ZERO).unwrap_err().to_string();
        assert!(err.contains("已經有一顆 daemon"), "{err}");
        assert!(err.contains(&format!("pid {}", std::process::id())), "{err}");
        let lock_file = dir.join("daemon.lock");
        drop(first);
        lock_dir(&dir, std::time::Duration::ZERO).unwrap();
        assert!(lock_file.exists());
        std::fs::remove_dir_all(&dir).ok();
    }
}

#[cfg(windows)]
pub fn lock_dir(dir: &Path, wait: std::time::Duration) -> Result<DirLock> {
    use std::io::Write;

    const ERROR_SHARING_VIOLATION: i32 = 32;
    let path = dir.join("daemon.lock");
    let deadline = std::time::Instant::now() + wait;
    let mut file = loop {
        match am_config::windows_fs::open_instance_lock(&path) {
            Err(e) if e.raw_os_error() == Some(ERROR_SHARING_VIOLATION) && std::time::Instant::now() < deadline => {
                std::thread::sleep(std::time::Duration::from_millis(200));
            }
            Err(e) if e.raw_os_error() == Some(ERROR_SHARING_VIOLATION) => {
                let who = std::fs::read_to_string(&path).ok().map(|s| s.trim().to_string()).filter(|s| !s.is_empty()).unwrap_or_else(|| "pid 不明".into());
                bail!("資料目錄 {} 已經有一顆 daemon 佔著（{who}；{e}）。同一個資料目錄只能有一顆 daemon。", dir.display());
            }
            result => break result.with_context(|| format!("open {}", path.display()))?,
        }
    };
    file.set_len(0)?;
    writeln!(file, "pid {}", std::process::id())?;
    Ok(DirLock { file })
}
