//! config.toml is the authority for the *desired* Project / Bot set; SQLite holds runtime state
//! and is projected from TOML (see `projection.rs`).

pub mod api_bot;
pub mod openai_api;
pub mod runtime_params;
#[cfg(windows)]
pub mod windows_fs;

use anyhow::{anyhow, Context, Result};
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};
use std::path::{Path, PathBuf};
use std::time::SystemTime;
#[cfg(unix)]
use std::time::UNIX_EPOCH;

#[cfg(test)]
type DiskReadHook = Option<Box<dyn Fn(&Path)>>;

#[cfg(test)]
thread_local! {
    static AFTER_DISK_READ: std::cell::RefCell<DiskReadHook> = const { std::cell::RefCell::new(None) };
    static BEFORE_RENAME: std::cell::RefCell<DiskReadHook> = const { std::cell::RefCell::new(None) };
}

fn default_listen() -> String {
    "127.0.0.1:7788".to_string()
}
/// `[server] herdr_session` 與每台主機的 `herdr_session` 的預設值。
pub const DEFAULT_HERDR_SESSION: &str = "agents-manager";

fn default_session() -> String {
    DEFAULT_HERDR_SESSION.to_string()
}
fn default_true() -> bool {
    true
}
fn default_ssh_port() -> u16 {
    22
}
fn is_default_ssh_port(port: &u16) -> bool {
    *port == default_ssh_port()
}
pub fn default_host() -> String {
    LOCAL_HOST.to_string()
}

pub const LOCAL_HOST: &str = "local";

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct ServerConfig {
    #[serde(default = "default_listen")]
    pub listen: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub external_access: Option<bool>,
    #[serde(default = "default_session")]
    pub herdr_session: String,
    /// 資料目錄（SQLite、ui-token、spool）。留空＝跟著設定檔所在目錄，預設設定檔就是 `~/.config/agents-manager`。
    /// 相對路徑以設定檔所在目錄為準；`startup.rs` 負責解析。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub data_dir: Option<String>,
    /// 網頁推播 VAPID `sub`（`https://…` 或 `mailto:…`）。留空＝用訂閱時網頁的 https origin，再沒有就用內建的合法 mailto。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub push_subject: Option<String>,
}

impl Default for ServerConfig {
    fn default() -> Self {
        Self { listen: default_listen(), external_access: None, herdr_session: default_session(), data_dir: None, push_subject: None }
    }
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct SupervisorCfg {
    /// Paces only the *push* (one digest per window); events still land in the inbox immediately.
    /// `0` = wake on every controller tick.
    #[serde(default = "default_notify_interval_secs")]
    pub notify_interval_secs: u64,
    /// Re-offer unacked notifications: delivery is not an answer.
    #[serde(default = "default_notify_ack_deadline_secs")]
    pub notify_ack_deadline_secs: u64,
    /// Then raise `notify_exhausted`; the event is kept, only the quota burn on a silent manager stops.
    /// 解析時就夾到 [`MIN_NOTIFY_MAX_ATTEMPTS`] 以上（Refs #504）。
    #[serde(default = "default_notify_max_attempts", deserialize_with = "de_notify_max_attempts")]
    pub notify_max_attempts: i64,
    /// Reconnect blips are not a fault.
    #[serde(default = "default_host_disconnected_secs")]
    pub host_disconnected_secs: u64,
    /// Autostart bots only; a bot the user stopped is never counted.
    #[serde(default = "default_bot_stopped_secs")]
    pub bot_stopped_secs: u64,
    #[serde(default = "default_assignment_stalled_secs")]
    pub assignment_stalled_secs: u64,
    /// 派工遇到對方回合中時排進 `queued`；排超過這個時間還沒送出就把交辦標成 blocked，不要無聲排下去
    /// （AGM 2026-09-16）。
    #[serde(default = "default_assignment_queue_wait_secs")]
    pub assignment_queue_wait_secs: u64,
    /// 協調者（AGM responder）的短窗批次：第一件待辦等滿這麼久、距上次喚醒也滿這麼久才叫醒，
    /// 同一陣的申請合成一次（SPEC §18.15）。
    #[serde(default = "default_responder_batch_secs")]
    pub responder_batch_secs: u64,
    /// 協調者送不出去或等額度時，下一次重試最多隔多久。沒有次數上限。
    /// 解析時就夾到 [`MIN_RESPONDER_MAX_BACKOFF_SECS`] 以上（Refs #504）。
    #[serde(default = "default_responder_max_backoff_secs", deserialize_with = "de_responder_max_backoff_secs")]
    pub responder_max_backoff_secs: u64,
}

/// 補送次數的下限（Refs #504）：`0`／負數不是「不補送」，是「每一筆事件一建立就算用完」——
/// `due_for` 的 `notify_attempts < max` 從頭到尾不成立，沒有人會被叫醒。`controller` 一直在
/// 讀取端寫 `.max(1)` 補救，但 `incidents::Thresholds::from_cfg` 這類地方抄漏就破功，
/// 所以在解析設定時就夾好，結構裡永遠不會有離譜的值。
pub const MIN_NOTIFY_MAX_ATTEMPTS: i64 = 1;

/// 退避上限的下限（Refs #504）：`0` 會讓 `notify_next_at` 永遠等於「現在」，協調者每個 controller tick
/// （`controller::TICK`，10 秒）重寫一次角色列、推一次 SSE——那正是 `responder::notify` 的 `Blocked`
/// 分支註解在防的抖動。低於一個 tick 的值本來也觀測不到，所以下限就取一個 tick。
pub const MIN_RESPONDER_MAX_BACKOFF_SECS: u64 = 10;

fn de_notify_max_attempts<'de, D: serde::Deserializer<'de>>(d: D) -> Result<i64, D::Error> {
    let raw = i64::deserialize(d)?;
    if raw < MIN_NOTIFY_MAX_ATTEMPTS {
        tracing::warn!(raw, used = MIN_NOTIFY_MAX_ATTEMPTS, "[supervisor] notify_max_attempts 太小，改用下限（0／負數＝沒有人會被叫醒）");
    }
    Ok(raw.max(MIN_NOTIFY_MAX_ATTEMPTS))
}

fn de_responder_max_backoff_secs<'de, D: serde::Deserializer<'de>>(d: D) -> Result<u64, D::Error> {
    let raw = u64::deserialize(d)?;
    if raw < MIN_RESPONDER_MAX_BACKOFF_SECS {
        tracing::warn!(raw, used = MIN_RESPONDER_MAX_BACKOFF_SECS, "[supervisor] responder_max_backoff_secs 太小，改用下限（低於一個 controller tick 觀測不到）");
    }
    Ok(raw.max(MIN_RESPONDER_MAX_BACKOFF_SECS))
}

fn default_responder_batch_secs() -> u64 {
    15
}

fn default_responder_max_backoff_secs() -> u64 {
    300
}

fn default_notify_interval_secs() -> u64 {
    600
}

fn default_notify_ack_deadline_secs() -> u64 {
    1800
}

fn default_notify_max_attempts() -> i64 {
    5
}

fn default_host_disconnected_secs() -> u64 {
    120
}

fn default_bot_stopped_secs() -> u64 {
    300
}

fn default_assignment_stalled_secs() -> u64 {
    7200
}

fn default_assignment_queue_wait_secs() -> u64 {
    1800
}

impl Default for SupervisorCfg {
    fn default() -> Self {
        Self {
            notify_interval_secs: default_notify_interval_secs(),
            notify_ack_deadline_secs: default_notify_ack_deadline_secs(),
            notify_max_attempts: default_notify_max_attempts(),
            host_disconnected_secs: default_host_disconnected_secs(),
            bot_stopped_secs: default_bot_stopped_secs(),
            assignment_stalled_secs: default_assignment_stalled_secs(),
            assignment_queue_wait_secs: default_assignment_queue_wait_secs(),
            responder_batch_secs: default_responder_batch_secs(),
            responder_max_backoff_secs: default_responder_max_backoff_secs(),
        }
    }
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct BotCfg {
    /// Missing on hand-written files; filled in (ULID) and written back on first load.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub id: Option<String>,
    pub name: String,
    pub kind: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub role: Option<String>,
    /// 專家模式專長軌道（role=specialist 時必填）
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub track: Option<String>,
    /// 專家模式執行期覆蓋（JSON，Phase B，NULL＝跟角色）
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub runtime_override: Option<serde_json::Value>,
    /// false＝manager 不能派工給它、不能啟動／重啟它、agm peers 列為不可派。使用者自己照常可用。
    #[serde(default = "default_true")]
    pub manager_use: bool,
    /// claude 撞 5 小時上限時自動送 `/low-priority`（#2331）。`None`＝照角色預設（執行者開，其他關）。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub auto_low_priority: Option<bool>,
    /// None = the CLI's own default.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub model: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub effort: Option<String>,
    /// codex only (`-c service_tier="priority"`).
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub fast: bool,
    /// Appended to the system prompt; never touches CLAUDE.md / AGENTS.md.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub persona: Option<String>,
    #[serde(default)]
    pub args: Vec<String>,
    #[serde(default)]
    pub autostart: bool,
    /// false exercises the terminal-fallback path (SPEC §4.3).
    #[serde(default = "default_true")]
    pub inject_hooks: bool,
    /// Grants all permissions on start (claude `--dangerously-skip-permissions`, codex `--yolo`,
    /// grok `--always-approve`). Defaults to true.
    #[serde(default = "default_true")]
    pub auto_approve: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub identity: Option<String>,
    /// Per-bot pane env; overrides the identity's.
    #[serde(default, skip_serializing_if = "std::collections::BTreeMap::is_empty")]
    pub env: std::collections::BTreeMap<String, String>,
    /// Set for bots imported from the local `default` session; others inherit the project's.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub herdr_session: Option<String>,
    /// 建這顆 bot 的那個請求的冪等鍵與指紋（`POST /api/projects/:id/bots` 的 `client_request_id`，#352）：回應遺失後原樣重送
    /// 拿回同一顆而不是再建一顆。記在 config.toml（daemon 持久、瀏覽器重整與 daemon 重啟都在）；bot 刪掉就一起沒了。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub create_request_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub create_fingerprint: Option<String>,
    /// 增聘時 `--fork-from` 指定的來源 codex bot：這顆第一次啟動時用 `codex fork <來源的 session>` 分岔（之後走它自己的 session）。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub fork_from: Option<String>,
    /// claude-api 專用：開啟 Anthropic 伺服器端工具 web_search（預設關）。
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub web_search: bool,
    /// claude-api 專用：開啟 Anthropic 伺服器端工具 web_fetch（預設關）。
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub web_fetch: bool,
}

impl Default for BotCfg {
    fn default() -> Self {
        Self {
            id: None,
            name: String::new(),
            kind: String::new(),
            role: None,
            track: None,
            runtime_override: None,
            fork_from: None,
            web_search: false,
            web_fetch: false,
            manager_use: true,
            auto_low_priority: None,
            model: None,
            effort: None,
            fast: false,
            persona: None,
            args: Vec::new(),
            autostart: false,
            inject_hooks: true,
            auto_approve: true,
            identity: None,
            env: std::collections::BTreeMap::new(),
            herdr_session: None,
            create_request_id: None,
            create_fingerprint: None,
        }
    }
}

/// Lets several bots of one kind run under different accounts (`CLAUDE_CONFIG_DIR`, `GROK_HOME`).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct IdentityCfg {
    pub name: String,
    /// Must match the bot it is applied to.
    pub kind: String,
    /// 這個身份屬於哪一台主機（SPEC §16.2：同名的 `cc1` 在不同機器上是不同帳號）。
    /// 鍵是 `(host, name)`：同一個名字可以在不同主機各有一份。
    /// 省略＝本機照舊優先；**遠端也適用，但讓位給那台自己同名的身份**（合併規則在 `tools::merge_identities`）。
    /// 以前省略＝只適用本機，codex／grok 身份只能寫在 config 裡，升級後遠端 bot 一啟動就 409（review 2026-09-16 M6）；
    /// 再更早是省略＝每台都鋪上而且蓋掉那台的 `ccN`。只要本機的話寫 `host = "local"`。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub host: Option<String>,
    /// `$HOME` / `${HOME}` / leading `~` expand to the *host's* home.
    #[serde(default)]
    pub env: std::collections::BTreeMap<String, String>,
    /// Inserted between the daemon's injected args and the bot's own.
    #[serde(default)]
    pub args: Vec<String>,
}

impl IdentityCfg {
    /// 這一筆屬於哪一台。沒寫就是本機。
    pub fn host_or_local(&self) -> &str {
        self.host.as_deref().map(str::trim).filter(|h| !h.is_empty()).unwrap_or(LOCAL_HOST)
    }

    /// 有沒有明寫 host。
    pub fn is_hostless(&self) -> bool {
        self.host.as_deref().map(str::trim).filter(|h| !h.is_empty()).is_none()
    }
}

/// SPEC §11.2 — a remote machine reached over SSH, running its own herdr.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct HostCfg {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub daemon_url: Option<String>,
    /// `"local"` is reserved.
    pub name: String,
    pub ssh: String,
    /// Only emitted when != 22, so ssh_config aliases keep their Port.
    #[serde(default = "default_ssh_port", skip_serializing_if = "is_default_ssh_port")]
    pub ssh_port: u16,
    /// Beyond SPEC §11.2 — needed for the loopback dev sshd (§11.8 R5).
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub ssh_opts: Vec<String>,
    /// Never the remote default session.
    #[serde(default = "default_session")]
    pub herdr_session: String,
    /// A non-interactive ssh shell's PATH is missing things; prefixed to the remote PATH.
    #[serde(default)]
    pub remote_path: String,
    /// #709：另一顆 daemon 也在用這台的 `herdr_session`（SPEC §11.10）。開著時這顆 daemon 在這台只碰自己的
    /// pane／tab／workspace、絕不 `herdr server stop`、不搬遠端的 bot 目錄。執行時讀當下的設定，改了不必重連。
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub shared_session: bool,
}

/// 欄位預設值與 serde 的 `default` 一致（`ssh_port`＝22、`herdr_session`＝預設 session）。`name`／`ssh` 沒有合理預設，
/// 這裡給空字串；正式的設定檔仍必須填，這個 `Default` 只給測試與 `..Default::default()` 用，不改解析行為。
impl Default for HostCfg {
    fn default() -> Self {
        Self {
            daemon_url: None,
            name: String::new(),
            ssh: String::new(),
            ssh_port: default_ssh_port(),
            ssh_opts: Vec::new(),
            herdr_session: default_session(),
            remote_path: String::new(),
            shared_session: false,
        }
    }
}

fn default_project_mode() -> String { "parent_child".into() }

/// 副管理者設定：`bot_id` 是同專案的成員；`after_sec` 是管理者忙多久（也是請求排隊多久）才改派，下限 `DEPUTY_MIN_AFTER_SEC`。
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct DeputyCfg {
    pub bot_id: String,
    #[serde(default = "default_deputy_after_sec")]
    pub after_sec: u32,
}
pub const DEPUTY_MIN_AFTER_SEC: u32 = 60;
pub const DEPUTY_DEFAULT_AFTER_SEC: u32 = 180;
fn default_deputy_after_sec() -> u32 { DEPUTY_DEFAULT_AFTER_SEC }

fn is_true(v: &bool) -> bool { *v }

fn is_false(v: &bool) -> bool { !*v }

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct ProjectCfg {
    /// Missing on hand-written files; filled in (ULID) and written back on first load.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub id: Option<String>,
    pub path: String,
    pub label: String,
    #[serde(default = "default_project_mode")]
    pub mode: String,
    /// 專家模式角色政策（role -> policy，Phase B 用）
    #[serde(default, skip_serializing_if = "std::collections::BTreeMap::is_empty")]
    pub role_policy: std::collections::BTreeMap<String, serde_json::Value>,
    /// 專家模式副管理者（管理者忙太久時代收排隊中的請求，見 `daemon/src/runners/relay_deputy.rs`）；沒設＝不啟用。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub deputy: Option<DeputyCfg>,
    /// 專家模式總開關（使用者 2026-11-06）：開著時，同一 expert 專案的存活頂層 specialist 可直接派工給任何存活頂層
    /// executor（含群集）；關掉＝只有管理者／代班中的副管理者能派。預設開；開著時不寫進檔案。
    /// 舊版逐對授權留下的 `[[projects.executor_grants]]` 當退役鍵忽略（見 `is_retired_key`）。
    #[serde(default = "default_true", skip_serializing_if = "is_true")]
    pub specialist_dispatch: bool,
    #[serde(default = "default_host")]
    pub host: String,
    #[serde(default, rename = "bots")]
    pub bots: Vec<BotCfg>,
    /// #708：已移交給另一台主機的 daemon 管（值＝接手主機的顯示名）。有值時這顆 daemon 對這個專案的
    /// bot／pane 一律不動（SPEC §6.5h）；清掉＝收回，下一輪對帳照常接手。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub handed_off_to: Option<String>,
}

impl ProjectCfg {
    /// 副管理者不再合格（bot 被刪、換成別專案、角色變成管理者／執行者或沒角色）就清掉設定；回傳有沒有清。
    /// 所有 config 變更都經 `update_and_project`，它在每次變更後呼叫這支，所以刪除或換角色不會留下失效的 `deputy`。
    pub fn clear_invalid_deputy(&mut self) -> bool {
        let Some(d) = &self.deputy else { return false };
        let ok = self.mode == "expert" && self.bots.iter().any(|b| b.id.as_deref() == Some(d.bot_id.as_str()) && matches!(b.role.as_deref(), Some("advisor" | "specialist")));
        if !ok { self.deputy = None; }
        !ok
    }
}

impl Default for ProjectCfg {
    fn default() -> Self {
        Self {
            id: None,
            path: String::new(),
            label: String::new(),
            mode: default_project_mode(),
            role_policy: std::collections::BTreeMap::new(),
            deputy: None,
            specialist_dispatch: true,
            host: default_host(),
            bots: Vec::new(),
            handed_off_to: None,
        }
    }
}

#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct ConfigFile {
    #[serde(default)]
    pub server: ServerConfig,
    #[serde(default)]
    pub supervisor: SupervisorCfg,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub identities: Vec<IdentityCfg>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub hosts: Vec<HostCfg>,
    #[serde(default)]
    pub projects: Vec<ProjectCfg>,
    /// §6.5e：非 agent pane 的 GC 門檻與例外。
    #[serde(default)]
    pub panes: PanesCfg,
    /// issue #90：全機 cargo/rustc 併發的排程設定。
    #[serde(default)]
    pub build: BuildCfg,
    /// issue #204：上游新版分診開 GitHub issue 的設定（預設不開）。
    #[serde(default, skip_serializing_if = "ReleaseTriageCfg::is_default")]
    pub release_triage: ReleaseTriageCfg,
    /// issue #240：撞限偵測的第二意見（只記錄），預設關。
    #[serde(default, skip_serializing_if = "JudgeCfg::is_default")]
    pub judge: JudgeCfg,
    /// issue #1870：更新框翻譯。預設關、預設語言 zh-Hant；沒寫這段，既有設定檔的長相不變。
    #[serde(default, skip_serializing_if = "ChangelogTranslateCfg::is_default")]
    pub changelog_translate: ChangelogTranslateCfg,
    /// issue #1919：一次性 LLM 工作改走 Claude API key。預設關；沒寫這段，既有設定檔的長相不變。
    #[serde(default, skip_serializing_if = "ClaudeApiCfg::is_default")]
    pub claude_api: ClaudeApiCfg,
    /// openai-api bot kind（切片 C）：預設關；沒寫這段，既有設定檔的長相不變。key 檔與 Claude 的分開。
    #[serde(default, skip_serializing_if = "openai_api::OpenAiApiCfg::is_default")]
    pub openai_api: openai_api::OpenAiApiCfg,
    /// 使用者 2026-10-01：bot 的指示檔（agent md）由這裡指定，CLI 自己的 CLAUDE.md／AGENTS.md 一律不讀（SPEC §6.5i）。
    #[serde(default, skip_serializing_if = "AgentsCfg::is_default")]
    pub agents: AgentsCfg,
    /// issue #748：codex 0.159 `instant_interrupt` 的 canary 旗標（預設關）。
    #[serde(default, skip_serializing_if = "CodexCfg::is_default")]
    pub codex: CodexCfg,
    #[serde(default, skip_serializing_if = "ClaudeCfg::is_default")]
    pub claude: ClaudeCfg,
    /// issue #749：codex app-server 的 thread 歷史當結構化 turn evidence（SPEC §4.4a）。預設開，可關。
    #[serde(default, skip_serializing_if = "CodexHistoryCfg::is_default")]
    pub codex_history: CodexHistoryCfg,
    /// `[agy]`：agy 的 context 視窗大小（網頁顯示用量百分比的分母）。預設 1,048,576（1M），可調到 2,000,000；沒寫這段，既有設定檔的長相不變。
    #[serde(default, skip_serializing_if = "AgyCfg::is_default")]
    pub agy: AgyCfg,
    /// `[ledger]`：承諾帳本的自動收件（預設關）。關著時使用者訊息不會自動建項；要追蹤的由使用者按「加入追蹤」，或管理者建立。
    #[serde(default, skip_serializing_if = "LedgerCfg::is_default")]
    pub ledger: LedgerCfg,
    /// 分享 bot 的對外入口（SPEC「分享 bot」）。沒寫＝不開那個 listener、也不能開分享連結。
    #[serde(default, skip_serializing_if = "ShareCfg::is_default")]
    pub share: ShareCfg,
    /// issue #719 階段 3a：逐台開啟主機一致性補齊（`[host_baseline.sync]`）。沒寫＝每台都 off，既有設定檔的長相不變。
    #[serde(default, skip_serializing_if = "HostBaselineCfg::is_default")]
    pub host_baseline: HostBaselineCfg,
    /// CLI 自動更新設定（`[updates]`）。
    #[serde(default, skip_serializing_if = "UpdatesCfg::is_default")]
    pub updates: UpdatesCfg,
    /// 遠端預覽代理（`[preview]`，SPEC §6.12）：單一 listener 的 port 與對外網址。沒寫＝預設 port、沒有對外網址。
    #[serde(default, skip_serializing_if = "PreviewCfg::is_default")]
    pub preview: PreviewCfg,
    /// 黃金錄製（`[golden]`，issue #2348）：預設關；設 `record_dir`（或環境變數 `AM_GOLDEN_RECORD_DIR`）才啟用。
    #[serde(default, skip_serializing_if = "GoldenCfg::is_default")]
    pub golden: GoldenCfg,
    /// `[quota]`：額度判讀的帳號例外（#2500）。熱重載。
    #[serde(default, skip_serializing_if = "QuotaCfg::is_default")]
    pub quota: QuotaCfg,
}

/// `[quota]`。
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct QuotaCfg {
    #[serde(default, skip_serializing_if = "QuotaClaudeCfg::is_default")]
    pub claude: QuotaClaudeCfg,
}

impl QuotaCfg {
    pub fn is_default(&self) -> bool {
        *self == Self::default()
    }
}

/// `[quota.claude]`：`no_five_hour` 列出沒有 5 小時窗的 claude 身份名（`cc0`＝預設帳號），所有主機一體適用。
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct QuotaClaudeCfg {
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub no_five_hour: Vec<String>,
    /// 身份名 → 方案標籤（例 `cc0 = "Ultra"`），覆寫 `claude auth status` 讀到的方案；標籤含 Ultra 也算沒有 5 小時窗。
    #[serde(default, skip_serializing_if = "std::collections::BTreeMap::is_empty")]
    pub plan_label: std::collections::BTreeMap<String, String>,
}

impl QuotaClaudeCfg {
    pub fn is_default(&self) -> bool {
        self.no_five_hour.is_empty() && self.plan_label.is_empty()
    }
}

/// `[golden]`：HTTP 與 hook 黃金錄製設定（預設關）。
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct GoldenCfg {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub record_dir: Option<String>,
    #[serde(default = "default_true", skip_serializing_if = "is_true")]
    pub redact_content: bool,
    #[serde(default, skip_serializing_if = "is_false")]
    pub trace: bool,
}

impl Default for GoldenCfg {
    fn default() -> Self {
        Self { record_dir: None, redact_content: true, trace: false }
    }
}

impl GoldenCfg {
    pub fn is_default(&self) -> bool {
        *self == Self::default()
    }
}

/// 遠端預覽代理的預設 port。
pub const PREVIEW_PROXY_PORT: u16 = 7800;

/// `[preview]`：`proxy_port` 是代理 listener 的 port（預設 [`PREVIEW_PROXY_PORT`]）；`public_base_url` 是瀏覽器連代理用的網址（例如 tailscale serve 掛上的 https）。
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct PreviewCfg {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub proxy_port: Option<u16>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub public_base_url: Option<String>,
}

impl PreviewCfg {
    pub fn is_default(&self) -> bool {
        *self == Self::default()
    }

    pub fn port(&self) -> u16 {
        self.proxy_port.filter(|p| *p != 0).unwrap_or(PREVIEW_PROXY_PORT)
    }

    /// `https://…`／`http://…`，去掉結尾的 `/`；帶路徑、查詢或空白的當沒設。
    pub fn base(&self) -> Option<String> {
        let b = self.public_base_url.as_deref()?.trim().trim_end_matches('/');
        let rest = b.strip_prefix("https://").or_else(|| b.strip_prefix("http://"))?;
        (!rest.is_empty() && !rest.contains(['/', '?', '#', '@']) && !rest.contains(char::is_whitespace)).then(|| b.to_string())
    }
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct UpdatesCfg {
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub auto: Vec<String>,
}

impl UpdatesCfg {
    pub fn is_default(&self) -> bool {
        self.auto.is_empty()
    }

    pub fn is_auto(&self, kind: &str) -> bool {
        self.auto.iter().any(|k| k == kind)
    }
}

/// `[host_baseline.sync]` 一台主機的值。`auto` 由自動補齊負責；讀不懂的值當 `off`（都只記一次 WARN，不讓設定檔載入失敗）。
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum HostBaselineSyncMode {
    Off,
    Ask,
    Auto,
    /// 寫錯的值（例如 `"yes"`）：當 `off`。存回去寫成 `off`。
    #[serde(rename = "off")]
    Invalid,
}

impl<'de> Deserialize<'de> for HostBaselineSyncMode {
    fn deserialize<D: serde::Deserializer<'de>>(d: D) -> Result<Self, D::Error> {
        Ok(match String::deserialize(d)?.as_str() {
            "off" => Self::Off,
            "ask" => Self::Ask,
            "auto" => Self::Auto,
            _ => Self::Invalid,
        })
    }
}

/// `[host_baseline]`（issue #719 階段 3a，SPEC §16.7）：`sync` 的鍵是主機名（`local` 或 `[[hosts]]` 的 `name`），值是 `off`／`ask`／`auto`。
/// 獨立一張表、不掛在 `[[hosts]]` 上：主機改名或刪掉時舊鍵會留著（孤兒鍵），一律當 off，網頁從 `host_baseline_orphan_sync_keys` 看得到。
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct HostBaselineCfg {
    #[serde(default, skip_serializing_if = "std::collections::BTreeMap::is_empty")]
    pub sync: std::collections::BTreeMap<String, HostBaselineSyncMode>,
}

impl HostBaselineCfg {
    pub fn is_default(&self) -> bool {
        self.sync.is_empty()
    }
}

impl ConfigFile {
    fn host_baseline_known(&self, name: &str) -> bool {
        name == LOCAL_HOST || self.hosts.iter().any(|h| h.name == name)
    }

    pub fn host_baseline_mode(&self, host: &str) -> HostBaselineSyncMode {
        if !self.host_baseline_known(host) {
            return HostBaselineSyncMode::Off;
        }
        match self.host_baseline.sync.get(host) {
            Some(HostBaselineSyncMode::Auto) => HostBaselineSyncMode::Auto,
            Some(HostBaselineSyncMode::Ask) => HostBaselineSyncMode::Ask,
            _ => HostBaselineSyncMode::Off,
        }
    }

    /// `[host_baseline.sync]` 裡對不上 `local`／`[[hosts]]` 的鍵（主機改名或刪掉後留下的），排好序。
    pub fn host_baseline_orphan_sync_keys(&self) -> Vec<String> {
        self.host_baseline.sync.keys().filter(|k| !self.host_baseline_known(k)).cloned().collect()
    }

