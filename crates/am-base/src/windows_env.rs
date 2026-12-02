//! What the daemon needs on Windows (herdr and the agent CLIs), looked up without a POSIX shell.

use std::ffi::OsStr;
use std::path::{Path, PathBuf};

pub const HERDR_MIN: (u64, u64, u64) = (0, 9, 5);
pub const HERDR_URL: &str = "https://herdr.dev/docs/windows-beta/";

/// `(command, winget package id, official page)`; herdr first. `Herdr.HerdrCore` is a different product without `herdr.exe`.
pub const PROGRAMS: [(&str, &str, &str); 5] = [
    ("herdr", "Herdr.Herdr", HERDR_URL),
    ("claude", "Anthropic.ClaudeCode", "https://code.claude.com/docs/en/setup"),
    ("codex", "OpenAI.Codex", "https://github.com/openai/codex"),
    ("agy", "Google.AntigravityCLI", "https://antigravity.google/"),
    ("grok", "xAI.GrokBuild", "https://x.ai/cli"),
];

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Program {
    pub name: &'static str,
    pub path: Option<PathBuf>,
    pub version: Option<String>,
}

/// CreateProcess runs `.exe` directly and Rust runs `.cmd`/`.bat` (npm shims) through `cmd.exe`; PowerShell scripts cannot be started.
fn find_in(path: &OsStr, name: &str) -> Option<PathBuf> {
    std::env::split_paths(path)
        .filter(|dir| dir.is_absolute())
        .flat_map(|dir| ["exe", "cmd", "bat"].map(|ext| dir.join(format!("{name}.{ext}"))))
        .find(|file| file.is_file())
}

pub fn find(name: &str) -> Option<PathBuf> {
    #[cfg(windows)]
    live::refresh_path();
    find_in(&std::env::var_os("PATH")?, name)
}

/// `current` with the directories of `added` it lacks at the end, or `None` when it lacks none.
#[cfg(any(windows, test))]
fn extended_path(current: &OsStr, added: &[std::ffi::OsString]) -> Option<std::ffi::OsString> {
    let key = |dir: &Path| dir.to_string_lossy().trim_end_matches(['\\', '/']).to_lowercase();
    let mut dirs: Vec<PathBuf> = std::env::split_paths(current).collect();
    let before = dirs.len();
    for dir in added.iter().flat_map(std::env::split_paths).filter(|dir| dir.is_absolute()) {
        if !dirs.iter().any(|known| key(known) == key(&dir)) {
            dirs.push(dir);
        }
    }
    (dirs.len() > before).then(|| std::env::join_paths(dirs).ok()).flatten()
}

fn version_numbers(line: &str) -> Option<(u64, u64, u64)> {
    let text = crate::changelog::cli_version_string(line)?;
    let mut parts = text.split(['.', '-', '+']).map(|part| part.parse().ok());
    Some((parts.next()??, parts.next()??, parts.next()??))
}

/// `None` when the version cannot be read: that is not proof of an old herdr.
pub fn herdr_is_old(version: Option<&str>) -> Option<bool> {
    Some(version_numbers(version?)? < HERDR_MIN)
}

/// The startup list printed by `serve`. `herdr_error` is the failed connection attempt, if any.
pub fn report(programs: &[Program], herdr_error: Option<&str>) -> String {
    let mut out = String::from("\nWindows 啟動檢查\n");
    for program in programs {
        let Some((_, winget, url)) = PROGRAMS.iter().find(|(name, ..)| *name == program.name) else { continue };
        let version = program.version.as_deref().and_then(crate::changelog::cli_version_string).unwrap_or_else(|| "版本讀不到".into());
        let install = format!("winget install --id {winget} -e（官網：{url}）");
        let line = match (program.name, &program.path) {
            ("herdr", None) => format!("[缺少] herdr：主要功能（啟動 bot、對話、終端）都不能用。\n         安裝：{install}\n         裝好後在網頁的「環境準備」按「重新檢查」，不必重新啟動。"),
            ("herdr", Some(_)) if herdr_is_old(program.version.as_deref()) == Some(true) => {
                let (a, b, c) = HERDR_MIN;
                format!("[太舊] herdr {version}：需要 {a}.{b}.{c} 以上，主要功能可能不能用。\n         更新：{install}")
            }
            ("herdr", Some(_)) => match herdr_error {
                Some(error) => format!("[連不上] herdr {version} 已安裝，但 named pipe 連不上，主要功能不能用：{error}"),
                None => format!("[正常] herdr {version}，named pipe 已連線"),
            },
            (name, None) => format!("[警告] 找不到 {name}：{name} 的 bot 不能啟動。\n         安裝：{install}"),
            (name, Some(_)) => format!("[正常] {name} {version}"),
        };
        out.push_str("  ");
        out.push_str(&line);
        out.push('\n');
    }
    out
}

