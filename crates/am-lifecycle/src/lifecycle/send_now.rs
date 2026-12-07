//! 插隊送出（issue #103）：用 claude 2.1.275 的 send-now 鍵把一句話送進**正在忙**的 bot。
//!
//! 一般的 prompt 遇到 in-flight 回合一律回 409（AGM 派工才排隊）。使用者想「現在就讓它看到這句」時，
//! 以前只有兩條路：先中斷、等它停下來再送（中間那一回合的收尾要自己顧），或直接在終端分頁打字
//! （daemon 完全不知道那句話存在，對話裡也沒有）。
//!
//! 2.1.275 起 CLI 自己有一顆鍵把這兩步併成一步——它自己決定怎麼收掉當下那一回合，比我們從外面送
//! `ctrl+c` 再貼字準。daemon 這一側要做的只有兩件事：**打字前**確認這顆 run 真的認得那顆鍵，
//! **那顆鍵確定生效之後**把被打斷的那一回合收成 `failed`（見 [`deliver`]，#120）——不能留一個永遠 `in_flight`
//! 的回合，也不能在鍵沒生效時假裝打斷了。

use super::*;

/// am-turn-send（P4send）對其他 feature 的窄介面與 `App` 端實作（crate 拆分第 3 步）；檔案在 `daemon/src/`，不碰 `lifecycle/mod.rs`。
#[path = "../send_ports.rs"]
pub mod ports;
/// 有 send-now 鍵的最低 claude 版本。低於它的 run 照舊排隊／409。
pub const MIN_VERSION: &str = "2.1.275";

/// claude 2.1.281 起 send-now 鍵不再打斷回合：執行中的工具移到背景、新句併入同一回合（[`Mode::ClaudeSteer`]）。
pub const STEER_MIN_VERSION: &str = "2.1.281";

/// 有 `instant_interrupt` 的最低 codex 版本（issue #748，codex 0.159.0 release）。
pub const CODEX_MIN_VERSION: &str = "0.159.0";

/// agy 的 `queuedMessages: send-immediately`（issue #2341）：實測 1.5.25 起回合中送出的字在下一個 step 邊界併入同一回合。
pub const AGY_MIN_VERSION: &str = "1.5.25";

/// 不能插隊的原因；回進 409 的 body（`send_now_refused`），讓呼叫端知道為什麼沒插隊。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Refusal {
    /// 只有 claude 有這顆鍵。codex／grok 照舊。
    UnsupportedKind,
    /// 這個 run 跑的 claude 比 2.1.275 舊：那顆鍵按下去是別的東西（或什麼都不是）。
    CliTooOld,
    /// statusLine 還沒回報版本。**不賭**：按錯鍵的代價是把使用者的字打進不知道什麼地方。
    VersionUnknown,
    /// 旗標開著，但這個 run 跑的 codex 比 0.159.0 舊：沒有 `instant_interrupt`，打進去的字只會排在輸入佇列（#748）。
    CodexTooOld,
    /// 旗標開著，但還沒看過這個 run 的 codex 版本（畫面上的版本行還沒被巡邏讀到）。不賭（#748）。
    CodexVersionUnknown,
    /// 旗標開著，但這個 run 啟動時沒帶 `-c features.instant_interrupt=true`（旗標打開前就起的、adopt 來的、升版前的舊列）：
    /// 不知道 codex 那一側開了沒有，不賭（#748）。重啟這顆 bot 就會帶上。
    CodexRestartNeeded,
    /// agy 的插隊送出開著，但這個 run 啟動時沒帶 `--settings {"queuedMessages":"send-immediately"}`（打開之前就起的、升版前的舊列）。
    AgyRestartNeeded,
    /// agy 版本取不到（啟動時 `agy --version` 沒探到）。不賭。
    AgyVersionUnknown,
    /// 這個 run 跑的 agy 比 [`AGY_MIN_VERSION`] 舊：沒有 send-immediately。
    AgyTooOld,
    /// agy 主對話閒置、還有背景工作（#2266 的 agy_insert 條件）：不插進進行中回合，照排隊走 agy_insert 的守門。
    AgyWaitingOnBackground,
}

