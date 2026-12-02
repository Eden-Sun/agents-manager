use std::path::{Path, PathBuf};
use tokio::net::UnixStream;

pub(crate) async fn connect_herdr(path: &Path) -> std::io::Result<UnixStream> {
    UnixStream::connect(path).await
}

pub(crate) fn herdr_session_socket(session: &str) -> PathBuf {
    let base = dirs::home_dir().unwrap_or_else(|| PathBuf::from("."));
    if session == "default" {
        base.join(".config/herdr/herdr.sock")
    } else {
        base.join(".config/herdr/sessions").join(session).join("herdr.sock")
    }
}


pub(crate) fn create_private_dir(dir: &Path) -> std::io::Result<()> {
    use std::os::unix::fs::{DirBuilderExt as _, PermissionsExt as _};

    std::fs::DirBuilder::new().recursive(true).mode(0o700).create(dir)?;
    let loose = std::fs::metadata(dir).map(|m| m.permissions().mode() & 0o077 != 0).unwrap_or(false);
    if loose {
        std::fs::set_permissions(dir, std::fs::Permissions::from_mode(0o700))?;
    }
    Ok(())
}

pub(crate) fn create_private_truncate(path: &Path) -> std::io::Result<std::fs::File> {
    use std::os::unix::fs::OpenOptionsExt as _;

    std::fs::OpenOptions::new().write(true).create(true).truncate(true)
        .mode(0o600).custom_flags(libc::O_NOFOLLOW).open(path)
}

pub(crate) fn append_private(path: &Path) -> std::io::Result<std::fs::File> {
    use std::os::unix::fs::OpenOptionsExt as _;

    std::fs::OpenOptions::new().create(true).append(true)
        .mode(0o600).custom_flags(libc::O_NOFOLLOW).open(path)
}

pub(crate) fn write_atomic(path: &Path, data: &[u8], mode: crate::atomic_file::Mode) -> std::io::Result<()> {
    use std::io::Write as _;
    use std::os::unix::fs::{OpenOptionsExt as _, PermissionsExt as _};
    use std::sync::atomic::{AtomicU64, Ordering};
    use crate::atomic_file::Mode;

    static SEQ: AtomicU64 = AtomicU64::new(0);
    let dir = path
        .parent()
        .filter(|d| !d.as_os_str().is_empty())
        .unwrap_or_else(|| Path::new("."));
    let name = path
        .file_name()
        .and_then(|s| s.to_str())
        .ok_or_else(|| std::io::Error::new(std::io::ErrorKind::InvalidInput, format!("{} 沒有檔名", path.display())))?;
    let tmp = dir.join(format!(".{name}.am-tmp.{}.{}", std::process::id(), SEQ.fetch_add(1, Ordering::Relaxed)));
    let written = (|| {
        let mut f = std::fs::OpenOptions::new().write(true).create_new(true).mode(0o600).open(&tmp)?;
        f.write_all(data)?;
        match mode {
            Mode::Exact(m) => f.set_permissions(std::fs::Permissions::from_mode(m))?,
            Mode::Preserve => {
                if let Ok(md) = std::fs::metadata(path) {
                    f.set_permissions(md.permissions())?;
                }
            }
        }
        f.sync_all()?;
        drop(f);
        std::fs::rename(&tmp, path)
    })();
    if let Err(e) = written {
        let _ = std::fs::remove_file(&tmp);
        return Err(e);
    }
    if let Ok(d) = std::fs::File::open(dir) {
        let _ = d.sync_all();
    }
    Ok(())
}

pub(crate) fn default_data_dir() -> PathBuf {
    crate::home::dir().unwrap_or_else(|| PathBuf::from(".")).join(".config/agents-manager")
}

pub(crate) async fn local_shell_output(script: &str, limit: std::time::Duration) -> std::io::Result<std::process::Output> {
    use std::process::Stdio;
    let mut cmd = tokio::process::Command::new("/bin/sh");
    cmd.arg("-c").arg(script).stdin(Stdio::null()).stdout(Stdio::piped()).stderr(Stdio::piped()).kill_on_drop(true);
    unsafe {
        cmd.pre_exec(|| {
            if libc::setsid() == -1 {
                return Err(std::io::Error::last_os_error());
            }
            Ok(())
        });
    }
    let child = cmd.spawn()?;
    let mut group = KillGroupOnDrop(child.id().map(|pid| pid as i32));
    match tokio::time::timeout(limit, child.wait_with_output()).await {
        Ok(r) => {
            group.0 = None;
            r
        }
        Err(_) => Err(std::io::Error::new(std::io::ErrorKind::TimedOut, format!("local sh timed out after {limit:?}"))),
    }
}

/// 逾時或 future 被丟掉（還沒跑完）時殺整個行程群組；正常結束前會先清成 `None`。
struct KillGroupOnDrop(Option<i32>);

impl Drop for KillGroupOnDrop {
    fn drop(&mut self) {
        if let Some(pgid) = self.0 {
            unsafe { libc::killpg(pgid, libc::SIGKILL) };
        }
    }
}

pub async fn wait_for_shutdown_signal() {
    let mut term = tokio::signal::unix::signal(tokio::signal::unix::SignalKind::terminate()).ok();
    match term.as_mut() {
        Some(t) => tokio::select! { _ = tokio::signal::ctrl_c() => {}, _ = t.recv() => {} },
        None => {
            let _ = tokio::signal::ctrl_c().await;
        }
    }
}
