//! SQLite storage (SPEC appendix C).

use anyhow::{Context, Result};
use sqlx::sqlite::{SqliteConnectOptions, SqlitePoolOptions};
use sqlx::{FromRow, SqlitePool};
use std::collections::BTreeSet;
use std::path::Path;

pub mod schema_guard;
pub mod predicates;
pub mod turn_guard;
pub mod api_bot;
pub mod update_restart;
pub mod lineage;

/// 各 feature 自己那幾張表的 migration（`supervisor::store`、`read_marks`、`panes`…）：db 只建共用的 schema，這些由 composition 層
/// 以明確的順序提供（[`open_with`]）。失敗語意不變：任何一步回錯，整個 `open_with` 就回錯，版本戳記不蓋（見 [`migrate_with`]）。
pub type MigrationFuture<'a> = std::pin::Pin<Box<dyn std::future::Future<Output = Result<()>> + Send + 'a>>;
pub type FeatureMigration = for<'a> fn(&'a SqlitePool) -> MigrationFuture<'a>;
/// `(名字, migrate)`，名字只給 log／測試看。順序就是執行順序。
pub type FeatureMigrations = &'static [(&'static str, FeatureMigration)];

/// Serialize expert activation with bot startup on the same host.
pub fn expert_host_gate(host: &str) -> std::sync::Arc<tokio::sync::Mutex<()>> {
    static GATES: std::sync::OnceLock<std::sync::Mutex<std::collections::HashMap<String, std::sync::Arc<tokio::sync::Mutex<()>>>>> = std::sync::OnceLock::new();
    let mut gates = GATES.get_or_init(Default::default).lock().unwrap_or_else(|e| e.into_inner());
    gates.entry(host.to_string()).or_default().clone()
}

