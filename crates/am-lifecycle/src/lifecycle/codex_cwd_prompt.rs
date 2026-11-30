//! codex 0.172 `fork`／`resume` 的工作目錄選單（上游 `tui/src/cwd_prompt.rs`）。
//!
//! 被接續的 session 記的 cwd 跟目前目錄不同時（專案搬家後鎖的基準），codex 先停在「Working directory · fork」等鍵盤，
//! 預設（Enter／Esc）是沿用 session 的舊目錄；daemon 認不得時每次送字都卡成 `composer_busy`（2026-11-28～30 wits 排程 12 次）。
//! bot 的目錄是 AG Man 設定的（啟動時就 `cd` 進去），所以一律按 `2`＝Use current directory：上游 `2` 直接選定、不用 Enter，
//! 也不按 3／4（那兩個會寫進使用者的 codex 設定）。
//! 辨識要求標題、說明列、結尾操作列依序出現，且操作列底下沒有別的內容（輸入列），對話裡引用同一段文字不算。

use super::*;
use crate::capabilities::{Db, HerdrRoutes};
use crate::hosts::HostsAccess;

/// 選單還沒關掉時 `NotAttempted` 的 reason（可重試，不送字）。
pub const REASON: &str = "codex_cwd_prompt_pending";
const KEY: &str = "2";
const SETTLE: Duration = Duration::from_millis(600);

fn norm(line: &str) -> String {
    crate::composer_parse::strip_ansi(line).trim().trim_start_matches('›').trim().to_string()
}

/// 畫面上的工作目錄選單是否開著（可含 ANSI）。
pub fn prompt_open(screen: &str) -> bool {
    let lines: Vec<String> = screen.lines().map(norm).collect();
    lines.iter().enumerate().any(|(heading, line)| {
        if line != "Working directory · fork" && line != "Working directory · resume" {
            return false;
        }
        let window = &lines[heading + 1..lines.len().min(heading + 24)];
        let Some(session) = window.iter().position(|l| l.starts_with("Session = latest cwd recorded in the")) else {
            return false;
        };
        let Some(footer) = window.iter().position(|l| l.starts_with("enter continue") && l.contains("esc use session")) else {
            return false;
        };
        let below = &lines[heading + 1 + footer + 1..];
        session < footer && below.iter().all(|l| l.is_empty() || l == "⌃c quit" || l == "quit")
    })
}

/// 選單開著就按 `2`，回 `true`＝按過且選單已關。run／pane／主機換了、或兩次讀到的畫面不同，就不按（回錯，呼叫端可重試）。
pub fn answer_if_shown<'a>(
    app: &'a (impl Db + HerdrRoutes + HostsAccess),
    run: &'a db::Run,
) -> impl std::future::Future<Output = anyhow::Result<bool>> + Send + 'a {
    Box::pin(answer_body(app, run))
}

async fn still_current(app: &(impl Db + HostsAccess), run: &db::Run, client: &RunClient) -> anyhow::Result<bool> {
    if !app.hosts().is_current(&client.fence).await {
        return Ok(false);
    }
    Ok(matches!(db::active_run(app.db(), &run.bot_id).await?,
        Some(now) if now.id == run.id && matches!(now.state.as_str(), "starting" | "running") && now.pane_id == run.pane_id))
}

async fn answer_body(app: &(impl Db + HerdrRoutes + HostsAccess), run: &db::Run) -> anyhow::Result<bool> {
    if !matches!(db::bot(app.db(), &run.bot_id).await?, Some(b) if b.kind == "codex") {
        return Ok(false);
    }
    let Some(pane) = run.pane_id.as_deref().map(str::trim).filter(|p| !p.is_empty()) else {
        return Ok(false);
    };
    let client = super::client_for_run(app, run).await.map_err(|e| anyhow::anyhow!("{e:?}"))?;
    let read = client.pane_read(pane, "visible", 80).await?;
    if !prompt_open(&read.text) {
        return Ok(false);
    }
    if read.pane_id != pane || read.source != "visible" || read.truncated {
        anyhow::bail!(REASON);
    }
    let latest = client.pane_read(pane, "visible", 80).await?;
    if latest.text != read.text || !still_current(app, run, &client).await? {
        anyhow::bail!(REASON);
    }
    let Some(sent) = app.hosts().run_if_current(&client.fence, client.pane_send_keys(pane, &[KEY])).await else {
        anyhow::bail!(REASON);
    };
    sent?;
    tokio::time::sleep(pane_settle(SETTLE)).await;
    let after = client.pane_read(pane, "visible", 80).await?;
    if prompt_open(&after.text) {
        tracing::warn!(run = %run.id, bot = %run.bot_id, "codex working-directory prompt is still open after pressing 2");
        anyhow::bail!(REASON);
    }
    tracing::info!(run = %run.id, bot = %run.bot_id, "codex working-directory prompt: chose the current directory");
    Ok(true)
}

#[cfg(test)]
mod tests {
    use super::*;

    const FORK: &str = include_str!("fixtures/codex-0.172-cwd-fork-prompt.txt");
    const NARROW: &str = include_str!("fixtures/codex-0.172-cwd-resume-narrow.txt");

    #[test]
    fn the_real_fork_prompt_from_m4p_is_open() {
        assert!(prompt_open(FORK));
    }

    #[test]
    fn a_narrow_scrolled_resume_prompt_with_a_wrapped_footer_is_open() {
        assert!(prompt_open(NARROW));
    }

    #[test]
    fn a_colored_prompt_is_open() {
        let ansi = FORK
            .replace("Working directory · fork", "\x1b[1mWorking directory · fork\x1b[0m")
            .replace("› 1.", "\x1b[36m› 1.\x1b[39m")
            .replace("enter continue", "\x1b[2menter\x1b[22m continue");
        assert!(prompt_open(&ansi));
    }

    #[test]
    fn the_prompt_quoted_above_a_live_composer_is_not_open() {
        assert!(!prompt_open(&format!("{FORK}\n› Ask Codex to do anything\n\n  gpt-5 · ~/project/wt\n")));
    }

    #[test]
    fn a_heading_without_the_footer_is_not_open() {
        let screen: String = FORK.lines().filter(|l| !l.contains("enter continue")).collect::<Vec<_>>().join("\n");
        assert!(!prompt_open(&screen));
        assert!(!prompt_open("• 看到 Working directory · fork 的選單\n\n› \n  gpt-5 · ~/project\n"));
    }

    #[test]
    fn other_codex_menus_are_not_this_prompt() {
        assert!(!prompt_open(include_str!("fixtures/codex-0.155-update-menu.txt")));
        assert!(!prompt_open(include_str!("fixtures/codex-0.169.1-hooks-review.txt")));
        assert!(!prompt_open("• Done.\n\n› \n  gpt-5 · ~/project\n"));
    }

    #[test]
    fn the_prompt_is_a_retryable_dialog_not_composer_busy() {
        assert_eq!(super::super::prompt::agent_prompt_dialog_reason("codex", FORK), Some(REASON));
    }
}