impl Refusal {
    pub fn code(self) -> &'static str {
        match self {
            Refusal::UnsupportedKind => "send_now_unsupported_kind",
            Refusal::CliTooOld => "send_now_cli_too_old",
            Refusal::VersionUnknown => "send_now_version_unknown",
            Refusal::CodexTooOld => "send_now_codex_too_old",
            Refusal::CodexVersionUnknown => "send_now_codex_version_unknown",
            Refusal::CodexRestartNeeded => "send_now_codex_restart_needed",
            Refusal::AgyRestartNeeded => "send_now_agy_restart_needed",
            Refusal::AgyVersionUnknown => "send_now_agy_version_unknown",
            Refusal::AgyTooOld => "send_now_agy_too_old",
            Refusal::AgyWaitingOnBackground => "send_now_agy_waiting_background",
        }
    }

    pub fn message(self) -> String {
        match self {
            Refusal::UnsupportedKind => "插隊送出只有 claude 有（2.1.275 的 send-now 鍵）；這顆 bot 照舊排隊。".into(),
            Refusal::CliTooOld => format!("這個 run 跑的 claude 比 {MIN_VERSION} 舊，沒有 send-now 鍵；重啟套用新版後才能插隊。"),
            Refusal::VersionUnknown => "還不知道這個 run 跑的 claude 版本（statusLine 尚未回報），不賭那顆鍵。".into(),
            Refusal::CodexTooOld => format!("這個 run 跑的 codex 比 {CODEX_MIN_VERSION} 舊，沒有 instant_interrupt；重啟套用新版後才能插隊。"),
            Refusal::CodexVersionUnknown => "還不知道這個 run 跑的 codex 版本（畫面上的版本行尚未讀到），不賭 instant_interrupt。".into(),
            Refusal::CodexRestartNeeded => "這個 run 啟動時沒帶 instant_interrupt 參數（在打開 [codex] instant_interrupt 之前就起的）；重啟這顆 bot 後才能插隊。".into(),
            Refusal::AgyRestartNeeded => "這個 run 啟動時沒帶 queuedMessages: send-immediately（在打開 [agy] send_now_steer 之前就起的）；重啟這顆 bot 後才能插隊。若 bot 的啟動參數帶的是 --settings 檔案（無法合併），重啟也不會帶上，這顆 bot 不能插隊送出。".into(),
            Refusal::AgyWaitingOnBackground => "agy 還在等背景工作：這一句不插進進行中的回合，照一般方式排隊，等它閒置後依 agy 的插話規則送進去。".into(),
            Refusal::AgyVersionUnknown => "還不知道這個 run 跑的 agy 版本（啟動時沒探到），不賭 send-immediately。".into(),
            Refusal::AgyTooOld => format!("這個 run 跑的 agy 比 {AGY_MIN_VERSION} 舊，沒有 send-immediately；重啟套用新版後才能插隊。"),
        }
    }
}

/// 這顆 run 能不能插隊送出。`status_json` 是 statusLine 回報的那包（`runs.status_json`）——
/// **跑著的**版本，不是磁碟上的：更新下載完但還沒重啟時，磁碟已經 2.1.275、process 還是舊的。
pub fn supported(kind: &str, status_json: Option<&str>) -> Result<(), Refusal> {
    if kind != "claude" {
        return Err(Refusal::UnsupportedKind);
    }
    let running = claude_running(status_json)?;
    if !at_least(&running, MIN_VERSION) {
        return Err(Refusal::CliTooOld);
    }
    Ok(())
}

/// 這一次插隊怎麼做。兩條路的 DB 語意不同，不能混用：
/// claude 2.1.275～2.1.280 是**打斷舊回合再開新回合**（`deliver`，[`Mode::ClaudeKey`]）；claude 2.1.281 起與 codex 一樣是
/// **steer 進同一個進行中的回合**（`codex_steer`，不收舊回合，[`Mode::ClaudeSteer`]）；codex 是 [`Mode::CodexSteer`]。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Mode {
    ClaudeKey,
    ClaudeSteer,
    CodexSteer,
    AgySteer,
}

/// 跑著的 claude 版本（statusLine 回報）解析成可比較的數字；讀不到＝不知道，不賭。
fn claude_running(status_json: Option<&str>) -> Result<Vec<u64>, Refusal> {
    let running = crate::update_watch::running_version(status_json).ok_or(Refusal::VersionUnknown)?;
    crate::changelog::parse_version(&running).ok_or(Refusal::VersionUnknown)
}

fn at_least(running: &[u64], min: &str) -> bool {
    crate::changelog::parse_version(min).is_some_and(|m| running >= m.as_slice())
}

