//! 卡住回合的 idle 收尾之前，先看 composer 裡是不是還留著這一則（#1897）。
//!
//! 貼字之後 Enter 沒生效、送達證不出來（`delivery='unknown'`、`delivery_verified=0`）的回合，stall watchdog 與重送都只認
//! `delivery='ok'`，`late_proof` 只看「框已經空了」那一種，沒有任何一條路會再看框裡的字。以前閒置滿門檻就收成
//! `completed_fallback`，字留在框裡 34 小時（a-ci優化 2026-10-21 turn `01M5EAEK5Y1HX1DTTQHDGE7QY9`），之後每一則送達都因為
//! 框不是空的而被擋。
//!
//! 收尾前讀一次畫面：
//! - 框裡逐列對得上這一則（[`super::poller::composer_holds_prompt`]）：用掉唯一一次重送額度（`claim_resend`，寫在 DB，
//!   重啟也不會再按第二次），在 host 世代的 fence 裡重讀 run 與 in-flight turn 沒變才補按一次 Enter，這一輪不收、閒置重新計時；
//!   額度已經用掉、字還在：收成 failed＋系統訊息＋`ops_alert`（`undelivered_draft:<turn>`）；收尾前再驗一次框裡仍是這一則，是就清框，不留給下一則（#2570）。
//! - 框裡有字、但對不上（例如 TUI 把長段貼上摺起來）：一個鍵都不按，`ops_alert`（`undelivered_draft_suspect:<turn>`，同一個
//!   key 只寫一次）之後照原本的收尾。
//! - 框是空的：照原本的收尾。
//! - 讀不到畫面：最多等 [`UNREADABLE_ROUNDS`] 輪，這段期間不收；第三輪還讀不到就記一次 WARN、照原本的收尾。

use super::s6_ports::StuckTurnContext;
use super::*;
use std::collections::{HashMap, HashSet};
use std::sync::{Mutex, OnceLock};

/// 讀不到畫面時最多等幾輪 sweep（含第一次）；第這麼多輪還讀不到就照原本的收尾。
pub const UNREADABLE_ROUNDS: u32 = 3;
/// 讀不到的輪數記在記憶體；超過上限時淘汰最舊的一筆。
const UNREADABLE_MAX: usize = 256;
/// 框形狀日誌的長度上限與記錄過的 episode 數上限。
const DIAGNOSE_MAX_CHARS: usize = 200;
const DIAGNOSED_MAX: usize = 256;

/// 收尾前這一步的結論。
#[derive(Debug, PartialEq, Eq)]
pub enum Recovery {
    /// 照原本的收尾（`completed`／`completed_fallback`）。
    Proceed,
    /// 這一輪不收（補按了 Enter、或畫面還讀不到）。
    Wait,
    /// 已經收成 failed（字留在框裡、補按過也沒用）。
    Failed,
}

macro_rules! unreadable_type {
    ($vis:vis,) => {
        /// 讀不到的輪數（以 turn 為鍵）。表滿時新增前先淘汰最舊的一筆：回合若是被別的路收掉（例如 Stop hook），
        /// 它那一筆不會再被 `forget`，不淘汰的話會永遠占著位子、把之後的 turn 擋在等待之外。
        #[derive(Default)]
        $vis struct Unreadable {
            $vis seq: u64,
            /// turn → (讀不到的輪數, 插入序號)。
            $vis rounds: HashMap<String, (u32, u64)>,
        }

        impl Unreadable {
            /// 這一則又讀不到一次：回是否還要再等。
            $vis fn again(&mut self, turn_id: &str, max: usize) -> bool {
                if !self.rounds.contains_key(turn_id) && self.rounds.len() >= max {
                    if let Some(oldest) = self.rounds.iter().min_by_key(|(_, (_, at))| *at).map(|(k, _)| k.clone()) {
                        self.rounds.remove(&oldest);
                    }
                }
                self.seq += 1;
                let at = self.seq;
                let entry = self.rounds.entry(turn_id.to_string()).or_insert((0, at));
                entry.0 += 1;
                if entry.0 < UNREADABLE_ROUNDS {
                    return true;
                }
                self.rounds.remove(turn_id);
                false
            }
        }
    };
}
#[cfg(any(test, feature = "test-hooks"))]
unreadable_type!(pub,);
#[cfg(not(any(test, feature = "test-hooks")))]
unreadable_type!(,);

