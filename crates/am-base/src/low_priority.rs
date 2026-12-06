//! claude 撞 5 小時上限後的低優先權（`/low-priority`，#2331）：指令名、自動開關的預設、畫面文字判讀、
//! 每顆 bot 的記憶體狀態與「要不要自動送」的判斷。純函式與記憶體狀態，不碰 DB 與 pane；送指令在 daemon／am-lifecycle。
//! 重啟後狀態清空：CLI 自己的狀態以畫面為準，下一次讀到再補（見 [`observe`]）。
use std::collections::HashMap;
use std::sync::Mutex;

use chrono::{DateTime, Duration, Local, TimeZone, Utc};

pub const COMMAND: &str = "/low-priority";

/// 只有 claude 有這個指令（使用者 2026-12-05 授權的 `/slow` 即 `/low-priority`）。
pub fn command_for(kind: &str) -> Option<&'static str> {
    (kind == "claude").then_some(COMMAND)
}

/// 自動開關預設：只有執行者預設開；主力、管理者、顧問、專家都預設關。
pub fn default_auto(role: Option<&str>) -> bool {
    role == Some("executor")
}

/// 設定有寫就以設定為準，沒寫才看角色預設。
pub fn auto_enabled(configured: Option<bool>, role: Option<&str>) -> bool {
    configured.unwrap_or_else(|| default_auto(role))
}

/// 畫面上讀到的低優先權狀態（最後一次讀到的那一行）。
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Reading {
    /// `Lower priority until …` 或 `Continuing now at lower priority`；`until_text` 是畫面上的原文（沒有就 `None`）。
    Active { until_text: Option<String> },
    /// `Working at lower priority · waiting for capacity`：低優先權中、還在等算力。
    Waiting,
    /// `You've used this week's lower-priority allowance`：本週低優先權額度用完，不再自動送。
    Exhausted,
}

/// 逐行掃畫面，取最後一行能判讀的（畫面是由上往下印，較新的在後面）。
pub fn parse_screen(screen: &str) -> Option<Reading> {
    screen.lines().filter_map(|line| parse_line(line.trim())).last()
}

fn parse_line(line: &str) -> Option<Reading> {
    let lower = line.to_ascii_lowercase();
    if lower.contains("used this week's lower-priority allowance") || lower.contains("used this week’s lower-priority allowance") {
        return Some(Reading::Exhausted);
    }
    if lower.contains("waiting for capacity") && lower.contains("lower priority") {
        return Some(Reading::Waiting);
    }
    if lower.starts_with("lower priority until") {
        let rest = line["lower priority until".len()..].trim();
        return Some(Reading::Active { until_text: (!rest.is_empty()).then(|| rest.to_string()) });
    }
    if lower.contains("continuing now at lower priority") || lower.contains("lower-priority mode is back on") {
        return Some(Reading::Active { until_text: None });
    }
    None
}

/// 每顆 bot 目前的低優先權狀態。`until` 是 ISO 時間（撞限橫幅的重置時間）；過了就視為已經回正常。
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct State {
    pub active: bool,
    pub until: Option<String>,
    pub waiting: bool,
    pub exhausted: bool,
}

impl State {
    /// 這一刻是否真的還在低優先權中（`until` 過了就不算）。
    pub fn active_at(&self, now: &str) -> bool {
        self.active && self.until.as_deref().is_none_or(|u| u > now)
    }
}

/// 按鈕要做的事：沒在低優先權就送（開始），在低優先權就送（停止）。CLI 同一個指令，再送一次即停止。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Action {
    Start,
    Stop,
}

pub fn action_for(state: &State, now: &str) -> Action {
    if state.active_at(now) { Action::Stop } else { Action::Start }
}

static STATES: Mutex<Option<HashMap<String, State>>> = Mutex::new(None);

pub fn state(bot_id: &str) -> State {
    STATES.lock().unwrap_or_else(|e| e.into_inner()).as_ref().and_then(|m| m.get(bot_id).cloned()).unwrap_or_default()
}

fn update(bot_id: &str, f: impl FnOnce(&mut State)) {
    let mut g = STATES.lock().unwrap_or_else(|e| e.into_inner());
    let entry = g.get_or_insert_with(Default::default).entry(bot_id.to_string()).or_default();
    f(entry);
}

