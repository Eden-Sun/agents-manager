use std::path::Path;

use crate::lc_error::LcError;
use crate::cli::RemoteCargoEngine;

fn unsupported() -> LcError {
    am_base::platform::unsupported_request("remote Cargo")
}

pub async fn get_settings() -> LcError {
    unsupported()
}

pub async fn put_settings() -> LcError {
    unsupported()
}

pub async fn test_settings() -> LcError {
    unsupported()
}

pub async fn install_settings() -> LcError {
    unsupported()
}

pub fn run_command_cli(
    _config_path: &Path,
    _data_dir: Option<&Path>,
    _cwd: &Path,
    _args: &[String],
    _host: Option<&str>,
    _list_hosts: bool,
    _engine: RemoteCargoEngine,
) -> i32 {
    eprintln!("{}", am_base::platform::unsupported("remote Cargo"));
    2
}