#[cfg(windows)]
mod live {
    use super::*;
    use std::process::Stdio;
    use std::time::Duration;

    use std::ffi::OsString;
    use std::os::windows::ffi::OsStringExt;
    use windows_sys::Win32::System::Registry::{RegGetValueW, HKEY, HKEY_CURRENT_USER, HKEY_LOCAL_MACHINE, RRF_RT_REG_SZ};

    const VERSION_TIMEOUT: Duration = Duration::from_secs(15);
    const CREATE_NO_WINDOW: u32 = 0x0800_0000;

    fn wide(text: &str) -> Vec<u16> {
        text.encode_utf16().chain([0]).collect()
    }

    /// The `Path` value under `key`; `RRF_RT_REG_SZ` also returns a `REG_EXPAND_SZ` with its variables expanded.
    fn registry_path(root: HKEY, key: &str) -> Option<OsString> {
        let (key, name) = (wide(key), wide("Path"));
        let mut bytes = 0u32;
        for _ in 0..3 {
            let mut buffer = vec![0u16; bytes.div_ceil(2) as usize];
            let data = if buffer.is_empty() { std::ptr::null_mut() } else { buffer.as_mut_ptr().cast() };
            let status = unsafe { RegGetValueW(root, key.as_ptr(), name.as_ptr(), RRF_RT_REG_SZ, std::ptr::null_mut(), data, &mut bytes) };
            if status == 0 && !buffer.is_empty() {
                buffer.truncate(buffer.iter().position(|unit| *unit == 0).unwrap_or(buffer.len()));
                return Some(OsString::from_wide(&buffer));
            }
            if status != 0 && status != windows_sys::Win32::Foundation::ERROR_MORE_DATA {
                return None;
            }
        }
        None
    }

    /// A process keeps the PATH it was started with. Append what installers have added to the registry since, so that
    /// lookups here and every program started from here see a herdr or CLI installed while the daemon runs.
    pub fn refresh_path() {
        let added: Vec<OsString> = [
            registry_path(HKEY_LOCAL_MACHINE, r"SYSTEM\CurrentControlSet\Control\Session Manager\Environment"),
            registry_path(HKEY_CURRENT_USER, "Environment"),
        ]
        .into_iter()
        .flatten()
        .collect();
        if let Some(path) = extended_path(&std::env::var_os("PATH").unwrap_or_default(), &added) {
            std::env::set_var("PATH", path);
        }
    }

    /// Run a CLI without a console window and return its stdout.
    pub async fn stdout_of(program: &Path, args: &[&str], env: &[(&str, &str)], limit: Duration) -> anyhow::Result<String> {
        let mut command = tokio::process::Command::new(program);
        command.args(args).envs(env.iter().copied()).stdin(Stdio::null()).stderr(Stdio::null()).creation_flags(CREATE_NO_WINDOW).kill_on_drop(true);
        let output = tokio::time::timeout(limit, command.output()).await.map_err(|_| anyhow::anyhow!("{} timed out", program.display()))??;
        Ok(String::from_utf8_lossy(&output.stdout).into_owned())
    }

    pub async fn version_of(program: &Path) -> Option<String> {
        let text = stdout_of(program, &["--version"], &[], VERSION_TIMEOUT).await.ok()?;
        text.lines().map(str::trim).find(|line| !line.is_empty()).map(str::to_string)
    }

    pub async fn check() -> Vec<Program> {
        futures::future::join_all(PROGRAMS.iter().map(|&(name, ..)| async move {
            let path = find(name);
            let version = match &path {
                Some(path) => version_of(path).await,
                None => None,
            };
            Program { name, path, version }
        }))
        .await
    }

    fn home_of(variable: &str, default: &str) -> Option<PathBuf> {
        std::env::var_os(variable).filter(|value| !value.is_empty()).map(PathBuf::from).or_else(|| dirs::home_dir().map(|home| home.join(default)))
    }