/// 我們剛送出開始：記成低優先權中，`until` 用撞限橫幅的重置時間。
pub fn mark_started(bot_id: &str, until: Option<String>, now: DateTime<Utc>) {
    update(bot_id, |s| {
        s.active = true;
        s.until = until.or_else(|| Some(crate::db::iso_at(now + window())));
        s.waiting = false;
    });
}

/// 我們剛送出停止（或 CLI 回到正常）。
pub fn mark_stopped(bot_id: &str) {
    update(bot_id, |s| {
        s.active = false;
        s.until = None;
        s.waiting = false;
    });
}

/// 低優先權最長一個 5 小時窗：畫面沒寫重置時間、也沒有之前記下的時間時，最多撐這麼久，不讓狀態永遠卡著。
fn window() -> Duration {
    Duration::hours(5)
}

/// 畫面判讀結果寫回狀態。`until` 是畫面上的重置時間（已換算成 UTC），沒有就沿用之前的、再沒有就用一個窗。
/// `Exhausted` 會一直留著，直到讀到別的狀態。
pub fn observe(bot_id: &str, reading: &Reading, until: Option<String>, now: DateTime<Utc>) {
    update(bot_id, |s| match reading {
        Reading::Active { .. } => {
            s.active = true;
            s.until = until.or_else(|| s.until.take()).or_else(|| Some(crate::db::iso_at(now + window())));
            s.waiting = false;
            s.exhausted = false;
        }
        Reading::Waiting => {
            s.active = true;
            s.until = s.until.take().or_else(|| Some(crate::db::iso_at(now + window())));
            s.waiting = true;
            s.exhausted = false;
        }
        Reading::Exhausted => {
            s.active = false;
            s.waiting = false;
            s.exhausted = true;
        }
    });
}

/// 自動送的判斷（純函式）：開關開著、撞的是 5 小時桶、沒在低優先權中、本週額度沒用完。
/// 「同一次撞限只送一次」不在這裡判：呼叫端只在撞限紀錄是**新的**那一刻才問（見 `turn_error::mark_claude_limit_hit`），
/// 那份紀錄已持久化，重啟後同一則橫幅重讀不會再算新的。
pub fn should_auto_send(enabled: bool, state: &State, now: &str, bucket: Option<&str>) -> bool {
    enabled && bucket == Some("five_hour") && !state.active_at(now) && !state.exhausted
}

/// 掃一份畫面：判讀到低優先權狀態就寫回；回傳判讀到的狀態（沒有判讀到就 `None`，狀態不動）。
pub fn observe_screen(bot_id: &str, screen: &str, now: DateTime<Utc>) -> Option<Reading> {
    let reading = parse_screen(screen)?;
    let until = match &reading {
        Reading::Active { until_text: Some(text) } => parse_until(text, now),
        _ => None,
    };
    observe(bot_id, &reading, until, now);
    Some(reading)
}

/// 畫面上的重置時間（`3:40 PM`／`15:40`，本機時區）換成 UTC；已經過了就是明天同一時刻。讀不懂就 `None`。
pub fn parse_until(text: &str, now: DateTime<Utc>) -> Option<String> {
    let t = text.trim().to_ascii_lowercase();
    let (clock, meridiem) = if let Some(rest) = t.strip_suffix("pm") {
        (rest.trim_end(), Some(true))
    } else if let Some(rest) = t.strip_suffix("am") {
        (rest.trim_end(), Some(false))
    } else {
        (t.as_str(), None)
    };
    let (h, m) = clock.split_once(':')?;
    let (mut h, m): (u32, u32) = (h.trim().parse().ok()?, m.trim().parse().ok()?);
    match meridiem {
        Some(pm) => {
            if !(1..=12).contains(&h) {
                return None;
            }
            h = h % 12 + if pm { 12 } else { 0 };
        }
        None if h > 23 => return None,
        None => {}
    }
    if m > 59 {
        return None;
    }
    let local = now.with_timezone(&Local).date_naive().and_hms_opt(h, m, 0)?;
    let mut at = Local.from_local_datetime(&local).earliest()?.with_timezone(&Utc);
    if at <= now {
        at += Duration::days(1);
    }
    Some(crate::db::iso_at(at))
}

