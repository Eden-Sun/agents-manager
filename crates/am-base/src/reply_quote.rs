//! 引用回覆（#2317）：使用者選一段訊息的文字回覆，交給 agent 的字在前面加上「Re your 09:54 msg:」（英文省 token，#2344）與 `> ` 引文。
//!
//! 對話裡存的仍是使用者原本打的字；引用存成 `messages.reply_quote_json`，組字只在送出時做一次，之後所有比對
//! （送達確認、殘字、回音去重、倒回）都靠 [`crate::attach::delivered_texts`] 認得這段前綴。

use chrono::{DateTime, Utc};
use chrono_tz::Tz;
use serde::{Deserialize, Serialize};

/// 引文上限（字元）：超過前端先截短並加 `…`，後端超過回 400。
pub const MAX_QUOTE_CHARS: usize = 1000;

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ReplyQuote {
    pub message_id: String,
    /// `user`（引用使用者的訊息：`Re my … msg:`）或 `assistant`（引用 bot 的回覆：`Re your … msg:`）。
    pub who: String,
    /// 被引用那則的時間（使用者時區）；不是今天才帶日期。
    pub when: String,
    pub quote: String,
}

/// `POST /api/bots/{id}/prompt` 的 `reply_quote` 請求體；`when`／`who` 由 daemon 查資料庫補上。
#[derive(Debug, Clone, PartialEq, Eq, Deserialize)]
pub struct ReplyQuoteIn {
    pub message_id: String,
    pub quote: String,
}

/// 去掉控制字元（保留換行，tab 當空白）、去頭尾空白，空的或超過上限就拒絕。
pub fn clean_quote(raw: &str) -> Result<String, &'static str> {
    let cleaned: String = raw
        .chars()
        .filter_map(|c| match c {
            '\t' => Some(' '),
            '\n' => Some('\n'),
            c if c.is_control() => None,
            c => Some(c),
        })
        .collect();
    let cleaned = cleaned.trim().to_string();
    if cleaned.is_empty() {
        return Err("reply_quote_empty");
    }
    if cleaned.chars().count() > MAX_QUOTE_CHARS {
        return Err("reply_quote_too_long");
    }
    Ok(cleaned)
}

/// `who` 只收 `user`／`assistant`；系統訊息、daemon 通知不能被引用。
pub fn who_for_role(role: &str) -> Option<&'static str> {
    match role {
        "user" => Some("user"),
        "assistant" => Some("assistant"),
        _ => None,
    }
}

/// 被引用那則的時間標籤：今天只寫 `HH:MM`，其他日子寫 `YYYY-MM-DD HH:MM`（都是 `tz` 的當地時間）。
pub fn when_label(at: DateTime<Utc>, now: DateTime<Utc>, tz: Tz) -> String {
    let local = at.with_timezone(&tz);
    let today = now.with_timezone(&tz).date_naive();
    if local.date_naive() == today {
        local.format("%H:%M").to_string()
    } else {
        local.format("%Y-%m-%d %H:%M").to_string()
    }
}

pub fn prefix_line(q: &ReplyQuote) -> String {
    let who = if q.who == "user" { "my" } else { "your" };
    format!("Re {who} {} msg:", q.when)
}

/// 交給 agent 的組字：前綴、每行加 `> ` 的引文、空一行、再接原文（附件路徑已經在 `text` 裡）。
pub fn compose(text: &str, q: Option<&ReplyQuote>) -> String {
    let Some(q) = q else { return text.to_string() };
    let quoted = q
        .quote
        .lines()
        .map(|line| if line.is_empty() { ">".to_string() } else { format!("> {line}") })
        .collect::<Vec<_>>()
        .join("\n");
    format!("{}\n{quoted}\n\n{text}", prefix_line(q))
}

pub fn parse(json: Option<&str>) -> Option<ReplyQuote> {
    serde_json::from_str(json?).ok()
}

pub fn to_json(q: &ReplyQuote) -> String {
    serde_json::to_string(q).unwrap_or_else(|_| "null".into())
}

#[cfg(test)]
mod tests {
    use super::*;
    use chrono::TimeZone;

    fn q(who: &str, when: &str, quote: &str) -> ReplyQuote {
        ReplyQuote { message_id: "m1".into(), who: who.into(), when: when.into(), quote: quote.into() }
    }

    #[test]
    fn clean_keeps_lines_and_drops_control_characters() {
        assert_eq!(clean_quote("  a\tb\u{7}c\r\nd  ").unwrap(), "a bc\nd");
        assert_eq!(clean_quote(" \n\t ").unwrap_err(), "reply_quote_empty");
    }

    #[test]
    fn clean_limits_by_characters_not_bytes() {
        let ok = "字".repeat(MAX_QUOTE_CHARS);
        assert_eq!(clean_quote(&ok).unwrap().chars().count(), MAX_QUOTE_CHARS);
        assert_eq!(clean_quote(&"字".repeat(MAX_QUOTE_CHARS + 1)).unwrap_err(), "reply_quote_too_long");
    }

    #[test]
    fn only_user_and_assistant_can_be_quoted() {
        assert_eq!(who_for_role("user"), Some("user"));
        assert_eq!(who_for_role("assistant"), Some("assistant"));
        assert_eq!(who_for_role("system"), None);
    }

    #[test]
    fn today_is_a_clock_and_other_days_carry_the_date() {
        let tz: Tz = "Asia/Taipei".parse().unwrap();
        let now = Utc.with_ymd_and_hms(2026, 12, 5, 4, 0, 0).unwrap();
        let today = Utc.with_ymd_and_hms(2026, 12, 5, 1, 54, 0).unwrap();
        let earlier = Utc.with_ymd_and_hms(2026, 12, 4, 1, 54, 0).unwrap();
        assert_eq!(when_label(today, now, tz), "09:54");
        assert_eq!(when_label(earlier, now, tz), "2026-12-04 09:54");
    }

    #[test]
    fn compose_single_line_matches_the_spec_shape() {
        let text = compose("好，照這樣改", Some(&q("assistant", "09:54", "先把 API 拆開")));
        assert_eq!(text, "Re your 09:54 msg:\n> 先把 API 拆開\n\n好，照這樣改");
    }

    #[test]
    fn compose_multi_line_quotes_every_line_and_keeps_blank_lines_quoted() {
        let text = compose("hi", Some(&q("user", "2026-12-04 23:10", "第一行\n\n第三行")));
        assert_eq!(text, "Re my 2026-12-04 23:10 msg:\n> 第一行\n>\n> 第三行\n\nhi");
    }

    #[test]
    fn compose_without_quote_is_the_text_itself() {
        assert_eq!(compose("plain", None), "plain");
    }

    #[test]
    fn json_roundtrips_and_bad_json_is_none() {
        let original = q("user", "09:01", "x");
        assert_eq!(parse(Some(&to_json(&original))), Some(original));
        assert_eq!(parse(Some("{bad")), None);
        assert_eq!(parse(None), None);
    }
}
