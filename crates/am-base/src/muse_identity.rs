//! Meta Muse Code（kind `muse`，#2561）的身分、環境隔離、登入判讀與更新。依據 `reports/muse-cli-probe.md` §6／§9.2／§9.7。
//!
//! * **身分**＝`XDG_CONFIG_HOME=<身分目錄>`（憑證在 `<身分目錄>/muse/auth.json`；AG Man 不讀也不複製它），另可設 `XDG_DATA_HOME`
//!   分開 session 存放。這兩個變數也會改掉 muse 子行程（git、gh…）找設定的位置，所以身分目錄做成「影子目錄」：除了 `muse` 之外，
//!   真目錄（`~/.config`／`~/.local/share`）的每一項都用 symlink 連回去（[`SHADOW_FN_SH`]，比照 agy 的影子家目錄）。
//! * **隔離**：muse 會把 `CLAUDE_CONFIG_DIR`／`CODEX_HOME`（沒設時是 `~/.claude`／`~/.codex`）讀成 foreign personal context。
//!   pane 不帶那兩個變數（[`isolate_pane_env`]、[`pane_unset_line`]），啟動再用 `-c context.foreign_personal_*=false` 關掉預設目錄那條路
//!   （[`launch_args`]；1.4.28 實測布林值被接受、字串被拒）。`--contributor-mode` 由 `setup::permission_args` 帶。
//! * **更新**：bot 一律 `MUSE_NO_AUTO_UPDATE=1`；換版只由 AG Man 跑 [`INSTALL_COMMAND`]。launcher 裡 `MUSE_NO_AUTO_UPDATE=1`
//!   會蓋過 `MUSE_SYNC_UPDATE=1`，所以安裝指令要明寫 `MUSE_NO_AUTO_UPDATE=0`。

use std::collections::BTreeMap;
use std::time::Duration;

use anyhow::{anyhow, Result};
use serde_json::{json, Map, Value};

use crate::hosts::sh_quote;

pub const KIND: &str = "muse";
pub const CONFIG_VAR: &str = crate::muse::CONFIG_HOME_VAR;
pub const DATA_VAR: &str = "XDG_DATA_HOME";
/// 身分帶進 `$AM_IDENTITIES` 的 key（帳號目錄；其他 key 可能是憑證，不進 pane）。
pub const ACCOUNT_KEYS: [&str; 2] = [CONFIG_VAR, DATA_VAR];
/// 別家 CLI 的帳號目錄：muse 會讀成 foreign personal context，muse pane 不帶。
pub const FOREIGN_ENV: [&str; 2] = ["CLAUDE_CONFIG_DIR", "CODEX_HOME"];
pub const NO_AUTO_UPDATE_VAR: &str = "MUSE_NO_AUTO_UPDATE";

pub const LOGIN_COMMAND: &str = "MUSE_NO_AUTO_UPDATE=1 muse login";
pub const LOGOUT_COMMAND: &str = "MUSE_NO_AUTO_UPDATE=1 muse logout";
/// 登入狀態探測：不耗模型回合；未登入時非 0 結束並在 stderr 印 `not logged in`。
pub const LOGIN_STATUS_ARGS: &[&str] = &["usage", "--json"];

pub const CHANNEL_URL: &str = "https://api.meta.ai/muse-code/channels/muse-stable";
pub const INSTALL_COMMAND: &str = "MUSE_NO_AUTO_UPDATE=0 MUSE_SYNC_UPDATE=1 muse --version";
pub const INSTALL_LOCK: &str = "$HOME/.agents-manager-muse-install.lock";
/// 一次換版下載約 450 MB。
pub const INSTALL_TIMEOUT: Duration = Duration::from_secs(900);

/// 每次啟動都帶在最前面的旗標：關掉 foreign personal context（`--contributor-mode` 由 `setup::permission_args` 帶）。
pub fn launch_args() -> Vec<String> {
    ["-c", "context.foreign_personal_rules=false", "-c", "context.foreign_personal_skills=false"].map(String::from).to_vec()
}