/// 這顆 bot 現在是低優先權中、而且撞的是 5 小時桶：派送閘應放行（低優先權本來就是為了在撞限時繼續跑）。
pub fn lets_through(bot_id: &str, bucket: Option<&str>, now: &str) -> bool {
    bucket == Some("five_hour") && state(bot_id).active_at(now)
}

#[cfg(test)]
mod tests {
    use super::*;
    use chrono::{Local, TimeZone};

    #[test]
    fn only_claude_has_the_command_and_auto_defaults_to_executor_only() {
        assert_eq!(command_for("claude"), Some("/low-priority"));
        assert_eq!(command_for("codex"), None);
        assert_eq!(command_for("agy"), None);
        assert!(default_auto(Some("executor")));
        for role in [Some("manager"), Some("advisor"), Some("specialist"), None] {
            assert!(!default_auto(role), "{role:?} 預設關");
        }
        assert!(auto_enabled(Some(true), Some("manager")), "設定有寫就以設定為準");
        assert!(!auto_enabled(Some(false), Some("executor")));
        assert!(auto_enabled(None, Some("executor")));
    }

    #[test]
    fn screen_strings_map_to_readings_and_the_last_line_wins() {
        assert_eq!(parse_screen("  Lower priority until 3:40 PM  "), Some(Reading::Active { until_text: Some("3:40 PM".into()) }));
        assert_eq!(parse_screen("Continuing now at lower priority"), Some(Reading::Active { until_text: None }));
        assert_eq!(parse_screen("Working at lower priority · waiting for capacity"), Some(Reading::Waiting));
        assert_eq!(parse_screen("You've used this week's lower-priority allowance"), Some(Reading::Exhausted));
        assert_eq!(parse_screen("Lower priority until 3:40 PM\n› \nYou've used this week's lower-priority allowance"), Some(Reading::Exhausted), "較新的在後面");
        assert_eq!(parse_screen("› 寫一段程式\n  ? for shortcuts"), None);
        assert_eq!(parse_screen("Lower priority"), None, "沒有 until 的半句不判");
    }

    #[test]
    fn the_toggle_follows_the_state_and_expires_with_the_window() {
        let now = "2026-12-05T10:00:00Z";
        assert_eq!(action_for(&State::default(), now), Action::Start);
        let on = State { active: true, until: Some("2026-12-05T12:00:00Z".into()), ..Default::default() };
        assert_eq!(action_for(&on, now), Action::Stop);
        assert_eq!(action_for(&on, "2026-12-05T13:00:00Z"), Action::Start, "5 小時窗過了就回正常，再按是開始");
        let open_ended = State { active: true, until: None, ..Default::default() };
        assert_eq!(action_for(&open_ended, now), Action::Stop);
    }

    #[test]
    fn auto_sends_only_on_a_five_hour_hit_while_idle_and_enabled() {
        let now = "2026-12-05T10:00:00Z";
        let idle = State::default();
        assert!(should_auto_send(true, &idle, now, Some("five_hour")));
        assert!(!should_auto_send(true, &idle, now, Some("seven_day")), "7 天撞限不自動送");
        assert!(!should_auto_send(true, &idle, now, None));
        assert!(!should_auto_send(false, &idle, now, Some("five_hour")), "開關關著");
        let exhausted = State { exhausted: true, ..Default::default() };
        assert!(!should_auto_send(true, &exhausted, now, Some("five_hour")), "本週額度用完不再送");
        let running = State { active: true, until: Some("2026-12-05T12:00:00Z".into()), ..Default::default() };
        assert!(!should_auto_send(true, &running, now, Some("five_hour")), "已經在低優先權中就不再送（會變成停止）");
    }

    #[test]
    fn state_transitions_and_the_dispatch_gate() {
        let bot = "am-lp-test-transitions";
        let now_s = "2026-12-05T10:00:00Z";
        let now = DateTime::parse_from_rfc3339(now_s).unwrap().with_timezone(&Utc);
        assert!(!lets_through(bot, Some("five_hour"), now_s));
        mark_started(bot, Some("2026-12-05T12:00:00Z".into()), now);
        assert!(lets_through(bot, Some("five_hour"), now_s), "低優先權中放行五小時撞限");
        assert!(!lets_through(bot, Some("seven_day"), now_s), "七天撞限照擋");
        observe(bot, &Reading::Waiting, None, now);
        assert!(state(bot).waiting && lets_through(bot, Some("five_hour"), now_s));
        observe(bot, &Reading::Exhausted, None, now);
        assert!(state(bot).exhausted && !state(bot).active && !lets_through(bot, Some("five_hour"), now_s));
        observe(bot, &Reading::Active { until_text: None }, Some("2026-12-05T12:30:00Z".into()), now);
        assert_eq!(state(bot).until.as_deref(), Some("2026-12-05T12:30:00Z"));
        mark_stopped(bot);
        assert!(!state(bot).active && !lets_through(bot, Some("five_hour"), now_s));
    }