fn unreadable_rounds() -> &'static Mutex<Unreadable> {
    static ROUNDS: OnceLock<Mutex<Unreadable>> = OnceLock::new();
    ROUNDS.get_or_init(Default::default)
}

fn unreadable_again(turn_id: &str) -> bool {
    unreadable_rounds().lock().unwrap_or_else(|e| e.into_inner()).again(turn_id, UNREADABLE_MAX)
}

fn forget_unreadable(turn_id: &str) {
    unreadable_rounds().lock().unwrap_or_else(|e| e.into_inner()).rounds.remove(turn_id);
}

/// 呼叫端（`stuck_turns::close_stuck`）持 bot 鎖，`run` 是鎖內重讀的、`turn` 是它的 in-flight。
pub async fn before_idle_close(app: &impl StuckTurnContext, run: &db::Run, turn: &db::Turn) -> anyhow::Result<Recovery> {
    if turn.delivery != "unknown" || turn.delivery_verified != 0 {
        return Ok(Recovery::Proceed);
    }
    let sent = super::poller::turn_echo_texts(app, &turn.id).await?;
    if sent.is_empty() {
        return Ok(Recovery::Proceed);
    }
    let Some(bot) = db::bot(app.db(), &run.bot_id).await? else { return Ok(Recovery::Proceed) };
    if crate::config::is_api_kind(&bot.kind) {
        return Ok(Recovery::Proceed);
    }
    let screen = match read_screen(app, run).await {
        Ok(screen) => screen,
        Err(e) => {
            if unreadable_again(&turn.id) {
                tracing::debug!(turn = %turn.id, error = %e, "cannot read the composer before closing an idle turn; waiting for the next sweep");
                return Ok(Recovery::Wait);
            }
            tracing::warn!(turn = %turn.id, bot = %bot.name, reason = "screen_unreadable", error = %e,
                           "could not check the composer for an unsent prompt; closing the idle turn as before");
            return Ok(Recovery::Proceed);
        }
    };
    if sent.iter().any(|p| super::poller::composer_holds_prompt(&bot.kind, &screen, p)) {
        forget_unreadable(&turn.id);
        return still_in_box(app, run, &bot, turn, &sent).await;
    }
    let state = crate::composer_parse::box_state(&bot.kind, &screen);
    match state {
        crate::composer_parse::BoxState::NonEmpty => {
            forget_unreadable(&turn.id);
            diagnose_box_once(&turn.id, &bot.kind, &screen, &sent[0], state);
            alert(app, &bot, turn, "undelivered_draft_suspect",
                  "送達證不出來的回合要收尾時，輸入框裡還有字，但比對不出是不是這一則（可能是 TUI 把長段貼上摺起來了，或是別人打的）。daemon 沒有按任何鍵。",
                  "到終端看這顆 bot 的輸入框：是這一則就按 Enter，不是就自己決定要不要清掉。框裡有字的期間，之後的送達都會被擋。").await;
            Ok(Recovery::Proceed)
        }
        crate::composer_parse::BoxState::Empty => {
            forget_unreadable(&turn.id);
            Ok(Recovery::Proceed)
        }
        crate::composer_parse::BoxState::Unready => {
            diagnose_box_once(&turn.id, &bot.kind, &screen, &sent[0], state);
            if unreadable_again(&turn.id) {
                return Ok(Recovery::Wait);
            }
            alert_unreadable(app, turn, &bot, run).await;
            Ok(Recovery::Proceed)
        }
    }
}

