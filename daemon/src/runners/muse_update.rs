//! muse 的更新通知（SPEC §12b）：磁碟上已是新版、這個 run 還跑舊版才寫 `runs.update_notice`，重啟批次據此挑候選。
//! 執行中的版本只看 pane 前景行程的執行檔名 `muse-bin-<版本>`；讀不出來就沒有通知，不猜。還沒安裝的新版走上游快照，不寫在這裡。

use std::sync::Arc;

use crate::capabilities::{BotStatusEmit, Db, HerdrRoutes};
use crate::db;
use crate::herdr::HerdrClient;
use crate::hosts::{HostFence, HostsAccess};
use crate::muse_identity::{installed_text, KIND};
use crate::state::App;

async fn running_version(client: &HerdrClient, pane: &str) -> anyhow::Result<Option<Option<String>>> {
    let argvs: Vec<String> = client
        .pane_process_info(pane)
        .await?
        .into_iter()
        .map(|p| if p.argv.is_empty() { p.argv0.unwrap_or_default() } else { p.argv.join(" ") })
        .collect();
    if argvs.is_empty() {
        return Ok(None);
    }
    Ok(Some(crate::memproc::muse_version_of(argvs.iter().map(String::as_str))))
}

/// `None`＝主機換代了，沒有寫；`Some(false)`＝本來就是這個值，或同時被別的寫入改掉。
async fn write_notice(
    app: &(impl BotStatusEmit + Db + HostsAccess),
    run: &db::Run,
    notice: Option<&str>,
    fence: &HostFence,
) -> anyhow::Result<Option<bool>> {
    if notice == run.update_notice.as_deref() {
        return Ok(Some(false));
    }
    let update = async {
        sqlx::query("UPDATE runs SET update_notice = ? WHERE id = ? AND update_notice IS ?")
            .bind(notice)
            .bind(&run.id)
            .bind(run.update_notice.as_deref())
            .execute(app.db())
            .await
    };
    let Some(result) = app.hosts().run_if_current(fence, update).await else { return Ok(None) };
    let changed = result?.rows_affected() == 1;
    if changed {
        app.emit_bot_status(&run.bot_id).await;
    }
    Ok(Some(changed))
}

/// 巡邏一顆 muse run。磁碟版本這一輪讀不到、或 pane 前景行程清單是空的，就留著既有通知；herdr 讀不到 pane 的行程也不改。
pub async fn sync(app: &Arc<App>, run: &db::Run, client: &HerdrClient, pane: &str) {
    if crate::background_jobs::known(app, &run.id).is_some_and(|n| n > 0) {
        crate::runners::background_jobs::refresh(app, run, KIND).await;
    }
    let Ok(Some(running)) = running_version(client, pane).await else { return };
    let Ok(host) = db::bot_host(&app.db, &run.bot_id).await else { return };
    let Some(disk) = crate::runners::update_watch::disk_version(app, &host, KIND).await else { return };
    let seen = match (disk.version.as_deref(), running.as_deref()) {
        (_, None) => None,
        (Some(disk), Some(running)) => installed_text(disk, running),
        (None, Some(_)) => run.update_notice.clone(),
    };
    if let Err(e) = write_notice(app, run, seen.as_deref(), &disk.fence).await {
        tracing::warn!(run = %run.id, error = %e, "could not write update_notice");
    }
}

/// 剛在這台裝好 `after`：開重啟批次之前，把還跑著舊版的 muse run 標上通知。回寫了幾個；`None`＝主機換代。
pub async fn mark_installed(
    app: &(impl BotStatusEmit + Db + HerdrRoutes + HostsAccess),
    host: &str,
    after: &str,
    fence: &HostFence,
) -> anyhow::Result<Option<usize>> {
    let mut n = 0;
    for run in db::all_active_runs(app.db()).await?.into_iter().filter(|r| r.state == "running") {
        let Some(bot) = db::bot(app.db(), &run.bot_id).await? else { continue };
        if bot.kind != KIND || db::bot_host(app.db(), &run.bot_id).await? != host {
            continue;
        }
        let Some(pane) = run.pane_id.as_deref() else { continue };
        let Some(client) = app.herdr_for_run(&run).await else { continue };
        let running = match running_version(&client, pane).await {
            Ok(Some(v)) => v,
            Ok(None) => continue,
            Err(e) => {
                tracing::warn!(run = %run.id, error = %e, "could not read the running muse version; leaving its update notice alone");
                continue;
            }
        };
        let Some(notice) = running.as_deref().and_then(|running| installed_text(after, running)) else { continue };
        match write_notice(app, &run, Some(&notice), fence).await? {
            Some(true) => n += 1,
            Some(false) => {}
            None => return Ok(None),
        }
    }
    Ok(Some(n))
}

#[cfg(test)]
#[path = "muse_update_tests.rs"]
mod tests;