/// [`gate`] 的輸入從 run 與 kind 取出來：codex 的版本用呼叫端給的（記憶體優先），agy 用啟動時記的 `runs.cli_version`。
pub fn gate_for_run(kind: &str, run: &db::Run, codex_running: Option<String>, codex_on: bool, agy_on: bool) -> Result<Mode, Refusal> {
    match kind {
        "agy" => gate(kind, run.status_json.as_deref(), run.cli_version.as_deref(), agy_on, run.agy_send_now == Some(1)),
        _ => gate(kind, run.status_json.as_deref(), codex_running.as_deref(), codex_on, run.codex_instant_interrupt == Some(1)),
    }
}

/// 這顆 run 用哪一條路插隊，或為什麼不能（issue #748、#2341）。`cli_running` 是這顆 run 跑的那個 CLI 的版本
/// （codex 是 `codex_update::running_version_of`，agy 是啟動時探到的 `runs.cli_version`）；`flag_on` 是那個 kind 的
/// 設定旗標（`[codex] instant_interrupt`、`[agy] send_now_steer`）；`launched_with_flag` 是這個 run 啟動時有沒有帶對應的
/// 參數（codex 的 `-c features.instant_interrupt=true`、agy 的 `--settings` send-immediately）。旗標關的時候一律回
/// [`Refusal::UnsupportedKind`]，跟這個功能出現以前一模一樣（不看 run 記了什麼）。
pub fn gate(
    kind: &str,
    status_json: Option<&str>,
    cli_running: Option<&str>,
    flag_on: bool,
    launched_with_flag: bool,
) -> Result<Mode, Refusal> {
    match kind {
        "claude" => {
            supported(kind, status_json)?;
            let running = claude_running(status_json)?;
            Ok(if at_least(&running, STEER_MIN_VERSION) { Mode::ClaudeSteer } else { Mode::ClaudeKey })
        }
        "codex" if flag_on => {
            if !launched_with_flag {
                return Err(Refusal::CodexRestartNeeded);
            }
            let Some(running) = cli_running.and_then(crate::changelog::version_string) else {
                return Err(Refusal::CodexVersionUnknown);
            };
            let (Some(r), Some(min)) = (crate::changelog::parse_version(&running), crate::changelog::parse_version(CODEX_MIN_VERSION)) else {
                return Err(Refusal::CodexVersionUnknown);
            };
            if r < min {
                return Err(Refusal::CodexTooOld);
            }
            Ok(Mode::CodexSteer)
        }
        "agy" if flag_on => {
            if !launched_with_flag {
                return Err(Refusal::AgyRestartNeeded);
            }
            let Some(running) = cli_running.and_then(crate::changelog::version_string) else {
                return Err(Refusal::AgyVersionUnknown);
            };
            let Some(r) = crate::changelog::parse_version(&running) else {
                return Err(Refusal::AgyVersionUnknown);
            };
            if !at_least(&r, AGY_MIN_VERSION) {
                return Err(Refusal::AgyTooOld);
            }
            Ok(Mode::AgySteer)
        }
        _ => Err(Refusal::UnsupportedKind),
    }
}

