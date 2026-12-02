//! Operating-system implementations of local daemon capabilities.

#[cfg(unix)]
mod unix;
#[cfg(windows)]
mod windows;

#[cfg(unix)]
pub(crate) use unix::{connect_herdr, herdr_session_socket};
#[cfg(windows)]
pub(crate) use windows::{connect_herdr, herdr_session_socket};