    /// 載入時要記的 WARN（每則一行）：孤兒鍵、`auto` 降級、讀不懂的值。純函式，記 log 由 [`warn_host_baseline_once`] 負責。
    pub fn host_baseline_warnings(&self) -> Vec<String> {
        let mut out = Vec::new();
        for (host, mode) in &self.host_baseline.sync {
            if !self.host_baseline_known(host) {
                out.push(format!("[host_baseline.sync] `{host}` 不是 local 或 [[hosts]] 的主機名：忽略（當 off）"));
            } else if *mode == HostBaselineSyncMode::Auto {
                out.push(format!("[host_baseline.sync] `{host}` = \"auto\"：階段 3a 只開放手動確認，當 \"ask\""));
            } else if *mode == HostBaselineSyncMode::Invalid {
                out.push(format!("[host_baseline.sync] `{host}` 的值不是 off／ask／auto：當 off"));
            }
        }
        out
    }
}

/// 同一則 `[host_baseline]` WARN 在這個行程裡只記一次（設定檔每次重讀都會再算一遍）。回傳這次真的記了幾則。
pub fn warn_host_baseline_once(cfg: &ConfigFile) -> usize {
    static SEEN: std::sync::Mutex<Option<std::collections::HashSet<String>>> = std::sync::Mutex::new(None);
    let mut seen = SEEN.lock().unwrap_or_else(|e| e.into_inner());
    let seen = seen.get_or_insert_with(Default::default);
    let mut logged = 0;
    for w in cfg.host_baseline_warnings() {
        if seen.insert(w.clone()) {
            tracing::warn!("{w}");
            logged += 1;
        }
    }
    logged
}

#[cfg(test)]
mod specialist_dispatch_cfg_tests {
    use super::*;

    const TEXT: &str = r#"
[[projects]]
id = "P1"
path = "/tmp/p1"
label = "p1"
mode = "expert"
executor_pool = { claude = 1 }

[[projects.executor_grants]]
specialist = "S1"
executor = "E1"
track = "db"
granted_by = "user"
granted_at = "2026-11-06T00:00:00Z"

[[projects.bots]]
id = "S1"
name = "spec"
kind = "claude"
role = "specialist"
track = "db"
pool_entry = "claude-legacy"
"#;

    /// 預設開；開著時不寫進檔案，關掉才寫 `specialist_dispatch = false`；舊版逐對授權留下的鍵是退役鍵，忽略且不警告。
    #[test]
    fn specialist_switch_defaults_on_and_retired_keys_are_ignored() {
        let (cfg, unknown) = parse_config(TEXT).unwrap();
        assert!(cfg.projects[0].specialist_dispatch);
        assert!(!unknown.is_empty(), "舊授權鍵被 serde 忽略");
        assert!(unknown.iter().all(|k| is_retired_key(k)), "{unknown:?}");
        assert!(unknown.iter().any(|k| k.contains(".executor_pool")), "{unknown:?}");
        assert!(unknown.iter().any(|k| k.ends_with(".pool_entry")), "{unknown:?}");
        let text = toml::to_string_pretty(&cfg).unwrap();
        assert!(!text.contains("executor_pool") && !text.contains("pool_entry"), "{text}");
        assert!(!text.contains("specialist_dispatch"), "{text}");
        let mut off = cfg.clone();
        off.projects[0].specialist_dispatch = false;
        let text = toml::to_string_pretty(&off).unwrap();
        assert!(text.contains("specialist_dispatch = false"), "{text}");
        let again: ConfigFile = toml::from_str(&text).unwrap();
        assert!(!again.projects[0].specialist_dispatch);
        assert!(ProjectCfg::default().specialist_dispatch);
    }
}

#[cfg(test)]
mod host_baseline_cfg_tests {
    use super::*;

    fn host(name: &str) -> HostCfg {
        HostCfg { name: name.into(), ssh: "box".into(), herdr_session: "agents-manager".into(), ..Default::default() }
    }

    /// 沒寫這段＝每台 off，存回去也不會多出 `[host_baseline]`；寫了照讀、照存。
    #[test]
    fn an_absent_table_is_off_everywhere_and_is_never_written_out() {
        let (cfg, unknown) = parse_config("[[hosts]]\nname = 'mac_builder'\nssh = 'mac_builder'\n").unwrap();
        assert!(unknown.is_empty(), "{unknown:?}");
        assert!(cfg.host_baseline.is_default());
        assert_eq!(cfg.host_baseline_mode("mac_builder"), HostBaselineSyncMode::Off);
        assert_eq!(cfg.host_baseline_mode(LOCAL_HOST), HostBaselineSyncMode::Off);
        let text = toml::to_string_pretty(&cfg).unwrap();
        assert!(!text.contains("host_baseline"), "{text}");

        let (cfg, unknown) = parse_config("[[hosts]]\nname = 'mac_builder'\nssh = 'mac_builder'\n\n[host_baseline.sync]\nmac_builder = 'ask'\n").unwrap();
        assert!(unknown.is_empty(), "{unknown:?}");
        assert_eq!(cfg.host_baseline_mode("mac_builder"), HostBaselineSyncMode::Ask);
        assert_eq!(cfg.host_baseline_mode(LOCAL_HOST), HostBaselineSyncMode::Off, "a host that is not listed is off");
        let again: ConfigFile = toml::from_str(&toml::to_string_pretty(&cfg).unwrap()).unwrap();
        assert_eq!(again.host_baseline, cfg.host_baseline);
    }

    /// 鍵對不上主機、`auto`、寫錯的值：設定檔照樣載入，各自只當 off／ask，並且各記一則 WARN（同一則只記一次）。
    #[test]
    fn unknown_keys_auto_and_bad_values_load_with_one_warning_each() {
        let text = "[[hosts]]\nname = 'mac_builder'\nssh = 'mac_builder'\n\n[[hosts]]\nname = 'box2'\nssh = 'b'\n\n[host_baseline.sync]\nlocal = 'auto'\nmac_builder = 'yes'\ngone-host = 'ask'\nbox2 = 'off'\n";
        let (cfg, unknown) = parse_config(text).expect("a bad [host_baseline.sync] must not fail the config load");
        assert!(unknown.is_empty(), "{unknown:?}");
        assert_eq!(cfg.host_baseline_mode(LOCAL_HOST), HostBaselineSyncMode::Auto, "auto is its own effective mode");
        assert_eq!(cfg.host_baseline_mode("mac_builder"), HostBaselineSyncMode::Off, "an unreadable value is off");
        assert_eq!(cfg.host_baseline_mode("gone-host"), HostBaselineSyncMode::Off, "a key that names no host is ignored");
        assert_eq!(cfg.host_baseline_mode("box2"), HostBaselineSyncMode::Off);
        assert_eq!(cfg.host_baseline_orphan_sync_keys(), vec!["gone-host".to_string()]);
        let warnings = cfg.host_baseline_warnings();
        assert_eq!(warnings.len(), 3, "{warnings:?}");
        assert!(warnings.iter().any(|w| w.contains("`gone-host`")), "{warnings:?}");
        assert!(warnings.iter().any(|w| w.contains("`local`") && w.contains("auto")), "{warnings:?}");
        assert!(warnings.iter().any(|w| w.contains("`mac_builder`")), "{warnings:?}");
        assert_eq!(warn_host_baseline_once(&cfg), 3);
        assert_eq!(warn_host_baseline_once(&cfg), 0, "the same warning is logged once per process");
        let mut more = cfg.clone();
        more.hosts.push(host("gone-host"));
        assert!(more.host_baseline_orphan_sync_keys().is_empty(), "a key whose host came back is no longer an orphan");
        assert_eq!(more.host_baseline_mode("gone-host"), HostBaselineSyncMode::Ask);
    }
}

/// `[share]`：`listen` 是分享入口的獨立 listener（Tailscale Funnel 指過來的那個 port），`base_url` 是對外網址。
/// 兩個都可以不寫：沒 `listen` 就不開入口，沒 `base_url` 就不能開分享連結（409 `share_not_configured`）。
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct ShareCfg {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub listen: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub base_url: Option<String>,
    /// 受限 bot「新資料夾」的根目錄（可用 `~/`）；沒設＝`~/shared-bots`。要在 daemon 資料目錄之外。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub folders_root: Option<String>,
}

impl ShareCfg {
    pub fn is_default(&self) -> bool {
        *self == Self::default()
    }

    /// `https://…`／`http://…`，去掉結尾的 `/`；其他形狀當沒設。
    pub fn base(&self) -> Option<String> {
        let b = self.base_url.as_deref()?.trim().trim_end_matches('/');
        let rest = b.strip_prefix("https://").or_else(|| b.strip_prefix("http://"))?;
        (!rest.is_empty()
            && !rest.contains(char::is_whitespace)
            && !rest.contains('?')
            && !rest.contains('#'))
            .then(|| b.to_string())
    }
}

/// `[codex]`（issue #748，SPEC §6.3 第 9 點）：`instant_interrupt = true` 才讓 `send_now` 對 codex（>= 0.159.0）生效——
/// 把字打進正在忙的 TUI，由 codex 自己的 `instant_interrupt` 把它 steer 進進行中的回合。這個旗標**只管 daemon 這一側肯不肯送**；
/// codex 那一側要另外在它自己的設定打開 `instant_interrupt`，沒開的話那一句只是排在 codex 的輸入佇列。預設關＝codex 照舊不能插隊。
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct CodexCfg {
    #[serde(default)]
    pub instant_interrupt: bool,
    /// Opt in to installing stdin Stop hooks; legacy notify remains enabled (#1989).
    #[serde(default)]
    pub stop_hook: bool,
}

impl CodexCfg {
    fn is_default(&self) -> bool {
        *self == Self::default()
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ClaudeCfg {
    #[serde(default = "default_true")]
    pub exclude_dynamic_system_prompt: bool,
}

impl Default for ClaudeCfg {
    fn default() -> Self {
        Self { exclude_dynamic_system_prompt: true }
    }
}

impl ClaudeCfg {
    fn is_default(&self) -> bool {
        *self == Self::default()
    }
}

/// `[agy]`：agy 的 context 視窗大小（token）。agy 本身不回報視窗大小，網頁的 context % 用這個數當分母。
/// 預設 1048576（agy 的 Gemini 3.8 Flash、Gemini 4 Neon／Argon／Hydrogen 官方視窗都是 1,048,576），這裡照實際設定填。範圍 1..=2000000，超出範圍的值改用邊界並記一行 WARN。
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct AgyCfg {
    #[serde(default = "default_agy_context_window_tokens", deserialize_with = "de_agy_context_window_tokens")]
    pub context_window_tokens: u64,
    /// issue #2341：agy 啟動時帶 `--settings {"queuedMessages":"send-immediately"}`，回合進行中的 send_now 併進同一回合（預設開）。
    #[serde(default = "default_true")]
    pub send_now_steer: bool,
}

/// `[ledger]`：承諾帳本。`auto_ingest = true` 時，每則人打的使用者訊息自動建一筆待整理項目（舊行為）；預設 false。
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct LedgerCfg {
    #[serde(default)]
    pub auto_ingest: bool,
}

impl LedgerCfg {
    fn is_default(&self) -> bool {
        *self == Self::default()
    }
}

pub const AGY_CONTEXT_WINDOW_DEFAULT: u64 = 1_048_576;
pub const AGY_CONTEXT_WINDOW_MIN: u64 = 1;
pub const AGY_CONTEXT_WINDOW_MAX: u64 = 2_000_000;

fn default_agy_context_window_tokens() -> u64 {
    AGY_CONTEXT_WINDOW_DEFAULT
}

fn de_agy_context_window_tokens<'de, D: serde::Deserializer<'de>>(d: D) -> Result<u64, D::Error> {
    let raw = u64::deserialize(d)?;
    let clamped = raw.clamp(AGY_CONTEXT_WINDOW_MIN, AGY_CONTEXT_WINDOW_MAX);
    if clamped != raw {
        tracing::warn!(raw, used = clamped, "[agy] context_window_tokens 超出 1..=2000000，改用邊界值");
    }
    Ok(clamped)
}

impl Default for AgyCfg {
    fn default() -> Self {
        Self { context_window_tokens: AGY_CONTEXT_WINDOW_DEFAULT, send_now_steer: true }
    }
}

impl AgyCfg {
    fn is_default(&self) -> bool {
        *self == Self::default()
    }
}

/// `[codex_history]`：`enabled = false`（**預設**）時完全不開 app-server，送達／回覆／中斷證據只走 rollout 與畫面（舊路）。
/// 預設關的原因（#749 審查）：裝著的 codex 0.159.3 的 app-server 不支援 `thread/items/list`、`thread/turns/list` 又要先載入 thread，
/// 開著只是每則 prompt 白起一個 app-server（寫 CODEX_HOME、對外跑 `git ls-remote`）卻拿不到證據；等有支援的 codex 版本再開。
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize, Default)]
pub struct CodexHistoryCfg {
    #[serde(default)]
    pub enabled: bool,
}

impl CodexHistoryCfg {
    fn is_default(&self) -> bool {
        *self == Self::default()
    }
}

/// `[agents]`（SPEC §6.5i）：每顆 bot 啟動時讀這些檔，接在 AG Man 規則後面注入（claude `--append-system-prompt`、
/// codex `developer_instructions`、grok `--rules`），子 agent 經 herdr shim 拿同一份。路徑可用 `~`；讀不到只警告。
/// `projects` 的 key 是專案 id 或 label，值是那個專案的 agent md（接在全域那份後面）：一個路徑或路徑陣列（依序接起來；
/// CLAUDE.md 的 `@AGENTS.md` 匯入不會展開，要兩份就兩份都列）。
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ModelMode {
    #[default]
    Claude,
    ClaudeCodex,
}

#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct AgentsCfg {
    #[serde(default)]
    pub model_mode: ModelMode,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub instructions_file: Option<String>,
    #[serde(default, skip_serializing_if = "std::collections::BTreeMap::is_empty")]
    pub projects: std::collections::BTreeMap<String, AgentMdFiles>,
    /// 使用者時區（IANA 名稱，例如 `Asia/Taipei`）。沒寫＝`Asia/Taipei`。新啟動的 bot 套用。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub user_time_zone: Option<String>,
    /// 代表主控 daemon 的 bot（只認 bot id）：可跨專案、跨主機對頂層 bot 做 start／restart／stop／interrupt、
    /// 改 model／effort／fast／name、讀 terminal。預設空＝沒有這個權限。只有使用者能改（SPEC「fleet operator」）。
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub fleet_operators: Vec<String>,
}

/// 沒設定時的使用者時區。
pub const DEFAULT_USER_TIME_ZONE: &str = "Asia/Taipei";

/// `[agents.projects]` 的值：一個路徑或路徑陣列。
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(untagged)]
pub enum AgentMdFiles {
    One(String),
    Many(Vec<String>),
}

impl AgentMdFiles {
    pub fn paths(&self) -> Vec<&str> {
        let all: Vec<&str> = match self {
            Self::One(p) => vec![p.as_str()],
            Self::Many(v) => v.iter().map(String::as_str).collect(),
        };
        all.into_iter().filter(|p| !p.trim().is_empty()).collect()
    }
}

impl AgentsCfg {
    pub fn is_default(&self) -> bool {
        self == &Self::default()
    }

    /// 使用者時區（IANA 名稱）。空白或未設＝`Asia/Taipei`。
    pub fn time_zone(&self) -> &str {
        self.user_time_zone.as_deref().map(str::trim).filter(|t| !t.is_empty()).unwrap_or(DEFAULT_USER_TIME_ZONE)
    }

    /// 全域那份（在 daemon 這台機器上讀）。
    pub fn global_file(&self) -> Option<&str> {
        self.instructions_file.as_deref().filter(|p| !p.trim().is_empty())
    }

    /// 這個專案那幾份（在專案所在的主機上讀，跟 repo 放在一起），依序。id 優先於 label。
    pub fn project_files(&self, project_id: &str, project_label: &str) -> Vec<&str> {
        self.projects.get(project_id).or_else(|| self.projects.get(project_label)).map(AgentMdFiles::paths).unwrap_or_default()
    }
}

/// `[judge]`（SPEC §4.3c）：`enabled` 與 `projects`（專案 id、label 或 `"*"` 全專案標記）兩層都要開才會把遮罩後的畫面尾段
/// 送到 `endpoint`。`key_file` 只是路徑，key 本身不進設定檔。
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct JudgeCfg {
    #[serde(default)]
    pub enabled: bool,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub projects: Vec<String>,
    #[serde(default = "default_judge_key_file")]
    pub key_file: String,
    #[serde(default = "default_judge_endpoint")]
    pub endpoint: String,
    /// 釘版本：`jev-latest` 會漂，shadow 的數字就不能前後比。
    #[serde(default = "default_judge_model")]
    pub model: String,
    #[serde(default = "default_judge_timeout_ms")]
    pub timeout_ms: u64,
    /// 保險絲：一小時內問過這麼多次就不再問。
    #[serde(default = "default_judge_max_per_hour")]
    pub max_per_hour: u32,
    /// 訊息翻譯品質檢查門檻（預設 0.5）：Jev 的 is_faithful 機率低於此值則視為未通過。
    #[serde(default = "default_judge_translate_min_probability")]
    pub translate_min_probability: f64,
}

fn default_judge_key_file() -> String {
    "~/.config/typesafe/api-key".into()
}
fn default_judge_endpoint() -> String {
    "https://api.typesafe.ai/v1/systemone".into()
}
fn default_judge_model() -> String {
    "jev-1.13.0".into()
}
fn default_judge_timeout_ms() -> u64 {
    3000
}
fn default_judge_max_per_hour() -> u32 {
    60
}
fn default_judge_translate_min_probability() -> f64 {
    0.5
}

impl Default for JudgeCfg {
    fn default() -> Self {
        Self {
            enabled: false,
            projects: Vec::new(),
            key_file: default_judge_key_file(),
            endpoint: default_judge_endpoint(),
            model: default_judge_model(),
            timeout_ms: default_judge_timeout_ms(),
            max_per_hour: default_judge_max_per_hour(),
            translate_min_probability: default_judge_translate_min_probability(),
        }
    }
}

impl JudgeCfg {
    fn is_default(&self) -> bool {
        *self == Self::default()
    }
}

/// `[changelog_translate]`（SPEC §6.9d，issue #1870）：`enabled = false`（預設）時完全不打翻譯 API。
/// `key_file` 只是路徑，key 本身不進設定檔。模型名稱從這裡讀，不在程式裡釘死舊版。
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct ChangelogTranslateCfg {
    #[serde(default)]
    pub enabled: bool,
    /// 新版偵測時背景自動翻一次（#1948）。`false` 回到只有按鈕才送。預設開；`enabled` 仍是總開關。
    #[serde(default = "default_changelog_auto")]
    pub auto: bool,
    #[serde(default = "default_changelog_key_file")]
    pub key_file: String,
    #[serde(default = "default_changelog_endpoint")]
    pub endpoint: String,
    #[serde(default = "default_changelog_model")]
    pub model: String,
    #[serde(default = "default_changelog_lang")]
    pub lang: String,
    #[serde(default = "default_changelog_effort")]
    pub effort: String,
    /// 已廢棄（#1942）：翻譯改用 `[claude_api] timeout_ms`。讀到這個鍵時 daemon 記一次 WARN、不生效。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub timeout_ms: Option<u64>,
    #[serde(default = "default_changelog_max_input_chars")]
    pub max_input_chars: u32,
    /// Deprecated: ignored; translation uses the selected model maximum output.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_tokens: Option<u32>,
    #[serde(default = "default_changelog_max_in_flight")]
    pub max_in_flight: u32,
    #[serde(default = "default_changelog_max_queued")]
    pub max_queued: u32,
    /// 一小時最多送幾次。`0`＝不上限（預設，#1948）；使用者寫正數才生效。
    #[serde(default = "default_changelog_max_per_hour")]
    pub max_per_hour: u32,
    /// 同一份內容連續失敗最多送幾次（預設 3，舊值 0 也採 3），用盡後等一小時窗口。退避照常。
    #[serde(default = "default_changelog_max_attempts")]
    pub max_attempts: u32,
}

fn default_changelog_auto() -> bool {
    true
}
fn default_changelog_key_file() -> String {
    "~/.config/agents-manager/anthropic-api-key".into()
}
fn default_changelog_endpoint() -> String {
    "https://api.anthropic.com/v1/messages".into()
}
fn default_changelog_model() -> String {
    "claude-haiku-5-5".into()
}
fn default_changelog_lang() -> String {
    "zh-Hant".into()
}
fn default_changelog_effort() -> String {
    "low".into()
}
fn default_changelog_max_input_chars() -> u32 {
    6000
}
fn default_changelog_max_in_flight() -> u32 {
    1
}
fn default_changelog_max_queued() -> u32 {
    1
}
/// 0＝不上限（#1948 使用者裁示 2026-10-24）；使用者明寫正數才生效。
fn default_changelog_max_per_hour() -> u32 {
    0
}
/// 每個失敗窗口最多三次；既有成功結果永久重用。
fn default_changelog_max_attempts() -> u32 {
    3
}

impl Default for ChangelogTranslateCfg {
    fn default() -> Self {
        Self {
            enabled: false,
            auto: default_changelog_auto(),
            key_file: default_changelog_key_file(),
            endpoint: default_changelog_endpoint(),
            model: default_changelog_model(),
            lang: default_changelog_lang(),
            effort: default_changelog_effort(),
            timeout_ms: None,
            max_input_chars: default_changelog_max_input_chars(),
            max_tokens: None,
            max_in_flight: default_changelog_max_in_flight(),
            max_queued: default_changelog_max_queued(),
            max_per_hour: default_changelog_max_per_hour(),
            max_attempts: default_changelog_max_attempts(),
        }
    }
}

impl ChangelogTranslateCfg {
    fn is_default(&self) -> bool {
        *self == Self::default()
    }
}

/// `[claude_api]`（SPEC §4.3d，issue #1919）：把一次性、不需要工具與 repo 的 LLM 工作改走 Claude API key，
/// 不開 Claude Code session、不吃訂閱用量。`enabled` 是總開關，`uses.<用途>` 各自再有開關與模型；兩層都開才會呼叫。
/// `key_file` 只是路徑，key 本身不進設定檔；預設路徑跟 `[changelog_translate]` 共用同一把。
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct ClaudeApiCfg {
    #[serde(default)]
    pub enabled: bool,
    #[serde(default = "default_claude_api_key_file")]
    pub key_file: String,
    #[serde(default = "default_claude_api_endpoint")]
    pub endpoint: String,
    #[serde(default = "default_claude_api_timeout_ms")]
    pub timeout_ms: u64,
    /// Anthropic 組織查詢 cost_report 用的 admin key 檔路徑（選填，預設 None）。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub admin_key_file: Option<String>,
    /// 使用者在某時間點看到的 Console 餘額錨點（美元）。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub balance_anchor_usd: Option<f64>,
    /// 餘額錨點的時間點（RFC3339 字串）。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub balance_anchor_at: Option<String>,
    /// 定期用 agent-browser 讀 Console Billing 頁的實際餘額（使用者 2026-11-04 核准）。預設開；登入態檔不存在就不跑。
    #[serde(default = "default_true")]
    pub console_balance_enabled: bool,
    /// 讀 Console 餘額的間隔（分鐘），預設 30，最小 5。
    #[serde(default = "default_console_balance_interval_minutes")]
    pub console_balance_interval_minutes: u64,
    /// agent-browser `state save` 格式的登入態檔路徑（內含 cookie，是憑證，只准 0600）。
    #[serde(default = "default_console_state_file")]
    pub console_state_file: String,
    #[serde(default, skip_serializing_if = "api_bot::ApiBotCfg::is_default")]
    pub api_bot: api_bot::ApiBotCfg,
    /// 舊的逐用途設定（`[claude_api.uses.<id>]`）。仍照讀（沒有組設定時投影成組的值），新寫入走 `groups`。
    #[serde(default, skip_serializing_if = "std::collections::BTreeMap::is_empty")]
    pub uses: std::collections::BTreeMap<String, ClaudeApiUseCfg>,
    /// 用途分組設定（`[claude_api.groups.<組>]`，見 [`CLAUDE_API_GROUPS`]）：同組的用途共用模型／effort／開關／每小時上限。
    /// 寫了某組就整組以這份為準（`uses.*` 與 `[changelog_translate]` 的對應欄位不再影響生效值）。
    #[serde(default, skip_serializing_if = "std::collections::BTreeMap::is_empty")]
    pub groups: std::collections::BTreeMap<String, ClaudeApiUseCfg>,
}

/// 一個用途的設定。沒寫的欄位用 [`CLAUDE_API_USES`] 上的預設；`enabled` 預設關。
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct ClaudeApiUseCfg {
    /// 沒寫＝用該用途的預設（只改 `auto` 時不能順手把啟用關掉）。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub enabled: Option<bool>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub model: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub effort: String,
    /// 一小時內最多送幾次（保險絲）。沒寫（`None`）＝用該用途／組的預設；`0`＝不限（#1948 的 translate 同一套規矩）。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_per_hour: Option<u32>,
    /// 「自動」開關（目前只有 `message_translate`：英文訊息自動翻譯，使用者 2026-11-06）。沒寫＝用 [`ClaudeApiUseDef::auto_default`]。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub auto: Option<bool>,
    /// 品質檢查沒過時的重試模型（只有組會寫）。沒寫＝用組預設；空字串＝不升級。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub retry_model: Option<String>,
    /// 模型供應商：空字串或 `anthropic`＝Claude（現狀）；`openai`＝OpenAI Responses API。
    /// 只有 [`claude_api_group_allows_openai`] 的組（v1：`translate`）可以設 `openai`。
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub provider: String,
}

/// 一個用途的預設值（不含開關）。
pub struct ClaudeApiUseDef {
    pub id: &'static str,
    /// 所屬的組（[`CLAUDE_API_GROUPS`] 的 id）。呼叫端仍用用途 id，設定解析到這個組。
    pub group: &'static str,
    pub label: &'static str,
    pub model: &'static str,
    pub effort: &'static str,
    pub max_per_hour: u32,
    /// 這個用途的設定本來就在別的段（`[changelog_translate]`，#1870）：設定頁讀寫那一段，
    /// 不受 `[claude_api] enabled` 總開關管，舊設定檔照舊有效。
    pub legacy_section: Option<&'static str>,
    /// 設定檔沒寫這個用途時的開關（仍受 `[claude_api] enabled` 總開關管）。使用者每次都要親手按的用途（訊息翻譯）預設開，
    /// 背景自動跑的預設關（使用者 2026-11-04：按了翻譯卻回 not_configured）。
    pub default_on: bool,
    /// 這個用途有「自動」開關時的預設值；`None`＝這個用途沒有自動開關。
    /// 訊息翻譯預設自動開（使用者 2026-11-06：英文訊息自動翻，不用手動按）。
    pub auto_default: Option<bool>,
}

/// 已知用途。要加用途就加一行，設定頁、PUT 驗證、保險絲與帳本都從這張表走。
/// 預設模型：純摘要／翻譯用 Haiku，需要判斷的用 Sonnet；不預設 Opus／Fable。
pub const CLAUDE_API_USES: &[ClaudeApiUseDef] = &[
    ClaudeApiUseDef { id: "schedule_outcome", group: "schedule_outcome", label: "排程結果分類", model: "claude-haiku-5-5", effort: "low", max_per_hour: 120, legacy_section: None, default_on: true, auto_default: None },
    ClaudeApiUseDef { id: "changelog_review", group: "changelog_analysis", label: "影響分析 changelog", model: "claude-opus-5-5", effort: "low", max_per_hour: 30, legacy_section: None, default_on: false, auto_default: None },
    ClaudeApiUseDef { id: "release_triage", group: "changelog_analysis", label: "上游新版分診", model: "claude-opus-5-5", effort: "low", max_per_hour: 30, legacy_section: None, default_on: false, auto_default: None },
    ClaudeApiUseDef { id: "message_translate", group: "translate", label: "對話訊息翻譯", model: "claude-haiku-5-5", effort: "low", max_per_hour: 0, legacy_section: None, default_on: true, auto_default: Some(true) },
    ClaudeApiUseDef { id: "changelog_translate", group: "translate", label: "更新框翻譯", model: "claude-haiku-5-5", effort: "low", max_per_hour: 0, legacy_section: Some("changelog_translate"), default_on: false, auto_default: None },
];
/// 設定頁一列＝一組。同組的用途共用一份設定（開關、模型、effort、每小時上限、自動）；呼叫端與帳本仍按用途 id。
/// 每小時上限：一個值，**每個用途各自計數**（同組兩個用途各有一桶，不互相佔額度）；`changelog_translate` 照舊不走每小時名額（#1948）。
pub struct ClaudeApiGroupDef {
    pub id: &'static str,
    pub label: &'static str,
    pub members: &'static [&'static str],
    pub model: &'static str,
    pub effort: &'static str,
    pub max_per_hour: u32,
    pub default_on: bool,
    pub auto_default: Option<bool>,
    /// 品質檢查沒過（原樣回傳或沒翻成中文）時的重試模型；空字串＝不升級。
    pub retry_model: &'static str,
}
pub const CLAUDE_API_GROUPS: &[ClaudeApiGroupDef] = &[
    ClaudeApiGroupDef { id: "schedule_outcome", label: "排程結果分類", members: &["schedule_outcome"], model: "claude-haiku-5-5", effort: "low", max_per_hour: 120, default_on: true, auto_default: None , retry_model: "" },
    ClaudeApiGroupDef { id: "changelog_analysis", label: "changelog 影響分析", members: &["changelog_review", "release_triage"], model: "claude-opus-5-5", effort: "low", max_per_hour: 30, default_on: false, auto_default: None , retry_model: "" },
    ClaudeApiGroupDef { id: "translate", label: "翻譯", members: &["message_translate", "changelog_translate"], model: "claude-haiku-5-5", effort: "low", max_per_hour: 0, default_on: true, auto_default: Some(true) , retry_model: "claude-sonnet-5-5" },
];
/// 設定頁下拉的候選模型（最新 Haiku／Sonnet／Opus）。設定值不限於這兩個，但 id 必須是 `claude-` 開頭的安全字元。
pub const CLAUDE_API_MODELS: &[&str] = &["claude-haiku-5-5", "claude-sonnet-5-5", "claude-opus-5-5"];
pub const CLAUDE_API_EFFORTS: &[&str] = &["low", "medium", "high", "xhigh", "max"];

