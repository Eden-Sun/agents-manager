use std::io;
use std::path::{Path, PathBuf};
use std::time::Duration;

use tokio::net::windows::named_pipe::{ClientOptions, NamedPipeClient};

const ERROR_PIPE_BUSY: i32 = 231;
const PIPE_PREFIX: &str = r"\\.\pipe\";

fn herdr_pipe_address(path: &Path) -> String {
    let name = path.to_string_lossy();
    if name.starts_with(PIPE_PREFIX) {
        name.into_owned()
    } else {
        format!("{PIPE_PREFIX}{name}")
    }
}

pub(crate) async fn connect_herdr(path: &Path) -> io::Result<NamedPipeClient> {
    let address = herdr_pipe_address(path);
    loop {
        match ClientOptions::new().open(&address) {
            Err(error) if error.raw_os_error() == Some(ERROR_PIPE_BUSY) => {
                tokio::time::sleep(Duration::from_millis(10)).await;
            }
            result => return result,
        }
    }
}

pub(crate) fn herdr_session_socket(session: &str) -> PathBuf {
    if session == "default" {
        if let Some(socket) = std::env::var_os("HERDR_SOCKET_PATH").filter(|value| !value.is_empty()) {
            return PathBuf::from(socket);
        }
    }
    let base = std::env::var_os("XDG_CONFIG_HOME").map(PathBuf::from)
        .or_else(|| std::env::var_os("APPDATA").map(PathBuf::from))
        .or_else(|| std::env::var_os("USERPROFILE").map(|p| PathBuf::from(p).join("AppData").join("Roaming")))
        .or_else(|| std::env::var_os("HOME").map(|p| PathBuf::from(p).join(".config")))
        .unwrap_or_else(std::env::temp_dir)
        .join("herdr");
    match session {
        "default" => base.join("herdr.sock"),
        name => base.join("sessions").join(name).join("herdr.sock"),
    }
}

pub(crate) fn create_private_dir(_dir: &Path) -> io::Result<()> {
    Err(super::unsupported("private directory ACL"))
}

pub(crate) fn create_private_truncate(_path: &Path) -> io::Result<std::fs::File> {
    Err(super::unsupported("private file ACL"))
}

pub(crate) fn append_private(_path: &Path) -> io::Result<std::fs::File> {
    Err(super::unsupported("private file ACL"))
}

pub(crate) fn write_atomic(_path: &Path, _data: &[u8], _mode: crate::atomic_file::Mode) -> io::Result<()> {
    Err(super::unsupported("private atomic file"))
}

pub(crate) fn default_data_dir() -> PathBuf {
    std::env::var_os("APPDATA")
        .filter(|value| !value.is_empty())
        .map(PathBuf::from)
        .or_else(dirs::config_dir)
        .unwrap_or_else(|| PathBuf::from("."))
        .join("agents-manager")
}

pub(crate) async fn local_shell_output(_script: &str, _limit: Duration) -> io::Result<std::process::Output> {
    Err(super::unsupported("local POSIX shell"))
}

pub async fn wait_for_shutdown_signal() {
    let _ = tokio::signal::ctrl_c().await;
}