/// 框讀不到、輪數用完才收尾：告警只放 bot、pane、輪數、時間（不放畫面內容）。同一個回合只寫一次（key 去重）。
async fn alert_unreadable(app: &impl StuckTurnContext, turn: &db::Turn, bot: &db::Bot, run: &db::Run) {
    let key = format!("undelivered_draft_unreadable:{}", turn.id);
    let pane = run.pane_id.as_deref().unwrap_or("-");
    let payload = serde_json::json!({
        "source": "daemon",
        "reason": "undelivered_draft_unreadable",
        "subject": bot.name,
        "bot_id": bot.id,
        "bot_name": bot.name,
        "pane": pane,
        "rounds": UNREADABLE_ROUNDS,
        "at": db::now(),
        "detail": format!("bot `{}`（{}）pane `{pane}`：送達證不出來的回合要收尾時，輸入框連續 {UNREADABLE_ROUNDS} 輪讀不到；已照原本收尾，daemon 沒有按任何鍵。", bot.name, bot.id),
        "action": "到終端看這顆 bot 的輸入框：字還在就自己決定要不要送；框讀得到之後的送達才會恢復。",
    });
    match crate::supervisor_inbox::push_inbox(app.db(), &key, "ops_alert", None, Some(&bot.id), None, &payload).await {
        Ok(Some(_)) => app.emit("supervisor_changed", serde_json::json!({ "ops_alert": key })).await,
        Ok(None) => {}
        Err(e) => tracing::warn!(bot = %bot.name, error = %e, "could not queue the unreadable composer ops_alert"),
    }
}

/// 日誌用的框形狀（#1984 D）：只有行數、位置、字元數與固定字樣，**不含畫面文字**。
fn box_shape(kind: &str, screen: &str, sent: &str, state: crate::composer_parse::BoxState) -> String {
    let lines: Vec<&str> = screen.lines().collect();
    let from = lines.len().saturating_sub(super::poller::COMPOSER_TAIL);
    let glyph = match kind {
        "codex" => '›',
        "agy" => '>',
        _ => '❯',
    };
    let glyph_row = lines.iter().rposition(|l| crate::composer_parse::strip_ansi(l).trim_start().starts_with(glyph));
    let num = |n: Option<usize>| n.map_or_else(|| "none".to_string(), |n| n.to_string());
    let edge_col = glyph_row.and_then(|i| lines[i].chars().position(is_box_char));
    let edge_rows = lines[from..].iter().filter(|l| l.chars().any(is_box_char)).count();
    let folded = lines[from..].iter().find_map(|l| folded_chars(l));
    let shape = format!(
        "state={state:?} rows={} glyph_row={} from_bottom={} glyph_in_tail={} edge_col={} edge_rows_in_tail={edge_rows} folded_chars={} sent_chars={}",
        lines.len(),
        num(glyph_row),
        num(glyph_row.map(|i| lines.len() - i)),
        glyph_row.is_some_and(|i| i >= from),
        num(edge_col),
        num(folded),
        sent.chars().count(),
    );
    shape.chars().take(DIAGNOSE_MAX_CHARS).collect()
}

fn is_box_char(c: char) -> bool {
    "│╭╮╰╯─━".contains(c)
}

/// `[Pasted Content N chars]` 的 N（只取數字）。
fn folded_chars(line: &str) -> Option<usize> {
    let rest = line.split_once("[Pasted Content ")?.1;
    let digits: String = rest.chars().take_while(char::is_ascii_digit).collect();
    (!digits.is_empty() && rest[digits.len()..].starts_with(" chars]")).then(|| digits.parse().ok()).flatten()
}

/// 每個 episode（回合或 run）只記一次框的形狀；表滿就整個清掉重來。
pub(super) fn diagnose_box_once(episode: &str, kind: &str, screen: &str, sent: &str, state: crate::composer_parse::BoxState) {
    static LOGGED: OnceLock<Mutex<HashSet<String>>> = OnceLock::new();
    let fresh = {
        let mut set = LOGGED.get_or_init(Default::default).lock().unwrap_or_else(|e| e.into_inner());
        if set.len() >= DIAGNOSED_MAX {
            set.clear();
        }
        set.insert(episode.to_string())
    };
    if fresh {
        tracing::warn!(episode, kind, shape = %box_shape(kind, screen, sent, state), "composer shape at the stuck-turn check");
    }
}

pub(super) async fn read_screen(app: &impl StuckTurnContext, run: &db::Run) -> anyhow::Result<String> {
    let pane = run.pane_id.as_deref().ok_or_else(|| anyhow::anyhow!("the run has no pane"))?;
    let client = client_for_run(app, run).await.map_err(|e| anyhow::anyhow!("{e:?}"))?;
    super::delivery::read_composer(&client, pane).await
}