/// 用途可選的供應商。
pub const API_PROVIDER_ANTHROPIC: &str = "anthropic";
pub const API_PROVIDER_OPENAI: &str = "openai";
/// 用途走 OpenAI 時核准的模型與 effort（由低到高）；預設模型是第一個。
pub const OPENAI_USE_MODELS: &[&str] = &["gpt-6-luna"];
pub const OPENAI_USE_EFFORTS: &[&str] = &["none", "low", "medium", "high", "xhigh", "max"];
/// openai-api bot 核准的模型（有價表、有 harness）；預設是第一個。翻譯用途仍只用 [`OPENAI_USE_MODELS`]（luna），不跟這份共用。
pub const OPENAI_API_BOT_MODELS: &[&str] = &["gpt-6.2-astra", "gpt-6.2-sol", "gpt-6-luna"];
/// astra／sol 的 API 拒絕 `reasoning.effort = none`（官方模型頁）；luna 仍收 none。
pub const OPENAI_NO_NONE_EFFORTS: &[&str] = &["low", "medium", "high", "xhigh", "max"];
/// openai-api 模型的 effort 清單（唯一來源：設定驗證、/api/models、codec、provider 建構都用它）。
/// 不認得的模型回 `None`。
pub fn openai_api_efforts_for_model(model: &str) -> Option<&'static [&'static str]> {
    match model.trim() {
        "gpt-6-luna" => Some(OPENAI_USE_EFFORTS),
        "gpt-6.2-astra" | "gpt-6.2-sol" => Some(OPENAI_NO_NONE_EFFORTS),
        _ => None,
    }
}

/// 這個 openai-api 模型能不能用這個 effort（模型各自的清單，不是 kind 共用的）。
pub fn openai_api_effort_supported(model: &str, effort: &str) -> bool {
    openai_api_efforts_for_model(model).is_some_and(|list| list.contains(&effort))
}
pub const OPENAI_USE_DEFAULT_EFFORT: &str = "low";

/// 這一組可不可以改用 OpenAI（v1 只有翻譯）。
pub fn claude_api_group_allows_openai(gid: &str) -> bool {
    gid == "translate"
}

/// 這個用途的呼叫會不會跟著組改用 OpenAI。更新框翻譯（`changelog_translate`）有自己的串流 client 與工作檔，v1 留在 Claude。
pub fn claude_api_use_allows_openai(id: &str) -> bool {
    id == "message_translate"
}

/// 設定值 → 供應商；不認得的值回 `None`。
pub fn api_provider_of(raw: &str) -> Option<&'static str> {
    match raw.trim() {
        "" | API_PROVIDER_ANTHROPIC => Some(API_PROVIDER_ANTHROPIC),
        API_PROVIDER_OPENAI => Some(API_PROVIDER_OPENAI),
        _ => None,
    }
}

/// 這個模型 id 屬於哪個供應商（帳本與計價用）：核准的 OpenAI 模型是 `openai`，其餘是 `anthropic`。
pub fn api_provider_of_model(model: &str) -> &'static str {
    if OPENAI_USE_MODELS.contains(&model.trim()) || OPENAI_API_BOT_MODELS.contains(&model.trim()) {
        API_PROVIDER_OPENAI
    } else {
        API_PROVIDER_ANTHROPIC
    }
}

/// 一組設定（`[claude_api.groups.<gid>]`）的問題；`None`＝合法。PUT 與每次呼叫都查（手改設定檔也擋得住）：
/// - `provider` 只能是空／`anthropic`／`openai`，而且只有允許的組能設 `openai`。
/// - `retry_model`（品質沒過的重試模型）：空＝不升級；可以是 Claude 的 `claude-` id，也可以是核准的 OpenAI 模型，
///   但 OpenAI 模型只有允許的組（translate）能設（跨供應商重試，與組的 provider 無關）。
/// - `openai`：model 要在核准清單（空＝預設）、effort 照 OpenAI 的清單。
/// - Claude：model 要是 `claude-` 的 id、effort 照 Claude 的清單。
pub fn claude_api_group_problem(gid: &str, g: &ClaudeApiUseCfg) -> Option<String> {
    let Some(provider) = api_provider_of(&g.provider) else { return Some(format!("{gid}: unknown provider `{}`", g.provider.trim())) };
    let (model, effort) = (g.model.trim(), g.effort.trim());
    let retry = g.retry_model.as_deref().map(str::trim).unwrap_or("");
    if !retry.is_empty() {
        if OPENAI_USE_MODELS.contains(&retry) {
            if !claude_api_group_allows_openai(gid) {
                return Some(format!("{gid}: retry_model `{retry}` is an OpenAI model; only the translate group may retry on OpenAI"));
            }
        } else if !claude_model_id_ok(retry) {
            return Some(format!("{gid}: bad retry_model `{retry}`"));
        }
    }
    if provider == API_PROVIDER_OPENAI {
        if !claude_api_group_allows_openai(gid) {
            return Some(format!("{gid}: provider openai is only available for the translate group"));
        }
        if !model.is_empty() && !OPENAI_USE_MODELS.contains(&model) {
            return Some(format!("{gid}: `{model}` is not an approved OpenAI model"));
        }
        if !effort.is_empty() && !OPENAI_USE_EFFORTS.contains(&effort) {
            return Some(format!("{gid}: `{effort}` is not an OpenAI effort"));
        }
        return None;
    }
    if !model.is_empty() && !claude_model_id_ok(model) {
        return Some(format!("{gid}: bad model id `{model}`"));
    }
    if !effort.is_empty() && !CLAUDE_API_EFFORTS.contains(&effort) {
        return Some(format!("{gid}: bad effort `{effort}`"));
    }
    None
}

fn default_claude_api_key_file() -> String {
    default_changelog_key_file()
}
fn default_claude_api_endpoint() -> String {
    "https://api.anthropic.com/v1/messages".into()
}
fn default_claude_api_timeout_ms() -> u64 {
    60_000
}
fn default_console_balance_interval_minutes() -> u64 {
    30
}
fn default_console_state_file() -> String {
    "~/.config/agents-manager/claude-console-state.json".into()
}

impl Default for ClaudeApiCfg {
    fn default() -> Self {
        Self {
            enabled: false,
            key_file: default_claude_api_key_file(),
            endpoint: default_claude_api_endpoint(),
            timeout_ms: default_claude_api_timeout_ms(),
            admin_key_file: None,
            balance_anchor_usd: None,
            balance_anchor_at: None,
            console_balance_enabled: true,
            console_balance_interval_minutes: default_console_balance_interval_minutes(),
            console_state_file: default_console_state_file(),
            api_bot: api_bot::ApiBotCfg::default(),
            uses: Default::default(),
            groups: Default::default(),
        }
    }
}

/// 一個用途現在實際生效的值（缺的欄位已用預設補上）。
#[derive(Debug, Clone, PartialEq)]
pub struct ClaudeApiUseState {
    pub enabled: bool,
    pub model: String,
    pub effort: String,
    pub max_per_hour: u32,
    /// 自動開關的生效值；沒有自動開關的用途是 `None`。
    pub auto: Option<bool>,
    /// 品質檢查沒過時重試改用的模型（只給組用；空字串＝不升級，照舊同模型重試）。
    pub retry_model: String,
    /// 這次呼叫走哪個供應商（[`API_PROVIDER_ANTHROPIC`]／[`API_PROVIDER_OPENAI`]）。
    pub provider: &'static str,
}

impl ClaudeApiCfg {
    fn is_default(&self) -> bool {
        *self == Self::default()
    }

    /// 這個用途在 `[claude_api.uses.<id>]` 的生效值；不認得的用途回 `None`。
    /// 有 `legacy_section` 的用途請用 [`ConfigFile::claude_use_state`]（它會讀舊的那一段）。
    pub fn use_state(&self, id: &str) -> Option<ClaudeApiUseState> {
        let def = CLAUDE_API_USES.iter().find(|d| d.id == id)?;
        let written = self.uses.get(id).cloned();
        let enabled = written.as_ref().and_then(|c| c.enabled).unwrap_or(def.default_on);
        let cfg = written.unwrap_or_default();
        let pick = |v: &str, d: &str| if v.trim().is_empty() { d.to_string() } else { v.trim().to_string() };
        Some(ClaudeApiUseState {
            enabled,
            model: pick(&cfg.model, def.model),
            effort: pick(&cfg.effort, def.effort),
            max_per_hour: cfg.max_per_hour.unwrap_or(def.max_per_hour),
            auto: def.auto_default.map(|d| cfg.auto.unwrap_or(d)),
            retry_model: CLAUDE_API_GROUPS.iter().find(|g| g.id == def.group).map_or_else(String::new, |g| g.retry_model.to_string()),
            provider: API_PROVIDER_ANTHROPIC,
        })
    }
}

impl ConfigFile {
    /// 用途的生效值。這個用途所屬的組有寫 `[claude_api.groups.<組>]` 就用組的設定；沒寫就照舊：
    /// `changelog_translate` 讀 `[changelog_translate]`，其餘讀 `[claude_api.uses.*]`（舊設定檔照舊有效）。
    pub fn claude_use_state(&self, id: &str) -> Option<ClaudeApiUseState> {
        if let Some(def) = CLAUDE_API_USES.iter().find(|d| d.id == id) {
            if let (Some(g), Some(gd)) = (self.claude_api.groups.get(def.group), CLAUDE_API_GROUPS.iter().find(|g| g.id == def.group)) {
                let state = group_overlay(gd, g);
                if state.provider == API_PROVIDER_OPENAI && !claude_api_use_allows_openai(id) {
                    let written = if id == "changelog_translate" { Some(&self.changelog_translate) } else { None };
                    let claude = |v: Option<&String>, d: &str, ok: &dyn Fn(&str) -> bool| v.map(|s| s.trim()).filter(|s| ok(s)).unwrap_or(d).to_string();
                    return Some(ClaudeApiUseState {
                        model: claude(written.map(|t| &t.model), gd.model, &claude_model_id_ok),
                        effort: claude(written.map(|t| &t.effort), gd.effort, &|e| CLAUDE_API_EFFORTS.contains(&e)),
                        retry_model: String::new(),
                        provider: API_PROVIDER_ANTHROPIC,
                        ..state
                    });
                }
                return Some(state);
            }
        }
        match id {
            "changelog_translate" => {
                let t = &self.changelog_translate;
                Some(ClaudeApiUseState { enabled: t.enabled, model: t.model.clone(), effort: t.effort.clone(), max_per_hour: t.max_per_hour, auto: None, retry_model: String::new(), provider: API_PROVIDER_ANTHROPIC })
            }
            _ => self.claude_api.use_state(id),
        }
    }

    /// 一組的生效值（設定頁的一列）。有寫組設定就用它；沒寫就把舊的逐用途設定投影過來：
    /// 開關＝任一成員開著；模型／effort／上限／自動＝依成員順序第一個有寫的，都沒寫用組預設。
    pub fn claude_group_state(&self, gid: &str) -> Option<ClaudeApiUseState> {
        let gd = CLAUDE_API_GROUPS.iter().find(|g| g.id == gid)?;
        if let Some(g) = self.claude_api.groups.get(gid) {
            return Some(group_overlay(gd, g));
        }
        let written = |id: &str| -> ClaudeApiUseCfg {
            if id == "changelog_translate" && !self.changelog_translate.is_default() {
                let t = &self.changelog_translate;
                return ClaudeApiUseCfg { enabled: Some(t.enabled), model: t.model.clone(), effort: t.effort.clone(), max_per_hour: Some(t.max_per_hour), auto: None, retry_model: None, provider: String::new() };
            }
            self.claude_api.uses.get(id).cloned().unwrap_or_default()
        };
        let mut st = group_overlay(gd, &ClaudeApiUseCfg::default());
        st.enabled = gd.members.iter().any(|m| self.claude_use_state(m).is_some_and(|s| s.enabled));
        for m in gd.members {
            let w = written(m);
            if !w.model.trim().is_empty() {
                st.model = w.model.trim().to_string();
                break;
            }
        }
        for m in gd.members {
            let w = written(m);
            if !w.effort.trim().is_empty() {
                st.effort = w.effort.trim().to_string();
                break;
            }
        }
        if let Some(v) = gd.members.iter().find_map(|m| written(m).max_per_hour) {
            st.max_per_hour = v;
        }
        if let Some(a) = gd.members.iter().find_map(|m| self.claude_api.uses.get(*m).and_then(|u| u.auto)) {
            st.auto = gd.auto_default.map(|_| a);
        }
        Some(st)
    }

    /// 這個用途實際用哪個 key 檔：`[changelog_translate] key_file` 被明確改過就用它（舊設定檔），否則是 `[claude_api] key_file`。
    pub fn changelog_translate_key_file(&self) -> String {
        if self.changelog_translate.key_file != default_changelog_key_file() {
            self.changelog_translate.key_file.clone()
        } else {
            self.claude_api.key_file.clone()
        }
    }
}

fn group_overlay(gd: &ClaudeApiGroupDef, g: &ClaudeApiUseCfg) -> ClaudeApiUseState {
    let pick = |v: &str, d: &str| if v.trim().is_empty() { d.to_string() } else { v.trim().to_string() };
    if claude_api_group_allows_openai(gd.id) && api_provider_of(&g.provider) == Some(API_PROVIDER_OPENAI) {
        return ClaudeApiUseState {
            enabled: g.enabled.unwrap_or(gd.default_on),
            model: pick(&g.model, OPENAI_USE_MODELS[0]),
            effort: pick(&g.effort, OPENAI_USE_DEFAULT_EFFORT),
            max_per_hour: g.max_per_hour.unwrap_or(gd.max_per_hour),
            auto: gd.auto_default.map(|d| g.auto.unwrap_or(d)),
            retry_model: g.retry_model.as_deref().map(str::trim).unwrap_or("").to_string(),
            provider: API_PROVIDER_OPENAI,
        };
    }
    ClaudeApiUseState {
        enabled: g.enabled.unwrap_or(gd.default_on),
        model: pick(&g.model, gd.model),
        effort: pick(&g.effort, gd.effort),
        max_per_hour: g.max_per_hour.unwrap_or(gd.max_per_hour),
        auto: gd.auto_default.map(|d| g.auto.unwrap_or(d)),
        retry_model: g.retry_model.clone().unwrap_or_else(|| gd.retry_model.to_string()),
        provider: API_PROVIDER_ANTHROPIC,
    }
}

/// 模型 id 的形狀檢查：`claude-` 開頭，只含小寫英數、`.`、`-`，不超過 64 字。
pub fn claude_model_id_ok(model: &str) -> bool {
    model.len() <= 64
        && model.starts_with("claude-")
        && model.chars().all(|c| c.is_ascii_lowercase() || c.is_ascii_digit() || c == '.' || c == '-')
}

/// `[release_triage]`：`publish = false`（預設）時只寫帳本、完全不呼叫 `gh issue create`——先乾跑幾版，
/// 看過品質再打開。`gh_bin` 省略＝PATH 上的 `gh`（daemon 會補上 Homebrew 路徑）；`repo` 是 `owner/name`。
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct ReleaseTriageCfg {
    #[serde(default)]
    pub publish: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub gh_bin: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub repo: Option<String>,
    /// 這個 repo 對應的專案 ID（可多個）：開票撞題只拿這些專案在跑的工作來比。不用專案 label／路徑末段猜；沒設＝不問。
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub project_ids: Vec<String>,
}

impl ReleaseTriageCfg {
    fn is_default(&self) -> bool {
        *self == Self::default()
    }
}