    fn utc(s: &str) -> DateTime<Utc> {
        DateTime::parse_from_rfc3339(s).unwrap().with_timezone(&Utc)
    }

    #[test]
    fn the_spec_strings_are_read_from_a_screen_fixture() {
        let fixtures = [
            ("Lower priority until 3:40 PM", Reading::Active { until_text: Some("3:40 PM".into()) }),
            ("Continuing now at lower priority", Reading::Active { until_text: None }),
            ("Working at lower priority · waiting for capacity", Reading::Waiting),
            ("You've used this week's lower-priority allowance", Reading::Exhausted),
            ("Lower-priority mode is back on", Reading::Active { until_text: None }),
        ];
        for (line, want) in fixtures {
            let screen = format!("⏺ earlier answer\n\n> \n{line}\n  ? for shortcuts\n");
            assert_eq!(parse_screen(&screen), Some(want), "{line}");
        }
    }

    #[test]
    fn a_screen_read_rebuilds_the_state_with_no_prior_press() {
        let bot = "am-lp-test-screen-rebuild";
        let now = utc("2026-12-05T10:00:00Z");
        assert_eq!(observe_screen(bot, "⏺ hi\nLower priority until 3:40 PM\n", now), Some(Reading::Active { until_text: Some("3:40 PM".into()) }));
        let st = state(bot);
        assert!(st.active && st.active_at("2026-12-05T10:00:00.000Z"));
        assert!(st.until.is_some(), "畫面的時間換成 UTC 存著");
        observe_screen(bot, "You've used this week's lower-priority allowance", now);
        assert!(state(bot).exhausted && !state(bot).active);
        assert_eq!(observe_screen(bot, "› 寫一段程式\n  ? for shortcuts", now), None, "沒有低優先權字樣就不動狀態");
        assert!(state(bot).exhausted);
    }

    #[test]
    fn an_active_reading_without_any_time_expires_within_one_window() {
        let bot = "am-lp-test-window-cap";
        let now = utc("2026-12-05T10:00:00Z");
        observe_screen(bot, "Continuing now at lower priority", now);
        let until = state(bot).until.expect("一個窗的上限");
        assert_eq!(until, "2026-12-05T15:00:00.000Z");
        assert!(!state(bot).active_at("2026-12-05T15:00:01.000Z"), "過了一個窗就不算低優先權中");
    }

    #[test]
    fn parse_until_reads_clock_times_as_the_next_local_occurrence() {
        let now = Local.with_ymd_and_hms(2026, 12, 5, 10, 0, 0).unwrap().with_timezone(&Utc);
        let local_3_40_pm = Local.with_ymd_and_hms(2026, 12, 5, 15, 40, 0).unwrap().with_timezone(&Utc);
        assert_eq!(parse_until("3:40 PM", now).as_deref(), Some(crate::db::iso_at(local_3_40_pm).as_str()));
        assert_eq!(parse_until("3:40 pm", now), parse_until("3:40 PM", now));
        let past = Local.with_ymd_and_hms(2026, 12, 5, 20, 0, 0).unwrap().with_timezone(&Utc);
        let next_day = Local.with_ymd_and_hms(2026, 12, 5, 15, 40, 0).unwrap().with_timezone(&Utc) + Duration::days(1);
        assert_eq!(parse_until("3:40 PM", past).as_deref(), Some(crate::db::iso_at(next_day).as_str()), "已經過了就是明天");
        assert_eq!(parse_until("12:05 AM", now).is_some(), true);
        assert_eq!(parse_until("13:00 PM", now), None);
        assert_eq!(parse_until("3:61 PM", now), None);
        assert_eq!(parse_until("soon", now), None);
        assert_eq!(parse_until("", now), None);
    }
}
