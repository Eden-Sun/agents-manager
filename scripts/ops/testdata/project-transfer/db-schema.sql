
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