/// pane env 收尾：拿掉別家 CLI 的帳號目錄、關掉 launcher 的背景自動更新。放在身分與 bot 自己的 env 合併之後。
pub fn isolate_pane_env(env: &mut Map<String, Value>) {
    for key in FOREIGN_ENV {
        env.remove(key);
    }
    env.insert(NO_AUTO_UPDATE_VAR.into(), json!("1"));
}

/// 啟動 muse 之前打進 pane 的那一行：pane 的 shell 可能從 herdr server 或母 pane 繼承到那兩個變數，光是不注入拿不掉。
pub fn pane_unset_line() -> String {
    format!(" unset {}\n", FOREIGN_ENV.join(" "))
}

/// 版本查詢用的前綴：launcher 每次啟動都會檢查更新，讀版本不能順便觸發背景下載。對其他 kind 無作用。
pub const VERSION_ENV_PREFIX: &str = "MUSE_NO_AUTO_UPDATE=1";

/// `muse usage --json`（stdout 與 stderr 併在一起）→ 登入了沒。看不懂就是 `None`，不猜成未登入。
pub fn read_login_answer(text: &str) -> Option<bool> {
    let low = text.to_ascii_lowercase();
    if low.contains("not logged in") || low.contains("missing meta credentials") {
        return Some(false);
    }
    let (i, j) = (text.find('{')?, text.rfind('}')?);
    let v: Value = serde_json::from_str(text.get(i..=j)?).ok()?;
    v.get("allowance").is_some_and(Value::is_object).then_some(true)
}

/// 回合文字整則就是 muse 的未登入錯誤（`not logged in: run `muse login` first`、`missing meta credentials: …`）。
/// 只認整則：開頭就是那句、單行、不超過 400 字；bot 在回報裡引用那句話不算。
pub fn is_auth_failure_line(text: &str) -> bool {
    let t = text.trim().to_ascii_lowercase();
    if t.is_empty() || t.contains('\n') || t.chars().count() > 400 {
        return false;
    }
    let t = ["muse usage: ", "muse exec: ", "muse: ", "error: "].iter().find_map(|p| t.strip_prefix(p)).unwrap_or(&t);
    (t.starts_with("not logged in") || t.starts_with("missing meta credentials")) && t.contains("muse login")
}

const DEVICE_URL_PREFIX: &str = "https://auth.meta.com/oauth/device/";

/// `muse login` 的畫面：`https://auth.meta.com/oauth/device/?code=XXXX-XXXX`（裝置碼流程，不貼回終端）。
/// 取畫面上最後一個符合的網址；碼從網址的 `code=` 讀，格式不對就整個不認。
pub fn parse_login_screen(text: &str) -> crate::login_assist::LoginScreen {
    let mut out = crate::login_assist::LoginScreen::default();
    for line in text.lines().rev() {
        let Some(at) = line.find(DEVICE_URL_PREFIX) else { continue };
        let url = line[at..].split_whitespace().next().unwrap_or("");
        let Some(code) = url.split(['?', '&']).skip(1).find_map(|kv| kv.strip_prefix("code=")) else { continue };
        if url.len() <= 512 && crate::login_assist::valid_device_code(code) && url.chars().all(|c| c.is_ascii_alphanumeric() || "-._~:/?&=%".contains(c)) {
            out.url = Some(url.to_string());
            out.device_code = Some(code.to_string());
            break;
        }
    }
    out
}

/// channel 文件（`{"version":"1.4.28-R10562.1",…}`）→ `1.4.28`。只收 `x.y.z[-build]`，其他一律當看不懂。
pub fn latest(body: &str) -> Result<String> {
    let v: Value = serde_json::from_str(body).map_err(|e| anyhow!("讀 muse channel 回應失敗：{e}"))?;
    let raw = v.get("version").and_then(Value::as_str).ok_or_else(|| anyhow!("muse channel 回應沒有 version"))?;
    core_version(raw).ok_or_else(|| anyhow!("muse channel 的 version 看不懂：「{}」", raw.chars().take(60).collect::<String>()))
}