/// 字還在框裡：額度還在就補按一次 Enter；用掉了就收成 failed。
async fn still_in_box(app: &impl StuckTurnContext, run: &db::Run, bot: &db::Bot, turn: &db::Turn, sent: &[String]) -> anyhow::Result<Recovery> {
    if db::claim_resend(app.db(), &turn.id, super::poller::MAX_PROMPT_RESENDS).await? {
        return press_enter_once(app, run, &bot.kind, turn, sent).await;
    }
    fail_undelivered(app, run, bot, turn, sent).await
}

/// 補按一次 Enter：host 世代沒換、run 與 in-flight turn 還是同一筆、框裡的字仍然是這一則才按
/// （畫面在 fence 外讀過一次，fence 內送鍵前再讀一次）。畫面或回合對不上就退還額度；選單或送鍵處理失敗則用掉額度。
async fn press_enter_once(app: &impl StuckTurnContext, run: &db::Run, kind: &str, turn: &db::Turn, sent: &[String]) -> anyhow::Result<Recovery> {
    let pressed = match client_for_run(app, run).await {
        Ok(client) => {
            let pane = run.pane_id.clone().unwrap_or_default();
            let fenced = app.hosts().run_if_current(&client.fence, async {
                if !still_the_same(app, run, turn).await? {
                    return anyhow::Ok(false);
                }
                let Ok(screen) = super::delivery::read_composer(&client, &pane).await else {
                    return anyhow::Ok(false);
                };
                let Some(text) = sent.iter().find(|p| super::poller::composer_holds_prompt(kind, &screen, p)) else {
                    return anyhow::Ok(false);
                };
                if !super::delivery::dismiss_codex_completion(&client, &pane, kind, &screen, text).await? {
                    anyhow::bail!("Codex completion could not be dismissed with the draft intact");
                }
                if kind == "codex" && !still_the_same(app, run, turn).await? {
                    return anyhow::Ok(false);
                }
                client.pane_send_keys(&pane, &["Enter"]).await?;
                anyhow::Ok(true)
            });
            fenced.await.unwrap_or(Ok(false))
        }
        Err(_) => Ok(false),
    };
    match pressed {
        Ok(true) => {
            super::stuck_turns::observe(&run.id, "working");
            tracing::warn!(turn = %turn.id, run = %run.id, "an unproven prompt was still in the composer at the idle close; pressed Enter once");
            Ok(Recovery::Wait)
        }
        Ok(false) => {
            db::refund_resend(app.db(), &turn.id).await?;
            Ok(Recovery::Wait)
        }
        Err(e) => {
            tracing::warn!(turn = %turn.id, error = %e, "could not retry a prompt left in the composer; the retry budget is spent");
            Ok(Recovery::Wait)
        }
    }
}

async fn still_the_same(app: &impl StuckTurnContext, run: &db::Run, turn: &db::Turn) -> anyhow::Result<bool> {
    let Some(now) = db::run(app.db(), &run.id).await? else { return Ok(false) };
    if now.state != "running" || now.agent_status != "idle" || now.pane_id != run.pane_id || now.herdr_session != run.herdr_session {
        return Ok(false);
    }
    Ok(matches!(db::in_flight_turn(app.db(), &run.id).await?, Some(t) if t.id == turn.id && t.delivery == "unknown"))
}

async fn clear_our_draft(app: &impl StuckTurnContext, run: &db::Run, bot: &db::Bot, turn: &db::Turn, sent: &[String]) -> bool {
    let Some(first) = sent.first() else { return false };
    let Ok(client) = client_for_run(app, run).await else { return false };
    let pane = run.pane_id.clone().unwrap_or_default();
    let fenced = app.hosts().run_if_current(&client.fence, async {
        if !still_the_same(app, run, turn).await? {
            return anyhow::Ok(false);
        }
        let screen = super::delivery::read_composer(&client, &pane).await?;
        if !sent.iter().any(|p| super::poller::composer_holds_prompt(&bot.kind, &screen, p)) {
            return anyhow::Ok(false);
        }
        client.pane_send_keys(&pane, &["ctrl+c"]).await?;
        tokio::time::sleep(super::pane_settle(std::time::Duration::from_millis(700))).await;
        let screen = super::delivery::read_composer(&client, &pane).await?;
        anyhow::Ok(crate::composer_parse::box_state_within(&bot.kind, &screen, super::delivery::typed_tail(first)) == crate::composer_parse::BoxState::Empty)
    });
    fenced.await.unwrap_or(Ok(false))
}

