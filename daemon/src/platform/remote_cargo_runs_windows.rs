use am_base::config::BuildRemoteCfg;
use std::path::Path;
use std::time::Duration;

pub fn list(_data_dir: &Path) -> Vec<serde_json::Value> {
    Vec::new()
}

pub fn slot_counts(_remote: &BuildRemoteCfg, _data_dir: &Path, _limit: Duration) -> anyhow::Result<(u64, u64)> {
    Err(am_base::platform::unsupported("remote Cargo slots").into())
}
