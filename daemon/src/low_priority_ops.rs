//! claude 撞 5 小時上限後的低優先權（#2331）：按鈕（`POST /api/bots/{id}/low-priority`）與自動開關。
//! 判斷與狀態在 `am_base::low_priority`；這裡只負責讀設定、送指令、送完讀一次畫面把結果寫回狀態。
use std::sync::Arc;

use am_base::low_priority::{self, Action};

use crate::db;
use crate::lifecycle::{self, LcError};
use crate::state::App;

const OBSERVE_DELAY: std::time::Duration = std::time::Duration::from_secs(2);

/// `[[projects.bots]] auto_low_priority` 有寫就回那個值；沒寫回 `None`（照角色預設）。
pub fn configured_auto(projects: &[crate::config::ProjectCfg], bot_id: &str) -> Option<bool> {
    projects.iter().flat_map(|p| p.bots.iter()).find(|b| b.id.as_deref() == Some(bot_id)).and_then(|b| b.auto_low_priority)
}

pub async fn enabled_for(app: &Arc<App>, bot: &db::Bot) -> bool {
    let cfg = app.cfg.get().await;
    low_priority::auto_enabled(configured_auto(&cfg.projects, &bot.id), bot.role.as_deref())
}

pub fn state_json(bot_id: &str) -> serde_json::Value {
    let st = low_priority::state(bot_id);
    let now = db::now();
    serde_json::json!({"active": st.active_at(&now), "until": st.until, "waiting": st.waiting, "exhausted": st.exhausted})
}

/// 按一下：沒在低優先權就送（開始），在低優先權就送（停止）。同一個指令。
pub async fn press(app: &Arc<App>, bot: &db::Bot) -> Result<(Action, String), LcError> {
    let hit = crate::runners::quota::try_limit_hit_for_bot(app, bot).await.ok().flatten();
    press_with(app, bot, hit.and_then(|h| h.until)).await
}

async fn press_with(app: &Arc<App>, bot: &db::Bot, until: Option<String>) -> Result<(Action, String), LcError> {
    let action = low_priority::action_for(&low_priority::state(&bot.id), &db::now());
    let out = lifecycle::low_priority(app, &bot.id).await?;
    match action {
        Action::Start => low_priority::mark_started(&bot.id, until, chrono::Utc::now()),
        Action::Stop => low_priority::mark_stopped(&bot.id),
    }
    schedule_observe(app, &bot.id);
    tracing::info!(bot = %bot.id, ?action, "claude low-priority toggled");
    Ok((action, out.run_id))
}

/// 新的一則 5 小時撞限（`turn_error` 判定是新的才叫）：開關開著、沒在低優先權中、本週沒用完，就在背景送一次。
/// 同一次撞限不會再叫到這裡（那份紀錄已持久化），所以不必另外記「送過了」；送失敗就不重試，等下一次撞限。
pub async fn on_claude_limit_hit(app: &Arc<App>, bot: &db::Bot, hit: &am_base::quota::LimitHit) {
    let enabled = enabled_for(app, bot).await;
    if !low_priority::should_auto_send(enabled, &low_priority::state(&bot.id), &db::now(), hit.bucket.as_deref()) {
        return;
    }
    let (app, bot, until) = (app.clone(), bot.clone(), hit.until.clone());
    tokio::spawn(Box::pin(async move {
        if let Err(e) = press_with(&app, &bot, until).await {
            tracing::warn!(bot = %bot.id, error = ?e, "auto low-priority did not go out; the next new limit hit tries again");
        }
    }));
}

/// 送完讀一次畫面：CLI 對 `/low-priority` 的回應（`Continuing now…`／`Lower priority until…`／`…mode is back on`）就在那裡。
fn schedule_observe(app: &Arc<App>, bot_id: &str) {
    let (app, bot_id) = (app.clone(), bot_id.to_string());
    tokio::spawn(Box::pin(async move {
        tokio::time::sleep(OBSERVE_DELAY).await;
        if let Err(e) = observe_now(&app, &bot_id).await {
            tracing::debug!(bot = %bot_id, error = ?e, "low-priority screen read did not complete");
        }
    }));
}

async fn observe_now(app: &Arc<App>, bot_id: &str) -> anyhow::Result<()> {
    let Some(run) = db::active_run(&app.db, bot_id).await.map_err(|e| anyhow::anyhow!("{e:?}"))? else { return Ok(()) };
    let Some(pane) = run.pane_id.clone() else { return Ok(()) };
    let client = lifecycle::client_for_run(app.as_ref(), &run).await.map_err(|e| anyhow::anyhow!("{e:?}"))?;
    let read = client.pane_read(&pane, "recent_unwrapped", 160).await?;
    low_priority::observe_screen(bot_id, &read.text, chrono::Utc::now());
    Ok(())
}
