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

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn pipe_address_uses_the_herdr_socket_name() {
        let socket = Path::new(r"C:\Users\trial\AppData\Roaming\herdr\sessions\example\herdr.sock");
        let expected = r"\\.\pipe\C:\Users\trial\AppData\Roaming\herdr\sessions\example\herdr.sock";
        assert_eq!(herdr_pipe_address(socket), expected);
        assert_eq!(herdr_pipe_address(Path::new(expected)), expected);
    }

    #[tokio::test]
    async fn herdr_rpc_and_subscription_accept_named_pipe_json() {
        use tokio::io::{AsyncBufReadExt, AsyncWriteExt, BufReader};
        use tokio::net::windows::named_pipe::ServerOptions;

        let name = format!("am-herdr-test-{}", crate::db::ulid());
        let address = herdr_pipe_address(Path::new(&name));
        let client = crate::herdr::HerdrClient::new(PathBuf::from(name));
        for method in ["ping", "events.subscribe"] {
            let pipe = ServerOptions::new().first_pipe_instance(true).create(&address).unwrap();
            let serve = async {
                pipe.connect().await.unwrap();
                let mut reader = BufReader::new(pipe);
                let mut line = String::new();
                reader.read_line(&mut line).await.unwrap();
                let request: serde_json::Value = serde_json::from_str(&line).unwrap();
                assert_eq!(request["method"], method);
                let ack = serde_json::json!({"id":request["id"],"result":{"type":"ok"}});
                let response = format!("{ack}\n{{\"event\":\"fixture\",\"data\":{{}}}}\n");
                reader.get_mut().write_all(response.as_bytes()).await.unwrap();
            };
            let call = async {
                if method == "ping" {
                    assert_eq!(client.call(method, serde_json::json!({})).await.unwrap()["type"], "ok");
                } else {
                    let mut events = client.subscribe(Vec::new()).await.unwrap();
                    assert_eq!(events.recv().await.unwrap().event, "fixture");
                }
            };
            tokio::time::timeout(Duration::from_secs(3), async { tokio::join!(serve, call) }).await.unwrap();
        }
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

#[cfg(test)]
#[test]
fn private_files_fail_before_creating_or_truncating_anything() {
    let dir = crate::test_dirs::scratch_dir("windows-private-files");
    let missing_dir = dir.join("private");
    let missing_file = dir.join("new.txt");
    let existing = dir.join("existing.txt");
    std::fs::write(&existing, b"sentinel").unwrap();
    let kinds = [
        create_private_dir(&missing_dir).unwrap_err().kind(),
        create_private_truncate(&missing_file).unwrap_err().kind(),
        append_private(&missing_file).unwrap_err().kind(),
        write_atomic(&existing, b"replacement", crate::atomic_file::Mode::Preserve).unwrap_err().kind(),
    ];
    assert!(kinds.into_iter().all(|kind| kind == io::ErrorKind::Unsupported));
    assert!(!missing_dir.exists());
    assert!(!missing_file.exists());
    assert_eq!(std::fs::read(existing).unwrap(), b"sentinel");
}

pub(crate) async fn local_shell_output(_script: &str, _limit: Duration) -> io::Result<std::process::Output> {
    Err(super::unsupported("local POSIX shell"))
}

pub async fn wait_for_shutdown_signal() {
    let _ = tokio::signal::ctrl_c().await;
}