/// 插隊送出一句話的結果（#120）。
pub enum Outcome {
    /// 送出鍵確定生效（herdr 收下了，或證據證明送出去了）：被插隊的那一回合已經收成「被插隊打斷」，新的那一則
    /// 掛上 run。裡面是新那一則的送達結果。
    Interrupted(anyhow::Result<Delivered>),
    /// 一個字都沒進 pane（準備被擋、herdr 拒收打字）：撤回新的那一則、回可重試的 409。
    NotAttempted(Delivered),
    /// 送出鍵沒有生效：正在跑的那一回合照常，新的那一則沒送出（字可能還留在輸入框）。
    NotSent(&'static str),
    /// 不知道送出鍵有沒有生效：不假定打斷——正在跑的那一回合留在 in_flight，記成待證。
    Unknown(&'static str),
    /// 送出鍵生效了，DB 那一半（收舊的、掛新的）寫不進去：記成欠著，之後補。
    Uncommitted(anyhow::Error),
}

/// 按送出鍵之後的結論（[`press_until_settled`]）。
pub(super) enum Pressed {
    /// 鍵生效了。`Some` 是證據已經證明的送達結果；`None` 要再問 [`SendNowServices::confirm_send_now`]。
    Applied(Option<Delivered>),
    /// 鍵沒生效：字還在框裡。
    NotApplied(&'static str),
    /// 不知道生效沒有；`SentProof` 有的話之後 transcript 出現那一則就是證據。
    Unknown(&'static str, Option<SentProof>),
}

/// 按送出鍵、看它有沒有生效：沒回就看證據，字還在框裡就再按一次（最多兩次）。插隊送出（[`deliver`]）與 claude steer（[`steer_delivery`]）共用。
pub(super) async fn press_until_settled(app: &impl super::s6_ports::SendNowServices, client: &super::RunClient, run: &db::Run, bot: &db::Bot, text: &str, typed: &Typed) -> Pressed {
    use super::interruption::{key_fate, KeyFate};
    let mut fate = key_fate(&press_submit(client, typed).await);
    #[cfg(feature = "test-hooks")]
    super::race_point::hit("send_now_after_key", &bot.id).await;
    let mut presses = 1;
    loop {
        match fate {
            KeyFate::Applied => return Pressed::Applied(None),
            KeyFate::NotApplied => return Pressed::NotApplied("herdr_refused_key"),
            KeyFate::Unknown => match app.send_now_landed(client, run, bot, text, typed).await {
                Landed::Yes(d) => return Pressed::Applied(Some(d)),
                Landed::No if presses < 2 => {
                    if !super::delivery::retry_submit_ready(client, &bot.kind, text, typed).await.unwrap_or(false) {
                        return Pressed::Unknown("retry_composer_unconfirmed", SentProof::of(typed, text));
                    }
                    tracing::warn!(bot = %bot.name, "插隊送出：送出鍵沒有回、字還在框裡——鍵沒生效，再按一次");
                    fate = key_fate(&press_submit(client, typed).await);
                    presses += 1;
                }
                Landed::No => return Pressed::NotApplied("key_did_not_land"),
                Landed::Unknown => return Pressed::Unknown("key_unanswered", SentProof::of(typed, text)),
            },
        }
    }
}

/// 插隊送出（#120）。**會打斷正在跑的那一回合的是送出鍵**，不是打字：claude 忙的時候框裡照樣可以打字，回合照跑。
/// 所以被插隊的那一筆只在送出鍵**確定生效**之後才收，而且跟新的那一則掛上 run 是同一個交易（`interruption`）：
/// - 送出鍵之前的任何放棄——準備被擋、herdr 拒收打字、打字沒回、打完框是空的——舊回合原封不動。
/// - 送出鍵：herdr 回 ok＝生效；回錯誤＝沒生效；沒回＝看證據（transcript 出現這一則＝生效；字整個還在框裡＝沒生效，
///   再按一次；都看不出來＝不知道）。
///
/// 準備（`prepare_delivery`）緊接在打字前面，中間沒有任何 DB 寫入：它重看一次框就是對「人在終端裡打字」的圍籬——
/// 框裡有字就不打，不會把兩段字接在一起送出去。herdr 沒有「框是空的才打字」的原子操作，最後那一次讀到打字之間的
/// 空檔跟一般送出一樣短。
#[allow(clippy::too_many_arguments)]
pub async fn deliver(
    app: &impl super::s6_ports::SendNowContext,
    client: &super::RunClient,
    run: &db::Run,
    bot: &db::Bot,
    text: &str,
    plan: Plan,
    interrupted: &db::Turn,
    new_turn: &str,
) -> Outcome {
    let ready = match app.prepare_delivery(client, run, bot, text, plan).await {
        Ok(r) => r,
        Err(not) => return Outcome::NotAttempted(not),
    };
    let typed = match app.type_delivery_text(client, run, bot, text, ready).await {
        Ok(Typing::Ready(t)) => t,
        Ok(Typing::Done(not @ Delivered::NotAttempted { .. })) => return Outcome::NotAttempted(not),
        Ok(Typing::Done(Delivered::Submitted)) => return unknown(bot, run, interrupted, None, "submitted_before_key"),
        Ok(Typing::Done(_)) => return Outcome::NotSent("typed_but_not_in_box"),
        Err(e) if crate::herdr::never_applied(&e) => {
            tracing::warn!(bot = %bot.name, error = %e, "插隊送出：herdr 拒收打字，一個字都沒進去");
            return Outcome::NotAttempted(Delivered::NotAttempted { reason: "pane_send_refused", retry: true });
        }
        Err(e) => {
            tracing::warn!(bot = %bot.name, error = %e, "插隊送出：打字沒有回應，不按送出鍵");
            return Outcome::NotSent("typing_unanswered");
        }
    };
    let proven = match press_until_settled(app, client, run, bot, text, &typed).await {
        Pressed::Applied(proven) => proven,
        Pressed::NotApplied(why) => return Outcome::NotSent(why),
        Pressed::Unknown(why, proof) => return unknown(bot, run, interrupted, proof, why),
    };
    let committed = super::interruption::send_now_interrupted(app, &bot.id, &run.id, &interrupted.id, new_turn).await;
    let delivered = match proven {
        Some(d) => Ok(d),
        None => app.confirm_send_now(client, run, bot, text, &typed).await,
    };
    match committed {
        Ok(()) => Outcome::Interrupted(delivered),
        Err(e) => {
            let seen = delivered.as_ref().ok().copied().unwrap_or(Delivered::Unproven("send_now_unconfirmed"));
            super::interruption::owe_delivery(&bot.id, new_turn, seen.record(), db::now());
            #[cfg(feature = "test-hooks")]
            super::race_point::hit("send_now_owed", &bot.id).await;
            let settled = super::interruption::settle_locked(app, &bot.id, super::interruption::Evidence::Nothing).await;
            if settled.is_ok() && !super::interruption::owes(&bot.id, &interrupted.id) {
                Outcome::Interrupted(delivered)
            } else {
                Outcome::Uncommitted(e)
            }
        }
    }
}

/// claude 2.1.281 起的 steer（#2280）：字打進正在跑的回合，按的是同一顆送出鍵，但**不收舊回合、不開新回合**——
/// 由呼叫端（`codex_steer::steer`）把這一句記成進行中回合的補充。送出鍵之前的放棄一律是 `NotAttempted`（沒有任何鍵按下去）；
/// 按了沒生效是 `NotAttempted`（字還在框裡，不記成已插入）；不知道生效沒有是 `Unproven`（不重打）。
pub async fn steer_delivery(app: &impl super::s6_ports::SendNowServices, client: &super::RunClient, run: &db::Run, bot: &db::Bot, deliver: &str, plan: Plan) -> Delivered {
    let ready = match app.prepare_delivery(client, run, bot, deliver, plan.submitting_with(Submit::SendNow)).await {
        Ok(r) => r,
        Err(not) => return not,
    };
    let typed = match app.type_delivery_text(client, run, bot, deliver, ready).await {
        Ok(Typing::Ready(t)) => t,
        Ok(Typing::Done(Delivered::Submitted)) => return Delivered::Unproven("submitted_before_key"),
        Ok(Typing::Done(d)) => return d,
        Err(e) if crate::herdr::never_applied(&e) => return Delivered::NotAttempted { reason: "pane_send_refused", retry: true },
        Err(e) => {
            tracing::warn!(bot = %bot.name, error = %e, "claude steer：打字沒有回應，不按送出鍵");
            return Delivered::NotAttempted { reason: "typing_unanswered", retry: true };
        }
    };
    match press_until_settled(app, client, run, bot, deliver, &typed).await {
        Pressed::Applied(Some(d)) => d,
        Pressed::Applied(None) => match app.confirm_send_now(client, run, bot, deliver, &typed).await {
            Ok(Delivered::Unproven("not_proven_submitted")) => Delivered::Unverified,
            Ok(d) => d,
            Err(_) => Delivered::Unproven("send_now_unconfirmed"),
        },
        Pressed::NotApplied(why) => Delivered::NotAttempted { reason: why, retry: true },
        Pressed::Unknown(why, _) => Delivered::Unproven(why),
    }
}

fn unknown(bot: &db::Bot, run: &db::Run, interrupted: &db::Turn, proof: Option<SentProof>, why: &'static str) -> Outcome {
    super::interruption::unconfirmed_send_now(&bot.id, &run.id, &interrupted.id, proof);
    Outcome::Unknown(why)
}

#[cfg(test)]
mod tests {
    use super::*;
    fn status(version: &str) -> String {
        format!(r#"{{"version":"{version} (Claude Code)","model_name":"Opus"}}"#)
    }
    /// 2.1.275 起才有那顆鍵；剛好那一版要算過。
    #[test]
    fn the_send_now_key_starts_at_the_version_that_shipped_it() {
        assert_eq!(supported("claude", Some(&status("2.1.275"))), Ok(()));
        assert_eq!(supported("claude", Some(&status("2.1.280"))), Ok(()));
        assert_eq!(supported("claude", Some(&status("2.2.0"))), Ok(()));
        assert_eq!(supported("claude", Some(&status("2.1.274"))), Err(Refusal::CliTooOld));
        assert_eq!(supported("claude", Some(&status("2.1.9"))), Err(Refusal::CliTooOld));
    }
    /// 只有 claude 有這顆鍵：codex／grok 連版本都不用看，照舊排隊。
    #[test]
    fn only_claude_has_the_key() {
        for kind in ["codex", "grok", "shell"] {
            assert_eq!(supported(kind, Some(&status("2.1.275"))), Err(Refusal::UnsupportedKind), "{kind}");
        }
    }
    /// 版本不明就不插隊：按錯鍵的代價是把使用者的字打進不知道什麼地方，寧可退回排隊那條路。
    #[test]
    fn an_unknown_version_is_never_assumed_new_enough() {
        assert_eq!(supported("claude", None), Err(Refusal::VersionUnknown));
        assert_eq!(supported("claude", Some("{}")), Err(Refusal::VersionUnknown));
        assert_eq!(supported("claude", Some("not json")), Err(Refusal::VersionUnknown));
        assert_eq!(supported("claude", Some(r#"{"version":"unknown"}"#)), Err(Refusal::VersionUnknown));
    }
    /// 每個拒絕原因都有自己的機器可讀代碼與一句中文說明（回進 409 的 body）。
    #[test]
    fn every_refusal_says_why_in_both_forms() {
        for r in [Refusal::UnsupportedKind, Refusal::CliTooOld, Refusal::VersionUnknown, Refusal::CodexTooOld, Refusal::CodexVersionUnknown, Refusal::CodexRestartNeeded, Refusal::AgyRestartNeeded, Refusal::AgyVersionUnknown, Refusal::AgyTooOld, Refusal::AgyWaitingOnBackground] {
            assert!(r.code().starts_with("send_now_"), "{r:?}");
            assert!(!r.message().is_empty(), "{r:?}");
        }
        assert!(Refusal::CliTooOld.message().contains(MIN_VERSION));
        assert!(Refusal::CodexTooOld.message().contains(CODEX_MIN_VERSION));
        assert!(Refusal::CodexRestartNeeded.message().contains("重啟這顆 bot"), "要講解法");
    }
    /// issue #748：codex 的閘門。旗標關＝跟以前一樣「只有 claude 有」；旗標開還要看跑著的版本 >= 0.159.0，
    /// 版本不明就不賭（steer 打進去的字，舊版只會排進輸入佇列，等於假裝插了隊）。
    #[test]
    fn codex_steers_only_with_the_canary_on_and_a_new_enough_running_version() {
        let gate = |on, v: Option<&str>| gate("codex", None, v, on, true);
        assert_eq!(gate(false, Some("0.159.0")), Err(Refusal::UnsupportedKind), "旗標關：維持舊行為與舊代碼");
        assert_eq!(gate(false, None), Err(Refusal::UnsupportedKind));
        assert_eq!(gate(true, Some("0.159.0")), Ok(Mode::CodexSteer));
        assert_eq!(gate(true, Some("0.159.1")), Ok(Mode::CodexSteer));
        assert_eq!(gate(true, Some("0.160.0")), Ok(Mode::CodexSteer));
        assert_eq!(gate(true, Some("0.158.9")), Err(Refusal::CodexTooOld));
        assert_eq!(gate(true, Some("0.155.1")), Err(Refusal::CodexTooOld));
        assert_eq!(gate(true, None), Err(Refusal::CodexVersionUnknown));
        assert_eq!(gate(true, Some("garbage")), Err(Refusal::CodexVersionUnknown));
    }
    /// issue #748：旗標開著時，啟動沒帶 instant_interrupt 參數的 run（`runs.codex_instant_interrupt` 是 0 或 NULL）
    /// 一律回 restart_needed，版本再新也一樣；旗標關著時不看 run 記了什麼，跟以前完全相同。
    #[test]
    fn a_codex_run_launched_without_the_flag_needs_a_restart_only_while_the_canary_is_on() {
        for v in [Some("0.164.0"), Some("0.158.0"), None] {
            assert_eq!(gate("codex", None, v, true, false), Err(Refusal::CodexRestartNeeded), "{v:?}");
            assert_eq!(gate("codex", None, v, false, false), Err(Refusal::UnsupportedKind), "旗標關：{v:?}");
            assert_eq!(gate("codex", None, v, false, true), Err(Refusal::UnsupportedKind), "旗標關：{v:?}");
        }
        assert_eq!(gate("codex", None, Some("0.164.0"), true, true), Ok(Mode::CodexSteer));
    }
    /// #2341：agy 的閘門。旗標關＝只有 claude（與以前一樣）；旗標開要 run 啟動時帶了 send-immediately、版本 >= 1.5.25，版本不明不賭。
    #[test]
    fn agy_steers_only_with_the_flag_on_a_launched_run_and_a_new_enough_version() {
        let g = |on, launched, v: Option<&str>| gate("agy", None, v, on, launched);
        assert_eq!(g(false, true, Some("1.5.25")), Err(Refusal::UnsupportedKind), "旗標關：不看 run 記了什麼");
        assert_eq!(g(false, false, None), Err(Refusal::UnsupportedKind));
        assert_eq!(g(true, false, Some("1.5.25")), Err(Refusal::AgyRestartNeeded), "啟動沒帶參數：重啟");
        assert_eq!(g(true, true, Some("1.5.25")), Ok(Mode::AgySteer));
        assert_eq!(g(true, true, Some("1.5.25.1")), Ok(Mode::AgySteer));
        assert_eq!(g(true, true, Some("1.5.26")), Ok(Mode::AgySteer));
        assert_eq!(g(true, true, Some("1.5.24")), Err(Refusal::AgyTooOld));
        assert_eq!(g(true, true, Some("1.4.7")), Err(Refusal::AgyTooOld));
        assert_eq!(g(true, true, None), Err(Refusal::AgyVersionUnknown));
        assert_eq!(g(true, true, Some("garbage")), Err(Refusal::AgyVersionUnknown));
        assert!(Refusal::AgyTooOld.message().contains(AGY_MIN_VERSION));
        assert!(Refusal::AgyRestartNeeded.message().contains("--settings"), "講清楚 --settings 檔案無法合併");
    }
    /// #2280：claude 2.1.281 起 send-now 鍵不再打斷回合，閘門改成 steer；2.1.275～2.1.280 仍是打斷（ClaudeKey）。
    #[test]
    fn claude_steers_from_2_1_281_and_keeps_the_interrupt_before_it() {
        let g = |v: &str| gate("claude", Some(&status(v)), None, false, false);
        assert_eq!(g("2.1.274"), Err(Refusal::CliTooOld));
        assert_eq!(g("2.1.275"), Ok(Mode::ClaudeKey));
        assert_eq!(g("2.1.280"), Ok(Mode::ClaudeKey));
        assert_eq!(g("2.1.281"), Ok(Mode::ClaudeSteer));
        assert_eq!(g("2.1.336"), Ok(Mode::ClaudeSteer));
        assert_eq!(g("2.2.0"), Ok(Mode::ClaudeSteer));
        assert_eq!(gate("claude", None, None, false, false), Err(Refusal::VersionUnknown));
        assert_eq!(gate("claude", Some("{}"), None, true, true), Err(Refusal::VersionUnknown));
    }
    /// 旗標只管 codex：claude 的閘門照舊走 statusLine 版本，旗標開不開都一樣；grok／shell 永遠不行。
    #[test]
    fn the_codex_flag_changes_nothing_for_other_kinds() {
        for on in [false, true] {
            for launched in [false, true] {
                assert_eq!(gate("claude", Some(&status("2.1.275")), Some("0.159.0"), on, launched), Ok(Mode::ClaudeKey));
                assert_eq!(gate("claude", Some(&status("2.1.336")), Some("0.159.0"), on, launched), Ok(Mode::ClaudeSteer));
                assert_eq!(gate("claude", Some(&status("2.1.274")), None, on, launched), Err(Refusal::CliTooOld));
                for kind in ["grok", "shell"] {
                    assert_eq!(gate(kind, None, Some("0.159.0"), on, launched), Err(Refusal::UnsupportedKind), "{kind}");
                }
            }
        }
    }
}