/// issue #90：build scheduler 的門檻。名額的存活期（`lease_ttl_secs`）是「持有者多久沒續約就當它死了」，
/// 不是建置本身的時限——建置跑多久都行，只要背景續約還在動。
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct BuildCfg {
    /// 全機同時最多幾個受管的 cargo 佔用（`cargo-slot.sh` 現行手動限制是 2）。
    #[serde(default = "default_build_max_concurrent")]
    pub max_concurrent: usize,
    /// 每個佔用的 `CARGO_BUILD_JOBS`：不吃 cargo 預設的「核心數」，避免兩個佔用各自吃滿全機。
    #[serde(default = "default_build_cargo_jobs", deserialize_with = "de_build_cargo_jobs")]
    pub cargo_jobs: usize,
    /// 每個佔用的 `cargo test` 測試執行緒上限（shim 注入 `RUST_TEST_THREADS`，issue #813）；`0`＝不設（libtest 預設＝核心數）。
    /// 名額本來就罩住整個 test run，但 `CARGO_BUILD_JOBS` 只限 rustc，不限測試執行緒：32 核上每支 test binary 開 32 個、各吃 8 核以上。
    /// 呼叫端自己設了 `RUST_TEST_THREADS` 或帶 `--test-threads` 就尊重呼叫端。
    #[serde(default = "default_build_test_threads")]
    pub test_threads: usize,
    /// 名額 TTL（秒）：拿到之後這麼久沒 renew 就視為持有者已死，下一次 acquire 收回。
    #[serde(default = "default_build_lease_ttl_secs", deserialize_with = "de_build_lease_ttl_secs")]
    pub lease_ttl_secs: u64,
    /// issue #104：開發者專用的外部 Cargo verification worker。密碼不在這裡，另存 data-dir/remote-cargo-password。
    #[serde(default)]
    pub remote: BuildRemoteCfg,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct BuildRemoteCfg {
    #[serde(default)]
    pub enabled: bool,
    #[serde(default)]
    pub host: String,
    #[serde(default)]
    pub user: String,
    #[serde(default = "default_ssh_port")]
    pub ssh_port: u16,
    #[serde(default = "default_remote_build_root")]
    pub remote_root: String,
    #[serde(default = "default_remote_build_jobs")]
    pub cargo_jobs: usize,
    /// 遠端 `cargo test` 的測試執行緒上限（`RUST_TEST_THREADS`，issue #202）；`0`＝不設（用 libtest 的預設＝核心數）。
    /// 呼叫端自己帶了 `--test-threads`／`RUST_TEST_THREADS` 就尊重呼叫端。
    #[serde(default = "default_remote_test_threads")]
    pub test_threads: usize,
    /// 一次遠端編譯（同步＋編譯＋測試）的整體時間上限，秒（issue #194）；`0`＝不設上限。超過就整組砍掉、回 124，不退回本機重跑。
    #[serde(default = "default_remote_build_timeout_secs")]
    pub timeout_secs: u64,
    /// 遠端每棵 worktree 的 `shared/`（原始碼＋target，各 2～3G）閒置這麼多小時就回收（issue #196）。
    #[serde(default = "default_remote_shared_idle_hours")]
    pub shared_idle_hours: u64,
    /// 遠端 `shared/` 最多留幾份（連同正在用的）；超過就從最久沒用的開始收。`0`＝不限（issue #196）。
    #[serde(default = "default_remote_max_shared_dirs")]
    pub max_shared_dirs: usize,
    /// 遠端共用 target 池每一份 `target` 的大小上限，GB；`0`＝不限。cargo 不清舊版本的 deps 與 incremental，
    /// 輪流在用的份永遠不閒置、不會被整份回收，所以拿到鎖、開始建置前超過就先刪 `incremental`，仍超過就刪整個 `target`。
    #[serde(default = "default_remote_max_shared_gb")]
    pub max_shared_gb: u64,
    /// 同一個 `remote_root` 同時最多幾個遠端編譯（不分 worktree）；滿了就排隊。`0`（預設）＝依遠端的核數與 RAM 自動算（issue #104）。
    #[serde(default)]
    pub max_concurrent: usize,
    /// 密碼檔是 data-dir 的哪一份（issue #104）：`remote-cargo-password.<id>`。沒有這個 key＝舊版設定，讀 `remote-cargo-password`；
    /// 空字串＝沒有密碼（key/agent）。密碼本身永遠不在這裡——換主機與換密碼靠「config.toml 換成指向新檔」這一次 rename 一起生效。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub password_id: Option<String>,
    /// 指定 ssh 金鑰檔（issue #104）：ssh／rsync 帶 `-i <path> -o IdentitiesOnly=yes`。空字串＝走 ssh 預設（agent、`~/.ssh/config`、預設金鑰名）。
    /// 只放路徑，私鑰本身不進設定；檔案不存在會明確報錯，不退回本機。
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub identity_file: String,
    /// 本機執行器（`host = "local"`，#1956）的 1 分鐘負載上限：挑主機時負載超過就當這台沒有空槽。
    /// `0`＝呼叫端有 `CHECK_MAX_LOAD` 就用它，沒有就核心數 × 1.25（同 `scripts/wait-load.sh` 的預設）。ssh 主機不看。
    #[serde(default, skip_serializing_if = "is_zero_f64")]
    pub max_load: f64,
    /// 第一台（上面這些欄位）之後的建置主機，照寫的順序（#1956）。沒寫的欄位沿用第一台的值；
    /// 只支援金鑰／agent 登入（密碼檔只屬於第一台）。`enabled` 與 `timeout_secs` 是整組共用的。
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub hosts: Vec<BuildRemoteHostCfg>,
}

fn is_zero_f64(v: &f64) -> bool {
    *v == 0.0
}

/// 保留的主機名：本機執行器，不走 ssh／rsync-over-ssh（#1956）。
pub const LOCAL_BUILD_HOST: &str = "local";

/// `[[build.remote.hosts]]` 的一台（#1956）：`None`＝沿用 `[build.remote]` 的值。
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct BuildRemoteHostCfg {
    /// 單獨停掉這一台；預設開（總開關是 `[build.remote] enabled`）。
    #[serde(default = "default_true")]
    pub enabled: bool,
    pub host: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub user: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub ssh_port: Option<u16>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub remote_root: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub cargo_jobs: Option<usize>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub test_threads: Option<usize>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub shared_idle_hours: Option<u64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_shared_dirs: Option<usize>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_concurrent: Option<usize>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub identity_file: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_load: Option<f64>,
}

impl BuildRemoteCfg {
    pub fn is_local(&self) -> bool {
        self.host == LOCAL_BUILD_HOST
    }

    /// 健康檔與 `/api/build-slots` 用的那台的名字：`local` 或 `user@host:port`。
    pub fn target_label(&self) -> String {
        if self.is_local() {
            LOCAL_BUILD_HOST.to_string()
        } else {
            format!("{}@{}:{}", self.user, self.host, self.ssh_port)
        }
    }

    /// 指到這台機器自己的熱池（`host` 是 `local`、`127.0.0.1` 或 `localhost`）時，它的名額目錄與份數：
    /// `<remote_root>/.slots` 的 `<n>` flock 就是熱池的名額（守門拿、整段編譯持有）。本機原生 cargo 拿同一組，才不會
    /// 熱池用掉 3 個、本機另外再編 3 個。`home` 是這台的 `$HOME`（相對的 `remote_root` 接在它底下）；`max_concurrent = 0`
    /// （依遠端核數自動算）時沿用 `build_max`（與 `[build] max_concurrent` 同值）。沒有這樣的熱池（或停用）回 `None`。
    pub fn same_machine_slot_pool(&self, build_max: usize, home: &std::path::Path) -> Option<(std::path::PathBuf, usize)> {
        let t = self.targets().into_iter().find(|t| {
            matches!(t.host.trim(), LOCAL_BUILD_HOST | "127.0.0.1" | "localhost")
        })?;
        if !self.enabled {
            return None;
        }
        let max = if t.max_concurrent == 0 { build_max } else { t.max_concurrent };
        if max == 0 {
            return None;
        }
        let root = std::path::Path::new(&t.remote_root);
        let root = if root.is_absolute() { root.to_path_buf() } else { home.join(root) };
        Some((root.join(".slots"), max))
    }

    /// 照設定順序展開成每台一份完整設定（#1956）：第一台是 `[build.remote]` 本身（host 空就不算），
    /// 之後是 `hosts` 裡開著的那幾台，沒寫的欄位沿用第一台。展開後的每一份 `hosts` 都是空的。
    pub fn targets(&self) -> Vec<BuildRemoteCfg> {
        let mut base = self.clone();
        base.hosts.clear();
        let mut out = Vec::new();
        if !base.host.trim().is_empty() {
            out.push(base.clone());
        }
        for h in self.hosts.iter().filter(|h| h.enabled && !h.host.trim().is_empty()) {
            out.push(BuildRemoteCfg {
                host: h.host.clone(),
                user: h.user.clone(),
                ssh_port: h.ssh_port.unwrap_or(base.ssh_port),
                remote_root: h.remote_root.clone().unwrap_or_else(|| base.remote_root.clone()),
                cargo_jobs: h.cargo_jobs.unwrap_or(base.cargo_jobs),
                test_threads: h.test_threads.unwrap_or(base.test_threads),
                shared_idle_hours: h.shared_idle_hours.unwrap_or(base.shared_idle_hours),
                max_shared_dirs: h.max_shared_dirs.unwrap_or(base.max_shared_dirs),
                max_concurrent: h.max_concurrent.unwrap_or(base.max_concurrent),
                password_id: Some(String::new()),
                identity_file: h.identity_file.clone().unwrap_or_else(|| base.identity_file.clone()),
                max_load: h.max_load.unwrap_or(base.max_load),
                ..base.clone()
            });
        }
        out
    }
}

impl Default for BuildRemoteCfg {
    fn default() -> Self {
        Self {
            enabled: false,
            host: String::new(),
            user: String::new(),
            ssh_port: default_ssh_port(),
            remote_root: default_remote_build_root(),
            cargo_jobs: default_remote_build_jobs(),
            test_threads: default_remote_test_threads(),
            timeout_secs: default_remote_build_timeout_secs(),
            shared_idle_hours: default_remote_shared_idle_hours(),
            max_shared_dirs: default_remote_max_shared_dirs(),
            max_shared_gb: default_remote_max_shared_gb(),
            max_concurrent: 0,
            password_id: None,
            identity_file: String::new(),
            max_load: 0.0,
            hosts: Vec::new(),
        }
    }
}

pub fn default_remote_build_root() -> String {
    ".cache/agents-manager/remote-cargo".into()
}

fn default_remote_build_jobs() -> usize {
    4
}

/// 遠端是 32 vCPU 的超賣主機：測試預設開 32 個執行緒，大多在系統呼叫與鎖上互搶（`sy` 59～64%、每秒 50 萬次 context switch）。
/// 全套 1611 條測試（issue #202 實測）：32 個執行緒 283 秒、16 個 199 秒、12 個 219 秒、**8 個 168～176 秒**——挑 8。
fn default_remote_test_threads() -> usize {
    8
}

fn default_remote_shared_idle_hours() -> u64 {
    3
}

/// 每份約 2～3G：12 份約 30～36G，不把遠端的磁碟吃光（issue #196：一天開十幾顆子 agent、每張票數個變異副本，各是一個新 hash）。
/// 8 太小（issue #417）：常態就是十來顆 child 各一棵 worktree ＝ 十來個 hash，上限卡在 8 會在每一輪把最舊的幾份收掉，
/// 下一輪那幾顆又得整棵冷編譯一次——回收是要擋磁碟，不是要製造抖動。正式設定檔自己寫死 `max_shared_dirs` 時這個預設不生效，
/// 要改線上的值得走 `PUT /api/build/remote`。
fn default_remote_max_shared_dirs() -> usize {
    12
}

/// 2026-12-02 三份共用 target 各長到約 58G 把根磁碟塞滿；一份乾淨的 debug＋release 約 15～20G。
fn default_remote_max_shared_gb() -> u64 {
    20
}

/// 12 分鐘：實測 112 次遠端編譯最長 8.9 分鐘（全套 test 中位數 5.0、P90 8.7），約 1.35 倍，不誤殺正常編譯（issue #194）。
pub fn default_remote_build_timeout_secs() -> u64 {
    12 * 60
}

impl Default for BuildCfg {
    fn default() -> Self {
        Self {
            max_concurrent: default_build_max_concurrent(),
            cargo_jobs: default_build_cargo_jobs(),
            test_threads: default_build_test_threads(),
            lease_ttl_secs: default_build_lease_ttl_secs(),
            remote: BuildRemoteCfg::default(),
        }
    }
}

fn default_build_max_concurrent() -> usize {
    2
}

fn default_build_cargo_jobs() -> usize {
    2
}

/// 跟遠端同一個數字（`default_remote_test_threads`，issue #202 在 32 vCPU 上實測 8 個執行緒最快）。
fn default_build_test_threads() -> usize {
    8
}

/// `test_threads` 的上限，跟 `[build.remote] test_threads` 一樣。
pub const MAX_BUILD_TEST_THREADS: usize = 256;

/// `cargo_jobs` 的上限（#1011）：每個名額各開這麼多 rustc job，設太大會全機超訂。
pub const MAX_BUILD_CARGO_JOBS: usize = 256;

/// `0` 不是「交給 cargo 決定」：cargo 對 `CARGO_BUILD_JOBS=0` 直接報 `jobs may not be 0`，全機受管建置一起失敗。
fn de_build_cargo_jobs<'de, D: serde::Deserializer<'de>>(d: D) -> std::result::Result<usize, D::Error> {
    let raw = usize::deserialize(d)?;
    let used = if raw == 0 { default_build_cargo_jobs() } else { raw.min(MAX_BUILD_CARGO_JOBS) };
    if used != raw {
        tracing::warn!(raw, used, "[build] cargo_jobs 超出 1..=256，改用可用的值");
    }
    Ok(used)
}

fn default_build_lease_ttl_secs() -> u64 {
    180
}

/// 併發上限的下限：0 不是「停用排程」，是「誰都拿不到名額」，整台機器的受管建置會全部卡死。
pub const MIN_BUILD_MAX_CONCURRENT: usize = 1;

/// 名額租約 TTL 的下限（#322）：0 會讓每個 held 列一建立就過期，下一個 acquire 把它收掉，`max_concurrent` 形同虛設。
pub const MIN_BUILD_LEASE_TTL_SECS: u64 = 10;
/// 上限（#639）：`u64::MAX` 用 `as i64` 會變成 -1，名額立刻過期；更大的秒數讓 `Duration`／`DateTime` 加法 panic。
pub const MAX_BUILD_LEASE_TTL_SECS: u64 = 24 * 60 * 60;

fn de_build_lease_ttl_secs<'de, D: serde::Deserializer<'de>>(d: D) -> std::result::Result<u64, D::Error> {
    use serde::de::Error as _;

    let secs = u64::deserialize(d)?;
    checked_build_lease_ttl(secs).map(|_| secs).map_err(D::Error::custom)
}

/// 設定檔的 TTL 轉成可以加到現在的秒數。超出 [`MIN_BUILD_LEASE_TTL_SECS`]..=[`MAX_BUILD_LEASE_TTL_SECS`] 就拒絕。
pub fn checked_build_lease_ttl(secs: u64) -> Result<i64, String> {
    if !(MIN_BUILD_LEASE_TTL_SECS..=MAX_BUILD_LEASE_TTL_SECS).contains(&secs) {
        return Err(format!(
            "[build] lease_ttl_secs must be {MIN_BUILD_LEASE_TTL_SECS}..={MAX_BUILD_LEASE_TTL_SECS}, got {secs}"
        ));
    }
    i64::try_from(secs).map_err(|_| format!("[build] lease_ttl_secs {secs} does not fit in i64"))
}

impl BuildCfg {
    /// 實際使用的租約 TTL（秒）。超出範圍是設定錯誤，呼叫端要拒絕，不能夾成負數。
    pub fn lease_ttl(&self) -> Result<i64, String> {
        checked_build_lease_ttl(self.lease_ttl_secs)
    }

    /// 實際交給 shim 的測試執行緒數：`0`＝不設，其他夾在 [`MAX_BUILD_TEST_THREADS`] 以內。
    pub fn test_threads(&self) -> usize {
        self.test_threads.min(MAX_BUILD_TEST_THREADS)
    }

    /// 環境變數覆寫（`AM_BUILD_MAX_CONCURRENT`）；看不懂、0 一律不採用，回設定檔的值，設定檔也離譜才回預設。
    pub fn max_concurrent(&self) -> usize {
        resolve_build_max_concurrent(std::env::var("AM_BUILD_MAX_CONCURRENT").ok().as_deref(), self.max_concurrent)
    }
}

fn resolve_build_max_concurrent(env: Option<&str>, file: usize) -> usize {
    let sane = |n: usize| n >= MIN_BUILD_MAX_CONCURRENT;
    match env.and_then(|v| v.trim().parse::<usize>().ok()) {
        Some(n) if sane(n) => n,
        _ if sane(file) => file,
        _ => default_build_max_concurrent(),
    }
}

#[cfg(test)]
mod build_cfg_tests {
    use super::*;

    #[tokio::test]
    async fn loading_out_of_range_build_lease_ttl_is_rejected_with_the_valid_range() {
        let dir = super::test_support::scratch_dir("am-build-lease-ttl-load");
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("config.toml");
        let mut failures = Vec::new();
        for bad in [0_u64, u64::MAX, 10_000_000_000_000] {
            std::fs::write(&path, format!("[build]\nlease_ttl_secs = {bad}\n")).unwrap();
            match ConfigStore::load(path.clone()).await {
                Err(err) => {
                    let detail = format!("{err:#}");
                    let clear = detail.contains("lease_ttl_secs")
                        && (detail.contains("10..=86400") || (bad == u64::MAX && detail.contains("number too large")));
                    if !clear {
                        failures.push(format!("{bad}: rejected without a clear range/key error: {detail}"));
                    }
                }
                Ok(_) => failures.push(format!("{bad}: invalid TTL was accepted while loading config")),
            }
        }
        std::fs::remove_dir_all(&dir).unwrap();
        assert!(failures.is_empty(), "{}", failures.join("\n"));
    }

    /// #1011：`cargo_jobs = 0` 以前照單全收，cargo 收到 `CARGO_BUILD_JOBS=0` 直接失敗；解析時就夾好（同 `notify_max_attempts`）。
    #[test]
    fn a_zero_or_absurd_cargo_jobs_is_clamped_while_parsing() {
        let jobs = |text: &str| toml::from_str::<ConfigFile>(text).unwrap().build.cargo_jobs;
        assert_eq!(jobs(""), 2);
        assert_eq!(jobs("[build]\ncargo_jobs = 0\n"), 2, "0 不是停用，cargo 會直接報錯");
        assert_eq!(jobs("[build]\ncargo_jobs = 3\n"), 3);
        assert_eq!(jobs("[build]\ncargo_jobs = 100000\n"), MAX_BUILD_CARGO_JOBS);

        let once = toml::from_str::<ConfigFile>("[build]\ncargo_jobs = 0\n").unwrap();
        let twice = toml::from_str::<ConfigFile>(&toml::to_string_pretty(&once).unwrap()).unwrap();
        assert_eq!(once.build, twice.build);
        assert_eq!(twice.build.cargo_jobs, 2);
    }

    /// 稽核：`[build]` 的三個門檻只有手改 `config.toml` 一條路，而 `get()` 是記憶體快照——改了不生效。
    #[tokio::test]
    async fn a_hand_edited_build_section_is_picked_up_without_a_restart() {
        let dir = super::test_support::scratch_dir("am-build-fresh");
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("config.toml");
        std::fs::write(&path, "[server]\nherdr_session = 'one'\n\n[build]\nmax_concurrent = 2\n").unwrap();
        let store = ConfigStore::load(path.clone()).await.unwrap();
        assert_eq!(store.build_fresh().await.max_concurrent, 2);

        let bump = |text: &str| {
            std::fs::write(&path, text).unwrap();
            let at = std::time::SystemTime::now() + std::time::Duration::from_secs(bump_secs());
            std::fs::OpenOptions::new().write(true).open(&path).unwrap().set_modified(at).unwrap();
        };
        fn bump_secs() -> u64 {
            static N: std::sync::atomic::AtomicU64 = std::sync::atomic::AtomicU64::new(1);
            N.fetch_add(1, std::sync::atomic::Ordering::SeqCst)
        }

        bump("[server]\nherdr_session = 'two'\n\n[build]\nmax_concurrent = 4\ncargo_jobs = 3\ntest_threads = 6\n");
        let fresh = store.build_fresh().await;
        assert_eq!((fresh.max_concurrent, fresh.cargo_jobs, fresh.test_threads), (4, 3, 6), "手改的 [build] 讀得到");
        assert_eq!(store.get().await.build.max_concurrent, 4, "記憶體裡的 [build] 一起換");
        assert_eq!(store.get().await.server.herdr_session, "one", "其他段不熱載入（要連著投影一起處理）");

        bump("[build]\nlease_ttl_secs = 0\n");
        assert_eq!(store.build_fresh().await.max_concurrent, 4);
        bump("[build\nmax_concurrent = 9\n");
        assert_eq!(store.build_fresh().await.max_concurrent, 4);
        bump("[build]\nmax_concurrent = 1\n");
        assert_eq!(store.build_fresh().await.max_concurrent, 1);
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// 0 不是「停用排程」，是「誰都拿不到名額」——跟 `idle_close_secs` 同一條規矩：離譜的值回預設，不照單全收。
    #[test]
    fn a_zero_or_unreadable_override_falls_back_instead_of_locking_everyone_out() {
        let default = default_build_max_concurrent();
        assert_eq!(resolve_build_max_concurrent(None, 3), 3);
        assert_eq!(resolve_build_max_concurrent(Some("5"), 3), 5, "環境變數覆寫");
        for bad in ["0", "-1", "abc", ""] {
            assert_eq!(resolve_build_max_concurrent(Some(bad), 3), 3, "{bad:?} 不採用，回設定檔的值");
            assert_eq!(resolve_build_max_concurrent(Some(bad), 0), default, "{bad:?}＋設定檔 0 → 預設");
        }
    }
}

/// SPEC §6.5e。閒置門檻可用 `AM_PANE_IDLE_CLOSE_SECS` 覆寫（看不懂／0／負數／低於 10 分鐘一律不採用——
/// 一個手滑的值不該把 GC 變成「立刻關」；設定檔的值同一條規矩）。
#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct PanesCfg {
    #[serde(default = "default_idle_close_secs")]
    pub idle_close_secs: u64,
    /// 連專案都對不到的那唯一一顆 shell pane 的固定名字；它永不自動關。
    #[serde(default = "default_scratch_name")]
    pub scratch_name: String,
    /// 關掉之前先記下畫面最後幾行（自動關不可逆，出事要說得出關掉的是什麼）。
    #[serde(default = "default_close_log_lines")]
    pub close_log_lines: u32,
}

impl Default for PanesCfg {
    fn default() -> Self {
        Self {
            idle_close_secs: default_idle_close_secs(),
            scratch_name: default_scratch_name(),
            close_log_lines: default_close_log_lines(),
        }
    }
}

fn default_idle_close_secs() -> u64 {
    21600
}

fn default_scratch_name() -> String {
    "scratch".into()
}

fn default_close_log_lines() -> u32 {
    20
}

/// 閒置門檻的下限。低於這個值不是「GC 關快一點」，是每一輪對帳都把閒著的 shell 關光（review 2026-09-16 core 8：
/// 以為 0＝停用，結果被當成 1 秒）。
pub const MIN_IDLE_CLOSE_SECS: u64 = 600;

impl PanesCfg {
    /// 環境變數覆寫；看不懂、0、負數、低於 [`MIN_IDLE_CLOSE_SECS`] 一律不採用。設定檔的值同一條規矩，不採用時回預設。
    pub fn idle_close_secs(&self) -> u64 {
        resolve_idle_close_secs(std::env::var("AM_PANE_IDLE_CLOSE_SECS").ok().as_deref(), self.idle_close_secs)
    }
}

fn resolve_idle_close_secs(env: Option<&str>, file: u64) -> u64 {
    let sane = |n: u64| n >= MIN_IDLE_CLOSE_SECS;
    match env.and_then(|v| v.trim().parse::<u64>().ok()) {
        Some(n) if sane(n) => n,
        _ if sane(file) => file,
        _ => default_idle_close_secs(),
    }
}

#[cfg(test)]
mod panes_cfg_tests {
    use super::*;

    /// review 2026-09-16 core 8：設定檔寫 0 以前被 `.max(1)` 當成 1 秒，所有可 GC 的閒置 shell 下一輪就被關光。
    #[test]
    fn a_zero_or_tiny_idle_threshold_falls_back_to_the_default() {
        let default = default_idle_close_secs();
        assert_eq!(resolve_idle_close_secs(None, 0), default, "0 不是停用，也不是 1 秒");
        assert_eq!(resolve_idle_close_secs(None, 5), default, "低於下限");
        assert_eq!(resolve_idle_close_secs(None, 3600), 3600);
        assert_eq!(resolve_idle_close_secs(Some("7200"), 3600), 7200, "環境變數覆寫");
        for bad in ["0", "-5", "abc", "30", ""] {
            assert_eq!(resolve_idle_close_secs(Some(bad), 3600), 3600, "{bad:?} 不採用，回設定檔的值");
            assert_eq!(resolve_idle_close_secs(Some(bad), 0), default, "{bad:?}＋設定檔 0 → 預設");
        }
    }
}

/// Host / identity names end up in file paths and launchd labels.
pub const SLUG_NAME_RE: &str = "[a-z][a-z0-9_-]{0,31}";
pub const ID_RE: &str = "[A-Za-z0-9_-]{1,64}";
/// Nicknames, never given to herdr.
pub const BOT_NAME_RE: &str = "1–32 個字，不可含 @ , : ;，空白只能單一個、夾在中間";

/// SPEC §2, §12. Also the herdr `agent.start` `kind` value.
///
/// `agy` = Antigravity CLI（Google；2026-06-18 起取代對個人用戶停服的 Gemini CLI）。可執行檔就叫 `agy`，herdr 的 agent kind 同名。
/// `muse` = Meta Muse Code（#2561）。可執行檔就叫 `muse`，herdr 的 agent kind 同名。
pub const KINDS: [&str; 5] = ["claude", "codex", "grok", "agy", "muse"];

/// grok `xhigh` needs grok-4.6+ (verified); per-model lists may be narrower, `effort_checked` drops rejects.
/// claude `--effort` since 2.1 (verified 2.1.263); an unknown value only warns and falls back to default.
pub fn efforts_for_kind(kind: &str) -> &'static [&'static str] {
    match kind {
        "claude" => &["low", "medium", "high", "xhigh", "max"],
        "grok" => &["low", "medium", "high", "xhigh"],
        "codex" => &["none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra"],
        "agy" => &[],
        "muse" => &["minimal", "low", "medium", "high", "xhigh", "max"],
        API_BOT_KIND => &["low", "medium", "high", "xhigh", "max"],
        OPENAI_API_KIND => OPENAI_USE_EFFORTS,
        _ => &[],
    }
}

/// 在 daemon 內跑 harness、直接打 Claude API 的 bot kind（#1944）。**刻意不放進 [`KINDS`]**：`KINDS` 是「有 CLI、
/// 要 herdr pane、要探測安裝／額度」的那四種，`tools`／`quota`／`kind_probe`／`agent.start` 都會對它逐一迴圈。
/// 建立與設定檔驗證改用 [`valid_bot_kind`]。
pub const API_BOT_KIND: &str = CLAUDE_API_KIND;
/// 在 daemon 內跑 harness 的 API bot kind（openai-api 計畫 D2a）：**生命週期判斷一律用 [`is_api_kind`]／[`api_kinds_sql!`]，不要寫字面值**
/// （有一條守門測試 `no_literal_claude_api_kind_outside_the_kind_definitions` 擋）；Claude 專屬的（prompt cache TTL、Claude CLI 登入／
/// fast／compaction、Claude 總上限）才用 [`CLAUDE_API_KIND`]。`openai-api` 自 D2b-2 起是合法 kind（[`valid_bot_kind`]）。
pub const CLAUDE_API_KIND: &str = "claude-api";
pub const OPENAI_API_KIND: &str = "openai-api";
pub const API_BOT_KINDS: &[&str] = &[CLAUDE_API_KIND, OPENAI_API_KIND];
/// SQL 的 `kind IN …` 片段字面值（編譯期 `concat!` 用）：`concat!("… b.kind IN ", am_config::api_kinds_sql!(), " …")`。
#[macro_export]
macro_rules! api_kinds_sql {
    () => {
        "('claude-api','openai-api')"
    };
}
/// 同 [`api_kinds_sql!`]，給執行期組 SQL 的地方。
pub const API_KINDS_SQL: &str = api_kinds_sql!();
/// 是不是 API bot（daemon 內跑 harness、沒有 CLI／pane）：目前是 claude-api 與 openai-api。
pub fn is_api_kind(kind: &str) -> bool {
    API_BOT_KINDS.contains(&kind)
}
/// API bot kind 對應的 provider（`api_bot_attempts.provider`／checkpoint 標籤）；不是 API kind 回 `None`。
pub fn api_provider(kind: &str) -> Option<&'static str> {
    match kind {
        CLAUDE_API_KIND => Some("anthropic"),
        OPENAI_API_KIND => Some("openai"),
        _ => None,
    }
}
/// 未指定模型時保留 Opus 預設；可用模型必須有對應的 harness 與價格 snapshot。
pub const API_BOT_MODEL: &str = "claude-opus-5-5";
pub const API_BOT_FABLE_MODEL: &str = "claude-fable-5-2";
pub fn api_bot_model_supported(model: &str) -> bool {
    matches!(model, API_BOT_MODEL | API_BOT_FABLE_MODEL)
}
/// 建立時沒指定 effort 的預設（bot 的 effort 必填，runtime 讀到 NULL 會拒絕）。
pub const API_BOT_DEFAULT_EFFORT: &str = "high";
/// openai-api 的預設模型與 effort（模型清單是 [`OPENAI_API_BOT_MODELS`]，effort 依模型：[`openai_api_effort_supported`]）。
pub const OPENAI_API_BOT_MODEL: &str = "gpt-6.2-astra";
pub const OPENAI_API_BOT_DEFAULT_EFFORT: &str = "medium";

/// 這個 API bot kind 能不能用這個模型（各家只收自己核准、有價表的模型）；不是 API kind 回 false。
pub fn api_bot_model_supported_for(kind: &str, model: &str) -> bool {
    match kind {
        CLAUDE_API_KIND => api_bot_model_supported(model),
        OPENAI_API_KIND => OPENAI_API_BOT_MODELS.contains(&model),
        _ => false,
    }
}

/// 這個 API bot kind 沒指定時的模型與 effort；不是 API kind 回 `None`。
pub fn api_bot_defaults(kind: &str) -> Option<(&'static str, &'static str)> {
    match kind {
        CLAUDE_API_KIND => Some((API_BOT_MODEL, API_BOT_DEFAULT_EFFORT)),
        OPENAI_API_KIND => Some((OPENAI_API_BOT_MODEL, OPENAI_API_BOT_DEFAULT_EFFORT)),
        _ => None,
    }
}

/// 可建立的 bot kind：[`KINDS`] ∪ [`API_BOT_KINDS`]（claude-api、openai-api）。兩種 API kind 都**不在** CLI 的 [`KINDS`] 裡。
pub fn valid_bot_kind(kind: &str) -> bool {
    valid_kind(kind) || is_api_kind(kind)
}

pub fn bot_kinds_list() -> String {
    format!("{}, {}", kinds_list().replace(" or ", ", "), API_BOT_KINDS.join(", "))
}

pub fn normalize_effort(kind: &str, e: Option<&str>) -> Result<Option<String>, String> {
    let Some(e) = e.map(str::trim).filter(|s| !s.is_empty()) else { return Ok(None) };
    let v = e.to_ascii_lowercase();
    let allowed = efforts_for_kind(kind);
    if allowed.contains(&v.as_str()) {
        Ok(Some(v))
    } else {
        Err(format!("effort for {kind} must be one of {}", allowed.join(", ")))
    }
}

pub fn attach_command(host: Option<&HostCfg>, local_session: &str) -> String {
    match host {
        None => format!("herdr --session {local_session}"),
        Some(h) if h.ssh_port == 22 => format!("herdr --remote {} --session {}", h.ssh, h.herdr_session),
        Some(h) => format!("herdr --remote ssh://{}:{} --session {}", h.ssh, h.ssh_port, h.herdr_session),
    }
}

pub fn valid_kind(kind: &str) -> bool {
    KINDS.contains(&kind)
}

pub fn kinds_list() -> String {
    let (last, rest) = KINDS.split_last().unwrap();
    format!("{} or {last}", rest.join(", "))
}

pub fn valid_slug_name(name: &str) -> bool {
    let mut it = name.chars();
    match it.next() {
        Some(c) if c.is_ascii_lowercase() => {}
        _ => return false,
    }
    if name.len() > 32 {
        return false;
    }
    it.all(|c| c.is_ascii_lowercase() || c.is_ascii_digit() || c == '_' || c == '-')
}

pub fn valid_id(id: &str) -> bool {
    (1..=64).contains(&id.len())
        && id.bytes().all(|c| c.is_ascii_alphanumeric() || c == b'_' || c == b'-')
}

/// 名字中間可以有單一個半形空白（2026-09-19 使用者：「bot name should be able to include space」）；
/// 頭尾空白、連續空白、tab／換行照樣不行。herdr 的 agent 名字是另外從 bot id 算的（`agent_name`），不受影響；
/// 群組 `@` 靠 `group::spaced_member_at` 認整個名字。
/// 看不見或會改變顯示方向的字元：零寬、方向控制、BOM。放進名稱或標籤，畫面上看起來一樣、實際是另一個字串（或把後面的字倒過來）。
/// 純字元規則，住在 `config`（`bot_input` 的檢查與 bot 名稱規則共用這一份）。
pub fn is_invisible_format_char(c: char) -> bool {
    matches!(c, '\u{61c}' | '\u{200b}'..='\u{200f}' | '\u{202a}'..='\u{202e}' | '\u{2060}'..='\u{2064}' | '\u{2066}'..='\u{2069}' | '\u{feff}')
}

pub fn valid_bot_name(name: &str) -> bool {
    let n = name.chars().count();
    (1..=32).contains(&n)
        && !name.starts_with(' ')
        && !name.ends_with(' ')
        && !name.contains("  ")
        && !name.chars().any(|c| (c.is_whitespace() && c != ' ') || c.is_control() || is_invisible_format_char(c) || matches!(c, '@' | ',' | ':' | ';'))
}

/// Into herdr's `[a-z][a-z0-9_-]*` alphabet; empty when nothing usable is left.
fn label_slug(project_label: &str) -> String {
    let raw: String = project_label
        .to_lowercase()
        .chars()
        .map(|c| if c.is_ascii_lowercase() || c.is_ascii_digit() || c == '_' || c == '-' { c } else { '-' })
        .collect();
    let mut collapsed = String::with_capacity(raw.len());
    for c in raw.chars() {
        if c == '-' && collapsed.ends_with('-') {
            continue;
        }
        collapsed.push(c);
    }
    let mut slug = collapsed.trim_matches('-').to_string();
    if let Some(first) = slug.chars().next() {
        if !first.is_ascii_lowercase() {
            slug.insert(0, 'p');
        }
    }
    slug
}

/// `<project slug>-<ULID tail>`: the nickname never reaches herdr, so renaming needs no restart.
///
/// herdr names are at most 32 characters. Children are `<parent>-<suffix>` in the same budget
/// (#665), so a top-level name stops at 24 and leaves 8 characters (`-` plus a 7-character suffix).
pub fn agent_name(project_label: &str, bot_id: &str) -> String {
    const MAX: usize = 24;
    let tail: String = bot_id.to_ascii_lowercase().chars().rev().take(6).collect::<Vec<_>>().into_iter().rev().collect();
    let hash: String = tail.chars().filter(|c| c.is_ascii_alphanumeric()).collect();
    let hash = if hash.is_empty() { "bot".to_string() } else { hash };
    let mut slug = label_slug(project_label);
    let room = MAX.saturating_sub(hash.len() + 1);
    if slug.len() > room {
        slug.truncate(room);
        slug = slug.trim_end_matches('-').to_string();
    }
    if slug.is_empty() {
        format!("b-{hash}")
    } else {
        format!("{slug}-{hash}")
    }
}

/// Drop redundant project bot identities from an adopted child's nickname.
///
/// A child command can itself pass a full `<project slug>-<bot id tail>` name as its suffix.
/// Herdr still adds the actual parent's name, so the child then appears as
/// `<actual parent>-<other project bot>-<short suffix>`. The second identity is not useful as
/// the bot's display name. This only formats the nickname; it does not change herdr names.
pub fn short_child_name(project_label: &str, name: &str) -> String {
    const HERDR_NAME_MAX: usize = 24;
    const BOT_ID_TAIL: usize = 6;

    let mut slug = label_slug(project_label);
    let room = HERDR_NAME_MAX.saturating_sub(BOT_ID_TAIL + 1);
    if slug.len() > room {
        slug.truncate(room);
        slug = slug.trim_end_matches('-').to_string();
    }
    if slug.is_empty() {
        slug = "b".to_string();
    }
    let prefix = format!("{slug}-");

    let mut short = name;
    while let Some(after_slug) = short.strip_prefix(&prefix) {
        let Some(id_tail) = after_slug.get(..BOT_ID_TAIL) else { break };
        if !id_tail.bytes().all(|c| c.is_ascii_alphanumeric()) {
            break;
        }
        let Some(suffix) = after_slug.get(BOT_ID_TAIL + 1..).filter(|_| after_slug.as_bytes().get(BOT_ID_TAIL) == Some(&b'-')) else {
            break;
        };
        if !valid_bot_name(suffix) || suffix.len() >= short.len() {
            break;
        }
        short = suffix;
    }
    short.to_string()
}

pub fn valid_identity_name(name: &str) -> bool {
    valid_slug_name(name)
}

pub fn expand_home(value: &str, home: &str) -> String {
    let mut out = if value == "~" {
        home.to_string()
    } else if let Some(rest) = value.strip_prefix("~/") {
        format!("{home}/{rest}")
    } else {
        value.to_string()
    };
    out = out.replace("${HOME}", home);
    let mut res = String::with_capacity(out.len());
    let bytes: Vec<char> = out.chars().collect();
    let mut i = 0;
    while i < bytes.len() {
        if bytes[i] == '$' && bytes[i + 1..].starts_with(&['H', 'O', 'M', 'E']) {
            let after = bytes.get(i + 5);
            let boundary = match after {
                None => true,
                Some(c) => !(c.is_ascii_alphanumeric() || *c == '_'),
            };
            if boundary {
                res.push_str(home);
                i += 5;
                continue;
            }
        }
        res.push(bytes[i]);
        i += 1;
    }
    res
}

/// `ssh` 目標與 `herdr_session` 的形狀檢查（API 與手改 `config.toml` 共用）。`ssh` 原樣成為 `ssh <opts> <目標> …` 的一個 argv：
/// 開頭是 `-` 會被 ssh 當成選項（`-oProxyCommand=…` 在本機執行命令），空白／控制字元永遠不是合法的主機目標。
/// `herdr_session` 會被拼進遠端的 session 路徑、launchd label 與 plist，限制在 herdr session 名字該有的字元。
/// 呼叫端先 trim。
pub fn host_target_problem(ssh: &str, session: &str) -> Option<String> {
    let host_part = ssh.rsplit_once('@').map_or(ssh, |(_, h)| h);
    if ssh.is_empty() || ssh.starts_with('-') || host_part.starts_with('-') || ssh.chars().any(|c| c.is_whitespace() || c.is_control()) {
        return Some("ssh target must be a host (or user@host / ssh_config alias): no leading `-`, whitespace or control characters".into());
    }
    let first = session.chars().next();
    if session.len() > 64
        || !first.is_some_and(|c| c.is_ascii_alphanumeric())
        || !session.chars().all(|c| c.is_ascii_alphanumeric() || matches!(c, '.' | '_' | '-'))
    {
        return Some("herdr_session must be 1-64 characters of [A-Za-z0-9._-], starting with a letter or digit".into());
    }
    None
}

