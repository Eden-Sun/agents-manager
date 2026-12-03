//! agy 中斷後，底層 PTY 的 echo 會被打開，之後送進去的按鍵被核心直接回顯成 `^[[27u` 之類的殘影。
//! 還原：tty 上 `stty -echo`，再對 agy 送 SIGWINCH 讓它重畫。**不送任何按鍵**（送鍵會動到使用者打到一半的草稿）。

use crate::git_sh;
use crate::herdr::{HerdrClient, ProcessInfo};
use crate::hosts::{sh_quote, HostsAccess};
use std::future::Future;
use std::time::Duration;

const SCRIPT_TIMEOUT: Duration = Duration::from_secs(5);

/// 還原的結果：`Restored`＝關掉了 echo 並送了 SIGWINCH；`Ok`＝echo 本來就關著；`Skip`＝條件不成立，什麼都沒做。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Outcome {
    Restored,
    Ok,
    Skip,
    Failed,
}

/// `ps -o tty=,args= -p PID` 的一行：tty 欄（`?`／`??` 代表沒有 tty）與命令列。
pub fn parse_ps_line(line: &str) -> Option<(&str, &str)> {
    let (tty, args) = line.trim().split_once(char::is_whitespace)?;
    Some((tty, args.trim_start()))
}

/// tty 名稱只准 `ttys014`、`pts/12` 這類字元；`?`／`??` 與空字串都不算。
pub fn valid_tty(tty: &str) -> bool {
    !tty.is_empty() && tty != "?" && tty != "??" && tty.chars().all(|c| c.is_ascii_alphanumeric() || matches!(c, '/' | '_' | '-'))
}

/// 命令列的第一個字（不含路徑）是 `agy`。含空白的安裝路徑會被判成不是 agy，寧可放棄也不亂動。
pub fn args_are_agy(args: &str) -> bool {
    args.split_whitespace().next().is_some_and(|a| a.rsplit('/').next() == Some("agy"))
}

/// 前景行程裡**唯一**命令是 agy 的那一顆才回 pid；零顆或多顆都回 `None`。
pub fn agy_pid(procs: &[ProcessInfo]) -> Option<i64> {
    let is_agy = |p: &&ProcessInfo| p.argv.first().or(p.argv0.as_ref()).is_some_and(|a| a.rsplit('/').next() == Some("agy"));
    let mut found = procs.iter().filter(is_agy);
    let first = found.next()?;
    if found.next().is_some() {
        return None;
    }
    first.pid.filter(|p| *p > 0)
}

/// `stty -a` 的輸出裡有獨立的 `echo` 字（不是 `-echo`、`echoe`、`echoctl`）。
pub fn echo_on(stty_a: &str) -> bool {
    stty_a.split_whitespace().any(|t| t == "echo")
}

const DISCOVER_SCRIPT: &str = "ps -o tty=,args= -p @PID@ 2>/dev/null";

const RESTORE_SCRIPT: &str = r#"set -f
pid=@PID@
tty=@TTY@
case "$(uname -s)" in Darwin) f=-f ;; *) f=-F ;; esac
dev="/dev/$tty"
still_agy() {
  t=$(ps -o tty= -p "$pid" 2>/dev/null | tr -d ' ') || return 1
  a=$(ps -o args= -p "$pid" 2>/dev/null | sed 's/^ *//' | cut -d' ' -f1) || return 1
  [ "$t" = "$tty" ] || return 1
  [ -e "$dev" ] || return 1
  case "$a" in agy|*/agy) return 0 ;; esac
  return 1
}
still_agy || { echo skip; exit 0; }
s=$(stty $f "$dev" -a 2>/dev/null) || { echo skip; exit 0; }
on=no
for w in $s; do [ "$w" = echo ] && on=yes; done
[ "$on" = yes ] || { echo ok; exit 0; }
still_agy || { echo skip; exit 0; }
stty $f "$dev" -echo 2>/dev/null || { echo failed; exit 1; }
kill -WINCH "$pid" 2>/dev/null
echo restored
"#;

fn discover_script(pid: i64) -> String {
    DISCOVER_SCRIPT.replace("@PID@", &pid.to_string())
}

fn restore_script(pid: i64, tty: &str) -> String {
    RESTORE_SCRIPT.replace("@PID@", &pid.to_string()).replace("@TTY@", &sh_quote(tty))
}

/// 在 pane 所在的主機上還原 agy 的 echo（本機與遠端都走 `git_sh::sh`）。任何一步不成立就回 `Skip`，不影響呼叫端。
pub fn restore_echo<'a>(app: &'a impl HostsAccess, host: &'a str, client: &'a HerdrClient, pane: &'a str) -> impl Future<Output = Outcome> + 'a {
    Box::pin(restore_echo_body(app, host, client, pane))
}