pub const SCHEMA: &str = r#"
CREATE TABLE IF NOT EXISTS projects (
  id TEXT PRIMARY KEY, path TEXT NOT NULL, label TEXT NOT NULL,
  host TEXT NOT NULL DEFAULT 'local',
  workspace_id TEXT,
  deleted_at TEXT, created_at TEXT NOT NULL,
  -- 同 `bots.position`：側欄順序，來自 config.toml 的陣列位置。
  position INTEGER NOT NULL DEFAULT 0,
  -- #708：已移交給哪一台主機的 daemon（config.toml 的 `handed_off_to` 投影過來）；NULL＝這顆 daemon 管。
  handed_off_to TEXT
);
CREATE UNIQUE INDEX IF NOT EXISTS projects_host_path_live ON projects(host, path) WHERE deleted_at IS NULL;
CREATE TABLE IF NOT EXISTS bots (
  id TEXT PRIMARY KEY, project_id TEXT NOT NULL REFERENCES projects(id),
  name TEXT NOT NULL, kind TEXT NOT NULL CHECK (kind IN ('claude','codex','grok','agy','muse','claude-api','openai-api')),
  model TEXT,
  effort TEXT,
  fast INTEGER NOT NULL DEFAULT 0,
  persona TEXT,
  -- 已棄用（issue #213 加、2026-10-02 使用者決定移除）：不再讀寫；欄位留著讓舊 DB 照開、也不用升 schema 版。
  instruction_files TEXT,
  args_json TEXT NOT NULL DEFAULT '[]', autostart INTEGER NOT NULL DEFAULT 0,
  inject_hooks INTEGER NOT NULL DEFAULT 1,
  auto_approve INTEGER NOT NULL DEFAULT 1,
  identity TEXT,
  env_json TEXT NOT NULL DEFAULT '{}',
  managed_by TEXT NOT NULL DEFAULT 'user',
  cwd TEXT,
  herdr_session TEXT,
  -- A herdr agent the bot itself spawned (named `<parent agent name>-<suffix>`), adopted by
  -- the reconcile and shown under its parent. NULL = a top-level bot.
  parent_bot_id TEXT,
  hook_token TEXT NOT NULL, deleted_at TEXT, created_at TEXT NOT NULL,
  -- 使用者把這顆標成「主要執行的 bot」：純顯示用的釘選（UI 標題列下面那一列會把它們排在
  -- 最前面），跟 run 無關，所以不進 config.toml 的投影，改了也不用重啟。存在 daemon 而不是
  -- 瀏覽器：使用者在手機與電腦上追的是同一組 bot。
  is_primary INTEGER NOT NULL DEFAULT 0,
  -- 側欄順序 = config.toml 陣列裡的位置（`POST /api/order` 寫回去，投影時填這裡）。
  -- 沒有它的話清單只能照 created_at 排，排序就只能存在瀏覽器，每台裝置各自一份。
  position INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX IF NOT EXISTS bots_name_project_live ON bots(project_id, name) WHERE deleted_at IS NULL;
CREATE TABLE IF NOT EXISTS runs (
  id TEXT PRIMARY KEY, bot_id TEXT NOT NULL REFERENCES bots(id),
  state TEXT NOT NULL CHECK (state IN ('starting','running','stopping','stopped','exited')),
  agent_status TEXT NOT NULL DEFAULT 'unknown' CHECK (agent_status IN ('idle','working','blocked','unknown')),
  workspace_id TEXT, pane_id TEXT, tab_id TEXT, adopted INTEGER NOT NULL DEFAULT 0,
  agent_name TEXT, herdr_session TEXT,
  native_session_id TEXT, transcript_path TEXT,
  last_read_revision INTEGER, last_read_tail_hash TEXT,
  started_at TEXT NOT NULL, ended_at TEXT,
  -- SPEC §4.4a: what this run is *actually* on — stamped from the argv it was started with,
  -- and updated when a slash command changes it live. NULL = the daemon did not start it.
  runtime_model TEXT, runtime_effort TEXT, runtime_fast INTEGER,
  -- 這個 run 用哪個身份起來的（issue #238）：pane 裡實際的帳號。'' ＝沒有身份（預設帳號）；NULL＝沒記（不是 daemon 起的、
  -- 或加這一欄之前的舊列），退回 bot 設定的身份。PATCH 改身份要重啟才生效，這段時間額度要記在這個身份上。
  runtime_identity TEXT,
  -- Native session requested by a `resume_native` start. Cleared by the first identity/turn hook.
  resume_session_id TEXT,
  -- 那一次 `resume_native` 的結論（issue #92）：`verified`（回報的就是要接的那段）、`mismatch`（CLI 開了
  -- 新對話）、`unverified`（等滿 `resume_gate::VERIFY_WINDOW` 都沒回報，刻意放行）。NULL＝沒要求接回、或還在等。
  resume_outcome TEXT,
  -- The agent's terminal title, its statusLine output / payload, a pending claude update and
  -- the error that cut the last turn short. All belong to this CLI process, so a restart
  -- starts from NULL.
  agent_title TEXT, status_line TEXT, status_json TEXT, update_notice TEXT, turn_error TEXT,
  -- `agent_status` 最後一次**真的改變**的時間（下面的 trigger 蓋；同值重寫不算改變）。前端拿它算
  -- 「跑了多久」，不再自己用本地時鐘瞎猜起點（issue #93）。NULL＝這個 run 還沒真的變過狀態，或是
  -- 升級前的舊列——那種前端退回自己觀察到的時間，並標成「不是 daemon 的紀錄」。
  agent_status_since TEXT,
  -- claude 原生 SubagentStart／SubagentStop 的最後一筆快照（issue #82）：純輔助可見性，不影響
  -- §6.5a 的血緣認領——child 本來就沒有 hook（§4.3），這一欄只會有頂層 bot 自己（in-process
  -- Task 工具）的紀錄。`{"event","agent_id","agent_type","transcript_path","at"}`，一律整筆覆蓋。
  subagent_json TEXT,
  -- `mark_run_exited` 把 run 收成 exited 時的原因（`pane exited`、`agent not found during reconcile`…），只在它
  -- 的 CAS 真的寫下 exited 那一次記（issue #554）；退役紀錄靠它分辨 pane 是 herdr 親口報關掉的還是對帳時才發現不見。
  -- NULL＝不是那條路收的（停止、舊列）。
  exit_reason TEXT,
  -- live_apply 讀回且已持久化的 runtime snapshot 所屬版本；只在 launch_rev stamp 的同一交易清掉。
  live_rev TEXT
);
CREATE UNIQUE INDEX IF NOT EXISTS runs_one_active ON runs(bot_id) WHERE state IN ('starting','running','stopping');
CREATE INDEX IF NOT EXISTS runs_pane ON runs(pane_id);
-- §6.11：被 AGM 因為閒置收起來的 bot。有這一列 = 它不是壞掉也不是使用者關的，是睡著的，
-- 下次要用時得用 `--resume <native_session_id>` 接回原本那段對話。叫醒成功就把列刪掉。
CREATE TABLE IF NOT EXISTS bot_sleeps (
  bot_id TEXT PRIMARY KEY,
  native_session_id TEXT,
  -- 收起來時已經閒置幾分鐘。
  idle_minutes INTEGER NOT NULL DEFAULT 0,
  reason TEXT NOT NULL DEFAULT 'idle',
  slept_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS claude_idle_receipts (
  run_id TEXT PRIMARY KEY REFERENCES runs(id) ON DELETE CASCADE,
  idle_since TEXT NOT NULL,
  pane_id TEXT NOT NULL,
  herdr_session TEXT,
  native_session_id TEXT,
  terminal_id TEXT,
  host TEXT,
  host_generation INTEGER,
  last_turn_id TEXT,
  hook_rowid INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS relay_requests (
  id TEXT PRIMARY KEY,
  from_bot_id TEXT NOT NULL REFERENCES bots(id),
  to_bot_id TEXT NOT NULL REFERENCES bots(id),
  client_request_id TEXT NOT NULL,
  prompt_text TEXT NOT NULL, attachments_json TEXT NOT NULL,
  to_run_id TEXT REFERENCES runs(id) ON DELETE SET NULL,
  to_turn_id TEXT REFERENCES turns(id) ON DELETE SET NULL,
  state TEXT NOT NULL CHECK (state IN ('pending','delivered','answered','notified','failed')),
  created_at TEXT NOT NULL, answered_at TEXT, notified_at TEXT,
  notice_turn_id TEXT REFERENCES turns(id) ON DELETE SET NULL, processed_at TEXT,
  attempts INTEGER NOT NULL DEFAULT 0, error TEXT, alerted_at TEXT,
  track TEXT,
  UNIQUE(from_bot_id, to_bot_id, client_request_id),
  UNIQUE(to_turn_id)
);
CREATE INDEX IF NOT EXISTS relay_requests_target_state ON relay_requests(to_bot_id,state);
CREATE INDEX IF NOT EXISTS relay_requests_source ON relay_requests(from_bot_id,created_at);
CREATE TABLE IF NOT EXISTS child_done_state (
  child_id TEXT PRIMARY KEY REFERENCES bots(id) ON DELETE CASCADE,
  idle_at TEXT NOT NULL, idle_turn_id TEXT NOT NULL, initialized_at TEXT NOT NULL,
  notified_at TEXT, covered_rowid INTEGER NOT NULL DEFAULT 0, covered_at TEXT,
  pending_turn_id TEXT, pending_rowid INTEGER, pending_at TEXT, pending_idle_at TEXT, pending_background INTEGER,
  notified_background INTEGER NOT NULL DEFAULT 0, active INTEGER NOT NULL DEFAULT 1
);
CREATE TABLE IF NOT EXISTS child_done_sources (
  child_id TEXT NOT NULL REFERENCES bots(id) ON DELETE CASCADE,
  turn_id TEXT NOT NULL REFERENCES turns(id) ON DELETE CASCADE,
  batch TEXT, covered INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(child_id, turn_id)
);
CREATE TABLE IF NOT EXISTS conversations (
  id TEXT PRIMARY KEY, bot_id TEXT NOT NULL UNIQUE REFERENCES bots(id), created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS turns (
  id TEXT PRIMARY KEY, conversation_id TEXT NOT NULL REFERENCES conversations(id),
  run_id TEXT REFERENCES runs(id),
  origin TEXT NOT NULL CHECK (origin IN ('web','external')),
  status TEXT NOT NULL CHECK (status IN ('queued','in_flight','completed','completed_fallback','failed')),
  delivery TEXT NOT NULL DEFAULT 'pending' CHECK (delivery IN ('pending','ok','unknown','failed')),
  client_request_id TEXT,
  queue_class TEXT NOT NULL DEFAULT 'user' CHECK (queue_class IN ('user','relay','daemon')),
  native_session_id TEXT, native_turn_id TEXT,
  created_at TEXT NOT NULL, completed_at TEXT,
  -- The exact text to hand to the CLI when a queued web prompt is activated. NULL for
  -- external turns; the user-facing message keeps the original text.
  prompt_text TEXT,
  -- A composer submission whose transcript text still needs to replace the screen reading.
  -- Stores the proof path/format/session and byte offset so a same-request retry can finish it.
  composer_draft_proof TEXT
);
CREATE UNIQUE INDEX IF NOT EXISTS turns_one_in_flight ON turns(run_id) WHERE status = 'in_flight';
CREATE UNIQUE INDEX IF NOT EXISTS turns_client_req ON turns(conversation_id, client_request_id) WHERE client_request_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS turns_native ON turns(native_session_id, native_turn_id) WHERE native_turn_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS turns_conv_time ON turns(conversation_id, created_at);
-- #1493: delivery proof baselines needed to resume an unknown in-flight turn after daemon restart.
CREATE TABLE IF NOT EXISTS late_proof_pending (
  turn_id TEXT PRIMARY KEY REFERENCES turns(id) ON DELETE CASCADE,
  run_id TEXT NOT NULL UNIQUE REFERENCES runs(id) ON DELETE CASCADE,
  kind TEXT NOT NULL, pane TEXT NOT NULL,
  proof_kind TEXT NOT NULL CHECK (proof_kind IN ('echo_row','unverified','transcript')),
  proof_format TEXT, proof_path TEXT, proof_session_id TEXT,
  proof_offset INTEGER NOT NULL CHECK (proof_offset >= 0),
  baseline INTEGER NOT NULL CHECK (baseline >= 0),
  prompt_text TEXT NOT NULL, since TEXT NOT NULL,
  created_at TEXT NOT NULL, expires_at TEXT NOT NULL,
  CHECK (
    (proof_kind = 'transcript' AND proof_format IS NOT NULL AND proof_format IN ('claude','codex','agy') AND proof_path IS NOT NULL AND proof_session_id IS NOT NULL)
    OR (proof_kind IN ('echo_row','unverified') AND proof_format IS NULL AND proof_path IS NULL AND proof_session_id IS NULL)
  )
);
CREATE INDEX IF NOT EXISTS late_proof_pending_expires ON late_proof_pending(expires_at);
-- 以 run 找回合（issue #1653）：hook 收件與 grok 對話檔同步問「這個 run 記了哪些使用者訊息」、斷線收尾找最後一回合
-- （`ORDER BY created_at DESC, rowid DESC`）、supervisor 問「同一個 run 有沒有更晚的回合」（`run_id = ? AND created_at > ?`）
-- 都靠它；上面兩個 partial 唯一索引只對 status 字面相同的查詢有用，少了它 planner 會改掃整張 messages 再逐列回查 turns。
-- 第二欄是 created_at：同 run 的回合照時間排好，依時間取最新／取「之後」不必再開 temp b-tree。
CREATE INDEX IF NOT EXISTS turns_run_time ON turns(run_id, created_at);
CREATE TABLE IF NOT EXISTS messages (
  id TEXT PRIMARY KEY, conversation_id TEXT NOT NULL REFERENCES conversations(id),
  turn_id TEXT REFERENCES turns(id),
  role TEXT NOT NULL CHECK (role IN ('user','assistant','system')),
  content TEXT NOT NULL,
  source TEXT NOT NULL CHECK (source IN ('web','hook','transcript','terminal_fallback','system')),
  incomplete INTEGER NOT NULL DEFAULT 0, terminal_snapshot TEXT,
  group_id TEXT,
  attachments_json TEXT,
  relay_from TEXT,
  created_at TEXT NOT NULL, updated_at TEXT
);
CREATE INDEX IF NOT EXISTS messages_conv_time ON messages(conversation_id, created_at);
CREATE INDEX IF NOT EXISTS messages_turn ON messages(turn_id);
CREATE INDEX IF NOT EXISTS messages_group ON messages(group_id) WHERE group_id IS NOT NULL;
-- 帶附件的訊息只佔一小部分：清附件時問「有沒有訊息點名它」只需要看這些（attach.rs `NAMED_BY_A_MESSAGE`）。
CREATE INDEX IF NOT EXISTS messages_with_attachments ON messages(id) WHERE attachments_json IS NOT NULL;
-- 未讀數（read_marks.rs `UNREAD_SQL`）只看 assistant 訊息的 conversation／時間／turn／id：partial covering 索引讓它不必撈整列
-- （quoted `m.role = 'assistant'` 要跟查詢一字不差，partial index 才用得上）。
CREATE INDEX IF NOT EXISTS messages_assistant_unread ON messages(conversation_id, created_at, turn_id, id) WHERE role = 'assistant';
-- 主力「不用保溫」（`primary_keep_warm`）：有列＝這顆 bot 這一輪閒置跳過保溫與熱壓；since 之後有真的活動就刪掉。
CREATE TABLE IF NOT EXISTS keep_warm_skip (bot_id TEXT PRIMARY KEY, since TEXT NOT NULL);
-- 主力熱壓的 durable 收據（`primary_keep_warm`，issue #864）：先 claim 再送 `/compact`，同一個錨點只會有一列，
-- 聊天室的 system note 只是投影（寫失敗會補寫，不會重壓）。
CREATE TABLE IF NOT EXISTS primary_cache_actions (
  bot_id TEXT NOT NULL, anchor TEXT NOT NULL, kind TEXT NOT NULL CHECK (kind IN ('warm_compact')),
  run_id TEXT NOT NULL, status TEXT NOT NULL CHECK (status IN ('claimed','done')),
  age_min INTEGER NOT NULL, claimed_at TEXT NOT NULL, done_at TEXT, note_written INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (bot_id, anchor, kind));
CREATE TABLE IF NOT EXISTS attachments (
  id TEXT PRIMARY KEY, bot_id TEXT NOT NULL REFERENCES bots(id),
  name TEXT NOT NULL, mime TEXT NOT NULL, size INTEGER NOT NULL,
  -- Where the daemon can read the bytes back (UI thumbnails).
  local_path TEXT NOT NULL,
  -- Absolute path on the bot's host; this is what the agent is told to read.
  agent_path TEXT NOT NULL, host TEXT NOT NULL,
  message_id TEXT REFERENCES messages(id),
  -- 'staging'：row 先落地、位元組還在寫；'ready'：可以 resolve/bind/read；'failed'：save() 自己標的，
  -- best-effort cleanup 可能沒清乾淨。只有 'ready' 能被 resolve/bind/read；'staging'／'failed' 由
  -- `attach::reconcile_orphans`（開機跑一次）收掉（issue #88）。
  state TEXT NOT NULL DEFAULT 'ready' CHECK (state IN ('staging','ready','failed')),
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS attachments_msg ON attachments(message_id);
-- issue #94：一顆 bot 自己的 Bash 工具跑 `herdr pane split`／`agent start`，那條指令的 stdout 就是
-- herdr 自己回的 JSON——直接告訴 daemon「這個 pane_id 是我剛剛開的」，比 §6.5a 的同 tab／名字前綴推斷
-- 更早、更精確。`reconcile::adopt_child` 認領前先查這裡；查不到才退回原本的血緣／前綴推斷（見
-- `daemon/src/spawn_hints.rs`）。pane ID 只在各自的 host 內唯一。
CREATE TABLE IF NOT EXISTS spawn_hints (
  pane_id TEXT NOT NULL, host TEXT NOT NULL, bot_id TEXT NOT NULL REFERENCES bots(id),
  created_at TEXT NOT NULL, PRIMARY KEY(host, pane_id)
);
-- issue #1790：shim 開子 agent 成功後直接向 daemon 登記「這個 pane 是 bot_id 開的」。跟 `spawn_hints` 不同：
-- 認領後不消耗、也不照 10 分鐘過期，pane 還活著就一直算數（改名不換 parent；見 `spawn_hints::claim`）。
CREATE TABLE IF NOT EXISTS spawn_claims (
  pane_id TEXT NOT NULL, host TEXT NOT NULL, bot_id TEXT NOT NULL REFERENCES bots(id),
  parent_run_id TEXT, herdr_session TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL, PRIMARY KEY(host, herdr_session, pane_id)
);
-- Spawn credentials are stored as hashes and become valid only after child adoption.
CREATE TABLE IF NOT EXISTS child_credentials (
  spawn_id TEXT PRIMARY KEY, token_hash TEXT NOT NULL, parent_bot_id TEXT NOT NULL,
  child_name TEXT NOT NULL, host TEXT NOT NULL, herdr_session TEXT NOT NULL, pane_id TEXT NOT NULL,
  child_bot_id TEXT, run_id TEXT, state TEXT NOT NULL DEFAULT 'pending',
  created_at TEXT NOT NULL, expires_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS child_credentials_pane ON child_credentials(host, herdr_session, pane_id);
CREATE TRIGGER IF NOT EXISTS child_credential_run_closed AFTER UPDATE OF state ON runs WHEN NEW.state IN ('stopped','exited') BEGIN UPDATE child_credentials SET state='revoked' WHERE run_id=NEW.id; END;
CREATE TRIGGER IF NOT EXISTS child_credential_bot_unlinked AFTER UPDATE OF managed_by,parent_bot_id,deleted_at ON bots WHEN NEW.managed_by<>'child' OR NEW.parent_bot_id IS NOT OLD.parent_bot_id OR NEW.deleted_at IS NOT NULL BEGIN UPDATE child_credentials SET state='revoked' WHERE child_bot_id=NEW.id; END;
CREATE TRIGGER IF NOT EXISTS child_credential_bot_deleted AFTER DELETE ON bots BEGIN UPDATE child_credentials SET state='revoked' WHERE child_bot_id=OLD.id OR parent_bot_id=OLD.id; END;
CREATE TRIGGER IF NOT EXISTS child_credential_run_deleted AFTER DELETE ON runs BEGIN UPDATE child_credentials SET state='revoked' WHERE run_id=OLD.id; END;
-- 預覽模式（issue #253）：頂層 bot 的專案起的 vite dev server。一顆 bot 一列；`status` 是 off／starting／running／failed，
-- `pane_id` 是放在該 bot 那個 tab 裡的 service pane，`off` 時是 NULL、`port` 也不再算被佔用。
CREATE TABLE IF NOT EXISTS bot_previews (
  bot_id TEXT PRIMARY KEY REFERENCES bots(id), host TEXT NOT NULL, pane_id TEXT, port INTEGER, dir TEXT,
  status TEXT NOT NULL, error TEXT, started_at TEXT, updated_at TEXT NOT NULL
);
-- 持久 intent（#355）：多步驟動作「已承諾、可能只做了一半」的紀錄，daemon 中途死掉後開機由 `intents` 模組接續。
-- 一列＝一件動作；同一目標同一種動作同時只能有一件開著（partial unique index）。見 `intents.rs`。
CREATE TABLE IF NOT EXISTS voice_transcription_requests (
    request_id TEXT PRIMARY KEY,
    fingerprint BLOB NOT NULL,
    completed INTEGER NOT NULL DEFAULT 0 CHECK (completed IN (0, 1))
);
CREATE TABLE IF NOT EXISTS intents (
  id TEXT PRIMARY KEY, kind TEXT NOT NULL, subject_id TEXT NOT NULL, host TEXT NOT NULL DEFAULT 'local',
  payload_json TEXT NOT NULL DEFAULT '{}', step TEXT,
  status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','running','done','failed','abandoned')),
  owner_boot TEXT, attempts INTEGER NOT NULL DEFAULT 0, last_error TEXT,
  created_at TEXT NOT NULL, updated_at TEXT NOT NULL, expires_at TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS intents_one_open ON intents(kind, subject_id) WHERE status IN ('pending','running');
-- 專案排程（使用者 2026-10-13）：schedule 是設定，schedule_occurrences 是帳本。occurrence 凍結 prompt／bot，
-- 綁定的 turn_id 與 conversation_id 寫在同一個交易裡；每個排程最多一筆未結束的 occurrence。
CREATE TABLE IF NOT EXISTS schedules (
  id TEXT PRIMARY KEY, project_id TEXT NOT NULL REFERENCES projects(id), bot_id TEXT NOT NULL REFERENCES bots(id),
  name TEXT NOT NULL, prompt TEXT NOT NULL,
  mode TEXT NOT NULL CHECK (mode IN ('once','interval','daily','weekly')),
  tz TEXT NOT NULL, spec_json TEXT NOT NULL,
  next_due TEXT, enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
  generation INTEGER NOT NULL DEFAULT 1, notify TEXT NOT NULL DEFAULT 'failure',
  -- 跑完就清空對話（issue #1779）：這顆排程的回合 done 之後，讓綁定的 Bot 開新對話。
  clear_after INTEGER NOT NULL DEFAULT 0 CHECK (clear_after IN (0,1)),
  -- 建立的冪等 key（同 project 內唯一）與內容 fingerprint：回應遺失後原樣重送，回原筆，不建第二顆。
  create_crid TEXT, create_fp TEXT,
  created_at TEXT NOT NULL, updated_at TEXT NOT NULL, deleted_at TEXT,
  -- 失敗重試（P2）：放在表尾，跟 ALTER 補欄位的結果一致（指紋才對得上）。
  retry_count INTEGER NOT NULL DEFAULT 0 CHECK (retry_count BETWEEN 0 AND 5),
  retry_interval_mins INTEGER NOT NULL DEFAULT 3 CHECK (retry_interval_mins BETWEEN 1 AND 1440),
  retry_deadline_mins INTEGER NOT NULL DEFAULT 15 CHECK (retry_deadline_mins BETWEEN 1 AND 10080),
  -- 每次從基準快照開始：runner 送出前先把 bot 重啟成 `codex fork <基準 session>`（bot_base_snapshots）。
  from_base INTEGER NOT NULL DEFAULT 0 CHECK (from_base IN (0,1)),
  -- 排程代號 S<code_no>：全域遞增、建立後不變、刪除（soft delete）不回收；0＝尚未補號（migrate 依建立時間回填）。
  code_no INTEGER NOT NULL DEFAULT 0
);
-- codex bot 的基準快照：使用者把某一刻的 context 鎖成基準（session id 與時間）；排程可選每次從它 fork。每顆 bot 至多一筆。
CREATE TABLE IF NOT EXISTS bot_base_snapshots (
  bot_id TEXT PRIMARY KEY REFERENCES bots(id), session_id TEXT NOT NULL, transcript_path TEXT,
  locked_at TEXT NOT NULL, locked_by TEXT NOT NULL
);
-- AG Man 為 agy 基準快照複製出來的對話（purpose：base＝凍結的基準、run＝每次 from-base 執行）。清除只刪這裡記的 id。
CREATE TABLE IF NOT EXISTS agy_conversation_copies (
  id TEXT PRIMARY KEY, bot_id TEXT NOT NULL, host TEXT NOT NULL, identity TEXT,
  purpose TEXT NOT NULL CHECK (purpose IN ('base','run')), run_id TEXT, created_at TEXT NOT NULL
);
-- agy 產圖（#2215）：回合開始時拍的快照（`before_json` NULL＝拍不到、整回合不收）與收集進度；`agy_images` 是收進來的圖（同一 bot 同內容只一列）。
CREATE TABLE IF NOT EXISTS agy_image_marks (
  turn_id TEXT PRIMARY KEY, bot_id TEXT NOT NULL, host TEXT NOT NULL, conversation_id TEXT NOT NULL,
  session_id TEXT, before_json TEXT,
  state TEXT NOT NULL CHECK (state IN ('open','done','skipped')),
  attempts INTEGER NOT NULL DEFAULT 0, next_at TEXT, created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS agy_image_marks_open ON agy_image_marks(created_at) WHERE state = 'open';
CREATE TABLE IF NOT EXISTS agy_images (
  bot_id TEXT NOT NULL, sha256 TEXT NOT NULL, attachment_id TEXT NOT NULL, turn_id TEXT,
  size INTEGER NOT NULL, created_at TEXT NOT NULL, PRIMARY KEY (bot_id, sha256)
);
CREATE INDEX IF NOT EXISTS agy_images_created ON agy_images(created_at);
CREATE INDEX IF NOT EXISTS schedules_project ON schedules(project_id, deleted_at);
CREATE UNIQUE INDEX IF NOT EXISTS schedules_create_key ON schedules(project_id, create_crid) WHERE create_crid IS NOT NULL;
CREATE TABLE IF NOT EXISTS schedule_occurrences (
  id TEXT PRIMARY KEY, schedule_id TEXT NOT NULL REFERENCES schedules(id),
  source TEXT NOT NULL CHECK (source IN ('scheduled','manual','dry_run')),
  scheduled_for TEXT NOT NULL, generation INTEGER NOT NULL,
  bot_id TEXT NOT NULL, prompt TEXT NOT NULL,
  client_request_id TEXT,
  -- unknown：綁定的 turn 送出後結果不明（delivery unknown），需要人工確認；不自動重送、不算未結束。
  status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','queued','done','failed','cancelled','unknown')),
  -- 等待的原因（pending 時）：bot_busy／stopping／maintenance／handed_off／bot_unavailable 等，給 UI 顯示。
  waiting_reason TEXT,
  -- 終態通知是否已送出（去重：狀態轉移只通知一次）。
  notified INTEGER NOT NULL DEFAULT 0 CHECK (notified IN (0,1)),
  merged_count INTEGER NOT NULL DEFAULT 0,
  conversation_id TEXT, turn_id TEXT, error TEXT,
  created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
  -- 結果與重試（P2）：放在表尾，跟 ALTER 補欄位的結果一致。
  outcome TEXT CHECK (outcome IN ('success','failed','refused','unknown')),
  outcome_summary TEXT, reply_message_id TEXT,
  attempt_no INTEGER NOT NULL DEFAULT 1, next_retry_at TEXT,
  -- 總花費時間（SCHEMA 91）：第一次開始執行（turn 送出；fork 重啟則從重啟開始）與目前這次 attempt 的開始時間。
  first_started_at TEXT, attempt_started_at TEXT,
  -- 這次 attempt 開始時 bot 的名稱、kind、模型、effort、身份快照（JSON）；不是現值。
  runner_json TEXT
);
CREATE TABLE IF NOT EXISTS schedule_attempts (
  occurrence_id TEXT NOT NULL REFERENCES schedule_occurrences(id), attempt_no INTEGER NOT NULL,
  turn_id TEXT, reply_message_id TEXT, outcome TEXT NOT NULL CHECK (outcome IN ('success','failed','refused','unknown')),
  outcome_summary TEXT NOT NULL, finished_at TEXT NOT NULL, started_at TEXT, runner_json TEXT,
  PRIMARY KEY (occurrence_id, attempt_no)
);
CREATE INDEX IF NOT EXISTS schedule_occ_turn ON schedule_occurrences(turn_id) WHERE turn_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS schedule_occ_trigger_once ON schedule_occurrences(schedule_id, scheduled_for) WHERE source = 'scheduled';
CREATE UNIQUE INDEX IF NOT EXISTS schedule_occ_one_open ON schedule_occurrences(schedule_id) WHERE status IN ('pending','queued');
CREATE UNIQUE INDEX IF NOT EXISTS schedule_occ_request ON schedule_occurrences(schedule_id, client_request_id) WHERE client_request_id IS NOT NULL;
-- 手動執行的 key → 實際落在哪一筆 occurrence（重試的權威：回應遺失後同 key 重送，回同一筆，不多排 turn）。
-- 不論合併進排程來的或手動來的 occurrence，都寫下這張表；schedule_occurrences.client_request_id 只留作稽核。
CREATE TABLE IF NOT EXISTS schedule_manual_requests (
  schedule_id TEXT NOT NULL REFERENCES schedules(id),
  client_request_id TEXT NOT NULL,
  occurrence_id TEXT NOT NULL REFERENCES schedule_occurrences(id),
  created_at TEXT NOT NULL,
  PRIMARY KEY (schedule_id, client_request_id)
);
-- 試跑的冪等鍵與正式手動執行分開；同一個鍵可安全用在兩種不同動作。
CREATE TABLE IF NOT EXISTS schedule_dry_run_requests (
  schedule_id TEXT NOT NULL REFERENCES schedules(id), client_request_id TEXT NOT NULL,
  occurrence_id TEXT NOT NULL REFERENCES schedule_occurrences(id), created_at TEXT NOT NULL,
  PRIMARY KEY (schedule_id, client_request_id)
);
-- 額度最後一次探測結果（issue #392）；daemon 重啟後先顯示這份，API 會標成 stale。
CREATE TABLE IF NOT EXISTS quota_cache (
  key TEXT PRIMARY KEY,
  quota_json TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
-- TUI 已回讀成功但 runtime_* 尚未落庫時的 DB-only retry debt。run_id 固定副作用目標，不得搬到新 run。
CREATE TABLE IF NOT EXISTS live_apply_debts (
  run_id TEXT PRIMARY KEY,
  bot_id TEXT NOT NULL,
  baseline_rev TEXT NOT NULL,
  target_rev TEXT NOT NULL,
  runtime_model TEXT,
  runtime_effort TEXT,
  runtime_fast INTEGER,
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS live_apply_debts_bot ON live_apply_debts(bot_id);
-- 對話輸入框還沒送出的草稿（使用者 2026-10-01，見 `drafts.rs`）：以 daemon 為準，每個瀏覽器共用。
-- key＝`bot:<id>`／`group:<project id>`；rev 每個 key 單調遞增；text 空字串＝已刪除（留墓碑，rev 才不會從頭來）。
CREATE TABLE IF NOT EXISTS composer_drafts (
  key TEXT PRIMARY KEY,
  text TEXT NOT NULL,
  rev INTEGER NOT NULL,
  updated_at TEXT NOT NULL
);
-- claude 倒回（SPEC §6.13）的倒回點：TUI 的 /rewind 不寫 transcript，下一次 --resume／fork 之前補一行錨點（`rewind/anchor.rs`）。
-- leaf_uuid NULL＝倒回到空對話；transcript_len＝倒回當時的長度，之後長出 user／assistant 列＝有新回合，作廢。
CREATE TABLE IF NOT EXISTS rewind_anchors (
  session_id TEXT PRIMARY KEY,
  bot_id TEXT NOT NULL,
  transcript_path TEXT NOT NULL,
  leaf_uuid TEXT,
  transcript_len INTEGER NOT NULL,
  created_at TEXT NOT NULL
);
-- 原生對話接不回的警告紀錄（issue #852，retire_context_lost 依 session id 精確撤銷，不誤撤其他 session 仍有效的警告）。
CREATE TABLE IF NOT EXISTS context_lost_notices (
  id TEXT PRIMARY KEY,
  bot_id TEXT NOT NULL REFERENCES bots(id),
  native_session_id TEXT,
  message_id TEXT NOT NULL,
  created_at TEXT NOT NULL,
  retired_at TEXT
);
CREATE INDEX IF NOT EXISTS context_lost_notices_bot_session ON context_lost_notices(bot_id, native_session_id);
-- #1944 B: private backend state; never part of state/message/share projections.
CREATE TABLE IF NOT EXISTS api_bot_sessions (
  id TEXT PRIMARY KEY,
  bot_id TEXT NOT NULL REFERENCES bots(id) ON DELETE CASCADE,
  owner_run_id TEXT REFERENCES runs(id) ON DELETE SET NULL,
  owner_turn_id TEXT REFERENCES turns(id) ON DELETE SET NULL,
  generation INTEGER NOT NULL CHECK(generation > 0),
  revision INTEGER NOT NULL DEFAULT 0 CHECK(revision >= 0),
  format_version INTEGER NOT NULL DEFAULT 1 CHECK(format_version = 1),
  checkpoint_json TEXT NOT NULL,
  created_at TEXT NOT NULL, updated_at TEXT NOT NULL, expires_at TEXT NOT NULL,
  retired_at TEXT
);
CREATE UNIQUE INDEX IF NOT EXISTS api_bot_one_live_session ON api_bot_sessions(bot_id) WHERE retired_at IS NULL;
CREATE TABLE IF NOT EXISTS api_bot_attempts (
  id TEXT PRIMARY KEY,
  session_id TEXT REFERENCES api_bot_sessions(id) ON DELETE SET NULL,
  bot_id TEXT REFERENCES bots(id) ON DELETE SET NULL,
  run_id TEXT REFERENCES runs(id) ON DELETE SET NULL,
  turn_id TEXT REFERENCES turns(id) ON DELETE SET NULL,
  generation INTEGER NOT NULL CHECK(generation > 0),
  ordinal INTEGER NOT NULL CHECK(ordinal >= 0),
  request_hash TEXT NOT NULL,
  requested_speed TEXT NOT NULL CHECK(requested_speed IN ('standard','fast')),
  actual_speed TEXT CHECK(actual_speed IN ('standard','fast')),
  state TEXT NOT NULL CHECK(state IN ('reserved','recorded','failed','unknown')),
  usage_json TEXT,
  reserved_microusd INTEGER NOT NULL CHECK(typeof(reserved_microusd) = 'integer' AND reserved_microusd >= 0),
  estimated_microusd INTEGER CHECK(estimated_microusd IS NULL OR (typeof(estimated_microusd) = 'integer' AND estimated_microusd >= 0)),
  pricing_version TEXT NOT NULL,
  created_at TEXT NOT NULL, finished_at TEXT,
  UNIQUE(session_id, turn_id, ordinal)
);
CREATE INDEX IF NOT EXISTS api_bot_attempts_created ON api_bot_attempts(created_at);
CREATE INDEX IF NOT EXISTS api_bot_attempts_turn ON api_bot_attempts(turn_id);
-- #1944 D1: private, inert until joined completion/recovery is wired.
CREATE TABLE IF NOT EXISTS api_bot_join_receipts (
  session_id TEXT NOT NULL REFERENCES api_bot_sessions(id) ON DELETE CASCADE,
  bot_id TEXT NOT NULL REFERENCES bots(id) ON DELETE CASCADE,
  run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
  turn_id TEXT NOT NULL REFERENCES turns(id) ON DELETE CASCADE,
  generation INTEGER NOT NULL CHECK(generation > 0),
  revision INTEGER NOT NULL CHECK(revision >= 0),
  outcome TEXT NOT NULL CHECK(outcome IN ('completed','failed','cancelled')),
  final_text TEXT,
  state TEXT NOT NULL DEFAULT 'pending' CHECK(state IN ('pending','applied','fenced')),
  created_at TEXT NOT NULL,
  processed_at TEXT,
  PRIMARY KEY(session_id, turn_id),
  CHECK((outcome = 'completed' AND final_text IS NOT NULL) OR (outcome != 'completed' AND final_text IS NULL)),
  CHECK(final_text IS NULL OR length(CAST(final_text AS BLOB)) <= 1048576),
  CHECK((state = 'pending' AND processed_at IS NULL) OR (state != 'pending' AND processed_at IS NOT NULL))
);
CREATE INDEX IF NOT EXISTS api_bot_join_receipts_pending ON api_bot_join_receipts(created_at, session_id, turn_id) WHERE state = 'pending';
-- 被拒回應記錄（fixture 迴歸庫與事故追蹤）：只存原始 usage 與 content 類型序列，不存任何訊息內容。
CREATE TABLE IF NOT EXISTS api_bot_rejected_responses (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  bot_id TEXT NOT NULL REFERENCES bots(id) ON DELETE CASCADE,
  turn_id TEXT NOT NULL,
  attempt_id TEXT NOT NULL,
  created_at TEXT NOT NULL,
  reason TEXT NOT NULL,
  response_model TEXT NOT NULL,
  stop_reason TEXT NOT NULL,
  usage_json TEXT NOT NULL,
  content_blocks_json TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_api_bot_rejected_responses_bot ON api_bot_rejected_responses(bot_id, id);
-- 「閒下來自動重啟套用更新」（2026-11-18）：使用者在更新確認框排的；bot 下一次閒置時重啟（resume 接回），重啟後清掉。
CREATE TABLE IF NOT EXISTS bot_update_restart (
  bot_id TEXT PRIMARY KEY REFERENCES bots(id) ON DELETE CASCADE,
  requested_at TEXT NOT NULL
);
-- codex session 血統（issue #1943 子票 A）：每個專案按模組線（line）記 CLI session；一條線最多一顆 checkpoint（派工的起點）。
CREATE TABLE IF NOT EXISTS lineage_sessions (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL REFERENCES projects(id),
  line TEXT NOT NULL,
  role TEXT NOT NULL DEFAULT 'worker' CHECK (role IN ('worker','thinker')),
  kind TEXT NOT NULL DEFAULT 'codex' CHECK (kind IN ('codex')),
  session_id TEXT NOT NULL,
  parent_session_id TEXT,
  context_tokens INTEGER,
  input_tokens INTEGER NOT NULL DEFAULT 0,
  cached_input_tokens INTEGER NOT NULL DEFAULT 0,
  output_tokens INTEGER NOT NULL DEFAULT 0,
  tokens_include_parent INTEGER NOT NULL DEFAULT 0,
  last_api_at TEXT,
  head_sha TEXT,
  state TEXT NOT NULL DEFAULT 'active' CHECK (state IN ('checkpoint','active','retired')),
  summary TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  UNIQUE (project_id, session_id)
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_lineage_sessions_checkpoint ON lineage_sessions(project_id, line) WHERE state = 'checkpoint';
CREATE INDEX IF NOT EXISTS idx_lineage_sessions_line ON lineage_sessions(project_id, line, state);
-- codex session 血統認領（issue #1943 子票 B1）：每條線同一時間最多一筆 open resume 認領（部分唯一索引）；fork 可並存。
CREATE TABLE IF NOT EXISTS lineage_claims (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL REFERENCES projects(id),
  line TEXT NOT NULL,
  mode TEXT NOT NULL CHECK (mode IN ('resume','fork')),
  holder_bot_id TEXT,
  base_session_id TEXT NOT NULL,
  base_head_sha TEXT,
  backup_session_id TEXT,
  work_session_id TEXT,
  state TEXT NOT NULL DEFAULT 'open' CHECK (state IN ('open','advanced','abandoned')),
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_lineage_claims_open_resume ON lineage_claims(project_id, line) WHERE mode = 'resume' AND state = 'open';
CREATE INDEX IF NOT EXISTS idx_lineage_claims_line ON lineage_claims(project_id, line, state);

-- 承諾帳本（防遺忘，第 1 階段 T1，2026-11-21）：專案私有事項主表與交接稽核事件，見 am-base ledger 模組。
-- 1. 專案私有承諾帳本主表
CREATE TABLE IF NOT EXISTS ledger_items (
    id                      TEXT PRIMARY KEY,              -- ULID
    project_id              TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    code_no                 INTEGER NOT NULL,              -- 專案內單調遞增短碼（顯示為 L1, L2... 對齊第 0 階段）
    source_message_id       TEXT REFERENCES messages(id) ON DELETE SET NULL,
    source_turn_id          TEXT REFERENCES turns(id) ON DELETE SET NULL,
    ordinal                 INTEGER NOT NULL DEFAULT 0,    -- 同一訊息拆項序號（0 為原始收件項，1..N 為拆出子項或後續承諾）
    title                   TEXT NOT NULL,                 -- 欠使用者的結果（短標題，<= 120 字）
    status                  TEXT NOT NULL DEFAULT 'untriaged'
                            CHECK (status IN (
                                'untriaged',               -- 待分流（剛收件）
                                'answered',                -- 當輪已答（無後續動作）
                                'following',               -- 待跟進（有後續承諾／派工／等待）
                                'clarifying',              -- 待向使用者釐清
                                'done',                    -- 完成（已向使用者閉環或確認）
                                'cancelled',               -- 取消（使用者明示不做）
                                'merged'                   -- 已併入他項（指向 merged_into_id）
                            )),
    accountable_role        TEXT NOT NULL DEFAULT 'manager',
    owner_bot_id            TEXT,                          -- 當前唯一承辦 bot ID（不設 ON DELETE CASCADE；NULL = 待接佇列）
    promised_by_bot_id      TEXT,                          -- 作出承諾的 bot ID（例：代班副管理者）
    relay_request_id        TEXT,                          -- 關聯的 relay_requests.id（副管理者代班改派／對帳用）
    assignment_id           TEXT,                          -- 關聯的派工／子任務標識（可選）
    deliverable             TEXT NOT NULL DEFAULT '',      -- 交付條件（什麼才算能向使用者交代）
    next_step               TEXT NOT NULL DEFAULT '',      -- 下一步具體動作
    wait_for                TEXT,                          -- 等待條件說明（例：等 child 完成／等使用者回覆）
    due_at                  TEXT,                          -- 下次檢查／提醒到期時間（RFC3339 ms UTC）
    merged_into_id          TEXT REFERENCES ledger_items(id) ON DELETE SET NULL,
    close_reason            TEXT,                          -- 完成／取消／合併原因
    version                 INTEGER NOT NULL DEFAULT 1,    -- 樂觀鎖版本號，每次狀態或承辦異動 +1
    last_reminded_version   INTEGER,                       -- 去重提醒：上次已提醒的 version
    last_reminded_stage     TEXT,                          -- 去重提醒：'untriaged' | 'due' | 'orphaned'
    last_reminded_at        TEXT,                          -- 去重提醒時間
    created_at              TEXT NOT NULL,
    updated_at              TEXT NOT NULL
);

-- 專案內短碼唯一（L1, L2...）
CREATE UNIQUE INDEX IF NOT EXISTS idx_ledger_items_project_code
    ON ledger_items(project_id, code_no);

-- 同一使用者訊息冪等收件（source_message_id 非空時，同一 ordinal 只建一次）
CREATE UNIQUE INDEX IF NOT EXISTS idx_ledger_items_source_msg_ordinal
    ON ledger_items(project_id, source_message_id, ordinal)
    WHERE source_message_id IS NOT NULL;

-- 查詢索引：依專案＋未結狀態＋承辦人、依訊息 ID 附掛、依 relay_request_id 對帳
CREATE INDEX IF NOT EXISTS idx_ledger_items_project_status_owner
    ON ledger_items(project_id, status, owner_bot_id, due_at);

CREATE INDEX IF NOT EXISTS idx_ledger_items_source_msg
    ON ledger_items(source_message_id)
    WHERE source_message_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_ledger_items_relay_req
    ON ledger_items(relay_request_id)
    WHERE relay_request_id IS NOT NULL;

-- 2. 承諾帳本交接與狀態稽核事件表（append-only）
CREATE TABLE IF NOT EXISTS ledger_events (
    id              TEXT PRIMARY KEY,
    item_id         TEXT NOT NULL REFERENCES ledger_items(id) ON DELETE CASCADE,
    project_id      TEXT NOT NULL,
    actor           TEXT NOT NULL,                         -- 'user' | 'daemon' | 'bot:<id>'
    action          TEXT NOT NULL,                         -- 'ingest' | 'triage' | 'split' | 'commit' | 'claim' | 'handback' | 'redirect' | 'orphan_reclaim' | 'status' | 'merge' | 'cancel'
    from_owner      TEXT,
    to_owner        TEXT,
    from_status     TEXT,
    to_status       TEXT,
    version         INTEGER NOT NULL,
    detail_json     TEXT NOT NULL DEFAULT '{}',
    created_at      TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_ledger_events_item
    ON ledger_events(item_id, created_at);
"#;

/// 這個 binary 認得的 schema 版本，存在 SQLite 內建的 `PRAGMA user_version`（跟資料庫檔案綁在一起，
/// 讀寫都在同一個交易裡，不像 `journal_mode` 那類 pragma 有「不能包進交易」的限制）。
///
/// **它是「最低相容 binary」的圍籬，不是 migration 帳本**（issue #72）：DB 記著 N，代表 `SCHEMA_VERSION`
/// 至少是 N 的 binary 才准開它，更舊的在 `migrate` 一開頭就拒絕，一個 DDL 都不碰（`daemon-update-kick.sh`
/// 那類滾動升級卡在舊 binary、或手動回滾時，不會拿過期的假設去讀、甚至用 `sync_trigger` 把守衛換回舊規則）。
/// 它不記錄「跑過哪幾號 migration」：`SCHEMA`／ALTER 名單／各子模組的 migrate 全是 `IF NOT EXISTS`／
/// `has_column` 檢查過的冪等操作，每次開 DB 全部重跑，實際長相由 [`schema_guard::check_drift`] 對著全新 DB 的
/// 標準答案核對。等真的出現非 additive 的資料轉換（改欄位型別、拆表、改約束得重建表），再引入照順序執行的
/// migration 框架。
///
/// **什麼時候升**：migrate 建出來的任何 schema 物件變了就升——不管是 `SCHEMA`、ALTER 名單還是哪個子模組，
/// 表、欄位、型別、預設值、約束、索引、trigger 內容（含由轉移表產生的守衛）都算，排版與註解不算。不靠人記：
/// `schema_guard` 的測試拿全新 DB 的指紋跟這裡最後一行比，對不上就紅，錯誤訊息會給出要加的那一行。
/// **只准在最後加一行，不准改既有的**——版本號沒動，舊 binary 就會照開它不懂的 schema。
///
/// 1～4 版在指紋之前。4 版之後又改過子模組 schema 卻沒升（`supervisor_approvals.request_reason`、
/// `release_triage` 表），同樣記著 4 的 DB 長相不一，所以從 5 開始釘。
pub const SCHEMA_HISTORY: &[(i64, &str)] = &[
    (5, "519fd4f808b8ac5b"),
    (6, "f75ac921663299da"),
    (7, "7372788a43638544"),
    (8, "3b7f1d3c6f8712de"),
    (9, "be0411b44c5111ab"),
    (10, "d17c9db38b9c22e7"),
    (11, "b2704fdf9aeb332c"),
    (12, "dd16404b83c0823f"),
    (13, "44c2487afdf01452"),
    (14, "0cb16547e439691a"),
    (15, "0cb16547e439691a"),
    (16, "cd536b2d4cda75e5"),
    (17, "b9b1eb7d09e3cb5b"),
    (18, "5df2ad9350704345"),
    (19, "5df2ad9350704345"),
    (20, "bfb00c5a78aa5503"),
    (21, "80f6adcef290b9e3"),
    (22, "23efc61b27d2a5a9"),
    (23, "8118ff0f6b5b3027"),
    (24, "190576f2d85181bd"),
    (25, "62482003005235be"),
    (26, "4631f4f3433fc553"),
    (27, "ec6860a3b46abdd7"),
    (28, "a713484136f43301"),
    (29, "bfd0564e8c1a8d5e"),
    (30, "db1edd18d6bf4693"),
    (31, "4aa40b8a872df7d8"),
    (32, "4376ae24058f9753"),
    (33, "ed264766628799b2"),
    (34, "1fb4da468542c3bb"),
    (35, "fe4e118f866a5cfd"),
    (36, "dea182f6831c676b"),
    (37, "5560444159e4c9a5"),
    (38, "f2d07b091615d3d7"),
    (39, "827c54df62168fe1"),
    (40, "715f4def20647528"),
    (41, "7891fefaecfdb8e0"),
    (42, "e3b7ca73b8056a33"),
    (43, "d554cdfaeba6efe4"),
    (44, "0d15873cf9a77b83"),
    (45, "e88ca2badecc5381"),
    (46, "0d415c91ca473b5e"),
    (47, "d9e8f995cf7cd191"),
    (48, "0883f7828daa3cda"),
    (49, "62625b15ce32c1d2"),
    (50, "22bdbf27a684cd91"),
    (51, "d22c0281cffb2f15"),
    (52, "2facd719ec482737"),
    (53, "27e8089933d86980"),
    (54, "0761ab4fd4f7886e"),
    (55, "3337f703704eed22"),
    (56, "08b0bd7b0cd32821"),
    (57, "97ff8e05ebd65f0c"),
    (58, "f1fafc8c7e9ef622"),
    (59, "1d4bdc902d82f33b"),
    (60, "174c28815b653271"),
    (61, "912947f9ac233189"),
    (62, "cf53e353ad0b9965"),
    (63, "56fa10c366935e77"),
    (64, "18d72ba10ff77a10"),
    (65, "243128a550c2ec96"),
    (66, "47e922c6f2ab97d9"),
    (67, "14ee6138116e5ba4"),
    (68, "26359d939fbd1275"),
    (69, "5c5a67ab8a3b16d2"),
    (70, "b87dfcf444f07cd0"),
    (71, "d32e25a1e3418557"),
    (72, "1ea615a552a5e0ad"),
    (73, "7b90de666223749d"),
    (74, "1b4fc0fe9e17728b"),
    (75, "dab5e06d25106ac2"),
    (76, "f00a57c2bd7cfbfa"),
    (77, "02d3beb36275b2dc"),
    (78, "7191b39c27eab19f"),
    (79, "a75a882aefa18996"),
    (80, "f2044f7ae8a9f49a"),
    (81, "791ac96276182d69"),
    (82, "c16167decdd32a1d"),
    (83, "cd92a0ee3855fbc4"),
    (84, "1f27b51cf6de802a"),
    (85, "e55cfce83db3cb81"),
    (86, "5cb62ec809c30f7a"),
    (87, "1b910d09bc467d22"),
    (88, "70e406f78e62381f"),
    (89, "e5a94923aaa5bbbf"),
    (90, "af38ef82eaedb7b4"),
    (91, "f6d42636bb336366"),
    (92, "e31b0a1f55e8ed41"),
    (93, "7f4b8aaaa990df4d"),
    (94, "7ee64d1c638b0801"),
    (95, "9823d73c31741f77"),
    (96, "e0364d581dcb0388"),
    (97, "e221e96c9fdae2a0"),
    (98, "8bda24e0822e32ff"),
    (99, "8392961c08c2cf76"),
    (100, "d159d420a712b673"),
    (101, "bdaf849a9896d73f"),
    // codex session 血統快取統計（issue #1943 子票 D，2026-11-21）：`lineage_sessions` input_tokens／cached_input_tokens／output_tokens。
    (102, "ff718b0b270a7fc9"),
    // codex session 血統 token 含父歷史標記（issue #1943 子票 D2，2026-11-21）：`lineage_sessions.tokens_include_parent`。
    (103, "e3ed0454395c06d0"),
    (104, "636d5dd624cfe7ab"),
    // 啟動時 `codex --version` 的版本記在 runs（issue #748，2026-11-23）：`runs.cli_version`。
    (105, "f681d6a1e504e1db"),
    // 一條龍升級串接（2026-11-25）：`cli_update_chains`、`cli_update_chain_members`。
    (106, "38c5ec0d631f7a40"),
    // 排程每次執行的 bot／模型快照（2026-11-25）：`schedule_occurrences.runner_json`、`schedule_attempts.runner_json`。
    (107, "b490bf1089d0f868"),
    // 一條龍升級同台依序安裝（2026-11-26）：`cli_update_chains.pending`、`cli_update_chains.rejected`。
    (108, "4feb69a023e760d7"),
    // agy 基準快照的對話複本登記（2026-11-26）：`agy_conversation_copies`，清除只刪 AG Man 自己建立的複本。
    (109, "44979bd0e42fa14c"),
    // turn 的停止原因（2026-11-26，issue #2218）：`turns.stop_reason`，回合被呼叫上限或軟時限提早收尾時寫入，排程據此判未完成。
    (110, "faa899d4cb32f7de"),
    (111, "7ccc79bda6fd7d45"),
    // 最近回合查詢的保溫與系統訊息 partial index（2026-11-26）：`turns_keep_warm`、`messages_system_conv`。
    (112, "56f8895dd103439d"),
    (113, "1a45813b3a9010a2"),
    (114, "f6bb57281254371e"),
    (115, "c3d576f8dd3b33cc"),
    (116, "7306cb7931167d93"),
    (117, "a172c038cfcbe20c"),
    (118, "adbb72ff777a278e"),
    (119, "d99c2438b9dfe767"),
    (120, "f805ae37211356f8"),
    (121, "d548c9808d7531ed"),
    (122, "36796fca992a8709"),
    // agy 插隊送出（issue #2341，2026-12-07）：`runs.agy_send_now`，啟動時帶了 send-immediately 的 run 記 1。
    (123, "f99c843d890fa4fa"),
    (124, "9521558589b200d2"),
];
pub const SCHEMA_VERSION: i64 = SCHEMA_HISTORY[SCHEMA_HISTORY.len() - 1].0;

/// **先讀後寫的交易一律用這支開**（`BEGIN IMMEDIATE`，#814／#723／#831）。
///
/// `pool.begin()` 是 deferred：第一句讀拿到讀快照，之後第一句寫才升級成寫交易。WAL 下這個升級**不跑 busy handler**：
/// 讀完之後別的 writer 剛 commit 過（快照過期，517 BUSY_SNAPSHOT）或正拿著寫鎖（SQLITE_BUSY），就直接
/// `database is locked`，`busy_timeout` 完全不管用——負載越高、背景寫入越多越容易撞到。這支在 BEGIN 就拿寫鎖，
/// 撞到只會等 `busy_timeout`，讀到的東西到 commit 之前也不會被別人改掉。
///
/// 第一句就是寫（INSERT／UPDATE／DELETE，含沒改到任何列的）的交易不用：那一句本身就照 busy handler 等鎖。
/// 寫鎖整個交易都握著，裡面不要等網路、herdr 或別的鎖。
pub async fn begin_write(pool: &SqlitePool) -> Result<sqlx::Transaction<'static, sqlx::Sqlite>, sqlx::Error> {
    pool.begin_with("BEGIN IMMEDIATE").await
}

/// 測試用：這條連線開的是哪個 DB 檔。沒有 bot／turn 可以當 race point 鑰匙的地方（各模組的 migrate）拿它當鑰匙，
/// 平行跑的別的測試開自己的 DB，不會吃到這個測試掛的動作。
#[cfg(any(test, feature = "test-hooks"))]
pub async fn file_key(conn: &mut sqlx::SqliteConnection) -> String {
    let rows: Vec<(i64, String, String)> = sqlx::query_as("PRAGMA database_list").fetch_all(&mut *conn).await.unwrap_or_default();
    rows.into_iter().find(|(_, name, _)| name == "main").map(|(_, _, file)| file).unwrap_or_default()
}

/// 裝一個 trigger，DB 裡那一份跟 `ddl` 不同就換掉（issue #186）。
///
/// 守衛的內容是由轉移表產生的（`turn_guard::guard_ddl`、`assignment_state::guard_ddl`）。以前用
/// `CREATE TRIGGER IF NOT EXISTS`：只有第一次建得進去，之後轉移表改了（新增或拿掉一條合法邊），舊 DB 裡那一份已經存在，
/// 守衛就永遠停在舊規則——新的合法轉移被擋下、拿掉的照樣放行。這裡每次開 DB 都拿 `sqlite_master.sql`（SQLite 存的是去掉
/// `IF NOT EXISTS` 的原文）跟現在的 DDL 比，不同才 DROP 再建，舊 DB 不必等人手動重建。呼叫端要在同一個交易裡：
/// 換到一半失敗整批回滾，不會留下一段沒有守衛的空窗。這裡先讀後寫，交易要用 [`begin_write`] 開（#831）。守衛內容變了一樣要升 [`SCHEMA_VERSION`]（issue #72）：
/// 不然舊 binary 開到這個 DB，會照它自己的轉移表把守衛換回舊規則。
pub async fn sync_trigger(conn: &mut sqlx::SqliteConnection, name: &str, ddl: &str) -> Result<()> {
    let want = ddl.trim().replacen("CREATE TRIGGER IF NOT EXISTS ", "CREATE TRIGGER ", 1);
    let have: Option<Option<String>> = sqlx::query_scalar("SELECT sql FROM sqlite_master WHERE type = 'trigger' AND name = ?")
        .bind(name)
        .fetch_optional(&mut *conn)
        .await?;
    #[cfg(any(test, feature = "test-hooks"))]
    crate::race_point::hit("sync_trigger_after_read", &file_key(&mut *conn).await).await;
    if have.flatten().as_deref() == Some(want.as_str()) {
        return Ok(());
    }
    sqlx::query(&format!("DROP TRIGGER IF EXISTS {name}")).execute(&mut *conn).await?;
    sqlx::query(&want).execute(&mut *conn).await.with_context(|| format!("create trigger {name}"))?;
    Ok(())
}

/// 開啟資料庫；feature 的 migration 清單由呼叫端給（順序即執行順序）。
pub async fn open_with(path: &Path, features: FeatureMigrations) -> Result<SqlitePool> {
    let opts = SqliteConnectOptions::new()
        .filename(path)
        .create_if_missing(true)
        .foreign_keys(true)
        .journal_mode(sqlx::sqlite::SqliteJournalMode::Wal)
        .busy_timeout(std::time::Duration::from_secs(10));
    {
        let mpool = SqlitePoolOptions::new()
            .max_connections(1)
            .connect_with(opts.clone())
            .await
            .with_context(|| format!("open sqlite {}", path.display()))?;
        let migration = migrate_with(&mpool, features).await;
        mpool.close().await;
        migration?;
    }
    let pool = SqlitePoolOptions::new()
        .max_connections(8)
        .connect_with(opts)
        .await
        .with_context(|| format!("open sqlite {}", path.display()))?;
    Ok(pool)
}

async fn migrate_with(pool: &SqlitePool, features: FeatureMigrations) -> Result<()> {
    apply_migrations_with(pool, features).await?;
    schema_guard::check_drift_with(pool, features).await?;
    let stored: i64 = sqlx::query_scalar("PRAGMA user_version").fetch_one(pool).await?;
    if stored < SCHEMA_VERSION {
        sqlx::query(&format!("PRAGMA user_version = {SCHEMA_VERSION}")).execute(pool).await.context("stamp schema version")?;
    }
    Ok(())
}

/// Only the current schema is supported: older databases are not upgraded. Leftover tables of
/// removed features (`teams`, `team_*`) may exist; nothing reads them.
///
/// SCHEMA 與下面的 additive ALTER 包在同一個 transaction 裡：中途失敗（例如舊庫留下的資料
/// 違反新加的 UNIQUE INDEX）要整批回滾，不留半套 schema，重跑才會從乾淨的起點重新開始
/// （issue #58）。裡面全是 SQLite 認得在交易內執行的 DDL（`CREATE TABLE`／`CREATE INDEX`／
/// `ALTER TABLE ADD COLUMN`），沒有 `VACUUM`／`ATTACH`／`PRAGMA journal_mode` 這類定義上就
/// 不能包進交易的動作。下面各子模組自己的 `migrate`（`supervisor::store`、`read_marks`、
/// `panes`、`herdr_maintenance`、`identity_prefs`）不在這個交易裡：它們各自維護自己那張表，
/// 風險最高的「加欄＋回填」已經各自包了自己的 transaction（見 `read_marks::migrate`、
/// `supervisor::roles::migrate` 的 `claimed_by`），要把全部子模組併進同一個跨檔案交易得先把
/// 它們的 `&SqlitePool` 簽名都換成共用的連線／交易 handle，範圍超出這張 issue，先不動。
///
/// 進交易之前先比對 [`SCHEMA_VERSION`]：資料庫記的版本比這顆 binary 認得的還新，代表有更新版的
/// binary 已經動過這個檔案——直接拒絕，一個 SCHEMA／ALTER 都不碰，不要拿舊的欄位假設去讀一個看
/// 不懂的資料庫（issue #72）。版本戳記由 [`migrate`] 在全部子模組 migrate 與漂移核對通過之後才蓋，中途失敗時
/// 版本號維持原樣，不能宣稱「已經是這個版本」卻沒有真的套用成功。
///
/// 不含最後的漂移核對：`schema_guard` 拿它在全新的 in-memory DB 上跑一次，當 schema 的標準答案。
async fn apply_migrations_with(pool: &SqlitePool, features: FeatureMigrations) -> Result<()> {
    apply_migrations_inner(pool, false, features).await
}

async fn apply_migrations_inner(pool: &SqlitePool, fail_after_spawn_hints_drop: bool, features: FeatureMigrations) -> Result<()> {
    let mut tx = begin_write(pool).await?;
    let stored_version: i64 = sqlx::query_scalar("PRAGMA user_version").fetch_one(&mut *tx).await?;
    #[cfg(any(test, feature = "test-hooks"))]
    crate::race_point::hit("schema_after_version_read", &file_key(&mut tx).await).await;
    anyhow::ensure!(
        stored_version <= SCHEMA_VERSION,
        "資料庫的 schema 版本是 {stored_version}，這顆 daemon 只認得到 {SCHEMA_VERSION}（比較舊）。\
         代表已經有更新版的 daemon 動過這個檔案；請先把這顆升級到那個版本以上，不要用舊版繼續開它。"
    );
    let had_queue_class = has_column(&mut *tx, "turns", "queue_class").await?;
    for stmt in SCHEMA.split(";\n") {
        let s = stmt.trim();
        if s.is_empty() {
            continue;
        }
        sqlx::query(s).execute(&mut *tx).await.with_context(|| format!("apply schema: {s}"))?;
    }
    rebuild_schedule_occurrences_for_dry_run(&mut tx).await?;
    rebuild_spawn_hints_host_key(&mut tx, fail_after_spawn_hints_drop).await?;
    if !has_column(&mut *tx, "spawn_claims", "parent_run_id").await? {
        sqlx::query("CREATE TABLE spawn_claims_scoped (
            pane_id TEXT NOT NULL, host TEXT NOT NULL, bot_id TEXT NOT NULL REFERENCES bots(id),
            parent_run_id TEXT, herdr_session TEXT NOT NULL DEFAULT '',
            created_at TEXT NOT NULL, PRIMARY KEY(host, herdr_session, pane_id))").execute(&mut *tx).await?;
        sqlx::query("INSERT INTO spawn_claims_scoped (pane_id,host,bot_id,created_at,herdr_session)
            SELECT old.pane_id,old.host,old.bot_id,old.created_at,
                (SELECT CASE WHEN COUNT(DISTINCT r.herdr_session)=1 THEN MIN(r.herdr_session) ELSE '' END
                 FROM runs r JOIN bots b ON b.id=r.bot_id JOIN projects p ON p.id=b.project_id
                 WHERE COALESCE(r.host,p.host)=old.host AND r.state IN ('starting','running','stopping')
                   AND b.deleted_at IS NULL AND p.deleted_at IS NULL AND TRIM(COALESCE(r.herdr_session,''))<>'')
            FROM spawn_claims old").execute(&mut *tx).await?;
        sqlx::query("DROP TABLE spawn_claims").execute(&mut *tx).await?;
        sqlx::query("ALTER TABLE spawn_claims_scoped RENAME TO spawn_claims").execute(&mut *tx).await?;
    }
    for (table, col, ddl) in [
        ("runs", "pane_typed", "ALTER TABLE runs ADD COLUMN pane_typed INTEGER NOT NULL DEFAULT 0"),
        ("turns", "resend_count", "ALTER TABLE turns ADD COLUMN resend_count INTEGER NOT NULL DEFAULT 0"),
        ("turns", "delivery_verified", "ALTER TABLE turns ADD COLUMN delivery_verified INTEGER NOT NULL DEFAULT 1"),
        ("turns", "flush_retries", "ALTER TABLE turns ADD COLUMN flush_retries INTEGER NOT NULL DEFAULT 0"),
        ("turns", "next_flush_at", "ALTER TABLE turns ADD COLUMN next_flush_at TEXT"),
        ("turns", "auto_resend", "ALTER TABLE turns ADD COLUMN auto_resend INTEGER NOT NULL DEFAULT 1"),
        ("turns", "claimed_from_queue", "ALTER TABLE turns ADD COLUMN claimed_from_queue INTEGER NOT NULL DEFAULT 0"),
        ("turns", "rollout_waits", "ALTER TABLE turns ADD COLUMN rollout_waits INTEGER NOT NULL DEFAULT 0"),
        ("turns", "rollout_wait_key", "ALTER TABLE turns ADD COLUMN rollout_wait_key TEXT"),
        ("turns", "delivered_at", "ALTER TABLE turns ADD COLUMN delivered_at TEXT"),
        ("turns", "restamp_pending", "ALTER TABLE turns ADD COLUMN restamp_pending INTEGER NOT NULL DEFAULT 0"),
        ("turns", "quota_hold", "ALTER TABLE turns ADD COLUMN quota_hold TEXT"),
        ("turns", "awaits_start", "ALTER TABLE turns ADD COLUMN awaits_start INTEGER NOT NULL DEFAULT 0"),
        ("turns", "start_error", "ALTER TABLE turns ADD COLUMN start_error TEXT"),
        ("turns", "awaits_idle", "ALTER TABLE turns ADD COLUMN awaits_idle INTEGER NOT NULL DEFAULT 0"),
        ("turns", "composer_draft_proof", "ALTER TABLE turns ADD COLUMN composer_draft_proof TEXT"),
        ("turns", "queue_class", "ALTER TABLE turns ADD COLUMN queue_class TEXT NOT NULL DEFAULT 'user' CHECK (queue_class IN ('user','relay','daemon'))"),
        (
            "attachments",
            "state",
            "ALTER TABLE attachments ADD COLUMN state TEXT NOT NULL DEFAULT 'ready' CHECK (state IN ('staging','ready','failed'))",
        ),
        ("runs", "agent_status_since", "ALTER TABLE runs ADD COLUMN agent_status_since TEXT"),
        ("runs", "subagent_json", "ALTER TABLE runs ADD COLUMN subagent_json TEXT"),
        ("runs", "resume_outcome", "ALTER TABLE runs ADD COLUMN resume_outcome TEXT"),
        ("bots", "instruction_files", "ALTER TABLE bots ADD COLUMN instruction_files TEXT"),
        ("runs", "runtime_identity", "ALTER TABLE runs ADD COLUMN runtime_identity TEXT"),
        ("bot_previews", "source", "ALTER TABLE bot_previews ADD COLUMN source TEXT NOT NULL DEFAULT 'spawned'"),
        ("bot_previews", "pid", "ALTER TABLE bot_previews ADD COLUMN pid INTEGER"),
        ("bot_previews", "command", "ALTER TABLE bot_previews ADD COLUMN command TEXT"),
        ("bot_previews", "kind", "ALTER TABLE bot_previews ADD COLUMN kind TEXT"),
        ("bots", "primary_position", "ALTER TABLE bots ADD COLUMN primary_position INTEGER NOT NULL DEFAULT 0"),
        ("messages", "rewound_at", "ALTER TABLE messages ADD COLUMN rewound_at TEXT"),
        ("bots", "launch_rev", "ALTER TABLE bots ADD COLUMN launch_rev TEXT"),
        ("api_bot_attempts", "provider", "ALTER TABLE api_bot_attempts ADD COLUMN provider TEXT NOT NULL DEFAULT 'anthropic' CHECK(provider IN ('anthropic','openai'))"),
        ("api_bot_attempts", "service_tier", "ALTER TABLE api_bot_attempts ADD COLUMN service_tier TEXT"),
        ("runs", "launch_rev", "ALTER TABLE runs ADD COLUMN launch_rev TEXT"),
        ("messages", "relay_unverified", "ALTER TABLE messages ADD COLUMN relay_unverified INTEGER NOT NULL DEFAULT 0"),
        ("messages", "relay_turn_id", "ALTER TABLE messages ADD COLUMN relay_turn_id TEXT"),
        ("runs", "exit_reason", "ALTER TABLE runs ADD COLUMN exit_reason TEXT"),
        (
            "messages",
            "sent_via",
            "ALTER TABLE messages ADD COLUMN sent_via TEXT CHECK (sent_via IN ('send_now','supplement'))",
        ),
        ("runs", "live_rev", "ALTER TABLE runs ADD COLUMN live_rev TEXT"),
        ("runs", "terminal_id", "ALTER TABLE runs ADD COLUMN terminal_id TEXT"),
        ("runs", "transcript_baseline_at", "ALTER TABLE runs ADD COLUMN transcript_baseline_at TEXT"),
        ("runs", "host", "ALTER TABLE runs ADD COLUMN host TEXT"),
        ("runs", "host_generation", "ALTER TABLE runs ADD COLUMN host_generation INTEGER"),
        ("runs", "codex_instant_interrupt", "ALTER TABLE runs ADD COLUMN codex_instant_interrupt INTEGER"),
        ("runs", "agy_send_now", "ALTER TABLE runs ADD COLUMN agy_send_now INTEGER"),
        ("messages", "keep_warm", "ALTER TABLE messages ADD COLUMN keep_warm INTEGER NOT NULL DEFAULT 0"),
        ("messages", "reply_quote_json", "ALTER TABLE messages ADD COLUMN reply_quote_json TEXT"),
        ("projects", "handed_off_to", "ALTER TABLE projects ADD COLUMN handed_off_to TEXT"),
        ("projects", "mode", "ALTER TABLE projects ADD COLUMN mode TEXT NOT NULL DEFAULT 'parent_child'"),
        ("bots", "role", "ALTER TABLE bots ADD COLUMN role TEXT"),
        ("runs", "runtime_role_policy", "ALTER TABLE runs ADD COLUMN runtime_role_policy TEXT"),
        ("runs", "daemon_url_injected", "ALTER TABLE runs ADD COLUMN daemon_url_injected INTEGER NOT NULL DEFAULT 0"),
        ("runs", "policy_rev", "ALTER TABLE runs ADD COLUMN policy_rev TEXT"),
        ("runs", "cli_version", "ALTER TABLE runs ADD COLUMN cli_version TEXT"),
        ("turns", "source_event_id", "ALTER TABLE turns ADD COLUMN source_event_id TEXT"),
        ("schedules", "clear_after", "ALTER TABLE schedules ADD COLUMN clear_after INTEGER NOT NULL DEFAULT 0 CHECK (clear_after IN (0,1))"),
        ("schedules", "retry_count", "ALTER TABLE schedules ADD COLUMN retry_count INTEGER NOT NULL DEFAULT 0 CHECK (retry_count BETWEEN 0 AND 5)"),
        ("schedules", "retry_interval_mins", "ALTER TABLE schedules ADD COLUMN retry_interval_mins INTEGER NOT NULL DEFAULT 3 CHECK (retry_interval_mins BETWEEN 1 AND 1440)"),
        ("schedules", "retry_deadline_mins", "ALTER TABLE schedules ADD COLUMN retry_deadline_mins INTEGER NOT NULL DEFAULT 15 CHECK (retry_deadline_mins BETWEEN 1 AND 10080)"),
        ("schedule_occurrences", "first_started_at", "ALTER TABLE schedule_occurrences ADD COLUMN first_started_at TEXT"),
        ("schedule_occurrences", "attempt_started_at", "ALTER TABLE schedule_occurrences ADD COLUMN attempt_started_at TEXT"),
        ("schedule_attempts", "started_at", "ALTER TABLE schedule_attempts ADD COLUMN started_at TEXT"),
        ("schedule_occurrences", "runner_json", "ALTER TABLE schedule_occurrences ADD COLUMN runner_json TEXT"),
        ("schedule_attempts", "runner_json", "ALTER TABLE schedule_attempts ADD COLUMN runner_json TEXT"),
        ("schedules", "from_base", "ALTER TABLE schedules ADD COLUMN from_base INTEGER NOT NULL DEFAULT 0 CHECK (from_base IN (0,1))"),
        ("schedules", "code_no", "ALTER TABLE schedules ADD COLUMN code_no INTEGER NOT NULL DEFAULT 0"),
        ("schedule_occurrences", "slot_label", "ALTER TABLE schedule_occurrences ADD COLUMN slot_label TEXT"),
        ("schedule_occurrences", "outcome", "ALTER TABLE schedule_occurrences ADD COLUMN outcome TEXT CHECK (outcome IN ('success','failed','refused','unknown'))"),
        ("schedule_occurrences", "outcome_summary", "ALTER TABLE schedule_occurrences ADD COLUMN outcome_summary TEXT"),
        ("schedule_occurrences", "reply_message_id", "ALTER TABLE schedule_occurrences ADD COLUMN reply_message_id TEXT"),
        ("schedule_occurrences", "attempt_no", "ALTER TABLE schedule_occurrences ADD COLUMN attempt_no INTEGER NOT NULL DEFAULT 1"),
        ("schedule_occurrences", "next_retry_at", "ALTER TABLE schedule_occurrences ADD COLUMN next_retry_at TEXT"),
        ("relay_requests", "track", "ALTER TABLE relay_requests ADD COLUMN track TEXT"),
        ("bots", "manager_use", "ALTER TABLE bots ADD COLUMN manager_use INTEGER NOT NULL DEFAULT 1"),
        ("projects", "executor_pool_json", "ALTER TABLE projects ADD COLUMN executor_pool_json TEXT NOT NULL DEFAULT '{}'"),
        ("bots", "track", "ALTER TABLE bots ADD COLUMN track TEXT"),
        ("bots", "runtime_override_json", "ALTER TABLE bots ADD COLUMN runtime_override_json TEXT"),
        ("turns", "cache_ttl_secs", "ALTER TABLE turns ADD COLUMN cache_ttl_secs INTEGER NOT NULL DEFAULT 300"),
        ("turns", "stop_reason", "ALTER TABLE turns ADD COLUMN stop_reason TEXT"),
        ("turns", "claude_submit_event_id", "ALTER TABLE turns ADD COLUMN claude_submit_event_id TEXT"),
        ("turns", "agy_not_idle_at", "ALTER TABLE turns ADD COLUMN agy_not_idle_at INTEGER"),
        ("projects", "role_policy_json", "ALTER TABLE projects ADD COLUMN role_policy_json TEXT NOT NULL DEFAULT '{}'"),
        ("projects", "deputy_bot_id", "ALTER TABLE projects ADD COLUMN deputy_bot_id TEXT"),
        ("projects", "deputy_after_sec", "ALTER TABLE projects ADD COLUMN deputy_after_sec INTEGER"),
        ("relay_requests", "redirected_from", "ALTER TABLE relay_requests ADD COLUMN redirected_from TEXT"),
        ("relay_requests", "redirected_at", "ALTER TABLE relay_requests ADD COLUMN redirected_at TEXT"),
        ("relay_requests", "digest_at", "ALTER TABLE relay_requests ADD COLUMN digest_at TEXT"),
        ("relay_requests", "cluster", "ALTER TABLE relay_requests ADD COLUMN cluster TEXT"),
        ("relay_requests", "cluster_key", "ALTER TABLE relay_requests ADD COLUMN cluster_key TEXT"),
        ("relay_requests", "origin_request_id", "ALTER TABLE relay_requests ADD COLUMN origin_request_id TEXT"),
        ("projects", "executor_grants_json", "ALTER TABLE projects ADD COLUMN executor_grants_json TEXT NOT NULL DEFAULT '[]'"),
        ("messages", "relay_auth", "ALTER TABLE messages ADD COLUMN relay_auth TEXT"),
        ("projects", "specialist_dispatch", "ALTER TABLE projects ADD COLUMN specialist_dispatch INTEGER NOT NULL DEFAULT 1"),
        ("ledger_items", "deploy_sha", "ALTER TABLE ledger_items ADD COLUMN deploy_sha TEXT"),
        ("ledger_items", "last_reminded_count", "ALTER TABLE ledger_items ADD COLUMN last_reminded_count INTEGER NOT NULL DEFAULT 0"),
        // codex session 血統快取統計（issue #1943 子票 D，2026-11-21）：lineage_sessions.input_tokens / cached_input_tokens / output_tokens
        ("lineage_sessions", "input_tokens", "ALTER TABLE lineage_sessions ADD COLUMN input_tokens INTEGER NOT NULL DEFAULT 0"),
        ("lineage_sessions", "cached_input_tokens", "ALTER TABLE lineage_sessions ADD COLUMN cached_input_tokens INTEGER NOT NULL DEFAULT 0"),
        ("lineage_sessions", "output_tokens", "ALTER TABLE lineage_sessions ADD COLUMN output_tokens INTEGER NOT NULL DEFAULT 0"),
        // codex session 血統 token 含父歷史標記（issue #1943 子票 D2，2026-11-21）：父尚未記帳時保留原值並標記
        ("lineage_sessions", "tokens_include_parent", "ALTER TABLE lineage_sessions ADD COLUMN tokens_include_parent INTEGER NOT NULL DEFAULT 0"),
        ("bots", "deleted_cfg_json", "ALTER TABLE bots ADD COLUMN deleted_cfg_json TEXT"),
    ] {
        if !has_column(&mut *tx, table, col).await? {
            sqlx::query(ddl).execute(&mut *tx).await.with_context(|| format!("add {table}.{col}"))?;
        }
    }
    let unnumbered: Vec<String> = sqlx::query_scalar("SELECT id FROM schedules WHERE code_no = 0 ORDER BY created_at, id").fetch_all(&mut *tx).await.context("list unnumbered schedules")?;
    if !unnumbered.is_empty() {
        let mut next: i64 = sqlx::query_scalar("SELECT COALESCE(MAX(code_no),0) FROM schedules").fetch_one(&mut *tx).await.context("max schedules.code_no")?;
        for id in unnumbered {
            next += 1;
            sqlx::query("UPDATE schedules SET code_no = ? WHERE id = ?").bind(next).bind(id).execute(&mut *tx).await.context("backfill schedules.code_no")?;
        }
    }
    if !had_queue_class {
        for name in ["turns_one_queued", "turns_one_queued_user", "turns_one_queued_daemon", "turns_one_queued_relay"] {
            sqlx::query(&format!("DROP INDEX IF EXISTS {name}")).execute(&mut *tx).await?;
        }
        sqlx::query(
            "UPDATE turns AS t
                SET queue_class = CASE
                  WHEN EXISTS (SELECT 1 FROM messages m WHERE m.turn_id=t.id AND m.role='user' AND m.relay_from='daemon') THEN 'daemon'
                  WHEN EXISTS (SELECT 1 FROM messages m WHERE m.turn_id=t.id AND m.role='user' AND m.relay_from IS NOT NULL) THEN 'relay'
                  ELSE 'user'
                END
              WHERE t.status='queued'",
        )
        .execute(&mut *tx)
        .await
        .context("backfill queued turn classes")?;
    }
    for (name, class) in [("turns_one_queued_user", "user"), ("turns_one_queued_relay", "relay"), ("turns_one_queued_daemon", "daemon")] {
        sqlx::query(&format!("CREATE UNIQUE INDEX IF NOT EXISTS {name} ON turns(conversation_id) WHERE status='queued' AND queue_class='{class}'"))
            .execute(&mut *tx)
            .await
            .with_context(|| format!("index turns queued {class} lane"))?;
    }
    // 排隊與送達臨界區的查詢（flush、safety 每 15 秒逐 bot、`acquire_lease`）原本都會全表掃 turns（4 萬列）：
    // `status` 只有 queued／in_flight 會被問到，partial index 只收這兩種（SQLite 要看到查詢的 status 條件才用得上，
    // 所以 `DELIVERY_CRITICAL_PREDICATE` 自己也帶 `status IN (…)`）。
    sqlx::query("CREATE INDEX IF NOT EXISTS turns_queued_lane ON turns(conversation_id) WHERE status = 'queued'")
        .execute(&mut *tx)
        .await
        .context("index turns queued lane")?;
    sqlx::query("CREATE INDEX IF NOT EXISTS turns_active_status ON turns(status, conversation_id) WHERE status IN ('queued', 'in_flight')")
        .execute(&mut *tx)
        .await
        .context("index turns active status")?;
    sqlx::query("CREATE INDEX IF NOT EXISTS turns_keep_warm ON turns(conversation_id, completed_at) WHERE (client_request_id LIKE 'keep-warm:%' OR client_request_id LIKE 'keepalive:%')")
        .execute(&mut *tx)
        .await
        .context("index turns keep warm")?;
    sqlx::query("CREATE INDEX IF NOT EXISTS messages_system_conv ON messages(conversation_id, created_at) WHERE role = 'system'")
        .execute(&mut *tx)
        .await
        .context("index messages system")?;
    sqlx::query("CREATE UNIQUE INDEX IF NOT EXISTS turns_source_event ON turns(source_event_id) WHERE source_event_id IS NOT NULL")
        .execute(&mut *tx)
        .await
        .context("index turns.source_event_id")?;
    sqlx::query("CREATE UNIQUE INDEX IF NOT EXISTS turns_claude_submit_event ON turns(claude_submit_event_id) WHERE claude_submit_event_id IS NOT NULL")
        .execute(&mut *tx)
        .await
        .context("index turns.claude_submit_event_id")?;
    sqlx::query(
        "UPDATE turns SET restamp_pending=1
          WHERE restamp_pending=0 AND delivered_at IS NOT NULL
            AND julianday(delivered_at) - julianday(created_at) > 5.0 / 86400.0
            AND EXISTS (SELECT 1 FROM messages m WHERE m.turn_id=turns.id AND m.role='user'
                         AND m.sent_via IS NULL AND m.created_at < turns.delivered_at)",
    )
    .execute(&mut *tx)
    .await
    .context("re-arm queued prompt restamps left behind before issue #738")?;
    sync_trigger(&mut tx, "relay_named_cluster_key_on_insert", r#"CREATE TRIGGER relay_named_cluster_key_on_insert AFTER INSERT ON relay_requests
        WHEN NEW.cluster IS NOT NULL AND substr(NEW.cluster,1,5) <> 'auto:' AND NEW.cluster_key IS NULL
        BEGIN
          UPDATE relay_requests SET cluster_key = (SELECT json_object('project_id', project_id, 'kind', kind,
              'model', coalesce(model,''), 'effort', coalesce(effort,''), 'identity', coalesce(identity,'')) FROM bots WHERE id=NEW.to_bot_id)
          WHERE id=NEW.id;
        END"#).await.context("create named cluster key trigger")?;
    rebuild_bot_previews_fk(&mut tx).await?;
    sync_trigger(&mut tx, "schedule_retry_deadline", r#"CREATE TRIGGER IF NOT EXISTS schedule_retry_deadline BEFORE UPDATE OF status ON turns
WHEN OLD.status = 'queued' AND NEW.status = 'in_flight' AND EXISTS (
  SELECT 1 FROM schedule_occurrences o JOIN schedules s ON s.id = o.schedule_id
  WHERE o.turn_id = NEW.id AND o.status = 'queued' AND o.attempt_no > 1
    AND (o.attempt_no > s.retry_count + 1 OR julianday('now') > julianday(o.scheduled_for) + s.retry_deadline_mins / 1440.0)
)
BEGIN SELECT RAISE(ABORT, 'schedule_retry_deadline'); END;"#).await?;
    sync_trigger(
        &mut tx,
        "api_bot_attempts_provider_immutable",
        "CREATE TRIGGER api_bot_attempts_provider_immutable BEFORE UPDATE OF provider ON api_bot_attempts
           WHEN OLD.provider IS NOT NEW.provider
         BEGIN SELECT RAISE(ABORT, 'api_bot_attempts.provider is immutable'); END",
    )
    .await
    .context("create api_bot_attempts provider immutability trigger")?;
    sqlx::query("CREATE INDEX IF NOT EXISTS api_bot_attempts_provider_created ON api_bot_attempts(provider, created_at)").execute(&mut *tx).await.context("index api_bot_attempts provider")?;
    sync_trigger(
        &mut tx,
        "runs_agent_status_since",
        "CREATE TRIGGER runs_agent_status_since AFTER UPDATE OF agent_status ON runs
           WHEN OLD.agent_status IS NOT NEW.agent_status
         BEGIN
           UPDATE runs SET agent_status_since = strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id = NEW.id;
         END",
    )
    .await
    .context("create runs_agent_status_since trigger")?;
    sync_trigger(
        &mut tx,
        "claude_idle_receipt_on_work",
        "CREATE TRIGGER claude_idle_receipt_on_work AFTER UPDATE OF agent_status, state ON runs
           WHEN (OLD.agent_status IS NOT NEW.agent_status AND NEW.agent_status <> 'idle')
             OR (OLD.state = 'running' AND NEW.state <> 'running')
         BEGIN
           DELETE FROM claude_idle_receipts WHERE run_id=NEW.id;
         END",
    )
    .await
    .context("create claude_idle_receipt_on_work trigger")?;
    sync_trigger(
        &mut tx,
        "messages_keep_warm_mark",
        &format!(
            "CREATE TRIGGER messages_keep_warm_mark AFTER INSERT ON messages
               WHEN NEW.turn_id IS NOT NULL AND EXISTS (SELECT 1 FROM turns t WHERE t.id = NEW.turn_id AND {})
             BEGIN
               UPDATE messages SET keep_warm = 1 WHERE id = NEW.id;
             END",
            predicates::keep_warm_crid_sql("t.client_request_id")
        ),
    )
    .await
    .context("create messages_keep_warm_mark trigger")?;
    sqlx::query(&format!(
        "UPDATE messages SET keep_warm = 1
          WHERE keep_warm = 0 AND turn_id IN (SELECT t.id FROM turns t WHERE {})",
        predicates::keep_warm_crid_sql("t.client_request_id")
    ))
    .execute(&mut *tx)
    .await
    .context("backfill messages.keep_warm")?;
    sqlx::query(
        "UPDATE bots SET model = CASE model
             WHEN 'gpt-5.6-sol' THEN 'gpt-6-sol'
             WHEN 'gpt-5.6-terra' THEN 'gpt-6-sol'
             WHEN 'gpt-5.6-luna' THEN 'gpt-6-luna'
         END
         WHERE kind='codex' AND model IN ('gpt-5.6-sol','gpt-5.6-terra','gpt-5.6-luna')",
    )
    .execute(&mut *tx)
    .await
    .context("remap retired Codex models")?;
    sqlx::query("UPDATE bots SET model='claude-opus-5-5' WHERE kind='claude' AND model='opus'")
        .execute(&mut *tx).await.context("remap retired Claude alias")?;
    sqlx::query(
        "UPDATE turns SET delivery_verified = 1
          WHERE delivery_verified = 0 AND status = 'completed'
            AND native_turn_id IS NOT NULL AND source_event_id IS NOT NULL",
    )
    .execute(&mut *tx)
    .await
    .context("backfill turns.delivery_verified for hook-completed turns")?;
    turn_guard::install_guard(&mut tx).await.context("create turns_status_transition trigger")?;
    widen_bots_kind_check(&mut tx).await?;
    tx.commit().await?;
    for (_name, feature_migrate) in features {
        feature_migrate(pool).await?;
    }
    Ok(())
}

/// crate 內測試拿到與正式啟動同一份 schema（不帶子模組 feature 的 migration）。
#[cfg(test)]
pub(crate) async fn migrate_for_crate_tests(pool: &SqlitePool) -> Result<()> {
    migrate_with(pool, &[]).await
}

/// Test-only entry points accept the composition's migration list so this crate does not own app migrations.
#[cfg(feature = "test-hooks")]
pub async fn migrate_for_test(pool: &SqlitePool, features: FeatureMigrations) -> Result<()> {
    migrate_with(pool, features).await
}

#[cfg(feature = "test-hooks")]
pub async fn apply_migrations_for_test(pool: &SqlitePool, features: FeatureMigrations) -> Result<()> {
    apply_migrations_with(pool, features).await
}

#[cfg(feature = "test-hooks")]
pub async fn apply_migrations_failing_after_spawn_hints_drop_for_test(pool: &SqlitePool, features: FeatureMigrations) -> Result<()> {
    apply_migrations_inner(pool, true, features).await
}

/// `bots.kind` 的 CHECK 從已知三種／四種擴為含 `claude-api` 的五種。舊庫的 `bots` 表是 `CREATE TABLE IF NOT EXISTS` 留下來的舊定義，收不下新的 kind。
///
/// 不重建 `bots`：十七張表 `REFERENCES bots(id)`，`foreign_keys` 開著時 `ALTER TABLE … RENAME` 會把子表的外鍵一起改名、`DROP TABLE`
/// 又會觸發 `ON DELETE` 檢查。SQLite 文件對「只放寬 CHECK」給的做法就是在交易裡改 `sqlite_master.sql` 並遞增 `schema_version`
/// （其他連線看到版本變了就會重讀 schema）；既有的列都滿足放寬後的約束，不必搬資料。改完的文字與全新 DB 的 `SCHEMA` 一字不差，
/// `schema_guard` 對得起來。
async fn widen_bots_kind_check(conn: &mut sqlx::SqliteConnection) -> Result<()> {
    const OLD: &str = "CHECK (kind IN ('claude','codex','grok'))";
    const FOUR: &str = "CHECK (kind IN ('claude','codex','grok','agy'))";
    const FIVE: &str = "CHECK (kind IN ('claude','codex','grok','agy','claude-api'))";
    const SIX: &str = "CHECK (kind IN ('claude','codex','grok','agy','claude-api','openai-api'))";
    const NEW: &str = "CHECK (kind IN ('claude','codex','grok','agy','muse','claude-api','openai-api'))";
    let sql: Option<String> = sqlx::query_scalar("SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'bots'").fetch_optional(&mut *conn).await?;
    let Some(sql) = sql else { return Ok(()) };
    if sql.contains(NEW) {
        return Ok(());
    }
    if !sql.contains("CHECK (kind IN") && !sql.contains("CHECK(kind IN") {
        return Ok(());
    }
    let previous = if sql.contains(SIX) {
        SIX
    } else if sql.contains(FIVE) {
        FIVE
    } else if sql.contains(FOUR) {
        FOUR
    } else {
        OLD
    };
    anyhow::ensure!(sql.contains(previous), "bots 表的 kind CHECK 長得不認得，不敢就地放寬：{sql}");
    let widened = sql.replacen(previous, NEW, 1);
    let version: i64 = sqlx::query_scalar("PRAGMA schema_version").fetch_one(&mut *conn).await?;
    sqlx::query("PRAGMA writable_schema = ON").execute(&mut *conn).await?;
    let updated = sqlx::query("UPDATE sqlite_master SET sql = ? WHERE type = 'table' AND name = 'bots'").bind(&widened).execute(&mut *conn).await;
    let bumped = sqlx::query(&format!("PRAGMA schema_version = {}", version + 1)).execute(&mut *conn).await;
    sqlx::query("PRAGMA writable_schema = OFF").execute(&mut *conn).await?;
    updated.context("widen bots.kind CHECK")?;
    bumped.context("bump schema_version after widening bots.kind CHECK")?;
    Ok(())
}

async fn rebuild_schedule_occurrences_for_dry_run(conn: &mut sqlx::SqliteConnection) -> Result<()> {
    let ddl: String = sqlx::query_scalar("SELECT sql FROM sqlite_master WHERE type='table' AND name='schedule_occurrences'")
        .fetch_one(&mut *conn).await?;
    if ddl.contains("'dry_run'") { return Ok(()); }
    let extras: Vec<(String,)> = sqlx::query_as("SELECT sql FROM sqlite_master WHERE tbl_name IN ('schedule_occurrences','schedule_manual_requests','schedule_dry_run_requests') AND type IN ('index','trigger') AND sql IS NOT NULL ORDER BY name")
        .fetch_all(&mut *conn).await?;
    let manual_ddl: String = sqlx::query_scalar("SELECT sql FROM sqlite_master WHERE type='table' AND name='schedule_manual_requests'").fetch_one(&mut *conn).await?;
    let dry_ddl: String = sqlx::query_scalar("SELECT sql FROM sqlite_master WHERE type='table' AND name='schedule_dry_run_requests'").fetch_one(&mut *conn).await?;
    let schema = SCHEMA.split("CREATE TABLE IF NOT EXISTS schedule_occurrences (").nth(1).context("missing schedule schema")?
        .split("\n);").next().context("unterminated schedule schema")?;
    let create = format!("CREATE TABLE schedule_occurrences ({}\n)", schema);
    for sql in ["CREATE TEMP TABLE schedule_manual_backup AS SELECT * FROM schedule_manual_requests",
                "CREATE TEMP TABLE schedule_dry_backup AS SELECT * FROM schedule_dry_run_requests",
                "DROP TABLE schedule_manual_requests", "DROP TABLE schedule_dry_run_requests"] {
        sqlx::query(sql).execute(&mut *conn).await?;
    }
    for sql in ["CREATE TEMP TABLE schedule_occ_backup AS SELECT * FROM schedule_occurrences",
                "DROP TABLE schedule_occurrences"] {
        sqlx::query(sql).execute(&mut *conn).await?;
    }
    sqlx::query(&create).execute(&mut *conn).await?;
    let cols: Vec<(String,)> = sqlx::query_as("SELECT name FROM pragma_table_info('schedule_occ_backup')").fetch_all(&mut *conn).await?;
    let cols = cols.into_iter().map(|(c,)| c).collect::<Vec<_>>().join(",");
    sqlx::query(&format!("INSERT INTO schedule_occurrences ({cols}) SELECT {cols} FROM schedule_occ_backup")).execute(&mut *conn).await?;
    sqlx::query("DROP TABLE schedule_occ_backup").execute(&mut *conn).await?;
    for sql in [&manual_ddl, &dry_ddl] { sqlx::query(sql).execute(&mut *conn).await?; }
    for sql in ["INSERT INTO schedule_manual_requests SELECT * FROM schedule_manual_backup",
                "INSERT INTO schedule_dry_run_requests SELECT * FROM schedule_dry_backup",
                "DROP TABLE schedule_manual_backup", "DROP TABLE schedule_dry_backup"] {
        sqlx::query(sql).execute(&mut *conn).await?;
    }
    for (sql,) in extras { sqlx::query(&sql).execute(&mut *conn).await?; }
    Ok(())
}

/// 試跑（dry_run）：`schedule_occurrences.source` 加上 `dry_run`，要重建表（CHECK 不能用 ALTER 改）。
/// issue #635：正式 v29 的 `spawn_hints` 已有 `host TEXT NOT NULL`，所以重建時照原值保留，無須補 host；
/// 它只把 `pane_id` 設成全域主鍵，但 herdr 只保證每台 host 內唯一。重建為 `(host, pane_id)` 時，
/// 若舊表有同一組鍵的重複列，留 `created_at` 最新的一列（時間相同取 rowid 較大的），其餘丟棄並記 warn。
/// 同 pane id 在不同 host 的列會都留下。新表、資料搬移、DROP、RENAME 和還原明寫索引／trigger
/// 都在 `apply_migrations` 的同一交易內；失敗會回滾整批，daemon 不會帶著半套 schema 啟動。
async fn rebuild_spawn_hints_host_key(conn: &mut sqlx::SqliteConnection, fail_after_drop: bool) -> Result<()> {
    let primary_key: Vec<(String, i64)> =
        sqlx::query_as("SELECT name, pk FROM pragma_table_info('spawn_hints') WHERE pk > 0 ORDER BY pk")
            .fetch_all(&mut *conn)
            .await
            .context("read spawn_hints primary key")?;
    let wanted = vec![("host".to_string(), 1), ("pane_id".to_string(), 2)];
    if primary_key == wanted {
        return Ok(());
    }
    anyhow::ensure!(primary_key.is_empty() || primary_key == vec![("pane_id".to_string(), 1)],
        "spawn_hints primary key is unexpected: {primary_key:?}; expected v29 pane_id, unconstrained legacy data, or v30 (host, pane_id)");

    let before: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM spawn_hints")
        .fetch_one(&mut *conn)
        .await
        .context("count v29 spawn_hints rows")?;
    let extras: Vec<(String,)> = sqlx::query_as(
        "SELECT sql FROM sqlite_master
          WHERE tbl_name='spawn_hints' AND type IN ('index','trigger') AND sql IS NOT NULL
          ORDER BY name",
    )
    .fetch_all(&mut *conn)
    .await
    .context("read spawn_hints indexes and triggers")?;
    sqlx::query(
        "CREATE TABLE spawn_hints_new (
           pane_id TEXT NOT NULL, host TEXT NOT NULL, bot_id TEXT NOT NULL REFERENCES bots(id),
           created_at TEXT NOT NULL, PRIMARY KEY(host, pane_id)
         )",
    )
    .execute(&mut *conn)
    .await
    .context("create rebuilt spawn_hints table")?;
    sqlx::query(
        "INSERT INTO spawn_hints_new (pane_id, host, bot_id, created_at)
         SELECT pane_id, host, bot_id, created_at FROM (
           SELECT pane_id, host, bot_id, created_at,
                  ROW_NUMBER() OVER (
                    PARTITION BY host, pane_id
                    ORDER BY julianday(created_at) DESC, created_at DESC, rowid DESC
                  ) AS collision_rank
           FROM spawn_hints
           WHERE pane_id IS NOT NULL
         ) WHERE collision_rank = 1",
    )
    .execute(&mut *conn)
    .await
    .context("copy and deduplicate spawn_hints by host and pane id")?;
    sqlx::query("DROP TABLE spawn_hints").execute(&mut *conn).await.context("drop old spawn_hints table")?;
    if fail_after_drop {
        anyhow::bail!("injected failure after dropping old spawn_hints table");
    }
    sqlx::query("ALTER TABLE spawn_hints_new RENAME TO spawn_hints")
        .execute(&mut *conn)
    .await
    .context("rename rebuilt spawn_hints table")?;
    for (sql,) in &extras {
        sqlx::query(sql).execute(&mut *conn).await.with_context(|| format!("restore spawn_hints object: {sql}"))?;
    }
    let after: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM spawn_hints")
        .fetch_one(&mut *conn)
        .await
        .context("count rebuilt spawn_hints rows")?;
    anyhow::ensure!(after <= before, "spawn_hints rebuild created rows ({before} before, {after} after)");
    if after < before {
        tracing::warn!(
            rows_before = before,
            rows_kept = after,
            rows_dropped = before - after,
            "spawn_hints rebuild dropped rows with a NULL pane id or older duplicate (host, pane_id) keys"
        );
    }
    let restored_count: i64 = sqlx::query_scalar(
        "SELECT COUNT(*) FROM sqlite_master WHERE tbl_name='spawn_hints' AND type IN ('index','trigger') AND sql IS NOT NULL",
    )
    .fetch_one(&mut *conn)
    .await
    .context("count restored spawn_hints indexes and triggers")?;
    anyhow::ensure!(restored_count == extras.len() as i64, "spawn_hints rebuild restored {restored_count} explicit indexes/triggers, expected {}", extras.len());
    let primary_key: Vec<(String, i64)> =
        sqlx::query_as("SELECT name, pk FROM pragma_table_info('spawn_hints') WHERE pk > 0 ORDER BY pk")
            .fetch_all(&mut *conn)
            .await
            .context("verify rebuilt spawn_hints primary key")?;
    anyhow::ensure!(primary_key == wanted, "spawn_hints rebuild produced an unexpected primary key: {primary_key:?}");
    let foreign_keys: Vec<(String, String, String)> = sqlx::query_as(
        "SELECT \"table\", \"from\", \"to\" FROM pragma_foreign_key_list('spawn_hints')",
    )
    .fetch_all(&mut *conn)
    .await
    .context("verify rebuilt spawn_hints foreign key")?;
    anyhow::ensure!(foreign_keys == [("bots".into(), "bot_id".into(), "id".into())], "spawn_hints rebuild lost its bots(id) foreign key: {foreign_keys:?}");
    Ok(())
}

/// 把缺了 `REFERENCES bots(id)` 的 `bot_previews` 重建出來（issue #474）。
///
/// **只動缺 FK 的那種資料庫**：`pragma_foreign_key_list` 有東西就直接回來，所以全新 DB 與已經補過的
/// 都不會被碰，這支跑第二次是 no-op。
///
/// 欄位定義是從 `pragma_table_info` 現場讀出來重組的，不是寫死一份：這支在上面那串 additive ALTER
/// **之後**才跑，所以這時 `bot_previews` 已經有 `source`／`pid`／`command`／`kind`。寫死一份 DDL 的話，
/// 以後有人再加一欄就會在這裡悄悄把它的資料丟掉。（`bot_previews` 的欄位都沒有 `CHECK`，所以
/// pragma 讀得到的四樣——型別、NOT NULL、預設值、主鍵——就是全部；有 CHECK 的表不能照抄這個做法。）
///
/// 孤兒列（`bot_id` 指不到任何 bot）會被丟掉並記一行 warn：新表帶著 FK，而 `db::open` 開著
/// `foreign_keys`，不先濾掉的話 `INSERT … SELECT` 會整批失敗、整個 migrate 回滾、daemon 起不來。
/// 預覽是執行期狀態（一顆跑著的 vite），指不到 bot 的那幾列本來就沒有人會再用到。
async fn rebuild_bot_previews_fk(conn: &mut sqlx::SqliteConnection) -> Result<()> {
    let fks: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM pragma_foreign_key_list('bot_previews')")
        .fetch_one(&mut *conn)
        .await
        .context("read bot_previews foreign keys")?;
    if fks > 0 {
        return Ok(());
    }
    let cols: Vec<(String, String, i64, Option<String>, i64)> =
        sqlx::query_as("SELECT name, type, \"notnull\", dflt_value, pk FROM pragma_table_info('bot_previews') ORDER BY cid")
            .fetch_all(&mut *conn)
            .await
            .context("read bot_previews columns")?;
    if cols.is_empty() {
        return Ok(());
    }
    let mut defs = Vec::with_capacity(cols.len());
    let mut names = Vec::with_capacity(cols.len());
    for (name, ty, notnull, dflt, pk) in &cols {
        let mut def = format!("{name} {ty}");
        if *pk > 0 {
            def.push_str(" PRIMARY KEY");
        }
        if *notnull != 0 && *pk == 0 {
            def.push_str(" NOT NULL");
        }
        if let Some(d) = dflt {
            def.push_str(&format!(" DEFAULT {d}"));
        }
        if name == "bot_id" {
            def.push_str(" REFERENCES bots(id)");
        }
        defs.push(def);
        names.push(name.as_str());
    }
    let orphans: i64 =
        sqlx::query_scalar("SELECT COUNT(*) FROM bot_previews WHERE bot_id IS NULL OR bot_id NOT IN (SELECT id FROM bots)")
        .fetch_one(&mut *conn)
        .await
        .context("count orphan bot_previews rows")?;
    if orphans > 0 {
        tracing::warn!(orphans, "bot_previews 有指不到 bot 的列；補外鍵時一併丟掉（issue #474）");
    }
    let extras: Vec<(String,)> = sqlx::query_as(
        "SELECT sql FROM sqlite_master
          WHERE tbl_name='bot_previews' AND type IN ('index','trigger') AND sql IS NOT NULL
          ORDER BY name",
    )
    .fetch_all(&mut *conn)
    .await
    .context("read bot_previews indexes and triggers")?;
    let list = names.join(", ");
    for stmt in [
        format!("CREATE TABLE bot_previews_new ({})", defs.join(", ")),
        format!("INSERT INTO bot_previews_new ({list}) SELECT {list} FROM bot_previews WHERE bot_id IN (SELECT id FROM bots)"),
        "DROP TABLE bot_previews".to_string(),
        "ALTER TABLE bot_previews_new RENAME TO bot_previews".to_string(),
    ] {
        sqlx::query(&stmt).execute(&mut *conn).await.with_context(|| format!("rebuild bot_previews: {stmt}"))?;
    }
    for (sql,) in &extras {
        sqlx::query(sql).execute(&mut *conn).await.with_context(|| format!("restore bot_previews object: {sql}"))?;
    }
    let after: i64 = sqlx::query_scalar(
        "SELECT COUNT(*) FROM sqlite_master
          WHERE tbl_name='bot_previews' AND type IN ('index','trigger') AND sql IS NOT NULL",
    )
    .fetch_one(&mut *conn)
    .await
    .context("recount bot_previews indexes and triggers")?;
    anyhow::ensure!(
        after as usize == extras.len(),
        "bot_previews 重建後索引／trigger 數對不上（重建前 {}、重建後 {after}）：交易回滾，沒有動到資料庫",
        extras.len()
    );
    tracing::info!(
        rows_dropped = orphans,
        restored = extras.len(),
        "bot_previews 重建完成，補回 REFERENCES bots(id)（issue #474）"
    );
    Ok(())
}

/// 泛型 executor：`db::migrate` 要在自己的 transaction 裡查（`&mut *tx`），一般呼叫端仍然直接
/// 給 `&SqlitePool`（single-connection 的 migrate pool 同一時間只有一個實體連線，`tx` 開著時
/// 傳 `pool` 進來會卡住等一個永遠不會釋出的連線）。
pub async fn has_column<'e, E>(executor: E, table: &str, col: &str) -> Result<bool>
where
    E: sqlx::Executor<'e, Database = sqlx::Sqlite>,
{
    let cols: Vec<(i64, String, String, i64, Option<String>, i64)> =
        sqlx::query_as(&format!("PRAGMA table_info({table})")).fetch_all(executor).await?;
    Ok(cols.iter().any(|c| c.1 == col))
}

/// `runs.pane_typed`: has the daemon typed straight into this run's pane?
pub async fn set_pane_typed(pool: &SqlitePool, run_id: &str) -> Result<()> {
    sqlx::query("UPDATE runs SET pane_typed = 1 WHERE id = ?").bind(run_id).execute(pool).await?;
    Ok(())
}

/// `Err` is not `false`: the caller decides what an unreadable marker means, and for delivery it
/// means "assume this pane needs typing" (sol review 2026-09-14 #3).
pub async fn pane_typed(pool: &SqlitePool, run_id: &str) -> Result<bool> {
    let v: Option<i64> = sqlx::query_scalar("SELECT pane_typed FROM runs WHERE id = ?")
        .bind(run_id)
        .fetch_optional(pool)
        .await?;
    Ok(v.unwrap_or(0) != 0)
}

/// Claim one re-delivery for `turn_id`, at most `max` per turn. `true` = claimed (and counted);
/// the UPDATE is the lock, so a queue flush and the stall watchdog cannot both resend. 寫不進去回錯，
/// 不是「額度用完了」（#193）。
pub async fn claim_resend(pool: &SqlitePool, turn_id: &str, max: i64) -> Result<bool> {
    Ok(sqlx::query("UPDATE turns SET resend_count = resend_count + 1 WHERE id = ? AND resend_count < ?")
        .bind(turn_id)
        .bind(max)
        .execute(pool)
        .await?
        .rows_affected()
        > 0)
}

/// 退還一次重送額度。只有在**確定一個位元組都沒寫進 pane** 時才准叫（`Delivered::NotAttempted`
/// 的契約）：把「試過但被當下就消失的原因擋掉」算成「送過一次」，等於讓唯一一次補救機會白白蒸發
/// （review 2026-09-16）。
pub async fn refund_resend(pool: &SqlitePool, turn_id: &str) -> Result<()> {
    sqlx::query("UPDATE turns SET resend_count = resend_count - 1 WHERE id = ? AND resend_count > 0")
        .bind(turn_id)
        .execute(pool)
        .await?;
    Ok(())
}

/// 時間戳的**唯一**格式：RFC3339、UTC、固定到毫秒、以 `Z` 結尾（`2026-09-18T07:00:00.000Z`）。
///
/// 固定寬度而且以 `Z` 結尾這件事不是美觀問題——很多地方是拿這些字串**在 SQL 裡直接比大小**的
/// （`... WHERE next_attempt_at <= ?`）。同一種格式下字典序就等於時間序；一旦混進別種寬度，
/// 比較就會失準：`'…T07:00:00Z'` 與 `'…T07:00:00.000Z'` 在字串上不相等，`Z`(0x5A) 還大於 `.`(0x2E)。
/// 真正危險的是帶時區位移的格式（`+08:00`／`-05:00`）——那會讓字典序跟時間序差到**幾小時**。
/// 所以所有時間戳一律走 [`now`] 或 [`iso_in`]，不要各自 `to_rfc3339_opts`（issue #101）。
pub fn now() -> String {
    chrono::Utc::now().to_rfc3339_opts(chrono::SecondsFormat::Millis, true)
}

/// 現在起 `secs` 秒後的時間戳，格式同 [`now`]。
///
/// 到期時間（`next_attempt_at`／`resume_at`／`notify_next_at`／`watchdog_next_at`／維護窗口）全部走這支。
/// 以前總管、看門狗、維護、API 各有一份一模一樣、卻寫到**秒**的 `iso_in`，於是
/// `notify_next_at`（秒）跟 `db::now()`（毫秒）在 SQL 裡比大小會差不到一秒（issue #101）。
pub fn iso_in(secs: i64) -> String {
    let now = chrono::Utc::now();
    let Some(delta) = chrono::Duration::try_seconds(secs) else { return iso_at(now) };
    iso_at(now.checked_add_signed(delta).unwrap_or(now))
}

/// 把一個時刻寫成 [`now`] 的格式。外面來的時間（CLI 橫幅的重置時刻等）先 parse 再用這支正規化。
pub fn iso_at(t: chrono::DateTime<chrono::Utc>) -> String {
    t.to_rfc3339_opts(chrono::SecondsFormat::Millis, true)
}

/// 把 DB 裡讀出來的時間戳解成**時刻**。任何合法 RFC3339 都認（秒／毫秒／微秒、`Z` 或 `+08:00`）。
///
/// **讀取端**的入口：既有資料庫裡有舊版寫的秒格式（`…:00Z`），也有外部來的字串（CLI 回報的重置時間
/// 原樣存下來，`quota::unix_to_rfc3339`）。寫入端統一成 [`now`] 的格式管不到這些，所以到期／先後判斷
/// 一律**解析後比時刻**（[`cmp_ts`]），不拿字串的字典序當時間序（issue #101 重開）。
pub fn parse_ts(s: &str) -> Option<chrono::DateTime<chrono::Utc>> {
    chrono::DateTime::parse_from_rfc3339(s).ok().map(|t| t.with_timezone(&chrono::Utc))
}

/// 兩個時間戳誰先誰後——比時刻，不比字串。`cmp_ts(deadline, now).is_le()` 就是「到期了」。
///
/// 兩邊都解得開才比時刻；有一邊解不開就退回字串比較（跟過去一樣：不憑空替壞資料編一個時間）。
pub fn cmp_ts(a: &str, b: &str) -> std::cmp::Ordering {
    match (parse_ts(a), parse_ts(b)) {
        (Some(x), Some(y)) => x.cmp(&y),
        _ => a.cmp(b),
    }
}

/// 兩個（可能沒有的）時間戳是不是**同一個時刻**。都沒有算相同；只有一邊有就不同。
///
/// 拿存起來的 `quota_reset_at` 跟新讀到的重置時間比「有沒有變」用的：字串 `==` 會把舊資料的
/// `…:00Z` 與 `…:00.000Z` 當成兩個不同的時間，白白重寫一次狀態、多推一次事件。
pub fn same_instant(a: Option<&str>, b: Option<&str>) -> bool {
    match (a, b) {
        (None, None) => true,
        (Some(a), Some(b)) => cmp_ts(a, b).is_eq(),
        _ => false,
    }
}

/// [`cmp_ts`] 的 SQL 版：把時間欄位（或運算式）正規化成 [`now`] 的格式，`WHERE ... <= ?`／`ORDER BY`
/// 才是照時刻比，不是照舊資料的字串寫法比。**綁的那一邊仍要來自 [`now`]／[`iso_at`]。**
///
/// SQLite 的 `strftime` 認秒／毫秒／微秒、`Z` 與 `+08:00`，`%f` 固定吐 `SS.SSS`。解不開的值
/// （`strftime` 回 NULL）退回原字串，行為跟沒包一樣。欄位是 NULL 就還是 NULL，`IS NULL` 的判斷不受影響。
///
/// 代價是這一欄用不上索引：只用在**到期時間**這種筆數很小的欄位（收件匣、租約、核准、交辦），
/// 不用在 `messages`／`turns` 的 `created_at` 這種靠索引分頁的欄位——那些欄位只由 [`now`] 寫，本來就同一種格式。
pub fn ts_sql(col: &str) -> String {
    format!("COALESCE(strftime('%Y-%m-%dT%H:%M:%fZ', {col}), {col})")
}

/// 同一毫秒內**單調遞增**的 ULID。`Ulid::new()` 的隨機段在同一毫秒內不保證遞增，而 `created_at` 只到毫秒：
/// 同毫秒的兩列（同一個交易裡的 user／assistant 訊息、快速連送的兩個回合）若拿 `id` 當第二排序鍵，
/// 順序就是亂的——SQL 的 `ORDER BY created_at, id` 與前端的 `(created_at, id)` 排序都靠它（#695／#100 同一類）。
/// 產生器掛在行程裡，所以同一個 daemon 產生的 id 照產生順序排；跨行程或舊資料不保證（那些要靠 `rowid`）。
/// 隨機段溢位（同一毫秒內 2^80 個）時退回一般的 `Ulid::new()`。
pub fn ulid() -> String {
    static GEN: std::sync::Mutex<Option<ulid::Generator>> = std::sync::Mutex::new(None);
    let mut g = GEN.lock().unwrap_or_else(|e| e.into_inner());
    g.get_or_insert_with(ulid::Generator::new).generate().unwrap_or_else(|_| ulid::Ulid::new()).to_string()
}

#[derive(Debug, Clone, FromRow, serde::Serialize)]
pub struct Project {
    pub id: String,
    pub path: String,
    pub label: String,
    /// `"local"` or a configured host name (SPEC §11.2).
    pub host: String,
    pub workspace_id: Option<String>,
    pub deleted_at: Option<String>,
    pub created_at: String,
    /// #708：已移交給這台主機的 daemon；`None`＝這顆 daemon 管。
    pub handed_off_to: Option<String>,
    pub mode: String,
    /// 已退役執行者池欄位；保留供既有 schema 使用，不再投影或對外輸出。
    #[serde(skip)]
    pub executor_pool_json: String,
    #[serde(default = "default_empty_json_object")]
    pub role_policy_json: String,
    /// 專家模式副管理者（`ProjectCfg.deputy` 的投影）。
    #[serde(default)]
    pub deputy_bot_id: Option<String>,
    #[serde(default)]
    pub deputy_after_sec: Option<i64>,
    /// 專家派工總開關（`ProjectCfg.specialist_dispatch` 的投影）。
    #[serde(default = "default_true")]
    pub specialist_dispatch: bool,
}

fn default_true() -> bool {
    true
}

fn default_empty_json_object() -> String {
    "{}".into()
}

fn default_one() -> i64 {
    1
}

impl Project {
    pub fn role_policy(&self) -> std::collections::BTreeMap<String, serde_json::Value> {
        serde_json::from_str(&self.role_policy_json).unwrap_or_default()
    }
}

#[derive(Debug, Clone, FromRow, serde::Serialize)]
pub struct Bot {
    pub id: String,
    pub project_id: String,
    pub name: String,
    pub kind: String,
    /// NULL = the CLI's own default.
    pub model: Option<String>,
    pub role: Option<String>,
    pub effort: Option<String>,
    /// codex Fast service tier (`-c service_tier="priority"`).
    pub fast: i64,
    /// Appended to the agent's system prompt.
    pub persona: Option<String>,
    pub args_json: String,
    pub autostart: i64,
    pub inject_hooks: i64,
    pub auto_approve: i64,
    pub identity: Option<String>,
    pub env_json: String,
    /// `user` (from config.toml) or `child` (an agent another bot spawned; never in the TOML).
    pub managed_by: String,
    /// NULL = the project's path.
    pub cwd: Option<String>,
    /// `Some("default")` identifies an imported user-session bot.
    pub herdr_session: Option<String>,
    /// None = top-level.
    pub parent_bot_id: Option<String>,
    /// 使用者釘選的「主要執行的 bot」（見 SCHEMA 欄位註解）。
    pub is_primary: i64,
    /// 主力那列的固定順序（issue #344）：1 起算，0＝從沒排過；取消釘選不清。純顯示，不進 config.toml。
    pub primary_position: i64,
    /// 專家模式保護額度開關 A：可被管理者使用（1＝true，0＝false）
    #[serde(default = "default_one")]
    pub manager_use: i64,
    /// 專家模式專長軌道（role=specialist 時必填）
    pub track: Option<String>,
    /// 專家模式執行期覆蓋（JSON，NULL＝跟角色）
    pub runtime_override_json: Option<String>,
    #[serde(skip_serializing)]
    pub hook_token: String,
    pub deleted_at: Option<String>,
    pub created_at: String,
}

impl Bot {
    pub fn args(&self) -> Vec<String> {
        serde_json::from_str(&self.args_json).unwrap_or_default()
    }
    pub fn env(&self) -> std::collections::BTreeMap<String, String> {
        serde_json::from_str(&self.env_json).unwrap_or_default()
    }
}

#[derive(Debug, Clone, FromRow, serde::Serialize)]
pub struct Run {
    pub id: String,
    pub bot_id: String,
    pub state: String,
    pub agent_status: String,
    pub workspace_id: Option<String>,
    pub pane_id: Option<String>,
    /// Tearing the run down never closes a tab on this field alone: only if it is left with no panes.
    pub tab_id: Option<String>,
    pub adopted: i64,
    /// Name the run was started under, so a project-label rename keeps working; `None` → bot name.
    pub agent_name: Option<String>,
    /// NULL on older rows = the project's session.
    pub herdr_session: Option<String>,
    /// herdr's `terminal_title_stripped` (Claude Code's running task summary).
    pub agent_title: Option<String>,
    /// The user's own claude statusLine output, relayed by `statusline_cmd`.
    pub status_line: Option<String>,
    /// statusLine payload verbatim (minus transcript path).
    pub status_json: Option<String>,
    /// Kept in step by `update_watch`.
    pub update_notice: Option<String>,
    /// SPEC §4.4a: parsed back from the start argv, updated by live slash commands. `None` on
    /// adopted runs (argv unknown).
    pub runtime_model: Option<String>,
    /// See [`Run::runtime_model`].
    pub runtime_effort: Option<String>,
    /// See [`Run::runtime_model`].
    pub runtime_fast: Option<i64>,
    /// 啟動時的身份（issue #238），解讀見 [`Run::started_identity`]。
    pub runtime_identity: Option<String>,
    pub runtime_role_policy: Option<String>,
    pub daemon_url_injected: i64,
    /// `API Error: …` that cut the last turn short; cleared when the next turn opens (`turn_error`).
    pub turn_error: Option<String>,
    /// Herdr terminal identity captured while adopting a child; NULL is not evidence.
    #[sqlx(default)]
    pub terminal_id: Option<String>,
    pub native_session_id: Option<String>,
    pub transcript_path: Option<String>,
    pub last_read_revision: Option<i64>,
    pub last_read_tail_hash: Option<String>,
    pub started_at: String,
    pub ended_at: Option<String>,
    /// Consumed by the first identity hook (Claude) or first completed turn hook (Codex/Grok).
    pub resume_session_id: Option<String>,
    /// 那一次 `resume_native` 的結論：`verified`／`mismatch`／`unverified`（issue #92，`lifecycle::resume_gate`）。
    pub resume_outcome: Option<String>,
    /// `agent_status` 最後一次真的改變的時間（trigger 蓋，issue #93）；前端算「跑了多久」的起點。
    /// `None` = 還沒真的變過，或升級前的舊列。
    pub agent_status_since: Option<String>,
    /// claude 原生 SubagentStart／SubagentStop 的最後一筆快照（issue #82）。純可見性，`hookrecv` 是
    /// 唯一寫入者；不影響 §6.5a 的血緣認領。
    pub subagent_json: Option<String>,
    /// 這個 run 啟動時載入的啟動設定版本（`launch_rev::of`）；NULL＝沒記（adopt 來的、升版前的舊列），不誤報「需重啟」。
    #[sqlx(default)]
    pub launch_rev: Option<String>,
    /// 已落庫的 live runtime revision；等同 revision 的 `launch_rev` stamp 完成後清除。
    #[sqlx(default)]
    pub live_rev: Option<String>,
    /// issue #748：啟動 codex 時帶了 `-c features.instant_interrupt=true`＝1、沒帶＝0；NULL＝沒記（升版前的舊列、adopt 來的）。
    /// `[codex] instant_interrupt` 開著時，不是 1 的 run 不放行 codex steer（`send_now_codex_restart_needed`）。
    #[sqlx(default)]
    pub codex_instant_interrupt: Option<i64>,
    /// issue #2341：啟動 agy 時帶了 `--settings {"queuedMessages":"send-immediately"}`＝1、沒帶＝0；NULL＝沒記（升版前的舊列、adopt 來的）。
    /// `[agy] send_now_steer` 開著時，不是 1 的 run 不放行 agy steer（`send_now_agy_restart_needed`）。
    #[sqlx(default)]
    pub agy_send_now: Option<i64>,
    /// issue #748：啟動時在執行主機上 `codex --version` 探到的版本（開機畫面讀到的會覆寫）；NULL＝沒探到、升版前的舊列。
    /// 插隊閘門在記憶體沒有（daemon 重啟後）時退回這一欄（`codex_update::running_version_or`）。
    #[sqlx(default)]
    pub cli_version: Option<String>,
}

impl Run {
    /// 這個 run 是用哪個身份起來的（issue #238）：`Some(Some(名字))`、`Some(None)`＝沒有身份（預設帳號）、
    /// `None`＝沒記（不是 daemon 起的、或加欄位之前的舊列）——呼叫端退回 bot 設定的身份。
    pub fn started_identity(&self) -> Option<Option<String>> {
        let v = self.runtime_identity.as_deref()?;
        let v = v.trim();
        Some((!v.is_empty()).then(|| v.to_string()))
    }
}

#[derive(Debug, Clone, FromRow, serde::Serialize)]
pub struct Turn {
    pub id: String,
    pub conversation_id: String,
    pub run_id: Option<String>,
    pub origin: String,
    pub status: String,
    pub delivery: String,
    pub client_request_id: Option<String>,
    /// Trusted writer classification used to choose a queued lane; never derived from the request id.
    #[sqlx(default)]
    #[serde(skip_serializing)]
    pub queue_class: String,
    pub native_session_id: Option<String>,
    pub native_turn_id: Option<String>,
    pub created_at: String,
    pub completed_at: Option<String>,
    /// Exact prompt payload for a queued web turn; never exposed in REST/WS turn JSON.
    #[serde(skip_serializing)]
    pub prompt_text: Option<String>,
    /// 0 = 沒有無損證據（UI 標「未驗證送達」）。只講證據，不決定重送。
    #[sqlx(default)]
    pub delivery_verified: i64,
    /// 0 = 這一則不做自動重送（打過字但證不明，重送會重複派工）。欄位預設 1；
    /// 真的讀不到這一欄時（理論上不會，migrate 先跑）退成 0＝不重送，寧可少送不要重複送。
    #[sqlx(default)]
    pub auto_resend: i64,
    /// 1 = this in-flight prompt was claimed from the queue; unlike a direct prompt it may still be hidden while delivery is pending.
    #[sqlx(default)]
    #[serde(skip_serializing)]
    pub claimed_from_queue: i64,
    /// Times a queued prompt was put back because it could not be typed yet.
    #[sqlx(default)]
    #[serde(skip_serializing)]
    #[cfg_attr(not(test), allow(dead_code))]
    pub flush_retries: i64,
    /// Not before this (RFC 3339) is that queued prompt tried again.
    #[sqlx(default)]
    #[serde(skip_serializing)]
    pub next_flush_at: Option<String>,
    #[sqlx(default)]
    #[serde(skip_serializing)]
    pub rollout_waits: i64,
    #[sqlx(default)]
    #[serde(skip_serializing)]
    pub rollout_wait_key: Option<String>,
    /// 第一次記下送達結果的時間；排隊送出的 turn 靠它判「剛送出」（`created_at` 是排隊的時間）。
    #[sqlx(default)]
    #[serde(skip_serializing)]
    pub delivered_at: Option<String>,
    /// 1 = 送出時 bot 沒在跑，daemon 先收下、再替它啟動（issue #122）。只對 `queued` 有意義。
    #[sqlx(default)]
    pub awaits_start: i64,
    /// 1 = accepted with `queue_if_busy` while the agent was busy (#733).
    #[sqlx(default)]
    pub awaits_idle: i64,
    /// 上一次替這一則啟動 bot 失敗（或 run 起來後又結束）的原因；`None`＝沒失敗過或正在重試。
    #[sqlx(default)]
    pub start_error: Option<String>,
}

#[derive(Debug, Clone, FromRow, serde::Serialize)]
#[serde(into = "MessageWire")]
pub struct Message {
    pub id: String,
    pub conversation_id: String,
    pub turn_id: Option<String>,
    pub role: String,
    pub content: String,
    pub source: String,
    pub incomplete: i64,
    pub terminal_snapshot: Option<String>,
    /// See `attach.rs`.
    pub attachments_json: Option<String>,
    /// NULL = the user typed it.
    pub relay_from: Option<String>,
    /// 1 = `relay_from` 是呼叫端自稱、沒有 bot token 證明（issue #339 相容期）；前端在來源旁標「未驗證」。
    #[sqlx(default)]
    pub relay_unverified: i64,
    pub created_at: String,
    pub updated_at: Option<String>,
    /// 對話倒回（`rewind.rs`）標掉的時間：這一則已經不在 CLI 的對話脈絡裡了。標記不刪，NULL＝還在。
    #[sqlx(default)]
    pub rewound_at: Option<String>,
    /// `send_now`＝插隊送出、`supplement`＝回合中補充的一句（`POST /bots/:id/text` 帶 `record`）；NULL＝一般送出。
    #[sqlx(default)]
    pub sent_via: Option<String>,
    /// 引用回覆（#2317）：送出時帶的 `{message_id, who, when, quote}`；NULL＝沒有引用。組字見 `reply_quote.rs`。
    #[sqlx(default)]
    pub reply_quote_json: Option<String>,
    /// 1＝保溫回合的訊息（使用者那則 `any updates` 與 bot 的保溫回覆）；網頁淡化、未讀不計。trigger 蓋（`messages_keep_warm_mark`）。
    #[sqlx(default)]
    pub keep_warm: i64,
    /// 插入順序（SQLite rowid，單調遞增）：`created_at` 只有毫秒、ULID 的隨機段在同一毫秒內不單調，
    /// 同毫秒的訊息靠它定先後；`before=` 分頁也是照 rowid 切。查詢要寫 `SELECT *, rowid AS seq`，沒帶就是 0（＝未知）。
    #[sqlx(default)]
    pub seq: i64,
}

/// [`Message`] 對外的樣子：只差在 `source`。分享頁 end user 送來的（`relay_from` = [`crate::agent_relay::SHARE_SENDER`]）報
/// `share`——`messages.source` 的 CHECK 不收新值（要重建整張表），所以 DB 照存 `web`，只在輸出時改（SPEC「分享 bot」）。
#[derive(serde::Serialize)]
pub struct MessageWire {
    id: String,
    conversation_id: String,
    turn_id: Option<String>,
    role: String,
    content: String,
    source: String,
    incomplete: i64,
    terminal_snapshot: Option<String>,
    attachments_json: Option<String>,
    relay_from: Option<String>,
    relay_unverified: i64,
    created_at: String,
    updated_at: Option<String>,
    rewound_at: Option<String>,
    sent_via: Option<String>,
    keep_warm: bool,
    reply_quote: Option<crate::reply_quote::ReplyQuote>,
    seq: i64,
}

impl From<Message> for MessageWire {
    fn from(m: Message) -> Self {
        let source = if m.role == "user" && m.relay_from.as_deref() == Some(crate::agent_relay::SHARE_SENDER) { "share".to_string() } else { m.source };
        Self {
            id: m.id,
            conversation_id: m.conversation_id,
            turn_id: m.turn_id,
            role: m.role,
            content: m.content,
            source,
            incomplete: m.incomplete,
            terminal_snapshot: m.terminal_snapshot,
            attachments_json: m.attachments_json,
            relay_from: m.relay_from,
            relay_unverified: m.relay_unverified,
            created_at: m.created_at,
            updated_at: m.updated_at,
            rewound_at: m.rewound_at,
            sent_via: m.sent_via,
            keep_warm: m.keep_warm != 0,
            reply_quote: crate::reply_quote::parse(m.reply_quote_json.as_deref()),
            seq: m.seq,
        }
    }
}

pub const ACTIVE_STATES: &str = "('starting','running','stopping')";

pub async fn bot(pool: &SqlitePool, id: &str) -> Result<Option<Bot>> {
    note_per_bot_lookup();
    Ok(sqlx::query_as::<_, Bot>("SELECT * FROM bots WHERE id = ?").bind(id).fetch_optional(pool).await?)
}

pub async fn live_bots(pool: &SqlitePool) -> Result<Vec<Bot>> {
    Ok(sqlx::query_as::<_, Bot>("SELECT * FROM bots WHERE deleted_at IS NULL ORDER BY position, created_at")
        .fetch_all(pool)
        .await?)
}

pub async fn live_projects(pool: &SqlitePool) -> Result<Vec<Project>> {
    Ok(sqlx::query_as::<_, Project>("SELECT * FROM projects WHERE deleted_at IS NULL ORDER BY position, created_at")
        .fetch_all(pool)
        .await?)
}

pub async fn project(pool: &SqlitePool, id: &str) -> Result<Option<Project>> {
    Ok(sqlx::query_as::<_, Project>("SELECT * FROM projects WHERE id = ?").bind(id).fetch_optional(pool).await?)
}

#[cfg(any(test, feature = "test-hooks"))]
thread_local! {
    pub static PER_BOT_LOOKUPS: std::cell::Cell<usize> = const { std::cell::Cell::new(0) };
}

fn note_per_bot_lookup() {
    #[cfg(any(test, feature = "test-hooks"))]
    PER_BOT_LOOKUPS.with(|c| c.set(c.get() + 1));
}

/// issue #1035：run 啟動時記下的遠端主機世代；NULL（本機、舊列、啟動當下沒連上）＝不檢查。
pub async fn run_host_generation(pool: &SqlitePool, run_id: &str) -> Result<Option<i64>> {
    let row: Option<Option<i64>> = sqlx::query_scalar("SELECT host_generation FROM runs WHERE id = ?").bind(run_id).fetch_optional(pool).await?;
    Ok(row.flatten())
}

/// issue #1773：daemon 重啟時，還沒結束的遠端 run 改記這台主機目前的 [`crate::hosts::target_epoch`]。舊版記的是連線世代，
/// 重啟後那個數字不再對得上，run 的 hook 會全被圍掉。只在開機、套完設定之後呼叫；只動沒結束的 run。
pub async fn rebase_active_run_host_epoch(pool: &SqlitePool, host: &str, epoch: i64) -> Result<u64> {
    let res = sqlx::query("UPDATE runs SET host_generation = ? WHERE host = ? AND state IN ('starting','running','stopping') AND host_generation IS NOT NULL")
        .bind(epoch)
        .bind(host)
        .execute(pool)
        .await?;
    Ok(res.rows_affected())
}

pub async fn clear_sleep_for_running_run(conn: &mut sqlx::SqliteConnection, run_id: &str) -> std::result::Result<(), sqlx::Error> {
    sqlx::query("DELETE FROM bot_sleeps WHERE bot_id = (SELECT bot_id FROM runs WHERE id = ? AND state = 'running')")
        .bind(run_id)
        .execute(conn)
        .await?;
    Ok(())
}

pub async fn active_run(pool: &SqlitePool, bot_id: &str) -> Result<Option<Run>> {
    note_per_bot_lookup();
    Ok(sqlx::query_as::<_, Run>(
        "SELECT * FROM runs WHERE bot_id = ? AND state IN ('starting','running','stopping') LIMIT 1",
    )
    .bind(bot_id)
    .fetch_optional(pool)
    .await?)
}

/// CAS a synthetic status transition only while this exact run and pane are still live (`starting` or `running`).
/// `stopping`／`stopped`／`exited` 不收（#1321）；codex 的啟動框常在 `starting` 期間出現，也要能補標（#1408）。
pub async fn compare_and_set_running_run_agent_status(
    pool: &SqlitePool,
    run: &Run,
    expected_status: &str,
    next_status: &str,
) -> Result<bool> {
    let result = sqlx::query(
        "UPDATE runs SET agent_status=? WHERE id=? AND bot_id=? AND pane_id IS ? AND state IN ('starting','running') AND agent_status=?",
    )
    .bind(next_status)
    .bind(&run.id)
    .bind(&run.bot_id)
    .bind(run.pane_id.as_deref())
    .bind(expected_status)
    .execute(pool)
    .await?;
    Ok(result.rows_affected() == 1)
}

/// Whether a snapshot still names the current live (`starting` or `running`) run/pane generation for its bot.
pub async fn is_current_running_run(pool: &SqlitePool, run: &Run) -> Result<bool> {
    Ok(sqlx::query_scalar::<_, bool>(
        "SELECT EXISTS(SELECT 1 FROM runs WHERE id=? AND bot_id=? AND pane_id IS ? AND state IN ('starting','running'))",
    )
    .bind(&run.id)
    .bind(&run.bot_id)
    .bind(run.pane_id.as_deref())
    .fetch_one(pool)
    .await?)
}

/// 每顆 bot 現在的 active run，一次讀完（`GET /api/state` 用；逐顆 [`active_run`] 是 N+1）。同一顆 bot 同時只會有一個
/// （`runs_one_active` 唯一索引），所以直接以 bot id 為鍵。
pub async fn active_runs_by_bot(pool: &SqlitePool) -> Result<std::collections::HashMap<String, Run>> {
    let runs = sqlx::query_as::<_, Run>("SELECT * FROM runs WHERE state IN ('starting','running','stopping')").fetch_all(pool).await?;
    let mut out = std::collections::HashMap::with_capacity(runs.len());
    for run in runs {
        out.entry(run.bot_id.clone()).or_insert(run);
    }
    Ok(out)
}

/// 每顆 bot 排最前面的 `queued` 回合，一次讀完（同 [`queued_turn_for_bot`] 的排序）。
pub async fn queued_turns_by_bot(pool: &SqlitePool) -> Result<std::collections::HashMap<String, Turn>> {
    use sqlx::{FromRow, Row};
    let rows = sqlx::query(
        "SELECT t.*, c.bot_id AS queue_bot_id FROM turns t JOIN conversations c ON c.id = t.conversation_id
          WHERE t.status = 'queued' ORDER BY CASE t.queue_class WHEN 'user' THEN 0 WHEN 'relay' THEN 1 ELSE 2 END, t.created_at, t.id",
    )
    .fetch_all(pool)
    .await?;
    let mut out = std::collections::HashMap::new();
    for row in rows {
        let bot_id: String = row.try_get("queue_bot_id")?;
        if let std::collections::hash_map::Entry::Vacant(e) = out.entry(bot_id) {
            e.insert(Turn::from_row(&row)?);
        }
    }
    Ok(out)
}

pub async fn run(pool: &SqlitePool, id: &str) -> Result<Option<Run>> {
    Ok(sqlx::query_as::<_, Run>("SELECT * FROM runs WHERE id = ?").bind(id).fetch_optional(pool).await?)
}

#[cfg(any(test, feature = "test-hooks"))]
pub async fn last_native_session_id(pool: &SqlitePool, bot_id: &str) -> Result<Option<String>> {
    Ok(last_native_session(pool, bot_id).await?.map(|(id, _)| id))
}

/// 這顆 bot 最近一個有記 native session id 的 run（**含還在跑的**），`agm hire --fork-from` 用：
/// 來源 codex 正忙時也要能分岔，不能只看已結束的 run（[`last_native_session`] 是給 resume 用的）。
pub async fn latest_native_session_id(pool: &SqlitePool, bot_id: &str) -> Result<Option<String>> {
    Ok(sqlx::query_scalar::<_, String>(
        "SELECT native_session_id FROM runs
          WHERE bot_id = ? AND native_session_id IS NOT NULL
          ORDER BY (transcript_path IS NULL), started_at DESC, rowid DESC LIMIT 1",
    )
    .bind(bot_id)
    .fetch_optional(pool)
    .await?)
}

/// Transcript path included so a restart can tell a resumable session from one never written.
pub async fn last_native_session(pool: &SqlitePool, bot_id: &str) -> Result<Option<(String, Option<String>)>> {
    Ok(sqlx::query_as::<_, (String, Option<String>)>(
        "SELECT native_session_id, transcript_path FROM runs
          WHERE bot_id = ? AND ended_at IS NOT NULL AND native_session_id IS NOT NULL
          ORDER BY (transcript_path IS NULL), started_at DESC, rowid DESC LIMIT 1",
    )
    .bind(bot_id)
    .fetch_optional(pool)
    .await?)
}

pub async fn all_active_runs(pool: &SqlitePool) -> Result<Vec<Run>> {
    Ok(sqlx::query_as::<_, Run>("SELECT * FROM runs WHERE state IN ('starting','running','stopping')")
        .fetch_all(pool)
        .await?)
}

pub async fn conversation_id(pool: &SqlitePool, bot_id: &str) -> Result<String> {
    if let Some(row) =
        sqlx::query_scalar::<_, String>("SELECT id FROM conversations WHERE bot_id = ?").bind(bot_id).fetch_optional(pool).await?
    {
        return Ok(row);
    }
    let id = ulid();
    sqlx::query("INSERT INTO conversations (id, bot_id, created_at) VALUES (?,?,?) ON CONFLICT(bot_id) DO NOTHING")
        .bind(&id)
        .bind(bot_id)
        .bind(now())
        .execute(pool)
        .await?;
    Ok(sqlx::query_scalar::<_, String>("SELECT id FROM conversations WHERE bot_id = ?")
        .bind(bot_id)
        .fetch_one(pool)
        .await?)
}

pub async fn live_bots_on_host(pool: &SqlitePool, host: &str) -> Result<Vec<Bot>> {
    Ok(sqlx::query_as::<_, Bot>(
        "SELECT b.* FROM bots b JOIN projects p ON p.id = b.project_id
         WHERE b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.host = ? ORDER BY b.created_at",
    )
    .bind(host)
    .fetch_all(pool)
    .await?)
}

pub async fn bot_host(pool: &SqlitePool, bot_id: &str) -> Result<String> {
    note_per_bot_lookup();
    Ok(sqlx::query_scalar::<_, String>(
        "SELECT p.host FROM bots b JOIN projects p ON p.id = b.project_id WHERE b.id = ?",
    )
    .bind(bot_id)
    .fetch_optional(pool)
    .await?
    .unwrap_or_else(|| crate::config::LOCAL_HOST.to_string()))
}

/// A live run under an identity proves that account is logged in on `host`, whatever
/// `claude auth status` said (`quota_claude`); survives a daemon restart.
pub async fn live_identities_on_host(pool: &SqlitePool, host: &str) -> Result<BTreeSet<String>> {
    let rows = sqlx::query_scalar::<_, String>(
        "SELECT DISTINCT ident FROM (
           SELECT CASE WHEN r.runtime_identity IS NULL THEN b.identity ELSE r.runtime_identity END AS ident
             FROM runs r
             JOIN bots b ON b.id = r.bot_id
             JOIN projects p ON p.id = b.project_id
            WHERE r.state IN ('starting','running','stopping')
              AND p.host = ? AND b.deleted_at IS NULL)
          WHERE ident IS NOT NULL AND TRIM(ident) <> ''",
    )
    .bind(host)
    .fetch_all(pool)
    .await?;
    Ok(rows.into_iter().collect())
}

/// 停用的身份（不上額度條、不花探測詢問）。
pub async fn disabled_identities(pool: &SqlitePool, host: &str, kind: &str) -> Result<Vec<String>> {
    Ok(sqlx::query_scalar("SELECT identity FROM identity_prefs WHERE host = ? AND kind = ? AND disabled = 1")
        .bind(host)
        .bind(kind)
        .fetch_all(pool)
        .await?)
}

/// 分享用 bot 的工作目錄（上傳的 `inbox/` 在這裡）；不是分享用 bot＝`None`。
pub async fn share_workspace(pool: &SqlitePool, bot_id: &str) -> std::result::Result<Option<String>, sqlx::Error> {
    sqlx::query_scalar("SELECT workspace FROM shared_bots WHERE bot_id = ?").bind(bot_id).fetch_optional(pool).await
}

/// 分享用 bot（受限或信任分享）。
pub async fn is_share_bot(pool: &SqlitePool, bot_id: &str) -> std::result::Result<bool, sqlx::Error> {
    Ok(share_workspace(pool, bot_id).await?.is_some())
}

/// 要關進籠子的（受限）bot 的工作目錄；信任分享與一般 bot＝`None`。
pub async fn caged_workspace(pool: &SqlitePool, bot_id: &str) -> std::result::Result<Option<String>, sqlx::Error> {
    sqlx::query_scalar("SELECT workspace FROM shared_bots WHERE bot_id = ? AND profile = 'restricted'").bind(bot_id).fetch_optional(pool).await
}

/// 受限的 bot（hook token 只准打自己的 hook）。
pub async fn is_caged(pool: &SqlitePool, bot_id: &str) -> std::result::Result<bool, sqlx::Error> {
    Ok(caged_workspace(pool, bot_id).await?.is_some())
}

/// 受限 bot 的 hook token 只用來打自己的 hook（信任分享不算）：其他任何拿 bot 身份進來的路一律擋。讀不到 DB 也擋（fail closed）。
pub async fn refuses_bot_principal(db: &SqlitePool, bot_id: &str) -> bool {
    !matches!(is_caged(db, bot_id).await, Ok(false))
}

/// `fallback_session` covers old rows without a stored session.
pub async fn active_runs_for_pane(
    pool: &SqlitePool,
    host: &str,
    pane_id: &str,
    session: &str,
    fallback_session: &str,
) -> Result<Vec<Run>> {
    Ok(sqlx::query_as::<_, Run>(
        "SELECT r.* FROM runs r JOIN bots b ON b.id = r.bot_id JOIN projects p ON p.id = b.project_id
         WHERE r.pane_id = ? AND p.host = ? AND r.state IN ('starting','running','stopping')
           AND COALESCE(r.herdr_session, ?) = ?",
    )
    .bind(pane_id)
    .bind(host)
    .bind(fallback_session)
    .bind(session)
    .fetch_all(pool)
    .await?)
}

/// For a *new* run; existing runs use [`run_target`].
pub async fn agent_name_for_bot(pool: &SqlitePool, bot: &Bot) -> Result<String> {
    let label: Option<String> = sqlx::query_scalar("SELECT label FROM projects WHERE id = ?")
        .bind(&bot.project_id)
        .fetch_optional(pool)
        .await?;
    Ok(crate::config::agent_name(label.as_deref().unwrap_or(""), &bot.id))
}

/// An existing run is addressed only inside its captured host/herdr session, by pane ID.
/// Empty means the address is unknown; callers must not send an RPC or fall back to a name.
pub fn run_target(run: &Run, _bot: &Bot) -> String {
    run.pane_id.as_deref().map(str::trim).unwrap_or_default().to_string()
}

/// Keeps the Stop hook from re-adding a prompt already scraped off the pane's echo.
pub async fn turn_user_messages(pool: &SqlitePool, turn_id: &str) -> Result<Vec<String>> {
    Ok(sqlx::query_scalar("SELECT content FROM messages WHERE turn_id = ? AND role = 'user' ORDER BY created_at")
        .bind(turn_id)
        .fetch_all(pool)
        .await?)
}

/// 回合中「補充」打進 pane 的每一句（`sent_via = 'supplement'`）：CLI 把它們當成同一回合裡的使用者訊息，
/// hook 認領時要算成這一回合送出去的字。
pub async fn turn_supplements(pool: &SqlitePool, turn_id: &str) -> Result<Vec<String>> {
    let rows: Vec<(String, Option<String>, Option<String>)> = sqlx::query_as(
        "SELECT content, attachments_json, reply_quote_json FROM messages WHERE turn_id = ? AND role = 'user' AND sent_via = 'supplement' ORDER BY created_at, rowid",
    )
    .bind(turn_id)
    .fetch_all(pool)
    .await?;
    Ok(rows.into_iter().flat_map(|(content, files, reply)| crate::attach::delivered_texts(&content, files.as_deref(), reply.as_deref())).collect())
}

/// Only the text with attachment paths (`attach::deliver_text`) matches the pane echo,
/// not what the user typed.
pub async fn turn_user_messages_with_attachments(
    pool: &SqlitePool,
    turn_id: &str,
) -> Result<Vec<(String, Option<String>, Option<String>)>> {
    Ok(sqlx::query_as::<_, (String, Option<String>, Option<String>)>(
        "SELECT content, attachments_json, reply_quote_json FROM messages WHERE turn_id = ? AND role = 'user' ORDER BY created_at",
    )
    .bind(turn_id)
    .fetch_all(pool)
    .await?)
}

pub async fn in_flight_turn(pool: &SqlitePool, run_id: &str) -> Result<Option<Turn>> {
    Ok(sqlx::query_as::<_, Turn>("SELECT * FROM turns WHERE run_id = ? AND status = 'in_flight'")
        .bind(run_id)
        .fetch_optional(pool)
        .await?)
}

/// 一段對話排最前面的 `queued` 回合：使用者先於 relay 與 daemon 通知（#1685）；lane 內照 `created_at, id`。
pub async fn queued_turn(pool: &SqlitePool, conversation_id: &str) -> Result<Option<Turn>> {
    Ok(sqlx::query_as::<_, Turn>(
        "SELECT * FROM turns WHERE conversation_id = ? AND status = 'queued' ORDER BY CASE queue_class WHEN 'user' THEN 0 WHEN 'relay' THEN 1 ELSE 2 END, created_at, id LIMIT 1",
    )
    .bind(conversation_id)
    .fetch_optional(pool)
    .await?)
}

pub async fn queued_turn_for_bot(pool: &SqlitePool, bot_id: &str) -> Result<Option<Turn>> {
    note_per_bot_lookup();
    Ok(sqlx::query_as::<_, Turn>(
        "SELECT t.* FROM turns t JOIN conversations c ON c.id = t.conversation_id
         WHERE c.bot_id = ? AND t.status = 'queued' ORDER BY CASE t.queue_class WHEN 'user' THEN 0 WHEN 'relay' THEN 1 ELSE 2 END, t.created_at, t.id LIMIT 1",
    )
    .bind(bot_id)
    .fetch_optional(pool)
    .await?)
}
