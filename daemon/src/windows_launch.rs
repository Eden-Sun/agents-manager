//! Double-clicking `agents-managerd.exe` on Windows: no arguments means `serve`, plus the web page and a window that stays open on errors.

use std::ffi::OsString;
use std::net::{IpAddr, SocketAddr};
use std::path::Path;

use crate::config::ServerConfig;

/// Explorer passes only the program name.
pub fn no_arguments(args: impl IntoIterator<Item = OsString>) -> bool {
    args.into_iter().nth(1).is_none()
}

/// What answers on the configured address.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum Occupant {
    Nobody,
    Ready,
    Starting,
    OtherProgram,
}

/// `GET /api/healthz` of this daemon, including the 503 it gives while it starts or cannot reach its database.
fn occupant(status: u16, body: &str) -> Occupant {
    let body: serde_json::Value = serde_json::from_str(body).unwrap_or_default();
    match (status, body["error"].as_str()) {
        (200, None) if body["ok"] == true && body["db_ms"].is_u64() => Occupant::Ready,
        (503, Some("starting" | "db_unavailable")) => Occupant::Starting,
        _ => Occupant::OtherProgram,
    }
}

/// Where `serve` will listen. Reads only: a missing or unreadable config gives the default, and `serve` reports the real error.
fn configured_address(config: &Path) -> Option<SocketAddr> {
    let text = std::fs::read_to_string(config).unwrap_or_default();
    let listen = toml::from_str::<toml::Value>(&text).ok().and_then(|v| Some(v.get("server")?.get("listen")?.as_str()?.to_string()));
    listen.unwrap_or_else(|| ServerConfig::default().listen).parse().ok()
}

/// An address that a browser on this machine can open.
fn reachable(mut address: SocketAddr) -> SocketAddr {
    if address.ip().is_unspecified() {
        address.set_ip(match address.ip() {
            IpAddr::V4(_) => IpAddr::from([127, 0, 0, 1]),
            IpAddr::V6(_) => IpAddr::from([0, 0, 0, 0, 0, 0, 0, 1]),
        });
    }
    address
}

#[cfg(windows)]
pub use live::run;

#[cfg(windows)]
mod live {
    use std::io::Write as _;
    use std::sync::atomic::{AtomicBool, Ordering};
    use std::sync::Arc;
    use std::time::{Duration, Instant};

    use anyhow::{anyhow, bail, Result};

    use super::*;

    const STARTUP_WAIT: Duration = Duration::from_secs(120);

    async fn probe(address: SocketAddr) -> Occupant {
        match tokio::time::timeout(Duration::from_secs(3), tokio::net::TcpStream::connect(address)).await {
            Ok(Ok(_)) => {}
            _ => return Occupant::Nobody,
        }
        let answer = async {
            let client = reqwest::Client::builder().no_proxy().timeout(Duration::from_secs(5)).build()?;
            let response = client.get(format!("http://{address}/api/healthz")).send().await?;
            let status = response.status().as_u16();
            Ok::<_, reqwest::Error>(occupant(status, &response.text().await?))
        };
        answer.await.unwrap_or(Occupant::OtherProgram)
    }

    async fn wait_until_ready(address: SocketAddr) -> bool {
        let deadline = Instant::now() + STARTUP_WAIT;
        while Instant::now() < deadline {
            if probe(address).await == Occupant::Ready {
                return true;
            }
            tokio::time::sleep(Duration::from_millis(300)).await;
        }
        false
    }

    /// `AM_NO_BROWSER` keeps automated runs from opening one.
    fn open_browser(url: &str) {
        if std::env::var_os("AM_NO_BROWSER").is_some() {
            return;
        }
        if let Err(error) = std::process::Command::new("rundll32.exe").arg("url.dll,FileProtocolHandler").arg(url).spawn() {
            println!("無法自動開啟瀏覽器，請自行開啟 {url} / Could not open a browser, please open {url} yourself ({error})");
        }
    }

    /// A console window created by Explorer prints escape sequences literally until this mode is on.
    fn enable_colors() {
        use windows_sys::Win32::System::Console::{GetConsoleMode, GetStdHandle, SetConsoleMode, ENABLE_VIRTUAL_TERMINAL_PROCESSING, STD_OUTPUT_HANDLE};
        let mut mode = 0;
        unsafe {
            let out = GetStdHandle(STD_OUTPUT_HANDLE);
            if GetConsoleMode(out, &mut mode) != 0 {
                SetConsoleMode(out, mode | ENABLE_VIRTUAL_TERMINAL_PROCESSING);
            }
        }
    }

    fn already_running(url: &str) {
        println!("Agents Manager 已在執行：{url}\nAgents Manager is already running: {url}");
        open_browser(url);
    }

