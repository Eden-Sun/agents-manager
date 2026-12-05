//! claude 撞 5 小時上限後的低優先權（`/low-priority`，#2331）：指令名、自動開關的預設、畫面文字判讀、
//! 每顆 bot 的記憶體狀態與「要不要自動送」的判斷。純函式與記憶體狀態，不碰 DB 與 pane；送指令在 daemon／am-lifecycle。
//! 重啟後狀態清空：CLI 自己的狀態以畫面為準，下一次讀到再補（見 [`observe`]）。
use std::collections::HashMap;
use std::sync::Mutex;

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
pub fn mark_started(bot_id: &str, until: Option<String>) {
    update(bot_id, |s| {
        s.active = true;
        s.until = until;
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

/// 畫面判讀結果寫回狀態。`Exhausted` 會一直留著，直到讀到別的狀態。
pub fn observe(bot_id: &str, reading: &Reading, until: Option<String>) {
    update(bot_id, |s| match reading {
        Reading::Active { .. } => {
            s.active = true;
            s.until = until.or_else(|| s.until.take());
            s.waiting = false;
            s.exhausted = false;
        }
        Reading::Waiting => {
            s.active = true;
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

/// 自動送的判斷（純函式）：開關開著、撞的是 5 小時桶、這次撞限還沒送過、沒在低優先權中、本週額度沒用完。
pub fn should_auto_send(enabled: bool, state: &State, now: &str, bucket: Option<&str>, hit_at: &str, last_auto_at: Option<&str>) -> bool {
    enabled && bucket == Some("five_hour") && last_auto_at != Some(hit_at) && !state.active_at(now) && !state.exhausted
}

/// 這顆 bot 現在是低優先權中、而且撞的是 5 小時桶：派送閘應放行（低優先權本來就是為了在撞限時繼續跑）。
pub fn lets_through(bot_id: &str, bucket: Option<&str>, now: &str) -> bool {
    bucket == Some("five_hour") && state(bot_id).active_at(now)
}

#[cfg(test)]
mod tests {
    use super::*;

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
    fn auto_sends_once_per_hit_and_never_on_a_non_five_hour_or_exhausted_bot() {
        let now = "2026-12-05T10:00:00Z";
        let idle = State::default();
        assert!(should_auto_send(true, &idle, now, Some("five_hour"), "h1", None));
        assert!(!should_auto_send(true, &idle, now, Some("five_hour"), "h1", Some("h1")), "同一次撞限只送一次");
        assert!(should_auto_send(true, &idle, now, Some("five_hour"), "h2", Some("h1")), "新的一次撞限可以再送");
        assert!(!should_auto_send(true, &idle, now, Some("seven_day"), "h1", None), "7 天撞限不自動送");
        assert!(!should_auto_send(true, &idle, now, None, "h1", None));
        assert!(!should_auto_send(false, &idle, now, Some("five_hour"), "h1", None), "開關關著");
        let exhausted = State { exhausted: true, ..Default::default() };
        assert!(!should_auto_send(true, &exhausted, now, Some("five_hour"), "h1", None), "本週額度用完不再送");
        let running = State { active: true, until: Some("2026-12-05T12:00:00Z".into()), ..Default::default() };
        assert!(!should_auto_send(true, &running, now, Some("five_hour"), "h1", None), "已經在低優先權中就不再送（會變成停止）");
    }

    #[test]
    fn state_transitions_and_the_dispatch_gate() {
        let bot = "am-lp-test-transitions";
        let now = "2026-12-05T10:00:00Z";
        assert!(!lets_through(bot, Some("five_hour"), now));
        mark_started(bot, Some("2026-12-05T12:00:00Z".into()));
        assert!(lets_through(bot, Some("five_hour"), now), "低優先權中放行五小時撞限");
        assert!(!lets_through(bot, Some("seven_day"), now), "七天撞限照擋");
        observe(bot, &Reading::Waiting, None);
        assert!(state(bot).waiting && lets_through(bot, Some("five_hour"), now));
        observe(bot, &Reading::Exhausted, None);
        assert!(state(bot).exhausted && !state(bot).active && !lets_through(bot, Some("five_hour"), now));
        observe(bot, &Reading::Active { until_text: None }, Some("2026-12-05T12:30:00Z".into()));
        assert_eq!(state(bot).until.as_deref(), Some("2026-12-05T12:30:00Z"));
        mark_stopped(bot);
        assert!(!state(bot).active && !lets_through(bot, Some("five_hour"), now));
    }
}