/// `1.4.28-R10562.1` → `1.4.28`。只收 `x.y.z[-build]`，其他回 `None`。
pub(crate) fn core_version(raw: &str) -> Option<String> {
    let core = raw.split('-').next().unwrap_or("");
    let ok = core.split('.').count() == 3 && core.split('.').all(|p| !p.is_empty() && p.len() <= 9 && p.bytes().all(|b| b.is_ascii_digit()));
    ok.then(|| core.to_string())
}

/// 磁碟上已是新版、這個 run 還跑舊版時的 `runs.update_notice`；版本相同、磁碟較舊或任一邊讀不懂都是 `None`。
pub fn installed_text(disk: &str, running: &str) -> Option<String> {
    let (d, r) = (crate::changelog::parse_version(disk)?, crate::changelog::parse_version(running)?);
    (d > r).then(|| format!("muse 有新版 {disk}（這個 run 跑的是 {running}），已安裝，重啟套用"))
}

/// 影子目錄：`$1`＝身分目錄、`$2`＝真目錄、`$3`＝不連回去的那一項（`muse`）。可重複執行，只補沒有的連結，不動已存在的檔案；
/// 身分目錄就在真目錄裡面時不把自己連進來。herdr shim 內嵌同一段（`herdr_shim::SHIM_SH`，有測試守著兩邊一致）。
pub const SHADOW_FN_SH: &str = r#"am_xdg_shadow() {
    [ -n "$1" ] && [ -n "$2" ] && [ "$1" != "$2" ] || return 0
    ( umask 077; mkdir -p "$1/$3" ) || return 1
    [ -d "$2" ] || return 0
    _sd=$(cd "$1" 2>/dev/null && pwd -P) || return 1
    [ "$_sd" != "$(cd "$2" 2>/dev/null && pwd -P)" ] || return 0
    for _sp in "$2"/.[!.]* "$2"/..?* "$2"/*; do
        [ -e "$_sp" ] || [ -L "$_sp" ] || continue
        _sn=${_sp##*/}
        [ "$_sn" != "$3" ] || continue
        if [ -d "$_sp" ] && [ "$(cd "$_sp" 2>/dev/null && pwd -P)" = "$_sd" ]; then continue; fi
        [ -e "$1/$_sn" ] || [ -L "$1/$_sn" ] || ln -sn "$_sp" "$1/$_sn" 2>/dev/null || [ -L "$1/$_sn" ] || return 1
    done
    return 0
}"#;

/// 身分 env 裡要做成影子目錄的 `(身分目錄, 真目錄)`；路徑已展開成那台主機的家目錄。沒設的變數不列。
pub fn shadow_dirs(env: &BTreeMap<String, String>, home: &str) -> Vec<(String, String)> {
    [(CONFIG_VAR, ".config"), (DATA_VAR, ".local/share")]
        .into_iter()
        .filter_map(|(var, real)| {
            let dir = crate::config::expand_home(env.get(var)?.trim(), home);
            let real = format!("{}/{real}", home.trim_end_matches('/'));
            (dir.starts_with('/') && dir.trim_end_matches('/') != real).then_some((dir, real))
        })
        .collect()
}

pub fn shadow_sh(dirs: &[(String, String)]) -> String {
    let mut s = format!("{SHADOW_FN_SH}\n");
    for (dir, real) in dirs {
        s.push_str(&format!("am_xdg_shadow {} {} {KIND} || exit 1\n", sh_quote(dir), sh_quote(real)));
    }
    s
}