    fn launch() -> Result<()> {
        let config = crate::startup::config_path(None, crate::startup::env_dir()?)?;
        let address = configured_address(&config).map(reachable);
        let runtime = tokio::runtime::Runtime::new()?;
        let Some(address) = address else {
            return runtime.block_on(crate::serve::serve(None, false));
        };
        let url = format!("http://{address}");
        match runtime.block_on(probe(address)) {
            Occupant::Nobody => {}
            Occupant::OtherProgram => bail!(
                "{address} 已被別的程式使用。請關掉那個程式，或在 {0} 的 [server] listen 換一個 port。\n\
                 {address} is used by another program. Close it, or change the port in [server] listen in {0}.",
                config.display()
            ),
            Occupant::Ready | Occupant::Starting => {
                if !runtime.block_on(wait_until_ready(address)) {
                    bail!("Agents Manager 已在執行，但 {url} 沒有就緒。\nAgents Manager is already running, but {url} is not ready.");
                }
                already_running(&url);
                return Ok(());
            }
        }
        println!("Agents Manager 啟動中… / Agents Manager is starting…");
        let opened = Arc::new(AtomicBool::new(false));
        runtime.spawn({
            let (opened, url) = (opened.clone(), url.clone());
            async move {
                if wait_until_ready(address).await && !opened.swap(true, Ordering::SeqCst) {
                    println!(
                        "\nAgents Manager 網址：{url}（關閉這個視窗就會停止 Agents Manager）\n\
                         Agents Manager is at {url} (closing this window stops Agents Manager)\n"
                    );
                    open_browser(&url);
                }
            }
        });
        let served = std::panic::catch_unwind(std::panic::AssertUnwindSafe(|| runtime.block_on(crate::serve::serve(None, false))));
        runtime.shutdown_timeout(Duration::from_secs(3));
        let Err(error) = served.unwrap_or_else(|_| Err(anyhow!("internal error, see above"))) else { return Ok(()) };
        let runtime = tokio::runtime::Runtime::new()?;
        if matches!(runtime.block_on(probe(address)), Occupant::Ready | Occupant::Starting) && runtime.block_on(wait_until_ready(address)) {
            if !opened.swap(true, Ordering::SeqCst) {
                already_running(&url);
            }
            return Ok(());
        }
        Err(error)
    }

    /// Returns the exit code. A failure stays on screen until Enter, or until stdin turns out to be closed.
    pub fn run() -> i32 {
        enable_colors();
        let Err(error) = launch() else { return 0 };
        eprintln!("\nAgents Manager 無法啟動 / Agents Manager could not start\n\n{error:?}\n");
        print!("按 Enter 關閉視窗 / Press Enter to close this window ");
        let _ = std::io::stdout().flush();
        let _ = std::io::stdin().read_line(&mut String::new());
        1
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn only_a_bare_program_name_counts_as_a_double_click() {
        let args = |list: &[&str]| list.iter().map(OsString::from).collect::<Vec<_>>();
        assert!(no_arguments(args(&[r"C:\am\agents-managerd.exe"])));
        assert!(no_arguments(args(&[])));
        assert!(!no_arguments(args(&["agents-managerd.exe", "serve"])));
        assert!(!no_arguments(args(&["agents-managerd.exe", "hook", "claude"])));
        assert!(!no_arguments(args(&["agents-managerd.exe", ""])));
    }

    #[test]
    fn only_our_healthz_answers_count_as_a_running_daemon() {
        assert_eq!(occupant(200, r#"{"ok":true,"db_ms":0}"#), Occupant::Ready);
        assert_eq!(occupant(503, r#"{"error":"starting","message":"x"}"#), Occupant::Starting);
        assert_eq!(occupant(503, r#"{"ok":false,"error":"db_unavailable","detail":"x"}"#), Occupant::Starting);
        for (status, body) in [(200, "<html></html>"), (200, r#"{"ok":true}"#), (200, "true"), (404, r#"{"error":"starting"}"#), (503, "")] {
            assert_eq!(occupant(status, body), Occupant::OtherProgram, "{status} {body}");
        }
    }

    #[test]
    fn the_address_follows_the_config_and_is_one_a_browser_can_open() {
        let dir = crate::test_dirs::scratch_dir("am-windows-launch");
        let config = dir.join("config.toml");
        let address = |text: &str| {
            std::fs::write(&config, text).unwrap();
            configured_address(&config).map(|a| reachable(a).to_string())
        };
        assert_eq!(configured_address(&dir.join("missing.toml")).unwrap().to_string(), "127.0.0.1:7788");
        assert_eq!(address("[server]\nherdr_session = 'x'\n").as_deref(), Some("127.0.0.1:7788"));
        assert_eq!(address("[server]\nlisten = '0.0.0.0:7801'\n").as_deref(), Some("127.0.0.1:7801"));
        assert_eq!(address("[server]\nlisten = '[::]:7801'\n").as_deref(), Some("[::1]:7801"));
        assert_eq!(address("[server]\nlisten = '192.168.1.5:80'\n").as_deref(), Some("192.168.1.5:80"));
        assert_eq!(address("[server]\nlisten = 'nonsense'\n"), None);
        std::fs::remove_dir_all(&dir).ok();
    }
}