/// 補按過還在框裡、且再驗一次仍是這一則：收成 failed（送達欄位不動）＋系統訊息＋`ops_alert`，並清掉框裡這一則，不留給下一則。
async fn fail_undelivered(app: &impl StuckTurnContext, run: &db::Run, bot: &db::Bot, turn: &db::Turn, sent: &[String]) -> anyhow::Result<Recovery> {
    let cleared = clear_our_draft(app, run, bot, turn, sent).await;
    let mut tx = app.db().begin().await?;
    let out = super::turn_controller::fail_on(&mut tx, &turn.id, super::turn_controller::DeliveryOnFail::Keep, "字留在輸入框沒送出").await?;
    if out != super::turn_controller::Outcome::Applied {
        return Ok(Recovery::Wait);
    }
    let note = if cleared {
        "這一則貼進了輸入框，但 Enter 沒有生效（送達證不出來）；daemon 補按過一次 Enter 仍沒送出，已標成失敗，輸入框裡這一則的字也清掉了，之後的訊息可以正常送達。"
    } else {
        "這一則貼進了輸入框，但 Enter 沒有生效（送達證不出來）；daemon 補按過一次 Enter，字還留在框裡，所以標成失敗、沒有清掉輸入框。\
                請到終端看一下：要送就按 Enter，不要就清掉；框裡有字的期間，之後的訊息都送不進去。"
    };
    let m = insert_message_tx(&mut tx, &turn.conversation_id, Some(&turn.id), "system", note, "system", false, None).await?;
    tx.commit().await?;
    tracing::warn!(turn = %turn.id, bot = %bot.name, run = %run.id, cleared, "an unproven prompt stayed in the composer after one Enter; turn failed");
    emit_message_added(app, &bot.id, m).await;
    app.emit_turn(&turn.id).await;
    if cleared {
        alert(app, bot, turn, "undelivered_draft",
              "這一則貼進輸入框後 Enter 沒生效，daemon 補按一次 Enter 也沒送出；回合已標成失敗，輸入框裡這一則的字已清掉。",
              "輸入框已清掉這一則，之後的送達會恢復。").await;
    } else {
        alert(app, bot, turn, "undelivered_draft",
              "這一則貼進輸入框後 Enter 沒生效，daemon 補按一次 Enter 也沒送出；回合已標成失敗，字還留在框裡。",
              "到終端看這顆 bot 的輸入框：要送就按 Enter，不要就清掉，之後的送達才會恢復。").await;
    }
    Ok(Recovery::Failed)
}

/// `ops_alert`，key 是 `<reason>:<turn>`：同一個 key 只寫一次（`INSERT OR IGNORE`）。寫不進去只記 log。
async fn alert(app: &impl StuckTurnContext, bot: &db::Bot, turn: &db::Turn, reason: &str, detail: &str, action: &str) {
    let key = format!("{reason}:{}", turn.id);
    let payload = serde_json::json!({
        "source": "daemon",
        "reason": reason,
        "subject": bot.name,
        "bot_id": bot.id,
        "bot_name": bot.name,
        "turn_id": turn.id,
        "detail": format!("bot `{}`（{}）turn `{}`：{detail}", bot.name, bot.id, turn.id),
        "action": action,
    });
    match crate::supervisor_inbox::push_inbox(app.db(), &key, "ops_alert", None, Some(&bot.id), Some(&turn.id), &payload).await {
        Ok(Some(_)) => app.emit("supervisor_changed", serde_json::json!({ "ops_alert": key })).await,
        Ok(None) => {}
        Err(e) => tracing::warn!(turn = %turn.id, reason, error = %e, "could not queue the undelivered draft ops_alert"),
    }
}

#[cfg(test)]
#[path = "unsent_draft_tests.rs"]
mod tests;

#[cfg(any(test, feature = "test-hooks"))]
#[doc(hidden)]
pub mod test_seams {
    //! #1862 L2：daemon 測試要碰的私有項，窄轉呼叫（只在測試建置存在）。
    use super::*;
    pub async fn press_enter_once(app: &impl StuckTurnContext, run: &db::Run, kind: &str, turn: &db::Turn, sent: &[String]) -> anyhow::Result<Recovery> { super::press_enter_once(app, run, kind, turn, sent).await }
}