    /// The same `AM_*` lines `tools::PROBE_SH` prints on Unix.
    pub async fn probe() -> String {
        let mut out = String::new();
        for program in check().await {
            let version = program.version.unwrap_or_default();
            if program.name == "herdr" {
                if program.path.is_some() {
                    out.push_str(&format!("AM_HERDR {version}\n"));
                }
                continue;
            }
            if let Some(path) = program.path {
                out.push_str(&format!("AM_PATH {} {}\nAM_VER {} {version}\n", program.name, path.display(), program.name));
            }
        }
        for (kind, variable, default, file) in [
            ("claude", "CLAUDE_CONFIG_DIR", ".claude", ".credentials.json"),
            ("codex", "CODEX_HOME", ".codex", "auth.json"),
            ("grok", "GROK_HOME", ".grok", "auth.json"),
        ] {
            let found = home_of(variable, default).is_some_and(|dir| dir.join(file).is_file());
            out.push_str(&format!("AM_LOGIN {kind} {}\n", u8::from(found)));
        }
        out.push_str(&format!("AM_TZ {}\n", chrono::Local::now().format("%z")));
        out
    }
}

#[cfg(windows)]
pub use live::{check, probe, stdout_of, version_of};

#[cfg(test)]
mod tests {
    use super::*;

    fn program(name: &'static str, version: Option<&str>) -> Program {
        Program { name, path: version.map(|_| PathBuf::from(format!("{name}.exe"))), version: version.map(str::to_string) }
    }

    #[test]
    fn programs_are_found_in_path_order_and_only_when_windows_can_start_them() {
        let root = crate::test_dirs::scratch_dir("am-windows-env");
        let (first, second) = (root.join("first"), root.join("second"));
        std::fs::create_dir_all(first.join("codex.exe")).unwrap();
        std::fs::create_dir_all(&second).unwrap();
        for file in ["claude", "claude.ps1", "grok.cmd"] {
            std::fs::write(first.join(file), "").unwrap();
        }
        for file in ["claude.cmd", "claude.exe", "grok.exe", "codex.exe"] {
            std::fs::write(second.join(file), "").unwrap();
        }
        let path = std::env::join_paths([Path::new("relative"), &first, &second]).unwrap();
        assert_eq!(find_in(&path, "claude"), Some(second.join("claude.exe")));
        assert_eq!(find_in(&path, "grok"), Some(first.join("grok.cmd")));
        assert_eq!(find_in(&path, "codex"), Some(second.join("codex.exe")), "a directory is not a program");
        assert_eq!(find_in(&path, "agy"), None);
        std::fs::remove_dir_all(&root).ok();
    }

    #[test]
    fn directories_added_after_start_are_appended_once() {
        let root = Path::new(if cfg!(windows) { r"C:\apps" } else { "/apps" });
        let dir = |name: &str| root.join(name);
        let join = |dirs: &[PathBuf]| std::env::join_paths(dirs).unwrap();
        let current = join(&[dir("Windows"), dir("Tools")]);
        let added = [join(&[dir("windows"), dir("System")]), join(&[PathBuf::from("relative"), dir("Links"), dir("system").join("")])];
        let extended = extended_path(&current, &added).unwrap();
        assert_eq!(extended, join(&[dir("Windows"), dir("Tools"), dir("System"), dir("Links")]));
        assert_eq!(extended_path(&extended, &added), None);
    }

    #[test]
    fn herdr_versions_compare_numerically_and_an_unreadable_one_is_unknown() {
        assert_eq!(herdr_is_old(Some("herdr 0.9.4")), Some(true));
        assert_eq!(herdr_is_old(Some("herdr 0.9.5")), Some(false));
        assert_eq!(herdr_is_old(Some("herdr 0.10.0")), Some(false));
        assert_eq!(herdr_is_old(Some("")), None);
        assert_eq!(herdr_is_old(None), None);
    }

    #[test]
    fn the_report_says_what_each_missing_program_breaks_and_how_to_install_it() {
        let text = report(&[program("herdr", None), program("claude", Some("2.1.334 (Claude Code)")), program("codex", None)], None);
        assert!(text.contains("[缺少] herdr：主要功能"), "{text}");
        assert!(text.contains("winget install --id Herdr.Herdr -e"), "{text}");
        assert!(text.contains("[正常] claude 2.1.334"), "{text}");
        assert!(text.contains("[警告] 找不到 codex：codex 的 bot 不能啟動"), "{text}");
        assert!(text.contains("winget install --id OpenAI.Codex -e"), "{text}");

        assert!(report(&[program("herdr", Some("herdr 0.9.4"))], None).contains("[太舊] herdr 0.9.4：需要 0.9.5 以上"));
        assert!(report(&[program("herdr", Some("herdr 0.9.5"))], None).contains("[正常] herdr 0.9.5"));
        assert!(report(&[program("herdr", Some("herdr 0.9.5"))], Some("boom")).contains("[連不上] herdr 0.9.5 已安裝，但 named pipe 連不上，主要功能不能用：boom"));
    }
}