async fn restore_echo_body(app: &impl HostsAccess, host: &str, client: &HerdrClient, pane: &str) -> Outcome {
    #[cfg(not(unix))]
    {
        let _ = (app, host, client, pane);
        return Outcome::Skip;
    }
    #[cfg(unix)]
    {
        let procs = match client.pane_process_info(pane).await {
            Ok(p) => p,
            Err(e) => {
                tracing::debug!(error = ?e, "agy echo: could not read the pane's foreground processes");
                return Outcome::Failed;
            }
        };
        let Some(pid) = agy_pid(&procs) else { return Outcome::Skip };
        let listed = match git_sh::sh(app, host, &discover_script(pid), SCRIPT_TIMEOUT).await {
            Ok(o) if o.ok() => o.trimmed(),
            Ok(_) => return Outcome::Skip,
            other => {
                tracing::debug!(?other, "agy echo: ps lookup failed");
                return Outcome::Failed;
            }
        };
        let Some((tty, args)) = parse_ps_line(&listed) else { return Outcome::Skip };
        if !valid_tty(tty) || !args_are_agy(args) {
            return Outcome::Skip;
        }
        match git_sh::sh(app, host, &restore_script(pid, tty), SCRIPT_TIMEOUT).await {
            Ok(o) if o.ok() => match o.trimmed().as_str() {
                "restored" => Outcome::Restored,
                "ok" => Outcome::Ok,
                _ => Outcome::Skip,
            },
            other => {
                tracing::debug!(?other, "agy echo: restore script failed");
                Outcome::Failed
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn proc(argv: &[&str], pid: Option<i64>) -> ProcessInfo {
        ProcessInfo { argv: argv.iter().map(|s| s.to_string()).collect(), argv0: None, pid }
    }

    #[test]
    fn tty_names_are_accepted_only_as_device_style_names() {
        assert!(valid_tty("ttys002"));
        assert!(valid_tty("pts/12"));
        assert!(!valid_tty("?"));
        assert!(!valid_tty("??"));
        assert!(!valid_tty(""));
        assert!(!valid_tty("pts/1;rm"));
        assert!(!valid_tty("pts/1 x"));
        assert!(!valid_tty("$(id)"));
    }

    #[test]
    fn ps_line_splits_tty_from_args() {
        assert_eq!(parse_ps_line("ttys014  /Users/me/.local/bin/agy --x"), Some(("ttys014", "/Users/me/.local/bin/agy --x")));
        assert_eq!(parse_ps_line("pts/12 agy"), Some(("pts/12", "agy")));
        assert_eq!(parse_ps_line("??"), None);
    }

    #[test]
    fn args_must_start_with_agy_by_basename() {
        assert!(args_are_agy("agy"));
        assert!(args_are_agy("/home/u/.local/bin/agy --resume x"));
        assert!(!args_are_agy("node /x/agy.js"));
        assert!(!args_are_agy("/bin/bash"));
        assert!(!args_are_agy("/Users/me/Application Support/agy"));
    }

    #[test]
    fn only_a_single_agy_foreground_process_yields_a_pid() {
        assert_eq!(agy_pid(&[proc(&["/usr/local/bin/agy"], Some(4242))]), Some(4242));
        assert_eq!(agy_pid(&[proc(&["bash"], Some(1))]), None);
        assert_eq!(agy_pid(&[proc(&["agy"], Some(1)), proc(&["agy"], Some(2))]), None, "多顆 agy 不猜");
        assert_eq!(agy_pid(&[proc(&["agy"], None)]), None, "沒有 pid 不做");
        assert_eq!(agy_pid(&[proc(&["agy"], Some(0))]), None);
        assert_eq!(agy_pid(&[]), None);
    }

    #[test]
    fn echo_is_a_standalone_word_in_stty_output() {
        assert!(echo_on("speed 38400 baud; rows 50; echo echoe echoctl"));
        assert!(!echo_on("-echo echoe echoctl"));
        assert!(!echo_on("echoe echoctl -echo"));
        assert!(!echo_on(""));
    }

    #[test]
    fn restore_script_only_touches_the_one_tty_it_was_given() {
        let s = restore_script(4242, "pts/12");
        assert!(s.contains("pid=4242\n"));
        assert!(s.contains("tty='pts/12'\n"));
        assert!(!s.contains("@PID@") && !s.contains("@TTY@"));
    }

    /// 用假的 `ps`／`stty` 驗腳本：echo 開著才改、只碰那一個 tty、WINCH 只送給 pid。
    #[cfg(unix)]
    #[test]
    fn restore_script_turns_echo_off_only_when_it_is_on() {
        use std::os::unix::fs::PermissionsExt;
        let dir = crate::test_dirs::scratch_dir("agy-tty");
        std::fs::create_dir_all(&dir).unwrap();
        let log = dir.join("log");
        let stty_on = dir.join("stty_on");
        let stub = |name: &str, body: String| {
            let p = dir.join(name);
            std::fs::write(&p, body).unwrap();
            std::fs::set_permissions(&p, std::fs::Permissions::from_mode(0o755)).unwrap();
        };
        stub("ps", format!("#!/bin/sh\ncase \"$*\" in *tty=*) echo {tty} ;; *args=*) echo agy ;; esac\n", tty = "pts/12"));
        stub("stty", format!("#!/bin/sh\necho \"$*\" >> {log}\ncase \"$*\" in *-a*) if [ -e {on} ]; then echo 'echo echoe'; else echo '-echo echoe'; fi ;; esac\n", log = log.display(), on = stty_on.display()));
        let run = |script: &str| {
            let out = std::process::Command::new("sh")
                .arg("-c")
                .arg(script)
                .env("PATH", format!("{}:{}", dir.display(), std::env::var("PATH").unwrap_or_default()))
                .output()
                .unwrap();
            String::from_utf8_lossy(&out.stdout).trim().to_string()
        };
        let _ = std::fs::remove_file(&log);
        assert_eq!(run(&restore_script(4242, "pts/12")), "ok", "echo 關著：不改");
        assert!(!log.exists() || !std::fs::read_to_string(&log).unwrap().contains("-echo"));
        std::fs::write(&stty_on, "").unwrap();
        assert_eq!(run(&restore_script(4242, "pts/12")), "restored", "echo 開著：關掉");
        assert!(std::fs::read_to_string(&log).unwrap().contains("-echo"));
        let _ = std::fs::remove_dir_all(&dir);
    }
}
