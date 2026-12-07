//! Project the prompt admission gate into both state snapshots and bot_status frames.
use serde_json::Value;

pub(crate) fn annotate(value: &mut Value, kind: &str, run: Option<&crate::db::Run>, codex_on: bool, agy_on: bool) {
    let (Some(object), Some(run)) = (value.as_object_mut(), run) else { return };
    let codex_running = crate::codex_update::running_version_or(&run.id, run.cli_version.as_deref());
    let supported = crate::lifecycle::send_now::gate_for_run(kind, run, codex_running, codex_on, agy_on).is_ok();
    object.insert("send_now_supported".into(), Value::Bool(supported));
}