/// `ssh_opts` 白名單鍵（`-o Key=Value`）。刻意只放連線／驗證／逾時這類：`ProxyCommand`、`LocalCommand`、`KnownHostsCommand`、
/// `Include`、`Match`、`*Forward`、`SetEnv` 都不在內——它們會在**跑 daemon 的這台機器**上執行命令或開通道。
const SSH_OPT_KEYS: &[&str] = &[
    "connecttimeout", "connectionattempts", "stricthostkeychecking", "userknownhostsfile", "globalknownhostsfile", "identityfile",
    "identitiesonly", "serveraliveinterval", "serveralivecountmax", "hostkeyalgorithms", "pubkeyacceptedalgorithms",
    "pubkeyauthentication", "passwordauthentication", "kbdinteractiveauthentication", "compression", "addressfamily", "loglevel",
    "user", "hostkeyalias", "checkhostip", "updatehostkeys", "tcpkeepalive",
];

/// `ssh_opts` 是「原樣附加到每個 ssh 指令」的 argv。放行的形狀只有：`-i <檔>`、`-o Key=Value`／`-oKey=Value`（Key 在白名單內）、`-4`／`-6`／`-q`。
/// 其餘（`-F`、`-J`、`-L`／`-R`、`-p`、裸字串…）一律不收——埠用 `ssh_port`；要跳板請寫進 ssh_config 別名。
/// 值不得以 `-` 開頭、不得含空白以外的控制字元、換行。回 `Some(原因)`。
pub fn ssh_opts_problem(opts: &[String]) -> Option<String> {
    let bad = |why: String| Some(format!("ssh_opts: {why}"));
    let clean = |v: &str| !v.is_empty() && !v.starts_with('-') && !v.chars().any(|c| c.is_control());
    let mut it = opts.iter().map(String::as_str);
    while let Some(a) = it.next() {
        match a {
            "-4" | "-6" | "-q" => {}
            "-i" => match it.next() {
                Some(v) if clean(v) => {}
                _ => return bad("`-i` needs a key file path (not starting with `-`)".into()),
            },
            "-o" => match it.next() {
                Some(kv) => {
                    if let Some(why) = ssh_option_problem(kv) {
                        return bad(why);
                    }
                }
                None => return bad("`-o` needs a Key=Value".into()),
            },
            _ if a.starts_with("-o") && a.len() > 2 => {
                if let Some(why) = ssh_option_problem(&a[2..]) {
                    return bad(why);
                }
            }
            other => return bad(format!("`{}` is not an allowed ssh option (allowed: -i <file>, -o <Key>=<Value>, -4, -6, -q)", other.chars().take(40).collect::<String>())),
        }
    }
    None
}

fn ssh_option_problem(kv: &str) -> Option<String> {
    if kv.chars().any(|c| c.is_control() || (c.is_whitespace() && c != ' ')) {
        return Some("an -o value contains a control character, newline or non-ASCII whitespace".into());
    }
    let (key, value) = match kv.char_indices().find(|(_, c)| *c == '=' || c.is_whitespace()) {
        Some((i, c)) => (&kv[..i], kv[i + c.len_utf8()..].trim()),
        None => (kv, ""),
    };
    if !SSH_OPT_KEYS.contains(&key.to_ascii_lowercase().as_str()) {
        return Some(format!("`-o {}` is not an allowed ssh option key (it could run a command or open a tunnel)", key.chars().take(40).collect::<String>()));
    }
    if value.is_empty() || value.starts_with('-') {
        return Some(format!("`-o {key}` needs a value that does not start with `-`"));
    }
    None
}

pub fn valid_host_name(name: &str) -> bool {
    valid_slug_name(name)
}

/// `std::fs::canonicalize` without the `\\?\` prefix Windows adds.
pub fn canonicalize(path: impl AsRef<Path>) -> std::io::Result<PathBuf> {
    let path = std::fs::canonicalize(path)?;
    #[cfg(windows)]
    let path = windows_fs::strip_verbatim(path);
    Ok(path)
}

pub fn canonical_path(p: &str) -> Result<String> {
    let expanded = if p == "~" {
        dirs::home_dir().ok_or_else(|| anyhow!("no home dir"))?
    } else if let Some(rest) = p.strip_prefix("~/") {
        dirs::home_dir().ok_or_else(|| anyhow!("no home dir"))?.join(rest)
    } else {
        PathBuf::from(p)
    };
    let c = canonicalize(&expanded)
        .with_context(|| format!("project path does not exist: {}", expanded.display()))?;
    Ok(c.to_string_lossy().to_string())
}

/// 專案投影進 SQLite 的 `path`（唯一索引 `projects_host_path_live` 比的就是它）：本機取真實路徑、解不開就照原文；遠端照原文。
pub fn projected_path(host: &str, path: &str) -> String {
    if host == LOCAL_HOST { canonical_path(path).unwrap_or_else(|_| path.to_string()) } else { path.to_string() }
}

/// `ConfigStore` 寫入流程裡「不屬於設定本身」的那幾步：落盤前的投影驗證、與寫入／外部改動的稽核。
/// ConfigStore 只做 parse／atomic write，順序與錯誤處理在它這裡，**內容**由注入的實作決定
/// （`projection::validate`、`config_audit::log_*` 在 `app_ports_p2.rs` 組起來），所以 config 不依賴它們。
///
/// 全是同步方法：投影驗證是純函式、稽核只寫 log，都不碰 DB，也就不在持鎖期間 await 別的東西。
pub trait ConfigChangeHooks: Send + Sync {
    /// 落盤**之前**驗整份 `next` 投影出去會不會被擋（issue #73）；失敗的原因原樣往外傳。
    fn validate_projection(&self, next: &ConfigFile) -> Result<()>;
    /// 重讀時發現檔案內容跟記憶體那份不同＝別人改的（issue #406）。
    fn audit_external_change(&self, at: &'static std::panic::Location<'static>, path: &Path, old: &ConfigFile, new: &ConfigFile);
    /// 重讀時 mtime 變了、內容沒變。
    fn audit_reload_unchanged(&self, at: &'static std::panic::Location<'static>, path: &Path);
    /// daemon 自己寫了檔（`old` 是寫之前記憶體裡的那份）。
    fn audit_write(&self, at: &'static std::panic::Location<'static>, path: &Path, old: &ConfigFile, new: &ConfigFile);
}

#[cfg(any(test, feature = "test-hooks"))]
thread_local! {
    pub static GET_CALLS: std::cell::Cell<usize> = const { std::cell::Cell::new(0) };
}

fn note_get() {
    #[cfg(any(test, feature = "test-hooks"))]
    GET_CALLS.with(|c| c.set(c.get() + 1));
}

/// 寫之前發現磁碟被手改，這次沒寫（#1647）：呼叫端可以原樣重送，不是上游壞掉。API 層據此回 409（`config_written:false`）。
#[derive(Debug, Clone, Copy)]
pub struct ConfigChangedOnDisk;

impl std::fmt::Display for ConfigChangedOnDisk {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("config.toml changed on disk while it was being updated; nothing was written, retry the change")
    }
}

impl std::error::Error for ConfigChangedOnDisk {}

pub struct ConfigStore {
    pub path: PathBuf,
    inner: tokio::sync::Mutex<Loaded>,
    hooks: std::sync::Arc<dyn ConfigChangeHooks>,
}

/// 一次已經落盤的設定更新，失敗時交給 [`ConfigStore::undo_at`]。`text`／`written`＝寫入前後的全文；沒寫檔時 `written` 是 `None`。
pub struct ConfigChange {
    before: Box<ConfigFile>,
    next: Box<ConfigFile>,
    text: Option<String>,
    written: Option<String>,
}

impl ConfigChange {
    pub fn next(&self) -> &ConfigFile {
        &self.next
    }
}

struct Loaded {
    cfg: ConfigFile,
    mtime: Option<SystemTime>,
    hot_fingerprint: Option<[u8; 32]>,
    hot_read_error: Option<(Option<SystemTime>, String)>,
}

impl ConfigStore {
    /// 帶著注入的 [`ConfigChangeHooks`] 載入。daemon 一律走 `projection::app_ports_p2::load_config(path)`（掛 daemon 自己的投影驗證與稽核）。
    pub async fn load_with_hooks(path: PathBuf, hooks: std::sync::Arc<dyn ConfigChangeHooks>) -> Result<Self> {
        if let Some(dir) = path.parent() {
            std::fs::create_dir_all(dir).ok();
        }
        let (cfg, mtime, hot_fingerprint) = read_file(&path)?;
        Ok(Self {
            path,
            inner: tokio::sync::Mutex::new(Loaded { cfg, mtime, hot_fingerprint: Some(hot_fingerprint), hot_read_error: None }),
            hooks,
        })
    }

    pub async fn get(&self) -> ConfigFile {
        note_get();
        self.inner.lock().await.cfg.clone()
    }

    /// `[build]` 的最新值。`max_concurrent`／`cargo_jobs`／`lease_ttl_secs` 沒有任何 API 寫得進去，唯一的設定方式就是手改
    /// `config.toml`；而 [`Self::get`] 回的是記憶體那份，手改要等重啟、或下一次不相干的 API 寫入順手重讀才進得來——什麼時候生效
    /// 沒有人說得準。build scheduler 每次拿名額／續約／看狀態都走這支：檔案內容變了就重讀，**只**換 `[build]` 那一段
    /// （其他段要連著 TOML→SQLite 投影一起處理，仍然只在啟動與 [`Self::update`] 時載入）。檔案讀不了或解析失敗（半寫、打錯字）
    /// 就保留記憶體裡原本的值並記一次 WARN（同一份壞內容不重複報）。
    pub async fn build_fresh(&self) -> BuildCfg {
        let mut g = self.inner.lock().await;
        self.refresh_hot_sections(&mut g);
        g.cfg.build.clone()
    }

    /// `[agents]` 的最新值（bot 啟動時讀指示檔的設定）。跟 [`Self::build_fresh`] 同一條規矩：內容變了就重讀、只換 `[agents]`，
    /// 手改 `config.toml` 的 `[agents.projects]` 不必重啟 daemon（SPEC §6.5i：改完重啟 bot 就生效）。
    pub async fn agents_fresh(&self) -> AgentsCfg {
        let mut g = self.inner.lock().await;
        self.refresh_hot_sections(&mut g);
        g.cfg.agents.clone()
    }

    /// 翻譯與 Claude API 用途的設定（熱重載）：`[claude_api]` 的 `enabled`／`uses`／`groups`，以及 `[changelog_translate]` 的
    /// `enabled`／`model`／`effort`／`max_per_hour`，都是改完 config.toml 就生效，不必重啟 daemon。其餘欄位（key 檔、endpoint、
    /// timeout 等）照舊只在啟動與 [`Self::update`] 時載入。
    pub async fn claude_fresh(&self) -> ConfigFile {
        let mut g = self.inner.lock().await;
        self.refresh_hot_sections(&mut g);
        g.cfg.clone()
    }

    /// `[quota]` 的最新值（熱重載）。
    pub async fn quota_fresh(&self) -> QuotaCfg {
        let mut g = self.inner.lock().await;
        self.refresh_hot_sections(&mut g);
        g.cfg.quota.clone()
    }

    /// `[updates]` 的最新值（CLI 自動更新設定）。
    pub async fn updates_fresh(&self) -> UpdatesCfg {
        let mut g = self.inner.lock().await;
        self.refresh_hot_sections(&mut g);
        g.cfg.updates.clone()
    }

    /// 檔案內容變了就重讀一次，只換可以熱換的區段（`[build]`、`[agents]`、`[updates]`）。mtime 只用來判斷讀取錯誤是否改變；
    /// 內容指紋也會偵測相同 mtime 的原子替換，以及壞檔在相同 mtime 下被修好。
    fn refresh_hot_sections(&self, g: &mut Loaded) {
        let mtime = std::fs::metadata(&self.path).ok().and_then(|m| m.modified().ok());
        if mtime.is_none() {
            return;
        }
        let text = match std::fs::read_to_string(&self.path) {
            Ok(text) => {
                g.hot_read_error = None;
                text
            }
            Err(e) => {
                let error = format!("{e:#}");
                let changed = g.hot_read_error.as_ref().is_none_or(|(old_mtime, old_error)| *old_mtime != mtime || old_error != &error);
                if changed {
                    tracing::warn!(path = %self.path.display(), error = %error, "config.toml changed on disk but could not be read; keeping the in-memory [build]/[agents]");
                }
                g.hot_read_error = Some((mtime, error));
                return;
            }
        };
        let fingerprint = config_fingerprint(&text);
        if g.hot_fingerprint == Some(fingerprint) {
            g.mtime = mtime;
            return;
        }
        g.hot_fingerprint = Some(fingerprint);
        g.mtime = mtime;
        if text.trim().is_empty() {
            tracing::warn!(path = %self.path.display(), "config.toml changed on disk but is blank; keeping the in-memory [build]/[agents]");
            return;
        }
        match parse_config(&text).map(|(cfg, _)| cfg) {
            Ok(cfg) => {
                if cfg.build != g.cfg.build {
                    tracing::info!(path = %self.path.display(), before = ?g.cfg.build, after = ?cfg.build, "config.toml [build] changed on disk; using the new values");
                    g.cfg.build = cfg.build;
                }
                if cfg.agents != g.cfg.agents {
                    tracing::info!(path = %self.path.display(), "config.toml [agents] changed on disk; using the new values");
                    g.cfg.agents = cfg.agents;
                }
                if cfg.updates != g.cfg.updates {
                    tracing::info!(path = %self.path.display(), "config.toml [updates] changed on disk; using the new values");
                    g.cfg.updates = cfg.updates;
                }
                if cfg.quota != g.cfg.quota {
                    tracing::info!(path = %self.path.display(), "config.toml [quota] changed on disk; using the new values");
                    g.cfg.quota = cfg.quota;
                }
                if cfg.openai_api != g.cfg.openai_api {
                    tracing::info!(path = %self.path.display(), "config.toml [openai_api] changed on disk; using the new values");
                    g.cfg.openai_api = cfg.openai_api;
                }
                let claude_changed = cfg.claude_api.enabled != g.cfg.claude_api.enabled
                    || cfg.claude_api.uses != g.cfg.claude_api.uses
                    || cfg.claude_api.groups != g.cfg.claude_api.groups
                    || (cfg.changelog_translate.enabled, &cfg.changelog_translate.model, &cfg.changelog_translate.effort, cfg.changelog_translate.max_per_hour)
                        != (g.cfg.changelog_translate.enabled, &g.cfg.changelog_translate.model, &g.cfg.changelog_translate.effort, g.cfg.changelog_translate.max_per_hour);
                if claude_changed {
                    tracing::info!(path = %self.path.display(), "config.toml [claude_api] uses/groups or [changelog_translate] changed on disk; using the new values");
                    g.cfg.claude_api.enabled = cfg.claude_api.enabled;
                    g.cfg.claude_api.uses = cfg.claude_api.uses;
                    g.cfg.claude_api.groups = cfg.claude_api.groups;
                    g.cfg.changelog_translate.enabled = cfg.changelog_translate.enabled;
                    g.cfg.changelog_translate.model = cfg.changelog_translate.model;
                    g.cfg.changelog_translate.effort = cfg.changelog_translate.effort;
                    g.cfg.changelog_translate.max_per_hour = cfg.changelog_translate.max_per_hour;
                }
            }
            Err(e) => tracing::warn!(path = %self.path.display(), error = %format!("{e:#}"), "config.toml changed on disk but could not be parsed; keeping the in-memory [build]/[agents]"),
        }
    }

    /// `#[track_caller]`：寫入／重讀的 log 要記是哪一段程式叫的（issue #406）。async fn 不能掛
    /// track_caller，所以是回 future 的一般函式，呼叫端照樣 `.await`。
    #[track_caller]
    pub fn update<'a, F, T>(&'a self, f: F) -> impl std::future::Future<Output = Result<T>> + 'a
    where
        F: FnOnce(&mut ConfigFile) -> Result<T> + 'a,
        T: 'a,
    {
        let at = std::panic::Location::caller();
        async move { self.update_guarded_at(at, f, |_next| Ok(())).await }
    }

    /// 跟 [`Self::update`] 一樣的「重讀 → 套用 → 驗證 → 寫入」，多一道 `guard`：驗證過的 `next`
    /// 落盤之前再跑一次額外檢查，驗不過一樣直接回錯誤、檔案一個字都不動（issue #73 reopen）。
    ///
    /// 給需要 DB 才判得出來的規則用（`projection::update_and_project` 的大量軟刪閘門）：那類檢查得先在
    /// 呼叫端把 DB 快照查出來，再用同步的 `guard` 帶進來比對——`update_guarded_at` 本身不碰 DB，也不知道
    /// 什麼時候該問誰，只負責「套用與驗證都過了才寫檔」這個順序不能亂。
    ///
    /// `at`＝要記進 log 的呼叫位置（`projection` 的公開函式把自己的呼叫端傳下來，issue #406）。
    pub async fn update_guarded_at<F, T, G>(&self, at: &'static std::panic::Location<'static>, f: F, guard: G) -> Result<T>
    where
        F: FnOnce(&mut ConfigFile) -> Result<T>,
        G: FnOnce(&ConfigFile) -> Result<()>,
    {
        Ok(self.change_at(at, f, guard).await?.1)
    }

    /// 同 [`Self::update_guarded_at`]，另回這次的 [`ConfigChange`]。
    pub async fn change_at<F, T, G>(&self, at: &'static std::panic::Location<'static>, f: F, guard: G) -> Result<(ConfigChange, T)>
    where
        F: FnOnce(&mut ConfigFile) -> Result<T>,
        G: FnOnce(&ConfigFile) -> Result<()>,
    {
        self.update_guarded_inner(at, f, guard, None).await
    }

    /// 撤銷一次落盤。磁碟仍是這次寫出的全文就還原寫入前的全文；期間有別人寫過，只逐鍵撤銷這次的編輯（被移除的專案與 bot 從
    /// 寫入前的全文取回整段），合不起來就回錯、保留磁碟內容。仍允許還原這次原本要修復的舊語意錯誤。
    pub async fn undo_at(&self, at: &'static std::panic::Location<'static>, change: ConfigChange) -> Result<()> {
        let Some(written) = &change.written else { return Ok(()) };
        {
            let mut g = self.inner.lock().await;
            let target = resolve_write_target(&self.path)?;
            let restored = match &change.text {
                Some(text) => write_text(&target, text, Some(written))?,
                None => remove_if_expected(&target, written)?,
            };
            if restored {
                g.cfg = (*change.before).clone();
                g.mtime = std::fs::metadata(&self.path).ok().and_then(|m| m.modified().ok());
                g.hot_fingerprint = change.text.as_deref().map(config_fingerprint);
                g.hot_read_error = None;
                self.hooks.audit_write(at, &self.path, &change.next, &g.cfg);
                return Ok(());
            }
        }
        let Some(text) = &change.text else {
            anyhow::bail!("config.toml changed after this change created it; keeping the file as it is");
        };
        self.update_guarded_inner(at, |cfg| {
            let mut latest = toml::Table::try_from(&*cfg)?;
            config_undo::undo_table(&mut latest, &toml::Table::try_from(&*change.before)?, &toml::Table::try_from(&*change.next)?, "")?;
            let merged: ConfigFile = latest.try_into()?;
            config_undo::ensure_no_new_duplicates(&merged, cfg, &change.before)?;
            *cfg = merged;
            Ok(())
        }, |_| Ok(()), Some(text)).await?;
        Ok(())
    }

    /// `undo_from`＝撤銷時寫入前的全文：不做投影驗證，插回的列從它取原始節點。
    async fn update_guarded_inner<F, T, G>(
        &self,
        at: &'static std::panic::Location<'static>,
        f: F,
        guard: G,
        undo_from: Option<&str>,
    ) -> Result<(ConfigChange, T)>
    where
        F: FnOnce(&mut ConfigFile) -> Result<T>,
        G: FnOnce(&ConfigFile) -> Result<()>,
    {
        let mut g = self.inner.lock().await;
        let mut base: Option<String> = None;
        if self.path.exists() {
            let on_disk = std::fs::read_to_string(&self.path)
                .context("config.toml changed on disk and could not be re-read")?;
            base = Some(on_disk.clone());
            #[cfg(test)]
            AFTER_DISK_READ.with(|hook| {
                if let Some(hook) = hook.borrow().as_ref() {
                    hook(&self.path);
                }
            });
            if on_disk.trim().is_empty() {
                anyhow::bail!("config.toml changed on disk but is blank; keeping the in-memory config");
            }
            let (cfg, hot_fingerprint) = parse_file_text(&self.path, &on_disk)
                .context("config.toml changed on disk and could not be re-read")?;
            let mtime = std::fs::metadata(&self.path).ok().and_then(|m| m.modified().ok());
            if cfg != g.cfg {
                self.hooks.audit_external_change(at, &self.path, &g.cfg, &cfg);
            } else if mtime != g.mtime {
                self.hooks.audit_reload_unchanged(at, &self.path);
            }
            g.cfg = cfg;
            g.mtime = mtime;
            g.hot_fingerprint = Some(hot_fingerprint);
            g.hot_read_error = None;
        }
        let mut next = g.cfg.clone();
        let out = f(&mut next)?;
        if undo_from.is_none() {
            self.hooks.validate_projection(&next)?;
        }
        guard(&next)?;
        let before = Box::new(g.cfg.clone());
        let mut written = None;
        if next != g.cfg {
            if std::fs::read_to_string(&self.path).ok() != base {
                return Err(anyhow::Error::new(ConfigChangedOnDisk));
            }
            let text = write_resolved(&resolve_write_target(&self.path)?, base.as_deref(), &next, undo_from)?;
            g.mtime = std::fs::metadata(&self.path).ok().and_then(|m| m.modified().ok());
            g.hot_fingerprint = Some(config_fingerprint(&text));
            g.hot_read_error = None;
            self.hooks.audit_write(at, &self.path, &g.cfg, &next);
            written = Some(text);
        }
        g.cfg = next.clone();
        Ok((ConfigChange { before, next: Box::new(next), text: base, written }, out))
    }
}

mod config_undo;

/// Unknown keys warn, not error: an older daemon must start on a newer file, but typos must not vanish silently.
fn parse_config(text: &str) -> Result<(ConfigFile, Vec<String>)> {
    let mut ignored = Vec::new();
    let cfg = serde_ignored::deserialize(toml::Deserializer::new(text), |path| {
        ignored.push(path.to_string());
    })?;
    Ok((cfg, ignored))
}

/// daemon 自己以前寫進 config.toml、後來移除的鍵（舊檔裡還留著）：照樣忽略，但不是「打錯字或新版欄位」，不必每次開機都警告。
/// bot 層級的 `instruction_files`（2026-10-02 移除，見 `api.rs` 的 `a_leftover_instruction_files_key_in_config_toml_is_ignored`）、
/// 專案層級的 `executor_grants`（2026-11-06 改成 `specialist_dispatch` 開關）、`executor_pool`（2026-11-06 退役）。
/// bot 層級的 `pool_entry`（2026-11-06 隨執行者池退役）。
fn is_retired_key(path: &str) -> bool {
    let parts: Vec<&str> = path.split('.').collect();
    matches!(parts.as_slice(), ["projects", i, "bots", j, "instruction_files"] if i.parse::<usize>().is_ok() && j.parse::<usize>().is_ok())
        || matches!(parts.as_slice(), ["projects", i, "executor_grants", ..] if i.parse::<usize>().is_ok())
        || matches!(parts.as_slice(), ["projects", i, "executor_pool", ..] if i.parse::<usize>().is_ok())
        || matches!(parts.as_slice(), ["projects", i, "bots", j, "pool_entry"] if i.parse::<usize>().is_ok() && j.parse::<usize>().is_ok())
}

/// `exists()` follows symlinks, so it reports a dangling or looping link as absent even though
/// the directory entry still exists. Refuse to replace that link with a default config.
fn unresolvable_symlink(path: &Path) -> bool {
    !path.exists() && std::fs::symlink_metadata(path).is_ok()
}

fn read_file(path: &Path) -> Result<(ConfigFile, Option<SystemTime>, [u8; 32])> {
    if unresolvable_symlink(path) {
        anyhow::bail!("{} 是解析不了的 symlink：拒絕用預設設定蓋掉它（先把連結的目標放回來）", path.display());
    }
    if !path.exists() {
        let cfg = ConfigFile::default();
        write_atomic(path, &cfg)?;
        let mtime = std::fs::metadata(path).ok().and_then(|m| m.modified().ok());
        let text = std::fs::read_to_string(path).with_context(|| format!("read {} after creating it", path.display()))?;
        return Ok((cfg, mtime, config_fingerprint(&text)));
    }
    let text = std::fs::read_to_string(path).with_context(|| format!("read {}", path.display()))?;
    let (cfg, fingerprint) = parse_file_text(path, &text)?;
    let mtime = std::fs::metadata(path).ok().and_then(|m| m.modified().ok());
    Ok((cfg, mtime, fingerprint))
}

/// Parse an already-read config file; callers can validate and parse the same snapshot.
fn parse_file_text(path: &Path, text: &str) -> Result<(ConfigFile, [u8; 32])> {
    let (cfg, unknown) = parse_config(text).with_context(|| format!("parse {}", path.display()))?;
    for key in unknown.into_iter().filter(|k| !is_retired_key(k)) {
        tracing::warn!("{}: unknown key `{key}` is ignored (typo? or a newer daemon's field)", path.display());
    }
    warn_host_baseline_once(&cfg);
    Ok((cfg, config_fingerprint(text)))
}

fn config_fingerprint(text: &str) -> [u8; 32] {
    Sha256::digest(text.as_bytes()).into()
}

/// 寫回 `config.toml`：只改動被改的值，使用者手寫的註解、排版與（打錯字或新版才有的）未知鍵都留著（[`render_preserving`]）。
/// 檔案還不存在，或舊內容不是合法 TOML（沒辦法保留什麼），才整份重新序列化。
///
/// 寫的是 `path` **解開 symlink 之後**的那個檔（issue #506 的鄰居 #507）：`startup::normalize_config_file`
/// 刻意不 canonicalize 檔名那一段，因為 `config.toml` 常是指到 dotfiles 的 symlink，而資料目錄要留在
/// 連結所在的目錄。但 `rename(2)` 換掉的是連結本身，所以照著 `path` 寫等於第一次寫入就把連結吃掉：
/// 連結變成一般檔、dotfiles 那一份停在舊內容，而 `git status` 什麼都看不出來。
/// 暫存檔跟著搬到目標所在目錄，順便讓「目標在另一個檔案系統」不會 rename EXDEV。
///
/// 持久性：暫存檔 `fsync` 之後才 `rename`，再 `fsync` 所在目錄——否則寫到一半斷電／被砍，rename 先落地、內容還在快取裡，
/// 重開機看到的是一個空檔，而 daemon 看到空 config 會把它當成全新安裝。權限：暫存檔一開始就是 0600（不是先照 umask 寫出
/// 0644 的內容、再 chmod），再套上原檔的 mode；原檔不存在（第一次寫預設設定）就維持 0600。
pub fn write_atomic(path: &Path, cfg: &ConfigFile) -> Result<()> {
    let target = resolve_write_target(path)?;
    let base = std::fs::read_to_string(&target).ok();
    write_resolved(&target, base.as_deref(), cfg, None).map(|_| ())
}

fn resolve_write_target(path: &Path) -> Result<PathBuf> {
    match canonicalize(path) {
        Ok(target) => Ok(target),
        Err(_) if unresolvable_symlink(path) => {
            anyhow::bail!("{} 是解析不了的 symlink：拒絕用預設設定蓋掉它（先把連結的目標放回來）", path.display());
        }
        Err(_) => Ok(path.to_path_buf()),
    }
}

/// 合併的底稿 `base` 是呼叫端剛讀到的那一份（`None`＝讀的時候檔案還不存在），寫的時候不再重讀，否則讀與寫之間的手改會被
/// 合併時換回舊值（#1612）。回寫出去的全文。
fn write_resolved(target: &Path, base: Option<&str>, cfg: &ConfigFile, undo_from: Option<&str>) -> Result<String> {
    let text = match base {
        Some(old) => render_preserving(old, cfg, undo_from)?,
        None => toml::to_string_pretty(cfg)?,
    };
    write_text(target, &text, None)?;
    Ok(text)
}

