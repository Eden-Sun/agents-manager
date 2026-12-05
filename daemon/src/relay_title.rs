//! 「使用中的 worker」列的標題：從派工 prompt 取一句能認出這件事的話。純函式，不呼叫模型。

const TITLE_MAX: usize = 80;
const DONE_WORDS: [&str; 4] = ["已合入", "已合併", "已上線", "已關閉"];

/// 派工 prompt → 列表標題。整段 prompt 不離開 daemon，前端只拿這一行。
pub(crate) fn title(prompt: &str) -> String {
    let picked = prompt
        .split(['。', '\n'])
        .map(str::trim)
        .find(|s| !s.is_empty() && !s.starts_with("你是") && !DONE_WORDS.iter().any(|w| s.contains(w)));
    let raw = match picked {
        Some(s) => s.to_string(),
        None => prompt.lines().map(str::trim).find(|l| !l.is_empty()).unwrap_or_default().to_string(),
    };
    clamp(&lead_with_issue(&shorten_paths(&raw)))
}

fn is_path_lead(c: char) -> bool {
    c.is_whitespace() || "（(「\"'`：，,".contains(c)
}

fn is_path_end(c: char) -> bool {
    c.is_whitespace() || "，。、）)」\"'`,;；（(".contains(c)
}

/// 絕對路徑只留最後一段檔名。
fn shorten_paths(s: &str) -> String {
    let chars: Vec<char> = s.chars().collect();
    let mut out = String::with_capacity(s.len());
    let mut i = 0;
    while i < chars.len() {
        if chars[i] == '/' && (i == 0 || is_path_lead(chars[i - 1])) {
            let end = chars[i..].iter().position(|c| is_path_end(*c)).map_or(chars.len(), |p| i + p);
            let seg: String = chars[i..end].iter().collect();
            out.push_str(seg.rsplit('/').find(|x| !x.is_empty()).unwrap_or(&seg));
            i = end;
        } else {
            out.push(chars[i]);
            i += 1;
        }
    }
    out
}

/// 第一個 `#編號` 移到最前面，其餘空白收成一格。
fn lead_with_issue(s: &str) -> String {
    let bytes = s.as_bytes();
    let found = (0..bytes.len()).find(|&p| bytes[p] == b'#' && bytes.get(p + 1).is_some_and(u8::is_ascii_digit));
    let Some(at) = found else { return s.split_whitespace().collect::<Vec<_>>().join(" ") };
    let digits = s[at + 1..].chars().take_while(char::is_ascii_digit).count();
    let number = &s[at..at + 1 + digits];
    let rest = format!("{}{}", &s[..at], &s[at + 1 + digits..]);
    let rest = rest.split_whitespace().collect::<Vec<_>>().join(" ");
    format!("{number} {rest}")
}

fn clamp(s: &str) -> String {
    if s.chars().count() <= TITLE_MAX {
        return s.to_string();
    }
    let mut out: String = s.chars().take(TITLE_MAX - 1).collect();
    out.push('…');
    out
}

#[cfg(test)]
mod tests {
    use super::title;

    const ROLE: &str = "你是 X 的執行者，禁止開子 agent。";

    #[test]
    fn a_done_sentence_is_skipped_and_the_issue_leads() {
        let p = format!("{ROLE}#2302／#2303 已合入 main。接著做你回報的兩個缺口，#2309（worktree /home/u/wt）");
        assert!(title(&p).starts_with("#2309 "), "{}", title(&p));
    }

    #[test]
    fn an_absolute_path_is_cut_to_its_file_name() {
        let p = format!("{ROLE}做一個量測與試拆任務：規格 /a/b/task-test-build-split.md，要點如下。");
        let t = title(&p);
        assert!(!t.contains("/a/b"), "{t}");
        assert!(t.contains("task-test-build-split.md"), "{t}");
    }

    #[test]
    fn an_issue_sentence_leads_the_title() {
        let p = format!("{ROLE}#2308 驗收：做法與偏離都接受。其餘照舊。");
        assert_eq!(title(&p), "#2308 驗收：做法與偏離都接受");
    }

    #[test]
    fn merged_and_closed_words_drop_their_sentence() {
        let p = "已合併 #2100 的改動。已關閉舊票。檢查 web 的列表";
        assert_eq!(title(p), "檢查 web 的列表");
    }

    #[test]
    fn a_url_is_kept_whole() {
        let p = format!("{ROLE}看 https://github.com/a/b/pull/12 的 CI 結果。");
        assert!(title(&p).starts_with("看 https://github.com/a/b/pull/12"), "{}", title(&p));
    }

    #[test]
    fn when_every_sentence_is_dropped_the_first_line_is_used() {
        let p = "你是 X 的執行者。\n已合入 main。";
        assert_eq!(title(p), "你是 X 的執行者。");
    }

    #[test]
    fn long_titles_are_cut_by_characters_not_bytes() {
        let long: String = "測".repeat(200);
        let t = title(&long);
        assert_eq!(t.chars().count(), 80);
        assert!(t.ends_with('…'));
    }

    #[test]
    fn a_bare_prompt_keeps_its_text() {
        assert_eq!(title("看一下 agy 的登入狀態"), "看一下 agy 的登入狀態");
        assert_eq!(title("   "), "");
    }
}