/// 補齊這個身分的影子目錄（本機直接跑，遠端走 ssh）。失敗只回錯誤給呼叫端記 log：目錄沒補齊時 muse 仍讀自己的 `muse/`，
/// 不會用到別的帳號，只是子行程（git、gh）找不到使用者的設定。
pub async fn ensure_shadow(fence: &crate::hosts::HostFence, env: &BTreeMap<String, String>, home: &str) -> Result<()> {
    let dirs = shadow_dirs(env, home);
    if dirs.is_empty() {
        return Ok(());
    }
    let script = shadow_sh(&dirs);
    let conn = fence.conn();
    if conn.is_local() {
        let out = crate::hosts::sh_local(&script, Duration::from_secs(20)).await?.ok_or_else(|| anyhow!("muse shadow dir timed out"))?;
        if !out.status.success() {
            return Err(anyhow!("muse shadow dir failed: {}", String::from_utf8_lossy(&out.stderr).trim()));
        }
        Ok(())
    } else {
        conn.ssh_exec(&script).await.map(|_| ())
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn launch_args_turn_foreign_personal_context_off() {
        let a = launch_args();
        assert_eq!(a.len(), 4);
        for key in ["context.foreign_personal_rules=false", "context.foreign_personal_skills=false"] {
            let at = a.iter().position(|x| x == key).unwrap_or_else(|| panic!("少了 {key}"));
            assert_eq!(a[at - 1], "-c");
        }
    }

    #[test]
    fn pane_env_drops_foreign_account_dirs_and_keeps_am_vars() {
        let mut env = Map::new();
        for (k, v) in [("CLAUDE_CONFIG_DIR", "/h/.claude-cc1"), ("CODEX_HOME", "/h/.codex"), ("AM_BOT_ID", "b1"), ("XDG_CONFIG_HOME", "/h/.muse-m1")] {
            env.insert(k.into(), json!(v));
        }
        isolate_pane_env(&mut env);
        assert!(!env.contains_key("CLAUDE_CONFIG_DIR") && !env.contains_key("CODEX_HOME"));
        assert_eq!(env["AM_BOT_ID"], "b1");
        assert_eq!(env["XDG_CONFIG_HOME"], "/h/.muse-m1");
        assert_eq!(env["MUSE_NO_AUTO_UPDATE"], "1");
        assert_eq!(pane_unset_line(), " unset CLAUDE_CONFIG_DIR CODEX_HOME\n");
    }

    #[test]
    fn login_answer_reads_both_logged_out_messages_and_the_usage_json() {
        assert_eq!(read_login_answer("muse usage: not logged in: run `muse login` first"), Some(false));
        assert_eq!(read_login_answer("missing meta credentials: run `muse login` or set META_API_KEY, or save credentials at /h/.config/muse/auth.json"), Some(false));
        let ok = r#"{"allowance":{"asOfMs":1,"tier":"Muse Code Everyday Usage","weekly":{"usedPercent":2},"window":{"usedPercent":6}},"hint":null,"schemaVersion":1}"#;
        assert_eq!(read_login_answer(ok), Some(true));
        assert_eq!(read_login_answer(r#"{"allowance":null,"reason":"unavailable"}"#), None);
        assert_eq!(read_login_answer("curl: (6) Could not resolve host"), None);
        assert_eq!(read_login_answer(""), None);
    }

    #[test]
    fn the_restart_notice_needs_a_newer_disk_version_and_both_versions_readable() {
        let text = installed_text("1.5.0", "1.4.28").expect("磁碟較新");
        assert!(text.contains("1.5.0") && text.contains("1.4.28") && text.contains("已安裝") && !text.contains("需安裝"), "{text}");
        assert_eq!(installed_text("1.4.28", "1.4.28"), None, "版本相同");
        assert_eq!(installed_text("1.4.9", "1.4.28"), None, "磁碟較舊");
        assert_eq!(installed_text("1.5.0", "unknown"), None, "執行中的版本讀不懂");
        assert_eq!(installed_text("", "1.4.28"), None, "磁碟版本讀不懂");
    }

    #[test]
    fn only_a_whole_line_logged_out_error_is_an_auth_failure() {
        assert!(is_auth_failure_line("not logged in: run `muse login` first"));
        assert!(is_auth_failure_line("muse usage: not logged in: run `muse login` first\n"));
        assert!(is_auth_failure_line("missing meta credentials: run `muse login` or set META_API_KEY, or save credentials at /h/.config/muse/auth.json"));
        assert!(!is_auth_failure_line("畫面是「not logged in: run `muse login` first」，我已經請使用者處理"));
        assert!(!is_auth_failure_line("not logged in to the staging cluster"));
        assert!(!is_auth_failure_line("not logged in: run `muse login` first\n然後我重試了"));
        assert!(!is_auth_failure_line(""));
    }

    #[test]
    fn login_screen_takes_the_device_url_and_its_code() {
        let s = parse_login_screen("Open this URL:\n  https://auth.meta.com/oauth/device/?code=ABCD-1234\nPress Enter to open it in your browser:");
        assert_eq!(s.url.as_deref(), Some("https://auth.meta.com/oauth/device/?code=ABCD-1234"));
        assert_eq!(s.device_code.as_deref(), Some("ABCD-1234"));
        assert!(!s.awaiting_code);
        assert_eq!(parse_login_screen("https://evil.example/oauth/device/?code=ABCD-1234"), Default::default());
        assert_eq!(parse_login_screen("https://auth.meta.com/oauth/device/?code=AB$(id)"), Default::default());
        assert_eq!(parse_login_screen("https://auth.meta.com/oauth/device/"), Default::default());
    }

    #[test]
    fn latest_keeps_only_the_numeric_core_of_the_channel_version() {
        let body = r#"{"channel":"muse-stable","version":"1.4.28-R10562.1","urgency":"none","min_version":null}"#;
        assert_eq!(latest(body).unwrap(), "1.4.28");
        assert_eq!(latest(r#"{"version":"2.0.0"}"#).unwrap(), "2.0.0");
        for bad in [r#"{"version":"<!doctype html>"}"#, r#"{"version":"1.4"}"#, r#"{"version":"1.4.x-R1"}"#, r#"{"channel":"muse-stable"}"#, "<html>"] {
            assert!(latest(bad).is_err(), "{bad}");
        }
    }

    #[test]
    fn the_install_command_overrides_the_no_auto_update_switch() {
        assert!(INSTALL_COMMAND.contains("MUSE_NO_AUTO_UPDATE=0") && INSTALL_COMMAND.contains("MUSE_SYNC_UPDATE=1"));
        assert!(INSTALL_COMMAND.ends_with("muse --version"));
    }

    #[test]
    fn shadow_dirs_skip_unset_relative_and_real_dirs() {
        let env = |kv: &[(&str, &str)]| kv.iter().map(|(k, v)| (k.to_string(), v.to_string())).collect::<BTreeMap<_, _>>();
        assert_eq!(shadow_dirs(&env(&[("XDG_CONFIG_HOME", "$HOME/.muse-m1")]), "/h"), [("/h/.muse-m1".to_string(), "/h/.config".to_string())]);
        assert_eq!(
            shadow_dirs(&env(&[("XDG_CONFIG_HOME", "~/.muse-m1"), ("XDG_DATA_HOME", "/d/m1")]), "/h"),
            [("/h/.muse-m1".to_string(), "/h/.config".to_string()), ("/d/m1".to_string(), "/h/.local/share".to_string())]
        );
        assert!(shadow_dirs(&env(&[("XDG_CONFIG_HOME", "/h/.config/")]), "/h").is_empty());
        assert!(shadow_dirs(&env(&[("XDG_CONFIG_HOME", "rel/dir")]), "/h").is_empty());
        assert!(shadow_dirs(&env(&[("HOME", "/x")]), "/h").is_empty());
    }

    #[cfg(unix)]
    #[test]
    fn the_shadow_links_everything_but_muse_and_never_touches_existing_files() {
        let tmp = std::env::temp_dir().join(format!("am-muse-shadow-{}", crate::db::ulid())); // scratch-guard: allow 測試結尾刪掉
        let (real, dir) = (tmp.join("real"), tmp.join("real/muse-m1"));
        for d in ["git", "gh", "muse", ".hidden"] {
            std::fs::create_dir_all(real.join(d)).unwrap();
        }
        std::fs::write(real.join("git/config"), "[user]\n").unwrap();
        std::fs::write(real.join("muse/auth.json"), "default-account").unwrap();
        std::fs::create_dir_all(dir.join("gh")).unwrap();
        std::fs::write(dir.join("gh/own"), "kept").unwrap();
        let script = shadow_sh(&[(dir.to_string_lossy().into_owned(), real.to_string_lossy().into_owned())]);
        for _ in 0..2 {
            let ok = std::process::Command::new("/bin/sh").arg("-c").arg(&script).status().unwrap();
            assert!(ok.success());
        }
        assert_eq!(std::fs::read_link(dir.join("git")).unwrap(), real.join("git"));
        assert_eq!(std::fs::read_link(dir.join(".hidden")).unwrap(), real.join(".hidden"));
        assert_eq!(std::fs::read_to_string(dir.join("git/config")).unwrap(), "[user]\n");
        assert!(std::fs::symlink_metadata(dir.join("muse")).unwrap().file_type().is_dir(), "muse 是身分自己的真目錄");
        assert!(!dir.join("muse/auth.json").exists(), "預設帳號的憑證不能出現在身分目錄");
        assert_eq!(std::fs::read_to_string(dir.join("gh/own")).unwrap(), "kept");
        assert!(std::fs::symlink_metadata(dir.join("muse-m1")).is_err(), "不把自己連進自己");
        std::fs::remove_dir_all(&tmp).unwrap();
    }

    /// 兩處同時補同一個身分：假 `ln` 先替「另一邊」把連結建好再執行真的 `ln`。後到的不能跟著連結進到真目錄裡建東西，也不算失敗；
    /// 連結真的建不出來才回非 0。
    #[cfg(unix)]
    #[test]
    fn a_racing_shadow_never_links_inside_the_real_dir_and_a_failed_link_is_an_error() {
        use std::os::unix::fs::PermissionsExt;
        let tmp = std::env::temp_dir().join(format!("am-muse-shadow-race-{}", crate::db::ulid())); // scratch-guard: allow 測試結尾刪掉
        let (real, dir, bin) = (tmp.join("real"), tmp.join("id"), tmp.join("bin"));
        std::fs::create_dir_all(real.join("git")).unwrap();
        std::fs::write(real.join("gitconfig"), "x").unwrap();
        std::fs::create_dir_all(&bin).unwrap();
        let fake = |body: &str| {
            std::fs::write(bin.join("ln"), format!("#!/bin/sh\n{body}\n")).unwrap();
            std::fs::set_permissions(bin.join("ln"), std::fs::Permissions::from_mode(0o755)).unwrap();
        };
        let run = || {
            let script = shadow_sh(&[(dir.to_string_lossy().into_owned(), real.to_string_lossy().into_owned())]);
            let path = format!("{}:{}", bin.display(), std::env::var("PATH").unwrap_or_default());
            std::process::Command::new("/bin/sh").arg("-c").arg(&script).env("PATH", path).status().unwrap()
        };
        fake(r#"n=$#; eval "d=\${$n}"; eval "s=\${$((n-1))}"; /bin/ln -s "$s" "$d" 2>/dev/null; exec /bin/ln "$@""#);
        assert!(run().success(), "另一邊先建好連結不算失敗");
        assert_eq!(std::fs::read_link(dir.join("git")).unwrap(), real.join("git"));
        assert_eq!(std::fs::read_link(dir.join("gitconfig")).unwrap(), real.join("gitconfig"));
        let inside: Vec<_> = std::fs::read_dir(real.join("git")).unwrap().map(|e| e.unwrap().file_name()).collect();
        assert!(inside.is_empty(), "真目錄裡不能多出東西：{inside:?}");
        std::fs::remove_dir_all(&dir).unwrap();
        fake("exit 1");
        assert!(!run().success(), "連結建不出來要回非 0");
        std::fs::remove_dir_all(&tmp).unwrap();
    }
}