/// `expected`＝只有磁碟內容仍是它才換掉；在暫存檔備妥之後、`rename` 之前比對，不符就不寫、回 `false`。
#[cfg(unix)]
fn write_text(target: &Path, text: &str, expected: Option<&str>) -> Result<bool> {
    use std::io::Write as _;
    let nonce = SystemTime::now().duration_since(UNIX_EPOCH).unwrap_or_default().as_nanos();
    let tmp = target.with_extension(format!("toml.{}.{}.tmp", std::process::id(), nonce));
    let result = (|| -> Result<bool> {
        let mut opts = std::fs::OpenOptions::new();
        opts.write(true).create_new(true);
        #[cfg(unix)]
        {
            use std::os::unix::fs::OpenOptionsExt as _;
            opts.mode(0o600);
        }
        let mut f = opts.open(&tmp)?;
        f.write_all(text.as_bytes())?;
        if let Ok(md) = std::fs::metadata(target) {
            let _ = f.set_permissions(md.permissions());
        }
        f.sync_all()?;
        drop(f);
        #[cfg(test)]
        BEFORE_RENAME.with(|hook| {
            if let Some(hook) = hook.borrow_mut().take() {
                hook(target);
            }
        });
        if !still_expected(target, expected) {
            return Ok(false);
        }
        std::fs::rename(&tmp, target)?;
        if let Some(dir) = target.parent() {
            if let Ok(d) = std::fs::File::open(dir) {
                let _ = d.sync_all();
            }
        }
        Ok(true)
    })();
    if !matches!(result, Ok(true)) {
        let _ = std::fs::remove_file(&tmp);
    }
    result
}

fn still_expected(target: &Path, expected: Option<&str>) -> bool {
    expected.is_none_or(|want| std::fs::read_to_string(target).is_ok_and(|now| now == want))
}

fn remove_if_expected(target: &Path, expected: &str) -> Result<bool> {
    if !still_expected(target, Some(expected)) {
        return Ok(false);
    }
    std::fs::remove_file(target)?;
    Ok(true)
}

/// 把 `next` 套進 `old_text`（使用者的檔）：以舊文件為底就地改，所以註解、空行、排版、鍵的順序都留著。
///
/// - 兩邊都有的值：一樣就不碰（連引號風格都保留），不一樣才換掉並保留前後的註解；
/// - `next` 有、舊檔沒有：加在該表格尾端；`next` 沒有、舊檔有：拿掉——**除非**它是未知鍵（`parse_config` 報告的、結構不認得的鍵：
///   打錯字或新版 daemon 的欄位），那種原樣留著。因為 `skip_serializing_if` 而被省略的已知欄位（例如回到預設的 `[codex]`）不在未知清單裡，會被拿掉；
/// - `[[projects]]`、`[[projects.bots]]`、`[[hosts]]`、`[[identities]]` 這類陣列表格依 `id`／`name`／`label` 認人而不是靠位置，
///   刪掉或重排一顆 bot 不會讓別顆 bot 的註解與未知鍵錯位。
///
/// `undo_from`（撤銷時寫入前的全文）：要插回 `old_text` 裡已經沒有的專案或 bot 時，依 id 取它原本的整段表格當底稿。
///
/// 保險：合併後的文字必須重新解析成**完全等於** `next`，否則退回整份重新序列化（不留半吊子的檔）。
fn render_preserving(old_text: &str, next: &ConfigFile, undo_from: Option<&str>) -> Result<String> {
    let plain = toml::to_string_pretty(next)?;
    let Ok(mut doc) = old_text.parse::<toml_edit::DocumentMut>() else { return Ok(plain) };
    let want: toml_edit::DocumentMut = plain.parse().context("re-serialized config is not valid TOML")?;
    let keep = Keep { removed: undo_from.map(removed_rows).unwrap_or_default(), ..Keep::unknown_in(old_text) };
    merge_table(doc.as_table_mut(), want.as_table(), "", &keep);
    let merged = doc.to_string();
    match parse_config(&merged) {
        Ok((cfg, _)) if cfg == *next => Ok(merged),
        _ => {
            tracing::warn!("config.toml: could not apply the change in place; rewrote the whole file (comments and unknown keys are lost)");
            Ok(plain)
        }
    }
}

#[derive(Default)]
struct Keep {
    unknown: std::collections::HashSet<String>,
    removed: std::collections::HashMap<(&'static str, String), RemovedRow>,
}

struct RemovedRow {
    table: toml_edit::Table,
    path: String,
    keep: std::rc::Rc<Keep>,
}

impl Keep {
    fn unknown_in(text: &str) -> Self {
        Self { unknown: parse_config(text).map(|(_, u)| u.into_iter().collect()).unwrap_or_default(), ..Default::default() }
    }
}

fn removed_rows(text: &str) -> std::collections::HashMap<(&'static str, String), RemovedRow> {
    let keep = std::rc::Rc::new(Keep::unknown_in(text));
    let mut rows = std::collections::HashMap::new();
    let Ok(doc) = text.parse::<toml_edit::DocumentMut>() else { return rows };
    let mut add = |kind: &'static str, path: &str, table: &toml_edit::Table| {
        if let Some(id) = table.get("id").and_then(|id| id.as_str()) {
            rows.insert((kind, id.to_string()), RemovedRow { table: rebuilt_table(table), path: path.to_string(), keep: keep.clone() });
        }
    };
    let array = |item: Option<&toml_edit::Item>| item.and_then(|i| i.as_array_of_tables()).cloned().unwrap_or_default();
    for (i, project) in array(doc.get("projects")).iter().enumerate() {
        add("projects", &format!("projects.{i}"), project);
        for (j, bot) in array(project.get("bots")).iter().enumerate() {
            add("bots", &format!("projects.{i}.bots.{j}"), bot);
        }
    }
    rows
}

fn join_path(prefix: &str, key: &str) -> String {
    if prefix.is_empty() { key.to_string() } else { format!("{prefix}.{key}") }
}

fn merge_table(old: &mut toml_edit::Table, new: &toml_edit::Table, path: &str, keep: &Keep) {
    let stale: Vec<String> = old
        .iter()
        .map(|(k, _)| k.to_string())
        .filter(|k| !new.contains_key(k) && !keep.unknown.contains(&join_path(path, k)))
        .collect();
    for k in stale {
        old.remove(&k);
    }
    for (k, n) in new.iter() {
        let p = join_path(path, k);
        match old.get_mut(k) {
            Some(o) => merge_item(o, n, &p, keep),
            None => {
                old.insert(k, inserted(n, &p, keep));
            }
        }
    }
}

fn merge_item(old: &mut toml_edit::Item, new: &toml_edit::Item, path: &str, keep: &Keep) {
    use toml_edit::Item;
    match (&mut *old, new) {
        (Item::Table(o), Item::Table(n)) => merge_table(o, n, path, keep),
        (Item::ArrayOfTables(o), Item::ArrayOfTables(n)) => merge_array_of_tables(o, n, path, keep),
        (Item::Value(o), Item::Value(n)) => {
            if !same_value(o, n) {
                let decor = o.decor().clone();
                let mut v = n.clone();
                *v.decor_mut() = decor;
                *o = v;
            }
        }
        _ => {
            *old = inserted(new, path, keep);
        }
    }
}

/// 語意相同就不動它（使用者寫 `'x'` 而序列化器寫 `"x"` 不算改動）；陣列與 inline table 比去掉前後空白的文字。
fn same_value(a: &toml_edit::Value, b: &toml_edit::Value) -> bool {
    use toml_edit::Value::*;
    match (a, b) {
        (String(x), String(y)) => x.value() == y.value(),
        (Integer(x), Integer(y)) => x.value() == y.value(),
        (Boolean(x), Boolean(y)) => x.value() == y.value(),
        (Float(x), Float(y)) => x.value() == y.value(),
        _ => {
            let strip = |v: &toml_edit::Value| {
                let mut v = v.clone();
                *v.decor_mut() = toml_edit::Decor::default();
                v.to_string()
            };
            strip(a) == strip(b)
        }
    }
}

/// 依序試這幾組欄位找舊檔裡的同一個元素：`id`、（`name`＋`host`）、（`label`＋`path`）、`name`、`label`。每組要兩邊都有而且都相等。
fn match_old_element(old: &toml_edit::ArrayOfTables, used: &[bool], new: &toml_edit::Table) -> Option<usize> {
    const KEYS: &[&[&str]] = &[&["id"], &["name", "host"], &["label", "path"], &["name"], &["label"]];
    let field = |t: &toml_edit::Table, k: &str| t.get(k).and_then(|i| i.as_str()).map(str::to_owned);
    for keys in KEYS {
        let want: Option<Vec<String>> = keys.iter().map(|k| field(new, k)).collect();
        let Some(want) = want else { continue };
        for (i, t) in old.iter().enumerate() {
            if used[i] {
                continue;
            }
            let have: Option<Vec<String>> = keys.iter().map(|k| field(t, k)).collect();
            if have.as_ref() == Some(&want) {
                return Some(i);
            }
        }
    }
    None
}

/// 舊檔沒有的項目；陣列表格逐列走 [`merge_array_of_tables`]，撤銷時才找得回每一列的原始節點。
fn inserted(new: &toml_edit::Item, path: &str, keep: &Keep) -> toml_edit::Item {
    let toml_edit::Item::ArrayOfTables(rows) = new else { return without_positions(new) };
    let mut out = toml_edit::ArrayOfTables::new();
    merge_array_of_tables(&mut out, rows, path, keep);
    toml_edit::Item::ArrayOfTables(out)
}

fn merge_array_of_tables(old: &mut toml_edit::ArrayOfTables, new: &toml_edit::ArrayOfTables, path: &str, keep: &Keep) {
    let kind = if path == "projects" { "projects" } else if path.ends_with(".bots") { "bots" } else { "" };
    let id = |t: &toml_edit::Table| t.get("id").and_then(|id| id.as_str()).map(str::to_owned);
    let mut used = vec![false; old.len()];
    let mut merged = toml_edit::ArrayOfTables::new();
    for n in new.iter() {
        if let Some(row) = id(n).filter(|want| !old.iter().any(|t| id(t).as_ref() == Some(want))).and_then(|want| keep.removed.get(&(kind, want))) {
            let mut t = row.table.clone();
            merge_table(&mut t, n, &row.path, &row.keep);
            merged.push(t);
            continue;
        }
        match match_old_element(old, &used, n) {
            Some(i) => {
                used[i] = true;
                let mut t = old.get(i).expect("matched index").clone();
                merge_table(&mut t, n, &format!("{path}.{i}"), keep);
                merged.push(t);
            }
            None => {
                merged.push(rebuilt_table(n));
            }
        }
    }
    *old = merged;
}

/// 從另一份文件複製過來的表格帶著那份文件的顯示順序（`position`），toml_edit 又不給清掉：重建一份沒有 position 的（內容與
/// 表格旗標照舊），才會接在目標的最後面，不會插到別的表格中間。鍵上的註解照帶（撤銷時插回的是使用者原本的表格）。
fn without_positions(item: &toml_edit::Item) -> toml_edit::Item {
    match item {
        toml_edit::Item::Table(t) => toml_edit::Item::Table(rebuilt_table(t)),
        toml_edit::Item::ArrayOfTables(a) => {
            let mut out = toml_edit::ArrayOfTables::new();
            a.iter().for_each(|t| out.push(rebuilt_table(t)));
            toml_edit::Item::ArrayOfTables(out)
        }
        other => other.clone(),
    }
}

fn rebuilt_table(t: &toml_edit::Table) -> toml_edit::Table {
    let mut out = toml_edit::Table::new();
    out.set_implicit(t.is_implicit());
    out.set_dotted(t.is_dotted());
    *out.decor_mut() = t.decor().clone();
    for (k, v) in t.iter() {
        out.insert_formatted(t.key(k).expect("iterated key"), without_positions(v));
    }
    out
}

#[cfg(test)]
mod v40_tests {
    use super::{attach_command, normalize_effort, HostCfg};

    fn host(port: u16) -> HostCfg {
        HostCfg { name: "mac_builder".into(), ssh: "mac_builder@100.64.0.2".into(), ssh_port: port, herdr_session: "agents-manager".into(), ..Default::default() }
    }

    #[test]
    fn attach_commands() {
        assert_eq!(attach_command(None, "am-v40"), "herdr --session am-v40");
        assert_eq!(attach_command(Some(&host(22)), "x"), "herdr --remote mac_builder@100.64.0.2 --session agents-manager");
        assert_eq!(
            attach_command(Some(&host(2222)), "x"),
            "herdr --remote ssh://mac_builder@100.64.0.2:2222 --session agents-manager"
        );
    }

    /// `ssh_port` 的註解寫「只有不是 22 才寫出來」；以前沒有 `skip_serializing_if`，每次寫回 config.toml 都多一行 `ssh_port = 22`。
    #[test]
    fn host_cfg_omits_the_default_ssh_port_when_serialized() {
        let default = toml::to_string_pretty(&host(22)).unwrap();
        assert!(!default.contains("ssh_port"), "預設 22 不寫出來：\n{default}");
        assert_eq!(toml::from_str::<HostCfg>(&default).unwrap().ssh_port, 22, "省略後讀回來仍是 22");
        let custom = toml::to_string_pretty(&host(2222)).unwrap();
        assert!(custom.contains("ssh_port = 2222"), "{custom}");
    }

    #[test]
    fn effort_is_kind_dependent() {
        assert_eq!(normalize_effort("grok", Some(" High ")).unwrap(), Some("high".into()));
        assert_eq!(normalize_effort("grok", Some("xhigh")).unwrap(), Some("xhigh".into()));
        assert!(normalize_effort("grok", Some("max")).is_err());
        assert!(normalize_effort("agy", Some("high")).is_err(), "agy 的 effort 在模型 slug 裡，沒有獨立旗標");
        assert_eq!(normalize_effort("agy", None).unwrap(), None);
        assert_eq!(crate::efforts_for_kind("muse"), ["minimal", "low", "medium", "high", "xhigh", "max"]);
        assert_eq!(normalize_effort("muse", Some("XHigh")).unwrap(), Some("xhigh".into()));
        assert!(normalize_effort("muse", Some("ultra")).is_err() && normalize_effort("muse", Some("none")).is_err());
        assert_eq!(normalize_effort("codex", Some("xhigh")).unwrap(), Some("xhigh".into()));
        assert_eq!(normalize_effort("codex", Some("none")).unwrap(), Some("none".into()));
        assert!(normalize_effort("codex", Some("turbo")).is_err());
        assert_eq!(normalize_effort("claude", Some("High")).unwrap(), Some("high".into()));
        assert_eq!(normalize_effort("claude", Some("max")).unwrap(), Some("max".into()));
        assert!(normalize_effort("claude", Some("none")).is_err());
        assert!(normalize_effort("claude", Some("ultracode")).is_err());
        assert_eq!(normalize_effort("codex", Some("")).unwrap(), None);
        assert_eq!(normalize_effort("codex", None).unwrap(), None);
    }
}

#[cfg(test)]
mod agent_name_tests {
    use super::{agent_name, short_child_name, valid_bot_name};

    #[test]
    fn prefix_plus_id_tail() {
        assert_eq!(agent_name("agents-manager", "01M1S2SQPSYMQ8B1VQ50R963B9"), "agents-manager-r963b9");
        assert_eq!(agent_name("PowerTech Hub", "01M1S2SQPSYMQ8B1VQ50R963B9"), "powertech-hub-r963b9");
        assert_eq!(agent_name("2026 專案!!", "abcdef"), "p2026-abcdef");
        assert_eq!(agent_name("---", "abcdef"), "b-abcdef");
        let n = agent_name("a-very-long-project-label-indeed-and-more", "01M1S2SQPSYMQ8B1VQ50R963B9");
        assert!(n.len() <= 24, "{n}");
        assert!(n.ends_with("-r963b9"));
        assert!(32 - n.len() >= 8, "子 agent 至少留得下 `-` 與 7 字尾碼：{n}");
    }

    #[test]
    fn short_child_name_drops_redundant_project_agent_prefixes() {
        assert_eq!(short_child_name("智選hub", "hub-dgs9j9-dev"), "dev");
        assert_eq!(short_child_name("智選hub", "hub-dgs9j9-sheet"), "sheet");
        assert_eq!(short_child_name("智選hub", "hub-dgs9j9-code-review"), "code-review");
        assert_eq!(short_child_name("智選hub", "hub-dgs9j9-hub-kytpg9-sheet"), "sheet");
        assert_eq!(short_child_name("智選hub", "hub-dgs9j9"), "hub-dgs9j9", "bare bot names are not shortened");
        assert_eq!(short_child_name("智選hub", "feature-sheet"), "feature-sheet", "ordinary nicknames are unchanged");

        let long_label = "a-very-long-project-label-indeed-and-more";
        let prefix = agent_name(long_label, "01M1S2SQPSYMQ8B1VQ50R963B9");
        let suffix = format!("{prefix}-sheet");
        assert_eq!(short_child_name(long_label, &suffix), "sheet", "the generated label slug is truncated to herdr's parent-name budget");
    }

    #[test]
    fn nicknames_are_free_text_without_separators() {
        assert!(valid_bot_name("am-claude"));
        assert!(valid_bot_name("小幫手"));
        assert!(valid_bot_name("Reviewer_2"));
        assert!(!valid_bot_name(""));
        assert!(valid_bot_name("has space"));
        assert!(valid_bot_name("my bot 2"));
        assert!(!valid_bot_name(" lead"));
        assert!(!valid_bot_name("trail "));
        assert!(!valid_bot_name("two  spaces"));
        assert!(!valid_bot_name("tab\there"));
        assert!(!valid_bot_name("new\nline"));
        assert!(!valid_bot_name("esc\u{1b}[31m"), "終端機控制字元會出現在 pane 標題與畫面上");
        assert!(!valid_bot_name("bell\u{7}"));
        assert!(!valid_bot_name("rtl\u{202e}gnp"), "方向控制字元");
        assert!(!valid_bot_name("zero\u{200b}width"));
        assert!(!valid_bot_name(" "));
        assert!(!valid_bot_name("a@b"));
        assert!(!valid_bot_name(&"x".repeat(33)));
    }

    /// 註解寫「方向控制字元」要擋，但 Unicode 的 Bidi_Control 一共七個，以前漏了 U+061C ARABIC LETTER MARK。
    #[test]
    fn nicknames_reject_every_bidi_control_character() {
        for c in ['\u{61c}', '\u{200e}', '\u{200f}', '\u{202a}', '\u{202e}', '\u{2066}', '\u{2069}'] {
            assert!(super::is_invisible_format_char(c), "{c:?} 是 Bidi_Control，名字裡不可以有");
        }
        assert!(!valid_bot_name("rtl\u{61c}gnp"), "U+061C 會把後面的字倒過來顯示");
    }
}

#[cfg(test)]
mod issue38_tests {
    use super::{is_retired_key, parse_config, ConfigFile, ConfigStore};

    const SAMPLE: &str = r#"# top comment
[[projects]]
path = "/tmp"
label = "proj"
id = "01PROJ"

[[projects.bots]]
id = "01BOT"
name = "a"
kind = "claude"
auto_start = true   # typo for autostart
"#;

    fn unknown_keys(text: &str) -> Vec<String> {
        parse_config(text).map(|(_, ignored)| ignored).unwrap_or_default()
    }

    #[test]
    fn unknown_keys_are_reported_with_paths() {
        let keys = unknown_keys(SAMPLE);
        assert_eq!(keys, vec!["projects.0.bots.0.auto_start"]);

        let keys = unknown_keys("[server]\nport = 1\n[[hosts]]\nname = \"m\"\nssh = \"x\"\nherdr-session = \"s\"\n");
        assert!(keys.contains(&"hosts.0.herdr-session".to_string()));
        assert!(keys.contains(&"server.port".to_string()));

        assert!(unknown_keys("[[identities]]\nname = \"i\"\nkind = \"claude\"\n[identities.env]\nFOO = \"1\"\n").is_empty());
        assert!(unknown_keys("").is_empty());
    }

    #[test]
    fn quota_claude_no_five_hour_is_a_known_key() {
        let text = "[quota.claude]\nno_five_hour = [\"cc0\", \"cc1\"]\n[quota.claude.plan_label]\ncc0 = \"Ultra\"\n";
        assert!(unknown_keys(text).is_empty(), "{:?}", unknown_keys(text));
        let (cfg, _) = parse_config(text).unwrap();
        assert_eq!(cfg.quota.claude.no_five_hour, vec!["cc0", "cc1"]);
        assert_eq!(cfg.quota.claude.plan_label.get("cc0").map(String::as_str), Some("Ultra"));
        assert!(!toml::to_string_pretty(&ConfigFile::default()).unwrap().contains("quota"), "沒寫就不出現");
    }

    /// 自己以前寫過、後來移除的鍵不再每次開機警告成「打錯字」；真的打錯字的鍵照舊警告。
    #[test]
    fn a_retired_key_is_not_warned_about_but_a_typo_still_is() {
        let leftover = "[[projects]]\npath = \"/tmp\"\nlabel = \"p\"\nid = \"01P\"\n[[projects.bots]]\nid = \"01B\"\nname = \"a\"\nkind = \"claude\"\ninstruction_files = \"managed-only\"\nauto_start = true\n";
        let keys = unknown_keys(leftover);
        assert!(keys.contains(&"projects.0.bots.0.instruction_files".to_string()), "serde 還是回報它被忽略");
        let warned: Vec<_> = keys.iter().filter(|k| !is_retired_key(k)).collect();
        assert_eq!(warned, ["projects.0.bots.0.auto_start"]);
        assert!(!is_retired_key("projects.0.instruction_files"));
        assert!(!is_retired_key("hosts.0.bots.0.instruction_files"));
    }

    #[test]
    fn unknown_keys_are_still_parsed_leniently() {
        let cfg: ConfigFile = toml::from_str(SAMPLE).unwrap();
        assert!(!cfg.projects[0].bots[0].autostart, "typo'd key must not silently apply");
    }

    #[tokio::test]
    async fn noop_update_leaves_the_file_byte_identical() {
        let dir = super::test_support::scratch_dir("am-config-issue38");
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("config.toml");
        std::fs::write(&path, SAMPLE).unwrap();
        let store = ConfigStore::load(path.clone()).await.unwrap();

        let dirty = store.update(|_cfg| Ok(false)).await.unwrap();
        assert!(!dirty);
        assert_eq!(std::fs::read_to_string(&path).unwrap(), SAMPLE, "comments and typos survive a no-op update");

        store
            .update(|cfg| {
                cfg.projects[0].bots[0].autostart = true;
                Ok(true)
            })
            .await
            .unwrap();
        let text = std::fs::read_to_string(&path).unwrap();
        assert!(text.contains("autostart = true"));
        assert!(text.contains("# top comment"), "{text}");
        assert!(text.contains("auto_start = true   # typo for autostart"), "{text}");
        std::fs::remove_dir_all(&dir).ok();
    }
}

#[cfg(test)]
mod issue28_tests {
    use super::{ConfigFile, ConfigStore};
    use std::path::Path;
    use std::time::Duration;

    fn temp_config() -> (std::path::PathBuf, std::path::PathBuf) {
        let dir = super::test_support::scratch_dir("am-config-issue28");
        std::fs::create_dir_all(&dir).unwrap();
        (dir.clone(), dir.join("config.toml"))
    }

    fn rewrite_externally(path: &Path, text: &str) {
        let before = std::fs::metadata(path).unwrap().modified().unwrap();
        std::fs::write(path, text).unwrap();
        if std::fs::metadata(path).unwrap().modified().unwrap() == before {
            std::thread::sleep(Duration::from_secs(1));
            std::fs::write(path, text).unwrap();
        }
        assert_ne!(std::fs::metadata(path).unwrap().modified().unwrap(), before);
    }

    #[tokio::test]
    async fn update_reloads_external_changes_before_applying_closure() {
        let (dir, path) = temp_config();
        std::fs::write(
            &path,
            r#"[server]
listen = "127.0.0.1:7788"
herdr_session = "initial"

[[projects]]
path = "/tmp/initial"
label = "initial"
"#,
        )
        .unwrap();
        let store = ConfigStore::load(path.clone()).await.unwrap();

        rewrite_externally(
            &path,
            r#"[server]
listen = "127.0.0.1:8899"
herdr_session = "external"

[[projects]]
path = "/tmp/external"
label = "external"
"#,
        );
        store
            .update(|cfg| {
                cfg.server.herdr_session = "closure".to_string();
                Ok(())
            })
            .await
            .unwrap();

        let cfg: ConfigFile = store.get().await;
        assert_eq!(cfg.server.listen, "127.0.0.1:8899");
        assert_eq!(cfg.server.herdr_session, "closure");
        assert_eq!(cfg.projects[0].label, "external");
        assert_eq!(cfg.projects[0].path, "/tmp/external");
        std::fs::remove_dir_all(dir).unwrap();
    }

    #[tokio::test]
    async fn update_preserves_external_bots_even_when_the_file_mtime_did_not_change() {
        let (dir, path) = temp_config();
        std::fs::write(
            &path,
            "[server]\nlisten = '127.0.0.1:7788'\n\n[[projects]]\nid = 'p1'\npath = '/tmp/one'\nlabel = 'one'\nhost = 'local'\n\n[[projects.bots]]\nid = 'b1'\nname = 'one'\nkind = 'claude'\n",
        )
        .unwrap();
        let store = ConfigStore::load(path.clone()).await.unwrap();
        let original_mtime = std::fs::metadata(&path).unwrap().modified().unwrap();

        std::fs::write(
            &path,
            "[server]\nlisten = '127.0.0.1:7788'\n\n[[projects]]\nid = 'p1'\npath = '/tmp/one'\nlabel = 'one'\nhost = 'local'\n\n[[projects.bots]]\nid = 'b1'\nname = 'one'\nkind = 'claude'\n\n[[projects.bots]]\nid = 'b2'\nname = 'build'\nkind = 'claude'\n",
        )
        .unwrap();
        std::fs::OpenOptions::new().write(true).open(&path).unwrap().set_modified(original_mtime).unwrap();
        assert_eq!(std::fs::metadata(&path).unwrap().modified().unwrap(), original_mtime, "fixture models a stale mtime snapshot");

        store
            .update(|cfg| {
                cfg.server.herdr_session = "updated".into();
                Ok(())
            })
            .await
            .unwrap();

        let cfg = store.get().await;
        assert_eq!(cfg.server.herdr_session, "updated");
        assert_eq!(cfg.projects[0].bots.iter().map(|b| b.id.as_deref()).collect::<Vec<_>>(), vec![Some("b1"), Some("b2")]);
        std::fs::remove_dir_all(dir).unwrap();
    }

    #[tokio::test]
    async fn update_reports_external_toml_parse_errors() {
        let (dir, path) = temp_config();
        std::fs::write(&path, "[server]\nlisten = \"127.0.0.1:7788\"\n").unwrap();
        let store = ConfigStore::load(path.clone()).await.unwrap();

        rewrite_externally(&path, "[server\nlisten = \"127.0.0.1:8899\"\n");
        let err = store
            .update(|cfg| {
                cfg.server.herdr_session = "closure".to_string();
                Ok(())
            })
            .await
            .unwrap_err();
        let message = format!("{err:#}");
        assert!(message.contains("config.toml changed on disk and could not be re-read"), "{message}");
        assert!(message.contains("parse "), "{message}");
        assert!(!message.contains("reload required"), "{message}");
        std::fs::remove_dir_all(dir).unwrap();
    }
}

#[cfg(test)]
mod issue507_tests {
    use super::ConfigStore;

    /// issue #507：`~/.config/agents-manager/config.toml` 是指到 dotfiles 的 symlink 是本專案明示支援的
    /// 安裝方式（`startup::normalize_config_file` 的註解與 `a_symlinked_config_file_keeps_the_data_dir_where_the_link_is`），
    /// 但寫回是 `rename` 蓋過連結本身：第一次寫入連結就變成一般檔，dotfiles 那份停在舊內容。
    #[tokio::test]
    async fn writing_through_a_symlinked_config_updates_the_target_and_keeps_the_link() {
        let root = super::test_support::scratch_dir("am-config-symlink");
        let home = root.join("home");
        let dotfiles = root.join("dotfiles");
        std::fs::create_dir_all(&home).unwrap();
        std::fs::create_dir_all(&dotfiles).unwrap();
        let target = dotfiles.join("am.toml");
        std::fs::write(&target, "[server]\nlisten = '127.0.0.1:7788'\nherdr_session = 'before'\n").unwrap();
        let link = home.join("config.toml");
        std::os::unix::fs::symlink(&target, &link).unwrap();

        let store = ConfigStore::load(link.clone()).await.unwrap();
        store
            .update(|cfg| {
                cfg.server.herdr_session = "after".into();
                Ok(())
            })
            .await
            .unwrap();

        assert!(std::fs::symlink_metadata(&link).unwrap().file_type().is_symlink(), "連結被換成一般檔了");
        assert!(std::fs::read_to_string(&target).unwrap().contains("after"), "dotfiles 那份沒被更新");
        for dir in [&home, &dotfiles] {
            let left: Vec<String> = std::fs::read_dir(dir)
                .unwrap()
                .map(|e| e.unwrap().file_name().to_string_lossy().into_owned())
                .filter(|n| n.ends_with(".tmp"))
                .collect();
            assert!(left.is_empty(), "{}: 留下暫存檔 {left:?}", dir.display());
        }
        assert_eq!(ConfigStore::load(link).await.unwrap().get().await.server.herdr_session, "after");
        std::fs::remove_dir_all(&root).ok();
    }

