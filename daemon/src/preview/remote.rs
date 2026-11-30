//! 遠端主機（m4p 之類）的預覽辨識（SPEC §6.12，第一期 P1a）：經既有 SSH 連線（`HostConn`）跑有逾時的
//! `ps`／`lsof`／`git`，讓 [`PreviewEnv`] 的掃描、repo 判斷、port 換主在遠端一樣成立。
//!
//! 遠端只做 attach：沒有 pane、不起行程、不 kill 行程。macOS 沒有 `/proc`，cwd 一律用 `lsof -d cwd`。
//! 查詢全走 [`RemoteShell`]，測試換成假的輸出，不碰真 SSH。

use super::{join_servers, parse_lsof_cwd, parse_ps_commands, PreviewEnv, RepoKey, ViteProc};
use crate::state::App;
use futures::future::BoxFuture;
use std::sync::Arc;
use std::time::Duration;

/// 一次遠端查詢的上限：SSH 卡住不能拖住預覽的全域鎖。
const REMOTE_TIMEOUT: Duration = Duration::from_secs(10);
const SPLIT: &str = "__AGM_PREVIEW_SPLIT__";

/// 在遠端主機跑一段 sh；`None`＝問不到（主機不認得、沒連上、逾時、ssh 失敗），不是「沒有輸出」。
pub trait RemoteShell: Send + Sync {
    fn run<'a>(&'a self, script: &'a str) -> BoxFuture<'a, Option<String>>;
}

/// 正式版：`HostManager` 裡那台主機的 `HostConn`（共用 ControlMaster）。
pub struct HostShell {
    pub app: Arc<App>,
    pub host: String,
}

impl RemoteShell for HostShell {
    fn run<'a>(&'a self, script: &'a str) -> BoxFuture<'a, Option<String>> {
        Box::pin(async move {
            let conn = crate::hosts::HostsAccess::hosts(self.app.as_ref()).get(&self.host).await?;
            if conn.is_local() || !conn.is_connected() {
                return None;
            }
            match conn.ssh_exec_path_timeout(script, REMOTE_TIMEOUT).await {
                Ok(out) => Some(out),
                Err(e) => {
                    tracing::debug!(host = %self.host, error = %e, "preview: remote query failed");
                    None
                }
            }
        })
    }
}

/// 遠端主機的 [`PreviewEnv`]：只有查詢，沒有 pane。
pub struct RemoteEnv {
    pub shell: Arc<dyn RemoteShell>,
}

/// 一次 SSH 拿齊三份：每個 pid 的命令列、全機 listen 的 port、那些 pid 的 cwd。
pub fn scan_script() -> String {
    format!(
        "ps -axo pid=,command= 2>/dev/null; echo {SPLIT}; lsof -nP -iTCP -sTCP:LISTEN -Fpn 2>/dev/null; echo {SPLIT}; \
         p=$(lsof -nP -iTCP -sTCP:LISTEN -t 2>/dev/null | sort -u | tr '\\n' ',' | sed 's/,$//'); \
         [ -n \"$p\" ] && lsof -nP -a -d cwd -p \"$p\" -Fpn 2>/dev/null; true"
    )
}

/// [`scan_script`] 的輸出 → dev server；少了分隔線（腳本沒跑完）＝`None`。
pub fn parse_scan(out: &str, roots: &[String]) -> Option<Vec<ViteProc>> {
    let mut parts = out.split(SPLIT);
    let (ps, listen, cwd) = (parts.next()?, parts.next()?, parts.next()?);
    let ports = crate::panes::parse_lsof(listen);
    if ports.is_empty() {
        return Some(Vec::new());
    }
    Some(join_servers(&ports, &parse_lsof_cwd(cwd), &parse_ps_commands(ps), roots, -1))
}

pub fn port_script(port: u16) -> String {
    format!("lsof -nP -iTCP:{port} -sTCP:LISTEN -t 2>/dev/null; true")
}

/// common dir 在遠端解成絕對路徑（`pwd -P`），本機不 canonicalize：那是別台機器的路徑。
pub fn repo_script(dir: &str) -> String {
    let q = crate::hosts::sh_quote(dir);
    format!(
        "cd {q} 2>/dev/null || exit 0; c=$(git rev-parse --git-common-dir 2>/dev/null) || exit 0; \
         (cd \"$c\" 2>/dev/null && pwd -P); echo {SPLIT}; git config --get remote.origin.url 2>/dev/null; true"
    )
}

pub fn parse_repo(out: &str) -> Option<RepoKey> {
    let (common, origin) = out.split_once(SPLIT)?;
    let common = common.trim();
    if !common.starts_with('/') {
        return None;
    }
    let origin = Some(origin.trim().to_string()).filter(|o| !o.is_empty());
    Some(RepoKey { common: common.to_string(), origin })
}

impl PreviewEnv for RemoteEnv {
    fn spawn<'a>(&'a self, _target_pane: &'a str, _cwd: &'a str, _cmd: &'a str) -> BoxFuture<'a, anyhow::Result<String>> {
        Box::pin(async { anyhow::bail!("remote_spawn_unsupported") })
    }
    fn pane_alive<'a>(&'a self, _pane_id: &'a str) -> BoxFuture<'a, Option<bool>> {
        Box::pin(async { None })
    }
    fn pane_tail<'a>(&'a self, _pane_id: &'a str) -> BoxFuture<'a, String> {
        Box::pin(async { String::new() })
    }
    fn close_pane<'a>(&'a self, _pane_id: &'a str) -> BoxFuture<'a, bool> {
        Box::pin(async { false })
    }
    fn port_listening(&self, port: u16) -> BoxFuture<'_, bool> {
        Box::pin(async move { self.port_state(port).await.unwrap_or(false) })
    }
    /// SSH 問不到＝`None`（沒變），問到了才有「在聽／沒人聽」。
    fn port_state(&self, port: u16) -> BoxFuture<'_, Option<bool>> {
        Box::pin(async move { self.shell.run(&port_script(port)).await.map(|o| !o.trim().is_empty()) })
    }
    fn scan_servers<'a>(&'a self, roots: &'a [String]) -> BoxFuture<'a, Option<Vec<ViteProc>>> {
        Box::pin(async move { parse_scan(&self.shell.run(&scan_script()).await?, roots) })
    }
    fn pane_listeners<'a>(&'a self, _pane_id: &'a str) -> BoxFuture<'a, Option<Vec<(String, u16)>>> {
        Box::pin(async { None })
    }
    fn repo_key<'a>(&'a self, dir: &'a str) -> BoxFuture<'a, Option<RepoKey>> {
        Box::pin(async move { parse_repo(&self.shell.run(&repo_script(dir)).await?) })
    }
}

/// 遠端沒有本機那套 vite 設定檔偵測：落在 bot 工作目錄底下（含正好等於）的 dev server 都算同一份 checkout，
/// 工作目錄本身排最前面。
pub fn same_dirs(base: &str, scan: &[ViteProc]) -> Vec<std::path::PathBuf> {
    let roots = [base.to_string()];
    let mut v = vec![std::path::PathBuf::from(base)];
    for p in scan {
        let d = std::path::PathBuf::from(&p.cwd);
        if super::under_any(&p.cwd, &roots) && !v.contains(&d) {
            v.push(d);
        }
    }
    v
}
