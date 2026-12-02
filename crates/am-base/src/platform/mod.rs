//! Operating-system implementations of local daemon capabilities.

#[cfg(unix)]
mod unix;
#[cfg(windows)]
mod windows;

#[cfg(unix)]
#[path = "bound_fs_unix.rs"]
pub(crate) mod bound_fs;
#[cfg(windows)]
#[path = "bound_fs_windows.rs"]
pub(crate) mod bound_fs;

#[cfg(unix)]
pub(crate) use unix::{append_private, connect_herdr, create_private_dir, create_private_truncate, default_data_dir, herdr_session_socket, local_shell_output, write_atomic};
#[cfg(windows)]
pub(crate) use windows::{append_private, connect_herdr, create_private_dir, create_private_truncate, default_data_dir, herdr_session_socket, local_shell_output, write_atomic};

#[cfg(windows)]
pub fn unsupported(feature: &str) -> std::io::Error {
    std::io::Error::new(std::io::ErrorKind::Unsupported, format!("unsupported_on_windows: {feature}"))
}

#[cfg(windows)]
pub fn unsupported_request(feature: &str) -> crate::lc_error::LcError {
    crate::lc_error::LcError::Unprocessable(serde_json::json!({
        "error": "unsupported_on_windows",
        "reason": "unsupported_on_windows",
        "feature": feature,
    }))
}

#[cfg(unix)]
pub use unix::wait_for_shutdown_signal;
#[cfg(windows)]
pub use windows::wait_for_shutdown_signal;