    /// i92b review 的兩條：**相對路徑**的 symlink（`ln -s ../dotfiles/am.toml config.toml`，
    /// 比絕對路徑更常見）要以連結所在的目錄解析；而 `rename` 會把暫存檔的 umask 權限當成新檔的權限，
    /// 所以 chmod 600 過的設定檔不可以在第一次寫入時被悄悄放寬。
    #[tokio::test]
    async fn a_relative_symlink_resolves_beside_the_link_and_keeps_the_targets_mode() {
        use std::os::unix::fs::PermissionsExt;
        let root = super::test_support::scratch_dir("am-config-relsym");
        let home = root.join("home");
        let dotfiles = root.join("dotfiles");
        std::fs::create_dir_all(&home).unwrap();
        std::fs::create_dir_all(&dotfiles).unwrap();
        let target = dotfiles.join("am.toml");
        std::fs::write(&target, "[server]\nlisten = '127.0.0.1:7788'\nherdr_session = 'before'\n").unwrap();
        std::fs::set_permissions(&target, std::fs::Permissions::from_mode(0o600)).unwrap();
        let link = home.join("config.toml");
        std::os::unix::fs::symlink("../dotfiles/am.toml", &link).unwrap();

        let store = ConfigStore::load(link.clone()).await.unwrap();
        store.update(|cfg| { cfg.server.herdr_session = "after".into(); Ok(()) }).await.unwrap();

        assert!(std::fs::symlink_metadata(&link).unwrap().file_type().is_symlink(), "相對連結也不能被吃掉");
        assert_eq!(std::fs::read_link(&link).unwrap(), std::path::Path::new("../dotfiles/am.toml"), "連結內容不變");
        assert!(std::fs::read_to_string(&target).unwrap().contains("after"), "要寫到 ../dotfiles 那份");
        assert_eq!(
            std::fs::metadata(&target).unwrap().permissions().mode() & 0o777,
            0o600,
            "原本 0600 的設定檔不可以被 rename 放寬成 umask 的權限"
        );
        std::fs::remove_dir_all(&root).ok();
    }

    #[tokio::test]
    async fn a_dangling_symlinked_config_is_refused_instead_of_replaced_by_defaults() {
        let root = super::test_support::scratch_dir("am-config-dangling");
        std::fs::create_dir_all(&root).unwrap();
        let link = root.join("config.toml");
        let target = root.join("missing-target.toml");
        std::os::unix::fs::symlink("missing-target.toml", &link).unwrap();

        let error = match ConfigStore::load(link.clone()).await {
            Ok(_) => String::new(),
            Err(error) => format!("{error:#}"),
        };
        assert!(error.contains("symlink"), "應拒絕解析不了的連結：{error}");
        assert!(std::fs::symlink_metadata(&link).unwrap().file_type().is_symlink(), "連結必須保留");
        assert!(!target.exists(), "不能建立連結指向的目標");
    }

    #[tokio::test]
    async fn a_write_through_a_link_whose_target_vanished_fails_and_keeps_the_link() {
        let root = super::test_support::scratch_dir("am-config-vanished");
        std::fs::create_dir_all(&root).unwrap();
        let link = root.join("config.toml");
        let target = root.join("target.toml");
        std::fs::write(&target, "[server]\nlisten = '127.0.0.1:7788'\n").unwrap();
        std::os::unix::fs::symlink("target.toml", &link).unwrap();

        let store = ConfigStore::load(link.clone()).await.unwrap();
        std::fs::remove_file(&target).unwrap();
        let result = store.update(|cfg| {
            cfg.build.cargo_jobs += 1;
            Ok(())
        }).await;

        assert!(result.is_err(), "目標消失後不可把 symlink 換成一般檔");
        assert!(std::fs::symlink_metadata(&link).unwrap().file_type().is_symlink(), "連結必須保留");
        assert!(!target.exists(), "不可重建消失的目標");
    }

    /// 設定檔還不存在時（`read_file` 會寫一份預設）照原路徑建，不因為 canonicalize 失敗就爆掉。
    #[tokio::test]
    async fn a_missing_config_is_still_created_in_place() {
        let dir = super::test_support::scratch_dir("am-config-missing");
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("config.toml");
        let store = ConfigStore::load(path.clone()).await.unwrap();
        assert!(path.exists(), "不存在時要寫出一份預設 config");
        assert!(!std::fs::symlink_metadata(&path).unwrap().file_type().is_symlink());
        store.update(|cfg| { cfg.server.herdr_session = "x".into(); Ok(()) }).await.unwrap();
        assert!(std::fs::read_to_string(&path).unwrap().contains("herdr_session = \"x\""));
        std::fs::remove_dir_all(&dir).ok();
    }
}

#[cfg(test)]
mod supervisor_cfg_tests {
    use super::*;

    /// Refs #504：`notify_max_attempts = 0` 以前照單全收，`due_for` 的 `notify_attempts < max`
    /// 從頭到尾不成立＝沒有人會被叫醒；`responder_max_backoff_secs = 0` 讓重試時間永遠等於「現在」，
    /// 每個 controller tick 重寫一次角色列。跟 `idle_close_secs`／`max_concurrent` 同一條規矩：
    /// 離譜的值不採用，而且在**解析**時就夾好，讀取端抄漏 `.max(1)` 也不會破功。
    #[test]
    fn hostile_supervisor_thresholds_are_clamped_while_parsing() {
        let parse = |text: &str| toml::from_str::<ConfigFile>(text).unwrap().supervisor;

        let d = SupervisorCfg::default();
        assert_eq!(parse("").notify_max_attempts, d.notify_max_attempts, "沒寫就是預設");
        assert_eq!(parse("").responder_max_backoff_secs, d.responder_max_backoff_secs);

        for bad in ["0", "-1", "-999"] {
            let cfg = parse(&format!("[supervisor]\nnotify_max_attempts = {bad}\n"));
            assert_eq!(cfg.notify_max_attempts, MIN_NOTIFY_MAX_ATTEMPTS, "notify_max_attempts = {bad}");
        }
        assert_eq!(parse("[supervisor]\nnotify_max_attempts = 3\n").notify_max_attempts, 3, "合理的值照用");

        for bad in ["0", "1", "9"] {
            let cfg = parse(&format!("[supervisor]\nresponder_max_backoff_secs = {bad}\n"));
            assert_eq!(cfg.responder_max_backoff_secs, MIN_RESPONDER_MAX_BACKOFF_SECS, "responder_max_backoff_secs = {bad}");
        }
        assert_eq!(parse("[supervisor]\nresponder_max_backoff_secs = 600\n").responder_max_backoff_secs, 600);

        let once = parse("[supervisor]\nnotify_max_attempts = 0\nresponder_max_backoff_secs = 0\n");
        let twice = toml::from_str::<ConfigFile>(&toml::to_string_pretty(&ConfigFile {
            supervisor: once.clone(),
            ..Default::default()
        })
        .unwrap())
        .unwrap()
        .supervisor;
        assert_eq!(once, twice);
    }

    /// issue #748：`[codex] instant_interrupt` 預設關；沒寫就不出現在序列化結果裡（不改既有設定檔的長相）。
    #[test]
    fn codex_instant_interrupt_is_off_unless_the_config_turns_it_on() {
        let none: ConfigFile = toml::from_str("").unwrap();
        assert!(!none.codex.instant_interrupt);
        assert!(!toml::to_string_pretty(&none).unwrap().contains("[codex]"));
        let on: ConfigFile = toml::from_str("[codex]\ninstant_interrupt = true\n").unwrap();
        assert!(on.codex.instant_interrupt);
        let back: ConfigFile = toml::from_str(&toml::to_string_pretty(&on).unwrap()).unwrap();
        assert_eq!(on, back);
    }

    #[test]
    fn codex_stop_hook_is_off_unless_explicitly_enabled() {
        let default: ConfigFile = toml::from_str("").unwrap();
        assert!(!default.codex.stop_hook);
        assert!(!toml::to_string_pretty(&default).unwrap().contains("[codex]"));
        let enabled: ConfigFile = toml::from_str("[codex]\nstop_hook = true\n").unwrap();
        assert!(enabled.codex.stop_hook);
        assert!(!enabled.codex.instant_interrupt);
        let roundtrip: ConfigFile = toml::from_str(&toml::to_string_pretty(&enabled).unwrap()).unwrap();
        assert_eq!(roundtrip, enabled);
        let disabled: ConfigFile = toml::from_str("[codex]\nstop_hook = false\n").unwrap();
        assert_eq!(disabled.codex, default.codex);
    }

    /// issue #749 審查：`[codex_history]` 預設關。裝著的 codex 0.159.3 的 app-server 對 `thread/items/list` 回
    /// `-32601 not supported yet`、`thread/turns/list` 回 `thread not loaded`，預設開等於每則 codex prompt 白起一個 app-server
    /// （還會寫 CODEX_HOME、對外跑 `git ls-remote`）卻永遠拿不到證據。要用請在設定檔明寫 `enabled = true`。
    #[test]
    fn agy_context_window_defaults_to_1m_and_clamps_to_the_max() {
        let none: ConfigFile = toml::from_str("").unwrap();
        assert_eq!(none.agy.context_window_tokens, 1_048_576);
        assert!(none.agy.send_now_steer, "插隊送出預設開");
        assert!(!toml::to_string_pretty(&none).unwrap().contains("[agy]"), "沒寫就不出現在序列化結果裡");
        let off: ConfigFile = toml::from_str("[agy]\nsend_now_steer = false\n").unwrap();
        assert!(!off.agy.send_now_steer);
        assert!(toml::to_string_pretty(&off).unwrap().contains("send_now_steer = false"));
        let one_m: ConfigFile = toml::from_str("[agy]\ncontext_window_tokens = 1000000\n").unwrap();
        assert_eq!(one_m.agy.context_window_tokens, 1_000_000);
        let official: ConfigFile = toml::from_str("[agy]\ncontext_window_tokens = 1048576\n").unwrap();
        assert_eq!(official.agy.context_window_tokens, 1_048_576, "官方 1,048,576 要原樣保留");
        let high: ConfigFile = toml::from_str("[agy]\ncontext_window_tokens = 5000000\n").unwrap();
        assert_eq!(high.agy.context_window_tokens, AGY_CONTEXT_WINDOW_MAX, "超過上限改用上限");
        assert_eq!(AGY_CONTEXT_WINDOW_MAX, 2_000_000);
        let zero: ConfigFile = toml::from_str("[agy]\ncontext_window_tokens = 0\n").unwrap();
        assert_eq!(zero.agy.context_window_tokens, AGY_CONTEXT_WINDOW_MIN, "低於下限改用下限");
    }

    #[test]
    fn codex_history_is_off_unless_the_config_turns_it_on() {
        let none: ConfigFile = toml::from_str("").unwrap();
        assert!(!none.codex_history.enabled);
        assert!(!CodexHistoryCfg::default().enabled);
        assert!(!toml::to_string_pretty(&none).unwrap().contains("codex_history"));
        let on: ConfigFile = toml::from_str("[codex_history]\nenabled = true\n").unwrap();
        assert!(on.codex_history.enabled);
        let back: ConfigFile = toml::from_str(&toml::to_string_pretty(&on).unwrap()).unwrap();
        assert_eq!(on, back, "明寫開著要留得住");
        let off: ConfigFile = toml::from_str("[codex_history]\nenabled = false\n").unwrap();
        assert!(!off.codex_history.enabled);
    }

    #[test]
    fn openai_api_is_off_by_default_has_its_own_key_file_and_shares_the_limit_validation() {
        let none: ConfigFile = toml::from_str("").unwrap();
        assert!(!none.openai_api.enabled);
        assert!(!toml::to_string_pretty(&none).unwrap().contains("openai_api"), "沒寫這段，設定檔的長相不變");
        assert_ne!(none.openai_api.key_file, none.claude_api.key_file, "openai 用自己的 key 檔");
        assert_eq!(none.openai_api.api_bot.validated(none.openai_api.enabled), Ok(None));
        let on: ConfigFile = toml::from_str("[openai_api]\nenabled=true\nkey_file='/k/openai'\n[openai_api.api_bot]\nmax_turn_cost_microusd=250000\ntotal_cap_usd=5.0\ntotal_cap_since='2026-11-18T00:00:00Z'\n").unwrap();
        assert!(on.openai_api.enabled);
        assert_eq!(on.openai_api.api_bot.total_cap_usd, Some(5.0));
        let v = on.openai_api.api_bot.validated(true).unwrap().expect("開了就有限制");
        assert_eq!(v.max_turn_cost_microusd, 250_000);
        assert_eq!(openai_api::OpenAiApiBotCfg::default().validated(true).unwrap().expect("開了就有限制").max_turn_cost_microusd, i64::MAX);
        let zero = openai_api::OpenAiApiBotCfg { max_turn_cost_microusd: Some(0), ..openai_api::OpenAiApiBotCfg::default() };
        assert!(zero.validated(true).is_err(), "0 不是不限");
        let mut bad = on.openai_api.api_bot.clone();
        bad.max_api_calls_per_turn = 999;
        assert!(bad.validated(true).is_err());
        let with_claude_only: ConfigFile = toml::from_str("[openai_api.api_bot]\ncompact_at_input_tokens=1\nauto_lower_effort_turn_cost_microusd=5\n").unwrap();
        assert!(!toml::to_string_pretty(&with_claude_only).unwrap().contains("compact_at_input_tokens"));
        let back: ConfigFile = toml::from_str(&toml::to_string_pretty(&on).unwrap()).unwrap();
        assert_eq!(back.openai_api, on.openai_api);
    }

    #[test]
    fn claude_api_is_off_by_default_and_uses_resolve_to_the_latest_models() {
        let none: ConfigFile = toml::from_str("").unwrap();
        assert!(!none.claude_api.enabled);
        assert!(!toml::to_string_pretty(&none).unwrap().contains("claude_api"));
        let d = none.claude_api.use_state("changelog_review").unwrap();
        assert_eq!((d.enabled, d.model.as_str(), d.effort.as_str(), d.max_per_hour), (false, "claude-opus-5-5", "low", 30));
        assert_eq!(none.claude_use_state("changelog_translate").unwrap().model, "claude-haiku-5-5");
        assert_eq!(none.claude_api.use_state("nope"), None);
        assert!(none.claude_api.use_state("message_translate").unwrap().enabled);
        let off: ConfigFile = toml::from_str("[claude_api.uses.message_translate]\nenabled = false\n").unwrap();
        assert!(!off.claude_api.use_state("message_translate").unwrap().enabled);
        assert_eq!(none.claude_api.use_state("message_translate").unwrap().auto, Some(true));
        assert_eq!(none.claude_api.use_state("changelog_review").unwrap().auto, None);
        assert_eq!(none.claude_use_state("changelog_translate").unwrap().auto, None);
        let no_auto: ConfigFile = toml::from_str("[claude_api.uses.message_translate]\nauto = false\n").unwrap();
        assert_eq!(no_auto.claude_api.use_state("message_translate").unwrap().auto, Some(false));
        assert!(no_auto.claude_api.use_state("message_translate").unwrap().enabled, "只寫 auto 不影響啟用預設");
        let back_auto: ConfigFile = toml::from_str(&toml::to_string_pretty(&no_auto).unwrap()).unwrap();
        assert_eq!(no_auto, back_auto);
        assert!(!toml::to_string_pretty(&none).unwrap().contains("auto"), "沒寫就不吐出來");
        let on: ConfigFile = toml::from_str("[claude_api]\nenabled = true\n[claude_api.uses.changelog_review]\nenabled = true\nmodel = \"claude-sonnet-5-5\"\n").unwrap();
        let s = on.claude_api.use_state("changelog_review").unwrap();
        assert_eq!((s.enabled, s.model.as_str()), (true, "claude-sonnet-5-5"));
        let h: ConfigFile = toml::from_str("[claude_api.uses.changelog_review]\nenabled = true\nmodel = \"claude-haiku-5-5\"\nmax_per_hour = 5\n").unwrap();
        let hs = h.claude_api.use_state("changelog_review").unwrap();
        assert_eq!((hs.model.as_str(), hs.effort.as_str(), hs.max_per_hour), ("claude-haiku-5-5", "low", 5));
        let legacy: ConfigFile = toml::from_str("[changelog_translate]\nenabled = true\nkey_file = \"/k/old\"\n").unwrap();
        assert!(legacy.claude_use_state("changelog_translate").unwrap().enabled);
        assert_eq!(legacy.changelog_translate_key_file(), "/k/old");
        assert_eq!(none.changelog_translate_key_file(), none.claude_api.key_file);
        let back: ConfigFile = toml::from_str(&toml::to_string_pretty(&on).unwrap()).unwrap();
        assert_eq!(on, back);
        assert!(claude_model_id_ok("claude-haiku-5-5") && !claude_model_id_ok("gpt-4") && !claude_model_id_ok("claude-x y"));
    }

    #[test]
    fn claude_api_groups_resolve_use_to_group_and_project_legacy_config() {
        let none = ConfigFile::default();
        let a = none.claude_group_state("changelog_analysis").unwrap();
        assert_eq!((a.model.as_str(), a.effort.as_str(), a.enabled), ("claude-opus-5-5", "low", false));
        assert_eq!(none.claude_use_state("changelog_review"), none.claude_use_state("release_triage"));
        let t = none.claude_group_state("translate").unwrap();
        assert_eq!((t.model.as_str(), t.effort.as_str(), t.enabled, t.auto), ("claude-haiku-5-5", "low", true, Some(true)));
        assert!(none.claude_group_state("nope").is_none());
        assert!(CLAUDE_API_MODELS.contains(&"claude-opus-5-5"));
        for d in CLAUDE_API_USES {
            assert!(CLAUDE_API_GROUPS.iter().any(|g| g.id == d.group && g.members.contains(&d.id)), "{}", d.id);
        }
        let old: ConfigFile = toml::from_str("[claude_api.uses.release_triage]\nenabled = true\nmodel = \"claude-sonnet-5-5\"\neffort = \"high\"\nmax_per_hour = 7\n").unwrap();
        let g = old.claude_group_state("changelog_analysis").unwrap();
        assert_eq!((g.enabled, g.model.as_str(), g.effort.as_str(), g.max_per_hour), (true, "claude-sonnet-5-5", "high", 7));
        assert_eq!(old.claude_use_state("release_triage").unwrap().model, "claude-sonnet-5-5");
        assert_eq!(old.claude_use_state("changelog_review").unwrap().model, "claude-opus-5-5", "沒寫的成員用新預設");
        let legacy: ConfigFile = toml::from_str("[changelog_translate]\nenabled = true\nmodel = \"claude-sonnet-5-5\"\n[claude_api.uses.message_translate]\nenabled = false\n").unwrap();
        let lg = legacy.claude_group_state("translate").unwrap();
        assert!(lg.enabled);
        assert_eq!(lg.model, "claude-sonnet-5-5");
        let grouped: ConfigFile = toml::from_str("[claude_api.groups.translate]\nenabled = false\nmodel = \"claude-sonnet-5-5\"\n[claude_api.uses.message_translate]\nenabled = true\n").unwrap();
        for u in ["message_translate", "changelog_translate"] {
            let s = grouped.claude_use_state(u).unwrap();
            assert_eq!((s.enabled, s.model.as_str()), (false, "claude-sonnet-5-5"), "{u}");
        }
        let back: ConfigFile = toml::from_str(&toml::to_string_pretty(&grouped).unwrap()).unwrap();
        assert_eq!(grouped, back);
    }

    #[test]
    fn legacy_changelog_timeout_survives_a_save_of_other_fields() {
        let old = "# mine\n[changelog_translate]\nenabled = true\ntimeout_ms = 8000\n";
        let (mut cfg, _) = parse_config(old).unwrap();
        assert_eq!(cfg.changelog_translate.timeout_ms, Some(8000));
        cfg.changelog_translate.max_per_hour = 7;
        let out = render_preserving(old, &cfg, None).unwrap();
        assert!(out.contains("timeout_ms = 8000"), "{out}");
        assert!(out.contains("max_per_hour = 7"), "{out}");
        assert!(out.contains("# mine"), "{out}");
        assert_eq!(parse_config(&out).unwrap().0, cfg);
    }

    #[test]
    fn changelog_translate_is_off_unless_the_config_turns_it_on() {
        let none: ConfigFile = toml::from_str("").unwrap();
        assert!(!none.changelog_translate.enabled);
        assert_eq!(none.changelog_translate.model, "claude-haiku-5-5");
        assert!(!toml::to_string_pretty(&none).unwrap().contains("changelog_translate"));
        let on: ConfigFile = toml::from_str("[changelog_translate]\nenabled = true\nmodel = \"claude-sonnet-5-5\"\n").unwrap();
        assert!(on.changelog_translate.enabled);
        assert!(on.changelog_translate.auto, "auto defaults on");
        assert_eq!((on.changelog_translate.max_per_hour, on.changelog_translate.max_attempts), (0, 3), "hourly unlimited; failures bounded by default");
        let capped: ConfigFile = toml::from_str("[changelog_translate]\nmax_per_hour = 12\nmax_attempts = 3\nauto = false\n").unwrap();
        assert_eq!((capped.changelog_translate.max_per_hour, capped.changelog_translate.max_attempts, capped.changelog_translate.auto), (12, 3, false));
        let back: ConfigFile = toml::from_str(&toml::to_string_pretty(&capped).unwrap()).unwrap();
        assert_eq!((back.changelog_translate.max_per_hour, back.changelog_translate.max_attempts), (12, 3), "explicit caps survive a save");
        assert_eq!(on.changelog_translate.model, "claude-sonnet-5-5");
        assert_eq!(on.changelog_translate.effort, "low");
        assert_eq!(on.changelog_translate.max_tokens, None);
        let explicit: ConfigFile = toml::from_str("[changelog_translate]\nmax_tokens = 2000\n").unwrap();
        assert_eq!(explicit.changelog_translate.max_tokens, Some(2000), "preserve deprecated key on read");
        let back: ConfigFile = toml::from_str(&toml::to_string_pretty(&on).unwrap()).unwrap();
        assert_eq!(on, back);
    }
}

#[cfg(test)]
mod write_review_tests {
    use super::*;
    use std::os::unix::fs::PermissionsExt as _;
    use std::sync::Arc;

    const HAND_WRITTEN: &str = r#"# 我的設定：手寫的，別洗掉
[server]
listen = "127.0.0.1:7788"   # 只開本機

# 未來版本才有的區段
[future]
knob = 3

[[projects]]
# 主專案
path = "/tmp"
label = "main"
id = "01PROJ"

[[projects.bots]]
id = "01BOTA"
name = "a"
kind = "claude"
secret_note = "keep me"   # 未知鍵

[[projects.bots]]
id = "01BOTB"
name = "b"
kind = "codex"
# b 的註解
model = "gpt-6"
"#;

    const ONE_PROJECT: &str = "[[projects]]\n# 唯一的專案\nid = 'p'\nlabel = 'p'\npath = '/p'\nhost = 'h'\nfuture = 1\n";

    /// 撤銷時別人改過檔案：他的修改留著，被移除的專案與 bot 連註解、未知鍵整段插回原位（那層陣列被清空也一樣）。
    #[tokio::test(flavor = "current_thread")]
    async fn an_undo_after_a_concurrent_edit_puts_back_the_original_tables() {
        type Remove = fn(&mut ConfigFile);
        let cases: [(&str, &str, Remove); 5] = [
            ("第一顆 bot", HAND_WRITTEN, |c| { c.projects[0].bots.remove(0); }),
            ("全部 bot", HAND_WRITTEN, |c| c.projects[0].bots.clear()),
            ("整個專案", HAND_WRITTEN, |c| { c.projects.remove(0); }),
            ("中間的專案", "", |c| { c.projects.remove(1); }),
            ("唯一的專案", ONE_PROJECT, |c| c.projects.clear()),
        ];
        let three = ["a", "b", "c"].map(|id| format!("# 備註 {id}\n[[projects]]  # 標頭\n# 鍵的註解\nid = '{id}'\nlabel = 'same'\npath = '/{id}'  # 行尾\nhost = 'h'\nfuture = '{id}'\n\n[[projects.bots]]\nid = 'bot-{id}'\nname = 'w'\nkind = 'claude'\nnote = '{id}'\n\n")).concat();
        for late in [false, true] {
            for (what, text, remove) in cases {
                let body = if text.is_empty() { &three } else { text }.replace("[server]\n", "");
                let text = format!("[server]\nherdr_session = 'mine'\n{body}");
                let (store, path) = store_with(&text).await;
                let at = std::panic::Location::caller();
                let (change, ()) = store.change_at(at, |c| { remove(c); Ok(()) }, |_| Ok(())).await.unwrap();
                let edit = |p: &Path| std::fs::write(p, std::fs::read_to_string(p).unwrap().replace("'mine'", "'theirs'  # 我改的")).unwrap();
                if late {
                    BEFORE_RENAME.with(|hook| *hook.borrow_mut() = Some(Box::new(edit)));
                } else {
                    edit(&path);
                }
                store.undo_at(at, change).await.unwrap();
                let now = std::fs::read_to_string(&path).unwrap();
                assert!(now.contains("'theirs'  # 我改的"), "{what} late={late}：\n{now}");
                for line in text.lines().filter(|l| !l.trim().is_empty() && !l.contains("'mine'")) {
                    assert_eq!(now.matches(line).count(), text.matches(line).count(), "{what} late={late}：`{line}`\n{now}");
                }
                assert_eq!(store.get().await, parse_config(&text.replace("'mine'", "'theirs'")).unwrap().0, "{what}");
            }
        }
    }

    /// 寫入前檔案不存在：撤銷要把這次寫出來的檔案移掉、記憶體還原成寫入前的樣子。
    #[tokio::test(flavor = "current_thread")]
    async fn undo_of_a_first_write_removes_the_file_it_created() {
        let (store, path) = store_with("[server]\nherdr_session = 'mine'\n").await;
        let before = store.get().await;
        std::fs::remove_file(&path).unwrap();
        let at = std::panic::Location::caller();
        let (change, ()) = store.change_at(at, |c| { c.server.herdr_session = "other".into(); Ok(()) }, |_| Ok(())).await.unwrap();
        assert!(path.exists());
        store.undo_at(at, change).await.unwrap();
        assert!(!path.exists(), "撤銷後檔案應該移除");
        assert_eq!(store.get().await, before);
    }

    /// 寫入前檔案不存在，寫完又被別人改過：撤銷回錯，檔案一個字都不動。
    #[tokio::test(flavor = "current_thread")]
    async fn undo_of_a_first_write_refuses_when_the_file_changed_since() {
        let (store, path) = store_with("[server]\nherdr_session = 'mine'\n").await;
        std::fs::remove_file(&path).unwrap();
        let at = std::panic::Location::caller();
        let (change, ()) = store.change_at(at, |c| { c.server.herdr_session = "other".into(); Ok(()) }, |_| Ok(())).await.unwrap();
        let theirs = "[server]\nherdr_session = 'theirs'\n";
        std::fs::write(&path, theirs).unwrap();
        assert!(store.undo_at(at, change).await.is_err());
        assert_eq!(std::fs::read_to_string(&path).unwrap(), theirs);
    }

    async fn store_with(text: &str) -> (ConfigStore, PathBuf) {
        let dir = super::test_support::scratch_dir("am-config-write-review");
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("config.toml");
        std::fs::write(&path, text).unwrap();
        (ConfigStore::load(path.clone()).await.unwrap(), path)
    }

