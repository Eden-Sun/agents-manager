//! claude 撞 5 小時上限後的低優先權（#2331）：按鈕（`POST /api/bots/{id}/low-priority`）與自動開關。
//! 判斷與狀態在 `am_base::low_priority`；這裡只負責讀設定、送指令、把結果寫回狀態。
use std::collections::HashMap;
use std::sync::{Arc, Mutex};

use am_base::low_priority::{self, Action};

use crate::db;
use crate::lifecycle::{self, LcError};
use crate::state::App;

static LAST_AUTO: Mutex<Option<HashMap<String, String>>> = Mutex::new(None);

fn last_auto(bot_id: &str) -> Option<String> {
    LAST_AUTO.lock().unwrap_or_else(|e| e.into_inner()).as_ref().and_then(|m| m.get(bot_id).cloned())
}

fn remember_auto(bot_id: &str, at: Option<&str>) {
    let mut g = LAST_AUTO.lock().unwrap_or_else(|e| e.into_inner());
    let map = g.get_or_insert_with(Default::default);
    match at {
        Some(at) => {
            map.insert(bot_id.to_string(), at.to_string());
        }
        None => {
            map.remove(bot_id);
        }
    }
}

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
    let now = db::now();
    let action = low_priority::action_for(&low_priority::state(&bot.id), &now);
    let hit = crate::runners::quota::try_limit_hit_for_bot(app, bot).await.ok().flatten();
    let out = lifecycle::low_priority(app, &bot.id).await?;
    match action {
        Action::Start => low_priority::mark_started(&bot.id, hit.and_then(|h| h.until)),
        Action::Stop => low_priority::mark_stopped(&bot.id),
    }
    tracing::info!(bot = %bot.id, ?action, "claude low-priority toggled");
    Ok((action, out.run_id))
}

/// 撞限橫幅剛記下（claude）：開關開著、撞 5 小時、這次還沒送過，就在背景送一次。送失敗就忘掉這次撞限，下一次撞限再試。
pub async fn on_claude_limit_hit(app: &Arc<App>, bot: &db::Bot) {
    let enabled = enabled_for(app, bot).await;
    let Ok(Some(hit)) = crate::runners::quota::try_limit_hit_for_bot(app, bot).await else { return };
    let now = db::now();
    if !low_priority::should_auto_send(enabled, &low_priority::state(&bot.id), &now, hit.bucket.as_deref(), &hit.at, last_auto(&bot.id).as_deref()) {
        return;
    }
    remember_auto(&bot.id, Some(&hit.at));
    let (app, bot) = (app.clone(), bot.clone());
    tokio::spawn(async move {
        if let Err(e) = press(&app, &bot).await {
            tracing::warn!(bot = %bot.id, error = ?e, "auto low-priority did not go out; the next limit hit retries");
            remember_auto(&bot.id, None);
        }
    });
}