    #[tokio::test]
    async fn model_mode_defaults_and_persists() {
        let (store, path) = store_with("[agents]\ninstructions_file = \"~/rules.md\"\n").await;
        assert_eq!(store.agents_fresh().await.model_mode, ModelMode::Claude);
        store.update(|c| { c.agents.model_mode = ModelMode::ClaudeCodex; Ok(()) }).await.unwrap();
        let contents = std::fs::read_to_string(path).unwrap();
        assert!(contents.contains("model_mode = \"claude_codex\""));
        assert_eq!(parse_config(&contents).unwrap().0.agents.model_mode, ModelMode::ClaudeCodex);
        assert!(parse_config("[agents]\nmodel_mode = \"unknown\"").is_err());
    }

    /// 寫回只改動被改的值：手寫的註解、未知區段與未知鍵都留著，檔案重讀起來跟記憶體一致。
    #[tokio::test]
    async fn a_write_keeps_hand_written_comments_and_unknown_keys() {
        let (store, path) = store_with(HAND_WRITTEN).await;
        store.update(|c| { c.projects[0].bots[1].model = Some("gpt-6.1-sol".into()); Ok(()) }).await.unwrap();
        let text = std::fs::read_to_string(&path).unwrap();
        for keep in ["# 我的設定：手寫的，別洗掉", "# 只開本機", "# 未來版本才有的區段", "[future]", "knob = 3", "# 主專案", "secret_note = \"keep me\"   # 未知鍵", "# b 的註解"] {
            assert!(text.contains(keep), "lost `{keep}`:\n{text}");
        }
        assert!(text.contains("gpt-6.1-sol") && !text.contains("\"gpt-6\""), "{text}");
        let (reread, _) = parse_config(&text).unwrap();
        assert_eq!(reread, store.get().await);
    }

    /// 刪掉一顆 bot：它那段（含註解、未知鍵）一起走，其他 bot 不受影響；新增的 bot 接在後面。
    #[tokio::test]
    async fn removing_and_adding_bots_only_touches_those_bots() {
        let (store, path) = store_with(HAND_WRITTEN).await;
        store
            .update(|c| {
                c.projects[0].bots.retain(|b| b.id.as_deref() != Some("01BOTA"));
                let mut nb = c.projects[0].bots[0].clone();
                nb.id = Some("01BOTC".into());
                nb.name = "c".into();
                nb.model = None;
                c.projects[0].bots.push(nb);
                Ok(())
            })
            .await
            .unwrap();
        let text = std::fs::read_to_string(&path).unwrap();
        assert!(!text.contains("secret_note"), "被刪的 bot 的未知鍵跟著它走：\n{text}");
        assert!(text.contains("# b 的註解") && text.contains("# 未來版本才有的區段"), "{text}");
        let (reread, _) = parse_config(&text).unwrap();
        assert_eq!(reread.projects[0].bots.iter().map(|b| b.name.as_str()).collect::<Vec<_>>(), ["b", "c"]);
        assert_eq!(reread, store.get().await);
    }

    /// 回到預設而被省略序列化的區段（`skip_serializing_if`）要從檔案裡拿掉，不能因為「保留未知鍵」而殘留。
    #[tokio::test]
    async fn updates_section_round_trips_and_refreshes_hot() {
        let (store, path) = store_with("[updates]\nauto = [\"codex\", \"claude\"]\n").await;
        assert_eq!(store.updates_fresh().await.auto, vec!["codex", "claude"]);
        assert!(store.updates_fresh().await.is_auto("codex"));
        assert!(!store.updates_fresh().await.is_auto("grok"));

        std::fs::write(&path, "[updates]\nauto = [\"grok\"]\n").unwrap();
        assert_eq!(store.updates_fresh().await.auto, vec!["grok"]);
        assert!(store.updates_fresh().await.is_auto("grok"));
        assert!(!store.updates_fresh().await.is_auto("codex"));
    }

    #[tokio::test]
    async fn a_section_reset_to_its_default_is_removed_not_kept_as_an_unknown_key() {
        let (store, path) = store_with("[codex]\ninstant_interrupt = true\n\n[[projects]]\npath = \"/tmp\"\nlabel = \"p\"\nid = \"01P\"\n").await;
        store.update(|c| { c.codex = CodexCfg::default(); Ok(()) }).await.unwrap();
        let text = std::fs::read_to_string(&path).unwrap();
        assert!(!text.contains("instant_interrupt"), "{text}");
        assert_eq!(parse_config(&text).unwrap().0, store.get().await);
    }

    /// 同時兩個更新各加一個專案：誰都不能被蓋掉（lost update）。
    #[tokio::test]
    async fn concurrent_updates_do_not_lose_each_other() {
        let (store, path) = store_with(HAND_WRITTEN).await;
        let store = Arc::new(store);
        let mut tasks = Vec::new();
        for n in 0..16 {
            let store = store.clone();
            tasks.push(tokio::spawn(async move {
                store
                    .update(|c| {
                        c.projects.push(ProjectCfg { mode: "parent_child".into(), role_policy: Default::default(), deputy: None, specialist_dispatch: true, id: Some(format!("01CONC{n:02}")), path: "/tmp".into(), label: format!("conc-{n}"), host: LOCAL_HOST.into(), bots: vec![], handed_off_to: None });
                        Ok(())
                    })
                    .await
                    .unwrap();
            }));
        }
        for t in tasks { t.await.unwrap(); }
        let (reread, _) = parse_config(&std::fs::read_to_string(&path).unwrap()).unwrap();
        assert_eq!(reread.projects.len(), 17, "16 個並行新增＋原本那個");
        assert!(std::fs::read_to_string(&path).unwrap().contains("# 我的設定：手寫的，別洗掉"));
    }

    /// 設定檔權限：原本 0600 的寫回後仍是 0600；新建的檔（預設設定）是 0600，不是 umask 的 0644；暫存檔不留。
    #[tokio::test]
    async fn the_config_file_keeps_or_gets_owner_only_permissions_and_leaves_no_temp_file() {
        let (store, path) = store_with(HAND_WRITTEN).await;
        std::fs::set_permissions(&path, std::fs::Permissions::from_mode(0o600)).unwrap();
        store.update(|c| { c.projects[0].label = "renamed".into(); Ok(()) }).await.unwrap();
        assert_eq!(std::fs::metadata(&path).unwrap().permissions().mode() & 0o777, 0o600);

        let dir = path.parent().unwrap().to_path_buf();
        let fresh = dir.join("fresh").join("config.toml");
        std::fs::create_dir_all(fresh.parent().unwrap()).unwrap();
        ConfigStore::load(fresh.clone()).await.unwrap();
        assert_eq!(std::fs::metadata(&fresh).unwrap().permissions().mode() & 0o777, 0o600, "新檔不能吃 umask 變成 0644");
        for d in [&dir, fresh.parent().unwrap()] {
            let leftovers: Vec<_> = std::fs::read_dir(d).unwrap().filter_map(|e| e.ok()).filter(|e| e.file_name().to_string_lossy().ends_with(".tmp")).collect();
            assert!(leftovers.is_empty(), "{leftovers:?}");
        }
    }

    /// `[agents]` 手改了不必重啟 daemon（跟 `[build]` 同一條規矩）：mtime 變了就換，壞檔保留舊值。
    #[tokio::test]
    async fn agents_section_edited_on_disk_is_picked_up_without_a_restart() {
        let (store, path) = store_with("[agents]\ninstructions_file = \"~/old.md\"\n").await;
        assert_eq!(store.agents_fresh().await.instructions_file.as_deref(), Some("~/old.md"));
        std::thread::sleep(std::time::Duration::from_millis(20));
        std::fs::write(&path, "[agents]\ninstructions_file = \"~/new.md\"\n").unwrap();
        let t = std::time::SystemTime::now() + std::time::Duration::from_secs(5);
        std::fs::File::options().write(true).open(&path).unwrap().set_modified(t).unwrap();
        assert_eq!(store.agents_fresh().await.instructions_file.as_deref(), Some("~/new.md"));
        std::fs::write(&path, "[agents\ninstructions_file = ").unwrap();
        let t2 = t + std::time::Duration::from_secs(5);
        std::fs::File::options().write(true).open(&path).unwrap().set_modified(t2).unwrap();
        assert_eq!(store.agents_fresh().await.instructions_file.as_deref(), Some("~/new.md"));
    }

    #[tokio::test]
    async fn a_same_mtime_agents_edit_is_picked_up_from_its_content() {
        let (store, path) = store_with("[agents]\ninstructions_file = \"~/old.md\"\n").await;
        let original_mtime = std::fs::metadata(&path).unwrap().modified().unwrap();
        std::fs::write(&path, "[agents]\ninstructions_file = \"~/new.md\"\n").unwrap();
        std::fs::File::options().write(true).open(&path).unwrap().set_modified(original_mtime).unwrap();
        assert_eq!(store.agents_fresh().await.instructions_file.as_deref(), Some("~/new.md"), "原子替換或粗粒度檔案系統可能保留 mtime");
    }

    /// A malformed intermediate save must not poison the mtime cache when a same-mtime atomic
    /// replacement fixes it (coarse or preserved mtimes are possible on synced config files).
    #[tokio::test]
    async fn a_fixed_agents_file_is_reloaded_after_a_bad_same_mtime_save() {
        let (store, path) = store_with("[agents]\ninstructions_file = \"~/old.md\"\n").await;
        let same_mtime = std::time::SystemTime::now() + std::time::Duration::from_secs(120);

        std::fs::write(&path, "[agents\ninstructions_file = \"~/bad.md\"\n").unwrap();
        std::fs::File::options().write(true).open(&path).unwrap().set_modified(same_mtime).unwrap();
        assert_eq!(store.agents_fresh().await.instructions_file.as_deref(), Some("~/old.md"), "壞檔期間沿用上一份設定");

        std::fs::write(&path, "[agents]\ninstructions_file = \"~/new.md\"\n").unwrap();
        std::fs::File::options().write(true).open(&path).unwrap().set_modified(same_mtime).unwrap();
        assert_eq!(store.agents_fresh().await.instructions_file.as_deref(), Some("~/new.md"), "修好的設定要被重新載入，即使 mtime 沒變");
    }

    /// 寫到一半被讀到的空檔是合法 TOML（全部預設），不是解析錯誤。熱重載與 `update` 的重讀都必須留著記憶體裡的舊值。
    #[tokio::test]
    async fn a_blank_config_read_mid_write_keeps_the_previous_hot_sections() {
        let (store, path) = store_with("[agents]\ninstructions_file = \"~/old.md\"\n\n[build]\ncargo_jobs = 3\n").await;
        assert_eq!(store.build_fresh().await.cargo_jobs, 3);
        std::fs::write(&path, " \n\n").unwrap();
        let bumped = std::time::SystemTime::now() + std::time::Duration::from_secs(30);
        std::fs::File::options().write(true).open(&path).unwrap().set_modified(bumped).unwrap();
        assert_eq!(store.agents_fresh().await.instructions_file.as_deref(), Some("~/old.md"));
        assert_eq!(store.build_fresh().await.cargo_jobs, 3);
        let err = store.update(|cfg| { cfg.server.herdr_session = "from-blank".into(); Ok(()) }).await.unwrap_err();
        let message = format!("{err:#}");
        assert!(message.contains("blank"), "{message}");
        assert_eq!(store.get().await.agents.instructions_file.as_deref(), Some("~/old.md"));
        assert_eq!(store.get().await.build.cargo_jobs, 3);
        assert_ne!(store.get().await.server.herdr_session, "from-blank");
    }

    /// 手改發生在 daemon 讀完檔、寫回之前：寫回不能靜默蓋掉那次手改（寫回時會再讀一次、用它合併，所以以前會把手改換成舊值）。
    #[tokio::test(flavor = "current_thread")]
    async fn an_external_edit_that_lands_during_an_update_is_not_overwritten() {
        let (store, path) = store_with("[server]\nlisten = '127.0.0.1:7788'\nherdr_session = 'before'\n").await;
        AFTER_DISK_READ.with(|hook| {
            *hook.borrow_mut() = Some(Box::new(|p| {
                std::fs::write(p, "[server]\nlisten = '127.0.0.1:7788'\nherdr_session = 'external'\n").unwrap();
            }));
        });
        let result = store.update(|cfg| {
            cfg.server.listen = "127.0.0.1:8899".into();
            Ok(())
        }).await;
        AFTER_DISK_READ.with(|hook| *hook.borrow_mut() = None);
        let text = std::fs::read_to_string(&path).unwrap();
        assert!(text.contains("herdr_session = 'external'") || text.contains("herdr_session = \"external\""), "手改被蓋掉了（update 結果：{result:?}）：\n{text}");
    }

    /// 寫回前磁碟被手改而拒絕寫入：錯誤要能被呼叫端認出來是「這次沒寫、可以重試」，不能跟一般的上游失敗混在一起（#1612 之後）。
    #[tokio::test(flavor = "current_thread")]
    async fn a_write_refused_because_the_file_changed_is_a_typed_retryable_error() {
        let (store, path) = store_with("[server]\nlisten = '127.0.0.1:7788'\nherdr_session = 'before'\n").await;
        AFTER_DISK_READ.with(|hook| {
            *hook.borrow_mut() = Some(Box::new(|p| {
                std::fs::write(p, "[server]\nlisten = '127.0.0.1:7788'\nherdr_session = 'external'\n").unwrap();
            }));
        });
        let result = store.update(|cfg| {
            cfg.server.listen = "127.0.0.1:8899".into();
            Ok(())
        }).await;
        AFTER_DISK_READ.with(|hook| *hook.borrow_mut() = None);
        let err = result.expect_err("磁碟變了，這次不能寫");
        assert!(err.downcast_ref::<ConfigChangedOnDisk>().is_some(), "應是型別化的錯誤：{err:#}");
        assert!(std::fs::read_to_string(&path).unwrap().contains("external"), "手改保留");
    }

    #[tokio::test(flavor = "current_thread")]
    async fn a_file_truncated_right_after_the_read_does_not_become_the_config() {
        let (store, path) = store_with(HAND_WRITTEN).await;
        let observed_projects = std::cell::Cell::new(usize::MAX);
        AFTER_DISK_READ.with(|hook| {
            *hook.borrow_mut() = Some(Box::new(|path| std::fs::write(path, "").unwrap()));
        });

        let result = store.update(|cfg| {
            observed_projects.set(cfg.projects.len());
            Ok(())
        }).await;
        AFTER_DISK_READ.with(|hook| *hook.borrow_mut() = None);

        result.unwrap();
        assert!(std::fs::read_to_string(&path).unwrap().trim().is_empty(), "空檔不能被蓋掉");
        assert_eq!(observed_projects.get(), 1, "套用的對象應是剛讀到的那一份");
        assert_eq!(store.get().await.projects.len(), 1, "空檔不可把記憶體設定換成預設值");
    }
}

/// 本 crate 測試共用：暫存路徑登記（行程結束時刪）、不掛任何 hook 的 `ConfigStore::load`。
/// （daemon 的 `crate::testing`／`projection`／`config_audit` 不在這一層，帶 hook 的行為在 daemon 的 `app_ports_p2` 測試裡驗。）
#[cfg(test)]
mod test_support;

#[cfg(test)]
impl ConfigStore {
    /// 測試用：不掛 hook 載入（正式入口在 daemon 的 `projection::app_ports_p2::load_config`）。
    pub(crate) async fn load(path: PathBuf) -> Result<Self> {
        Self::load_with_hooks(path, std::sync::Arc::new(test_support::NoHooks)).await
    }
}

#[cfg(test)]
mod ssh_opts_tests {
    use super::*;

    #[test]
    fn non_ascii_whitespace_in_an_ssh_option_is_rejected_without_panicking() {
        for sep in ['\u{3000}', '\u{a0}', '\u{2003}'] {
            assert!(ssh_option_problem(&format!("User{sep}root")).is_some(), "sep={sep:?}");
            assert!(ssh_option_problem(&format!("ConnectTimeout{sep}5")).is_some(), "sep={sep:?}");
            assert!(ssh_opts_problem(&["-o".into(), format!("User{sep}root")]).is_some(), "sep={sep:?}");
            assert!(ssh_opts_problem(&[format!("-oConnectTimeout{sep}5")]).is_some(), "sep={sep:?}");
        }
        assert_eq!(ssh_opts_problem(&["-o".into(), "ConnectTimeout=5".into()]), None);
        assert_eq!(ssh_opts_problem(&["-oUser root".into()]), None);
        assert_eq!(ssh_opts_problem(&["-o".into(), "User root".into()]), None);
        assert_eq!(ssh_opts_problem(&["-i".into(), "/k".into()]), None);
        assert!(ssh_opts_problem(&["-o".into(), "ProxyCommand=x".into()]).is_some());
    }
}

#[cfg(test)]
mod canonical_path_tests {
    use super::*;

    #[test]
    fn canonical_path_expands_a_bare_tilde_to_the_home_directory() {
        let home = std::fs::canonicalize(dirs::home_dir().unwrap()).unwrap();
        assert_eq!(canonical_path("~").unwrap(), home.to_string_lossy());
        assert_eq!(canonical_path("~/").unwrap(), home.to_string_lossy());
        assert!(canonical_path("~no-such-user-dir-xyz").is_err());
    }
}

#[cfg(test)]
mod share_cfg_tests {
    use super::ShareCfg;

    #[test]
    fn a_share_base_url_with_a_query_cannot_be_used_as_a_link_prefix() {
        for base_url in [
            "https://share.example.com?campaign=summer",
            "https://share.example.com#dashboard",
        ] {
            let cfg = ShareCfg {
                base_url: Some(base_url.into()),
                ..ShareCfg::default()
            };

            assert_eq!(
                cfg.base(),
                None,
                "appending /s/<token> after a query or fragment cannot route to the share page: {base_url}"
            );
        }
    }
}

/// 專家模式（specialist）：`track`、`runtime_override`、`role_policy` 寫進 config.toml 再讀回來要一樣；沒設的不寫出來。
#[cfg(test)]
mod specialist_cfg_tests {
    use super::{BotCfg, ProjectCfg};

    #[test]
    fn track_runtime_override_and_role_policy_round_trip() {
        let text = r#"
id = "p1"
path = "/srv/work"
label = "demo"
mode = "expert"

[role_policy.specialist]
max_turns = 3

[[bots]]
id = "b1"
name = "infra-spec"
kind = "claude"
role = "specialist"
track = "infra"

[bots.runtime_override]
model = "claude-haiku-5-5"
"#;
        let p: ProjectCfg = toml::from_str(text).unwrap();
        assert_eq!(p.role_policy["specialist"]["max_turns"], 3);
        let b = &p.bots[0];
        assert_eq!(b.role.as_deref(), Some("specialist"));
        assert_eq!(b.track.as_deref(), Some("infra"));
        assert_eq!(b.runtime_override.as_ref().unwrap()["model"], "claude-haiku-5-5");

        let again: ProjectCfg = toml::from_str(&toml::to_string_pretty(&p).unwrap()).unwrap();
        assert_eq!(again, p, "config.toml 寫出去再讀回來要完全一樣");
    }

    #[test]
    fn unset_specialist_fields_are_not_written() {
        let plain = BotCfg { id: Some("b2".into()), name: "w".into(), kind: "claude".into(), ..Default::default() };
        let text = toml::to_string_pretty(&plain).unwrap();
        for key in ["track", "runtime_override"] {
            assert!(!text.contains(key), "{key} 沒設就不寫出來：\n{text}");
        }
        let project = ProjectCfg { id: Some("p2".into()), path: "/tmp".into(), label: "x".into(), ..Default::default() };
        assert!(!toml::to_string_pretty(&project).unwrap().contains("role_policy"));
    }
}

#[cfg(test)]
mod slot_pool_tests {
    use super::*;

    fn remote(host: &str, max: usize) -> BuildRemoteCfg {
        BuildRemoteCfg { enabled: true, host: host.into(), user: "ubuntu".into(), remote_root: ".cache/agents-manager/remote-cargo".into(), max_concurrent: max, ..BuildRemoteCfg::default() }
    }

    #[test]
    fn a_hot_pool_on_this_machine_shares_its_slot_names_with_native_cargo() {
        let home = std::path::Path::new("/home/u");
        assert_eq!(
            remote("127.0.0.1", 3).same_machine_slot_pool(2, home),
            Some((std::path::PathBuf::from("/home/u/.cache/agents-manager/remote-cargo/.slots"), 3))
        );
        assert!(remote("local", 1).same_machine_slot_pool(2, home).is_some());
        assert!(remote("localhost", 1).same_machine_slot_pool(2, home).is_some());
    }

    #[test]
    fn a_remote_host_elsewhere_or_a_disabled_pool_gates_nothing_locally() {
        let home = std::path::Path::new("/home/u");
        assert_eq!(remote("r7.example", 3).same_machine_slot_pool(2, home), None);
        let mut off = remote("127.0.0.1", 3);
        off.enabled = false;
        assert_eq!(off.same_machine_slot_pool(2, home), None);
    }

    #[test]
    fn auto_pool_size_falls_back_to_the_local_build_max_and_absolute_roots_are_kept() {
        let home = std::path::Path::new("/home/u");
        let mut r = remote("127.0.0.1", 0);
        r.remote_root = "/srv/rc".into();
        assert_eq!(r.same_machine_slot_pool(2, home), Some((std::path::PathBuf::from("/srv/rc/.slots"), 2)));
    }
}

#[cfg(test)]
mod claude_unlimited_tests {
    use super::*;

    /// 預設：翻譯組與對話訊息翻譯不限（0）；其他用途的預設不動。
    #[test]
    fn translate_defaults_are_unlimited_and_the_other_defaults_are_unchanged() {
        assert_eq!(CLAUDE_API_GROUPS.iter().find(|g| g.id == "translate").unwrap().max_per_hour, 0);
        assert_eq!(CLAUDE_API_USES.iter().find(|d| d.id == "message_translate").unwrap().max_per_hour, 0);
        assert_eq!(CLAUDE_API_GROUPS.iter().find(|g| g.id == "changelog_analysis").unwrap().max_per_hour, 30);
        let cfg: ConfigFile = toml::from_str("").unwrap();
        assert_eq!(cfg.claude_group_state("translate").unwrap().max_per_hour, 0);
        assert_eq!(cfg.claude_use_state("message_translate").unwrap().max_per_hour, 0);
    }

    /// 寫了 `0` 就是不限（不再被當成「沒寫」而換回預設）；沒寫才用預設。
    #[test]
    fn an_explicit_zero_is_unlimited_and_an_unset_limit_uses_the_default() {
        let zero: ConfigFile = toml::from_str("[claude_api.groups.changelog_analysis]\nmax_per_hour = 0\n").unwrap();
        assert_eq!(zero.claude_group_state("changelog_analysis").unwrap().max_per_hour, 0);
        assert_eq!(zero.claude_use_state("release_triage").unwrap().max_per_hour, 0);
        let unset: ConfigFile = toml::from_str("[claude_api.groups.changelog_analysis]\nmodel = \"claude-opus-5-5\"\n").unwrap();
        assert_eq!(unset.claude_group_state("changelog_analysis").unwrap().max_per_hour, 30);
        let old_zero: ConfigFile = toml::from_str("[claude_api.uses.release_triage]\nmax_per_hour = 0\n").unwrap();
        assert_eq!(old_zero.claude_group_state("changelog_analysis").unwrap().max_per_hour, 0, "舊的逐用途 0 也是不限");
    }

    /// 熱重載：改 config.toml 的 `groups`／`uses` 不必重啟，`claude_fresh()` 立刻看得到；key 檔等其他欄位不動。
    #[tokio::test]
    async fn an_edited_claude_limit_is_picked_up_without_a_restart() {
        let dir = super::test_support::scratch_dir("am-claude-hot");
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("config.toml");
        std::fs::write(&path, "[claude_api]\nkey_file = 'a.key'\n\n[claude_api.groups.translate]\nmax_per_hour = 5\n").unwrap();
        let store = ConfigStore::load(path.clone()).await.unwrap();
        assert_eq!(store.claude_fresh().await.claude_group_state("translate").unwrap().max_per_hour, 5);

        std::fs::write(&path, "[claude_api]\nkey_file = 'b.key'\n\n[claude_api.groups.translate]\nmax_per_hour = 0\n").unwrap();
        let at = std::time::SystemTime::now() + std::time::Duration::from_secs(5);
        std::fs::OpenOptions::new().write(true).open(&path).unwrap().set_modified(at).unwrap();
        let fresh = store.claude_fresh().await;
        assert_eq!(fresh.claude_group_state("translate").unwrap().max_per_hour, 0);
        assert_eq!(fresh.claude_api.key_file, "a.key", "其他欄位維持啟動時的值");
        std::fs::remove_dir_all(&dir).ok();
    }
}

#[cfg(test)]
mod api_kind_guard_tests;

#[cfg(test)]
mod retry_cross_provider_tests {
    use super::*;

    fn group(retry: &str) -> ClaudeApiUseCfg {
        ClaudeApiUseCfg { retry_model: Some(retry.into()), ..Default::default() }
    }

    /// 品質沒過的重試模型可以跨到 OpenAI，但只有翻譯組能；Claude 模型與空字串照舊。
    /// openai-api 的模型與 effort：預設 astra；astra／sol 不收 none，luna 收；不在清單的模型一律不收。
    #[test]
    fn openai_api_models_default_to_astra_and_only_luna_takes_effort_none() {
        assert_eq!(api_bot_defaults(OPENAI_API_KIND), Some(("gpt-6.2-astra", "medium")));
        for m in ["gpt-6.2-astra", "gpt-6.2-sol", "gpt-6-luna"] {
            assert!(api_bot_model_supported_for(OPENAI_API_KIND, m), "{m}");
        }
        assert!(!api_bot_model_supported_for(OPENAI_API_KIND, "gpt-6-sol"), "未核准的不收");
        assert!(!openai_api_effort_supported("gpt-6.2-astra", "none"));
        assert!(!openai_api_effort_supported("gpt-6.2-sol", "none"));
        assert!(openai_api_effort_supported("gpt-6-luna", "none"));
        assert!(openai_api_effort_supported("gpt-6.2-astra", "max"));
        assert!(!openai_api_effort_supported("gpt-6.2-astra", "ultra"));
    }

    #[test]
    fn a_retry_model_may_be_claude_or_an_approved_openai_model_but_openai_only_for_translate() {
        assert_eq!(claude_api_group_problem("translate", &group("gpt-6-luna")), None, "翻譯組可以重試到 OpenAI");
        assert_eq!(claude_api_group_problem("translate", &group("claude-sonnet-5-5")), None);
        assert_eq!(claude_api_group_problem("translate", &group("")), None, "空字串＝不升級");
        assert!(claude_api_group_problem("changelog_analysis", &group("gpt-6-luna")).is_some(), "其他組不能重試到 OpenAI");
        assert!(claude_api_group_problem("translate", &group("gpt-6.2-astra")).is_some(), "翻譯不用 astra（貴）");
        assert!(claude_api_group_problem("translate", &group("gpt-6.2-sol")).is_some(), "翻譯不用 sol");
        assert_eq!(api_provider_of_model("gpt-6.2-astra"), API_PROVIDER_OPENAI, "帳本與計價認得 astra 是 OpenAI");
        assert!(claude_api_group_problem("translate", &group("gpt-9-unknown")).is_some(), "不認得的模型擋下");
        assert!(claude_api_group_problem("translate", &group("not a model")).is_some());
    }
}

#[cfg(test)]
mod claude_exclude_dynamic_default_tests {
    use super::*;

    #[test]
    fn the_exclude_flag_is_on_unless_the_file_says_false() {
        assert!(ClaudeCfg::default().exclude_dynamic_system_prompt);
        assert!(serde_json::from_str::<ClaudeCfg>("{}").unwrap().exclude_dynamic_system_prompt);
        assert!(!serde_json::from_str::<ClaudeCfg>(r#"{"exclude_dynamic_system_prompt": false}"#).unwrap().exclude_dynamic_system_prompt);
        let (empty, _) = parse_config("").unwrap();
        assert!(empty.claude.exclude_dynamic_system_prompt);
        let (off, _) = parse_config("[claude]\nexclude_dynamic_system_prompt = false\n").unwrap();
        assert!(!off.claude.exclude_dynamic_system_prompt);
        let (on, _) = parse_config("[claude]\nexclude_dynamic_system_prompt = true\n").unwrap();
        assert!(on.claude.exclude_dynamic_system_prompt);
    }

    #[test]
    fn an_empty_config_does_not_write_the_default_claude_section() {
        let v = serde_json::to_value(ConfigFile::default()).unwrap();
        assert!(v.get("claude").is_none(), "{v}");
    }
}

#[cfg(windows)]
fn write_text(target: &Path, text: &str, expected: Option<&str>) -> Result<bool> {
    if !still_expected(target, expected) {
        return Ok(false);
    }
    windows_fs::write_atomic(target, text.as_bytes())?;
    Ok(true)
}
