CREATE TABLE agy_conversation_copies (
  id TEXT PRIMARY KEY, bot_id TEXT NOT NULL, host TEXT NOT NULL, identity TEXT,
  purpose TEXT NOT NULL CHECK (purpose IN ('base','run')), run_id TEXT, created_at TEXT NOT NULL
);
CREATE TABLE agy_image_marks (
  turn_id TEXT PRIMARY KEY, bot_id TEXT NOT NULL, host TEXT NOT NULL, conversation_id TEXT NOT NULL,
  session_id TEXT, before_json TEXT,
  state TEXT NOT NULL CHECK (state IN ('open','done','skipped')),
  attempts INTEGER NOT NULL DEFAULT 0, next_at TEXT, created_at TEXT NOT NULL
);
CREATE TABLE agy_images (
  bot_id TEXT NOT NULL, sha256 TEXT NOT NULL, attachment_id TEXT NOT NULL, turn_id TEXT,
  size INTEGER NOT NULL, created_at TEXT NOT NULL, PRIMARY KEY (bot_id, sha256)
);
CREATE TABLE agy_kickstarts (
        quota_key TEXT NOT NULL,
        resets_at TEXT NOT NULL,
        state TEXT NOT NULL CHECK (state IN ('pending','done','failed')),
        attempts INTEGER NOT NULL DEFAULT 0,
        last_error TEXT,
        updated_at TEXT NOT NULL,
        PRIMARY KEY (quota_key, resets_at)
    );
CREATE TABLE api_bot_attempts (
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
  created_at TEXT NOT NULL, finished_at TEXT, provider TEXT NOT NULL DEFAULT 'anthropic' CHECK(provider IN ('anthropic','openai')), service_tier TEXT,
  UNIQUE(session_id, turn_id, ordinal)
);
CREATE TABLE api_bot_join_receipts (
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
CREATE TABLE api_bot_rejected_responses (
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
CREATE TABLE api_bot_sessions (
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
CREATE TABLE attachments (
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
CREATE TABLE bot_base_snapshots (
  bot_id TEXT PRIMARY KEY REFERENCES bots(id), session_id TEXT NOT NULL, transcript_path TEXT,
  locked_at TEXT NOT NULL, locked_by TEXT NOT NULL
);
CREATE TABLE bot_previews (
  bot_id TEXT PRIMARY KEY REFERENCES bots(id), host TEXT NOT NULL, pane_id TEXT, port INTEGER, dir TEXT,
  status TEXT NOT NULL, error TEXT, started_at TEXT, updated_at TEXT NOT NULL
, source TEXT NOT NULL DEFAULT 'spawned', pid INTEGER, command TEXT, kind TEXT);
CREATE TABLE bot_reads (
           bot_id TEXT PRIMARY KEY, read_at TEXT NOT NULL, message_id TEXT NOT NULL DEFAULT ''
         );
CREATE TABLE bot_shares (
           bot_id TEXT PRIMARY KEY,
           -- SHA-256(token) 的 hex：入口用它查表。
           token_hash TEXT NOT NULL UNIQUE,
           token_hint TEXT NOT NULL,
           created_at TEXT NOT NULL,
           rotated_at TEXT,
           last_used_at TEXT,
           -- token 原文，管理端組完整網址用。NULL＝加這欄之前開的（只有 hash），重產一次就有。
           token TEXT
         , allow_embed INTEGER NOT NULL DEFAULT 0);
CREATE TABLE bot_sleeps (
  bot_id TEXT PRIMARY KEY,
  native_session_id TEXT,
  -- 收起來時已經閒置幾分鐘。
  idle_minutes INTEGER NOT NULL DEFAULT 0,
  reason TEXT NOT NULL DEFAULT 'idle',
  slept_at TEXT NOT NULL
);
CREATE TABLE bot_update_restart (
  bot_id TEXT PRIMARY KEY REFERENCES bots(id) ON DELETE CASCADE,
  requested_at TEXT NOT NULL
);
CREATE TABLE bots (
  id TEXT PRIMARY KEY, project_id TEXT NOT NULL REFERENCES projects(id),
  name TEXT NOT NULL, kind TEXT NOT NULL CHECK (kind IN ('claude','codex','grok','agy','muse','muse-claude','claude-api','openai-api')),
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
, primary_position INTEGER NOT NULL DEFAULT 0, launch_rev TEXT, role TEXT, manager_use INTEGER NOT NULL DEFAULT 1, track TEXT, runtime_override_json TEXT, deleted_cfg_json TEXT);
CREATE TABLE build_slots (
           holder TEXT PRIMARY KEY,
           -- 'waiting' 列沒有真的名額，token 是空字串（renew／release 用不到，也不該被拿去用）。
           token TEXT NOT NULL,
           bot_id TEXT,
           purpose TEXT,
           host TEXT NOT NULL DEFAULT 'local',
           status TEXT NOT NULL, -- 'held' | 'waiting'
           since TEXT NOT NULL,
           last_seen TEXT NOT NULL,
           expires_at TEXT
         );
CREATE TABLE child_credentials (
  spawn_id TEXT PRIMARY KEY, token_hash TEXT NOT NULL, parent_bot_id TEXT NOT NULL,
  child_name TEXT NOT NULL, host TEXT NOT NULL, herdr_session TEXT NOT NULL, pane_id TEXT NOT NULL,
  child_bot_id TEXT, run_id TEXT, state TEXT NOT NULL DEFAULT 'pending',
  created_at TEXT NOT NULL, expires_at TEXT NOT NULL
);
CREATE TABLE child_done_sources (
  child_id TEXT NOT NULL REFERENCES bots(id) ON DELETE CASCADE,
  turn_id TEXT NOT NULL REFERENCES turns(id) ON DELETE CASCADE,
  batch TEXT, covered INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(child_id, turn_id)
);
CREATE TABLE child_done_state (
  child_id TEXT PRIMARY KEY REFERENCES bots(id) ON DELETE CASCADE,
  idle_at TEXT NOT NULL, idle_turn_id TEXT NOT NULL, initialized_at TEXT NOT NULL,
  notified_at TEXT, covered_rowid INTEGER NOT NULL DEFAULT 0, covered_at TEXT,
  pending_turn_id TEXT, pending_rowid INTEGER, pending_at TEXT, pending_idle_at TEXT, pending_background INTEGER,
  notified_background INTEGER NOT NULL DEFAULT 0, active INTEGER NOT NULL DEFAULT 1
);
CREATE TABLE claude_idle_receipts (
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
CREATE TABLE cli_update_chain_members (update_id TEXT PRIMARY KEY, chain_id TEXT NOT NULL);
CREATE TABLE cli_update_chains (
           id TEXT PRIMARY KEY,
           status TEXT NOT NULL,
           members TEXT NOT NULL,
           result TEXT,
           started_at TEXT NOT NULL,
           updated_at TEXT NOT NULL,
           finished_at TEXT,
           pending TEXT NOT NULL DEFAULT '[]',
           rejected TEXT NOT NULL DEFAULT '[]'
         );
CREATE TABLE cli_updates (
           id TEXT PRIMARY KEY,
           host TEXT NOT NULL,
           kind TEXT NOT NULL,
           target_version TEXT NOT NULL,
           status TEXT NOT NULL,
           phase TEXT NOT NULL,
           from_version TEXT,
           boot TEXT NOT NULL,
           result TEXT,
           started_at TEXT NOT NULL,
           updated_at TEXT NOT NULL,
           finished_at TEXT,
           host_target TEXT
         );
CREATE TABLE codex_steers (
           bot_id TEXT NOT NULL,
           client_request_id TEXT NOT NULL,
           turn_id TEXT NOT NULL,
           text_hash TEXT NOT NULL,
           delivery TEXT NOT NULL,
           message_id TEXT,
           created_at TEXT NOT NULL,
           attachments_bound INTEGER NOT NULL DEFAULT 1,
           pending_attachments_json TEXT,
           PRIMARY KEY (bot_id, client_request_id)
         );
CREATE TABLE composer_drafts (
  key TEXT PRIMARY KEY,
  text TEXT NOT NULL,
  rev INTEGER NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE context_lost_notices (
  id TEXT PRIMARY KEY,
  bot_id TEXT NOT NULL REFERENCES bots(id),
  native_session_id TEXT,
  message_id TEXT NOT NULL,
  created_at TEXT NOT NULL,
  retired_at TEXT
);
CREATE TABLE conversations (
  id TEXT PRIMARY KEY, bot_id TEXT NOT NULL UNIQUE REFERENCES bots(id), created_at TEXT NOT NULL
);
CREATE TABLE fork_ops (
           client_request_id TEXT PRIMARY KEY,
           source_bot_id TEXT NOT NULL,
           requested_name TEXT NOT NULL DEFAULT '',
           target_bot_id TEXT NOT NULL,
           session_id TEXT NOT NULL,
           name TEXT NOT NULL,
           state TEXT NOT NULL,
           run_id TEXT,
           start_error TEXT,
           created_at TEXT NOT NULL,
           updated_at TEXT NOT NULL
         );
CREATE TABLE herdr_maintenance (
           id INTEGER PRIMARY KEY CHECK (id = 1),
           opened_at TEXT NOT NULL,
           until TEXT NOT NULL,
           opened_by TEXT NOT NULL,
           reason TEXT
         );
CREATE TABLE hook_events (
  id TEXT PRIMARY KEY,
  bot_id TEXT NOT NULL,
  provider TEXT NOT NULL,
  -- http | spool | remote
  source TEXT NOT NULL,
  -- 同一則事件重送要得到同一把鑰匙（見 `dedupe_key`）。NULL＝認不出身份，一律收下。
  dedupe_key TEXT,
  -- 整個 HookBody，worker 直接反序列化回來走 §6.7。
  body_json TEXT NOT NULL,
  received_at TEXT NOT NULL,
  -- NULL＝還沒處理完。重啟後就是靠這個欄位把上一輪沒做完的補回來。
  processed_at TEXT,
  attempts INTEGER NOT NULL DEFAULT 0,
  last_error TEXT,
  -- 失敗退避：早於這個時間不再試。
  next_attempt_at TEXT
);
CREATE TABLE identity_prefs (
          host TEXT NOT NULL,
          kind TEXT NOT NULL,
          identity TEXT NOT NULL,
          disabled INTEGER NOT NULL DEFAULT 0,
          updated_at TEXT NOT NULL, agy_kickstart_disabled INTEGER NOT NULL DEFAULT 0,
          PRIMARY KEY (host, kind, identity)
        );
CREATE TABLE intents (
  id TEXT PRIMARY KEY, kind TEXT NOT NULL, subject_id TEXT NOT NULL, host TEXT NOT NULL DEFAULT 'local',
  payload_json TEXT NOT NULL DEFAULT '{}', step TEXT,
  status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','running','done','failed','abandoned')),
  owner_boot TEXT, attempts INTEGER NOT NULL DEFAULT 0, last_error TEXT,
  created_at TEXT NOT NULL, updated_at TEXT NOT NULL, expires_at TEXT NOT NULL
);
CREATE TABLE judge_shadow (
           id TEXT PRIMARY KEY,
           at TEXT NOT NULL,
           bot_id TEXT NOT NULL,
           run_id TEXT NOT NULL,
           kind TEXT NOT NULL,
           -- 遮罩後的命中行；畫面全文不存（要複查看 runs.turn_error 釘的快照）。
           matched_line TEXT NOT NULL,
           composer_idle INTEGER NOT NULL,
           regex_verdict TEXT NOT NULL,
           jev_is_live_ui REAL,
           -- #557 撞題 Noul。不塞進 jev_is_live_ui（那個欄位只表示「是不是活的介面」）。
           jev_same_work REAL,
           model TEXT,
           ms INTEGER,
           input_tokens INTEGER,
           error TEXT,
           -- 這顆 bot 的撞限之後被成功回合清掉的時刻：撞限後幾分鐘內就清掉＝當時其實沒撞限。
           cleared_at TEXT,
           -- #558：完成回報對到哪一筆交辦。機率不塞進 jev_is_live_ui（那個欄位只表示「是不是活的介面」）。
           assignment_id TEXT,
           claims_verified REAL,
           asks_parent_action REAL
         );
CREATE TABLE keep_warm_skip (bot_id TEXT PRIMARY KEY, since TEXT NOT NULL);
CREATE TABLE kind_prefs (
          host TEXT NOT NULL,
          kind TEXT NOT NULL,
          disabled INTEGER NOT NULL DEFAULT 0,
          updated_at TEXT NOT NULL,
          PRIMARY KEY (host, kind)
        );
CREATE TABLE late_proof_pending (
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
CREATE TABLE ledger_events (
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
CREATE TABLE ledger_items (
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
, deploy_sha TEXT, last_reminded_count INTEGER NOT NULL DEFAULT 0);
CREATE TABLE lineage_claims (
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
CREATE TABLE lineage_sessions (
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
CREATE TABLE live_apply_debts (
  run_id TEXT PRIMARY KEY,
  bot_id TEXT NOT NULL,
  baseline_rev TEXT NOT NULL,
  target_rev TEXT NOT NULL,
  runtime_model TEXT,
  runtime_effort TEXT,
  runtime_fast INTEGER,
  created_at TEXT NOT NULL
);
CREATE TABLE messages (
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
, rewound_at TEXT, relay_unverified INTEGER NOT NULL DEFAULT 0, relay_turn_id TEXT, sent_via TEXT CHECK (sent_via IN ('send_now','supplement')), keep_warm INTEGER NOT NULL DEFAULT 0, reply_quote_json TEXT, relay_auth TEXT);
CREATE TABLE pane_aliases (
           key TEXT PRIMARY KEY,
           alias TEXT NOT NULL,
           updated_at TEXT NOT NULL
         );
CREATE TABLE panes (
           pane_id TEXT NOT NULL, host TEXT NOT NULL,
           workspace_id TEXT, tab_id TEXT, cwd TEXT,
           -- `service`（有前景程式或 listen port）／`shell`（只有 shell）。agent pane 不進這張表。
           kind TEXT NOT NULL,
           owner_bot_id TEXT, project_id TEXT, purpose TEXT,
           foreground TEXT, listen_ports TEXT,
           -- herdr 的 pane.revision：變了才算「有輸出」（§6.5e，不讀畫面內容）。
           last_revision INTEGER,
           last_output_at TEXT NOT NULL,
           first_seen TEXT NOT NULL, last_seen TEXT NOT NULL,
           orphan_notified_at TEXT,
           -- `bot`（AM_BOT_ID 推斷）／`user`（沒有標記但 cwd 對得到專案）／`none`（連專案都對不到）。
           owned_by TEXT NOT NULL DEFAULT 'none',
           unowned_notified_at TEXT,
           -- 使用者手開的 pane 只有人明確簽名（adopt allow_gc）才可自動關。
           gc_optin INTEGER NOT NULL DEFAULT 0,
           -- herdr 上的 pane 名字；scratch 靠它認（`[panes] scratch_name`）。
           label TEXT,
           -- 這一台那顆固定的 scratch（每輪完整掃描後重算，選中就黏住，不隨 first_seen 漂移）。
           scratch INTEGER NOT NULL DEFAULT 0,
           -- 環境（AM_PROJECT_ID，或 AM_BOT_ID 的專案）綁過的專案。讀不到環境的那幾輪（macOS 閒著的 -zsh）沿用。
           bound_project_id TEXT,
           -- 綁過的專案被刪、或擁有它的 bot 被刪（§6.5e 的 `pane_orphaned`）。孤兒不是 scratch 的候選。
           orphaned INTEGER NOT NULL DEFAULT 0,
           -- 人用 adopt 指定過 owner：掃描不再以環境覆寫它。
           owner_adopted INTEGER NOT NULL DEFAULT 0,
           PRIMARY KEY (host, pane_id)
         );
CREATE TABLE primary_cache_actions (
  bot_id TEXT NOT NULL, anchor TEXT NOT NULL, kind TEXT NOT NULL CHECK (kind IN ('warm_compact')),
  run_id TEXT NOT NULL, status TEXT NOT NULL CHECK (status IN ('claimed','done')),
  age_min INTEGER NOT NULL, claimed_at TEXT NOT NULL, done_at TEXT, note_written INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (bot_id, anchor, kind));
CREATE TABLE projects (
  id TEXT PRIMARY KEY, path TEXT NOT NULL, label TEXT NOT NULL,
  host TEXT NOT NULL DEFAULT 'local',
  workspace_id TEXT,
  deleted_at TEXT, created_at TEXT NOT NULL,
  -- 同 `bots.position`：側欄順序，來自 config.toml 的陣列位置。
  position INTEGER NOT NULL DEFAULT 0,
  -- #708：已移交給哪一台主機的 daemon（config.toml 的 `handed_off_to` 投影過來）；NULL＝這顆 daemon 管。
  handed_off_to TEXT
, mode TEXT NOT NULL DEFAULT 'parent_child', executor_pool_json TEXT NOT NULL DEFAULT '{}', role_policy_json TEXT NOT NULL DEFAULT '{}', deputy_bot_id TEXT, deputy_after_sec INTEGER, executor_grants_json TEXT NOT NULL DEFAULT '[]', specialist_dispatch INTEGER NOT NULL DEFAULT 1, work_mode INTEGER NOT NULL DEFAULT 0, work_mode_since TEXT);
CREATE TABLE quota_cache (
  key TEXT PRIMARY KEY,
  quota_json TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE quota_samples (
  key TEXT NOT NULL,
  pool TEXT NOT NULL,
  plan TEXT NOT NULL,
  five_used REAL NOT NULL,
  five_resets_at TEXT NOT NULL,
  week_used REAL NOT NULL,
  week_resets_at TEXT NOT NULL,
  at TEXT NOT NULL,
  PRIMARY KEY (key, pool, at)
);
CREATE TABLE relay_requests (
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
  track TEXT, redirected_from TEXT, redirected_at TEXT, digest_at TEXT, cluster TEXT, cluster_key TEXT, origin_request_id TEXT,
  UNIQUE(from_bot_id, to_bot_id, client_request_id),
  UNIQUE(to_turn_id)
);
CREATE TABLE release_triage (
           kind TEXT NOT NULL,
           version TEXT NOT NULL,
           status TEXT NOT NULL CHECK (status IN ('pending','dispatched','judged','published','empty','failed')),
           -- [{id,text,bucket,categories,rules}]：切條當下的快照，規則之後改了也不追溯。
           entries_json TEXT NOT NULL DEFAULT '[]',
           -- 模型交回、daemon 驗過的整份 verdict（逐條結論＋issue 提案），事後能逐條複查。
           verdicts_json TEXT,
           -- [{marker,entry_ids,number,url,created_at,comment}]：開出去（或只留言）的 issue，名字沿用 issue #204。
           issue_numbers_json TEXT NOT NULL DEFAULT '[]',
           dispatched_at TEXT,
           -- #801：派出時收件的 bot（`dispatched` 那一刻記下）與派工代數（每派一次＋1）。verdict 只收這個 bot（或它底下的 child）、這一代的。
           assigned_bot_id TEXT,
           dispatch_gen INTEGER NOT NULL DEFAULT 0,
           attempts INTEGER NOT NULL DEFAULT 0,
           publish_error TEXT,
           created_at TEXT NOT NULL,
           updated_at TEXT NOT NULL,
           PRIMARY KEY (kind, version)
         );
CREATE TABLE release_triage_issue_creates (
           kind TEXT NOT NULL,
           version TEXT NOT NULL,
           created_at TEXT NOT NULL
         );
CREATE TABLE release_triage_migrations (name TEXT PRIMARY KEY);
CREATE TABLE release_triage_publish_intents (
           kind TEXT NOT NULL,
           version TEXT NOT NULL,
           marker TEXT NOT NULL,
           action TEXT NOT NULL CHECK (action IN ('create','comment')),
           target_number INTEGER,
           created_at TEXT NOT NULL,
           PRIMARY KEY (kind, version, marker),
           CHECK ((action = 'create' AND target_number IS NULL) OR (action = 'comment' AND target_number IS NOT NULL))
         );
CREATE TABLE "remote_bot_dir_purges" (
           bot_id TEXT NOT NULL,
           host TEXT NOT NULL,
           purged_at TEXT,
           attempts INTEGER NOT NULL DEFAULT 0,
           last_error TEXT,
           next_attempt_at TEXT,
           updated_at TEXT NOT NULL,
           PRIMARY KEY (bot_id, host)
         );
CREATE TABLE remote_restore_backoff (
           host TEXT NOT NULL,
           bot_id TEXT NOT NULL,
           attempts INTEGER NOT NULL DEFAULT 0,
           last_error TEXT,
           next_attempt_at TEXT,
           updated_at TEXT NOT NULL,
           PRIMARY KEY (host, bot_id)
         );
CREATE TABLE rewind_anchors (
  session_id TEXT PRIMARY KEY,
  bot_id TEXT NOT NULL,
  transcript_path TEXT NOT NULL,
  leaf_uuid TEXT,
  transcript_len INTEGER NOT NULL,
  created_at TEXT NOT NULL
);
CREATE TABLE runs (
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
, pane_typed INTEGER NOT NULL DEFAULT 0, launch_rev TEXT, terminal_id TEXT, transcript_baseline_at TEXT, host TEXT, host_generation INTEGER, codex_instant_interrupt INTEGER, agy_send_now INTEGER, runtime_role_policy TEXT, daemon_url_injected INTEGER NOT NULL DEFAULT 0, policy_rev TEXT, cli_version TEXT, launch_model TEXT, up_at TEXT);
CREATE TABLE schedule_attempts (
  occurrence_id TEXT NOT NULL REFERENCES schedule_occurrences(id), attempt_no INTEGER NOT NULL,
  turn_id TEXT, reply_message_id TEXT, outcome TEXT NOT NULL CHECK (outcome IN ('success','failed','refused','unknown')),
  outcome_summary TEXT NOT NULL, finished_at TEXT NOT NULL, started_at TEXT, runner_json TEXT,
  PRIMARY KEY (occurrence_id, attempt_no)
);
CREATE TABLE schedule_dry_run_requests (
  schedule_id TEXT NOT NULL REFERENCES schedules(id), client_request_id TEXT NOT NULL,
  occurrence_id TEXT NOT NULL REFERENCES schedule_occurrences(id), created_at TEXT NOT NULL,
  PRIMARY KEY (schedule_id, client_request_id)
);
CREATE TABLE schedule_manual_requests (
  schedule_id TEXT NOT NULL REFERENCES schedules(id),
  client_request_id TEXT NOT NULL,
  occurrence_id TEXT NOT NULL REFERENCES schedule_occurrences(id),
  created_at TEXT NOT NULL,
  PRIMARY KEY (schedule_id, client_request_id)
);
CREATE TABLE schedule_occurrences (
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
, slot_label TEXT);
CREATE TABLE schedules (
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
  code_no INTEGER NOT NULL DEFAULT 0,
  -- 當天已結算的時段開始時間（JSON {"date":"2026-12-25","slots":["10:30"]}），排程編輯同日不再重跑；NULL＝無。
  day_done TEXT
);
CREATE TABLE share_keep_pending (
           host TEXT NOT NULL,
           bot_id TEXT NOT NULL,
           seq INTEGER NOT NULL,
           attempts INTEGER NOT NULL DEFAULT 0,
           last_error TEXT,
           updated_at TEXT NOT NULL,
           PRIMARY KEY (host, bot_id)
         );
CREATE TABLE share_reply_visible (
           -- 擁有者（或別顆 bot）送給分享 bot 的 user 訊息：預設那一回合 bot 的回覆也不給分享頁看，
           -- 送的時候帶 `share_reply_visible:true` 才記在這裡（API.md §5.6）。
           message_id TEXT PRIMARY KEY,
           created_at TEXT NOT NULL
         );
CREATE TABLE shared_bots (
           bot_id TEXT PRIMARY KEY,
           -- restricted＝受限（籠子）、trusted＝信任分享（一般 bot 的權限）。建 bot 時決定，之後不能切換（要分享就新建一顆）。
           profile TEXT NOT NULL CHECK (profile IN ('restricted','trusted')),
           -- 它的 cwd：受限的是檔案工具唯一碰得到的地方（另加自己的 outbox）；兩種都把上傳的檔放在這裡的 `inbox/`。
           workspace TEXT NOT NULL,
           created_at TEXT NOT NULL
         );
CREATE TABLE spawn_claims (
  pane_id TEXT NOT NULL, host TEXT NOT NULL, bot_id TEXT NOT NULL REFERENCES bots(id),
  parent_run_id TEXT, herdr_session TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL, PRIMARY KEY(host, herdr_session, pane_id)
);
CREATE TABLE spawn_hints (
  pane_id TEXT NOT NULL, host TEXT NOT NULL, bot_id TEXT NOT NULL REFERENCES bots(id),
  created_at TEXT NOT NULL, PRIMARY KEY(host, pane_id)
);
CREATE TABLE supervisor_approvals (
  id TEXT PRIMARY KEY,
  supervisor_id TEXT NOT NULL,
  requester TEXT NOT NULL,
  -- rebuild | restart | other: what the approval is *for*. A lease can only be taken on the
  -- resource its approval names.
  purpose TEXT NOT NULL,
  scope TEXT NOT NULL,
  -- The commit the approval was granted against. A different tree is a different decision.
  target_commit TEXT,
  -- pending | approved | denied | revoked | consumed
  status TEXT NOT NULL DEFAULT 'pending',
  decided_by TEXT,
  decided_at TEXT,
  -- AGM **裁示**時寫的理由。申請時寫的那段在 `request_reason`：以前共用一欄，裁示一寫就把申請
  -- 理由蓋掉，事後查「他當初為什麼要申請」只剩 deny 的那句（2026-09-19 實測）。
  reason TEXT,
  -- 申請者寫的理由（`approval request --reason`）。
  request_reason TEXT,
  -- `requester` 是呼叫端自稱的、還是驗過的（issue #436）。`1`＝沒帶 `X-AM-Bot-Id`／帶了但那顆
  -- 不是自稱的那位，只是一段字串；`0`＝建立時附上了那顆 bot 自己的 hook token，確實是它本人。
  -- 舊列一律 `1`（那時候整欄都是自稱的），所以預設是 1 而不是 0：沒驗過的不能事後被讀成驗過。
  requester_unverified INTEGER NOT NULL DEFAULT 1,
  expires_at TEXT,
  -- 呼叫端自己給的穩定 id：同一個 supervisor 下重送同一個 id 回原本那一筆（冪等）。NULL＝沒帶。
  client_request_id TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
, wait_since TEXT);
CREATE TABLE supervisor_assignments (
  id TEXT PRIMARY KEY,
  supervisor_id TEXT NOT NULL,
  request_id TEXT,
  target_bot_id TEXT NOT NULL,
  -- The one id every retry of this assignment reuses, so `lifecycle::prompt` dedupes for us.
  client_request_id TEXT NOT NULL,
  turn_id TEXT,
  text TEXT NOT NULL,
  -- Lifecycle, *not* transport. In flight: queued | delivered | unknown. The turn ending puts
  -- it in `awaiting_review`; only an explicit AGM decision reaches completed | failed |
  -- cancelled | superseded, and `blocked` is a decision that keeps it open. The raw transport
  -- facts stay in `delivery`, `turn_status` and `evidence_complete` — a turn that ended is not
  -- the same claim as a job that was accepted.
  status TEXT NOT NULL DEFAULT 'queued',
  -- 0 = 通知（notice）：AGM 只是要把話說給 bot 聽，不等回覆也不驗收。回合一結束就自己結案，
  -- 不進 awaiting_review、不會變成 assignment_stalled。1 = 一般交辦，照 §18.3 等 AGM 裁示。
  expects_review INTEGER NOT NULL DEFAULT 1,
  -- `quota_blocked` 用：額度什麼時候回來（CLI 橫幅寫的 `try again at …`，沒寫就給預設）。
  resume_at TEXT,
  -- 因為額度被擋、之後自動重送的次數。重送用 `<crid>#r<n>` 當 client_request_id：
  -- 同一次重送重跑幾遍都只會有一個 turn，但跟前一次撞上限的那個 turn 分得開。
  quota_retries INTEGER NOT NULL DEFAULT 0,
  delivery TEXT,
  result TEXT,
  error TEXT,
  attempts INTEGER NOT NULL DEFAULT 0,
  -- 排不進去幾輪（409：對方回合中、沒有 run、框裡有字）。跟 `attempts` 分開記（issue #528）：
  -- `attempts` 是「上游錯誤重試到第幾次」的界，混進 409 的等待之後，一顆忙碌的 bot 排個八分鐘
  -- 就把那個界用完，之後第一個暫時性錯誤直接判 dispatch_failed。
  busy_rounds INTEGER NOT NULL DEFAULT 0,
  next_attempt_at TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  completed_at TEXT
, turn_status TEXT, evidence_complete INTEGER, reviewed_at TEXT, reviewed_by TEXT, review_decision TEXT, review_reason TEXT, followup_assignment_id TEXT, follow_up_of TEXT, legacy_closed INTEGER NOT NULL DEFAULT 0, ownership_json TEXT, mission_id TEXT, mission_role TEXT, turn_error TEXT, conflict_since TEXT, review_role TEXT);
CREATE TABLE supervisor_inbox (
  id TEXT PRIMARY KEY,
  supervisor_id TEXT NOT NULL,
  -- Dedupe key for a replayed / re-scanned event, e.g. `turn:<turn_id>:completed`.
  event_key TEXT NOT NULL,
  assignment_id TEXT,
  bot_id TEXT,
  turn_id TEXT,
  kind TEXT NOT NULL,
  payload_json TEXT NOT NULL DEFAULT '{}',
  -- pending (not shown to the manager yet) | delivered (prompted) | handled (acked)
  state TEXT NOT NULL DEFAULT 'pending',
  notify_turn_id TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
, notify_delivery TEXT, notify_attempts INTEGER NOT NULL DEFAULT 0, notify_next_at TEXT, notify_error TEXT, delivered_at TEXT, role TEXT, wake INTEGER, acked_by TEXT, merged_into TEXT, claimed_by TEXT);
CREATE TABLE supervisor_incidents (
  id TEXT PRIMARY KEY,
  supervisor_id TEXT NOT NULL,
  -- host_disconnected | bot_stopped | assignment_stalled | notify_exhausted | approval_stalled（舊的 remote_entry 已隨 #1477 移除，開著的會被下一拍探針收掉）
  kind TEXT NOT NULL,
  -- What is wrong: a host name, a bot id, an assignment id. Never a message.
  resource TEXT NOT NULL,
  severity TEXT NOT NULL DEFAULT 'degraded',
  -- open | resolved
  status TEXT NOT NULL DEFAULT 'open',
  detail_json TEXT NOT NULL DEFAULT '{}',
  -- How many ticks have confirmed it since it opened; the threshold is applied before the row
  -- exists, so 1 already means "past the threshold".
  occurrences INTEGER NOT NULL DEFAULT 1,
  first_seen_at TEXT NOT NULL,
  last_seen_at TEXT NOT NULL,
  resolved_at TEXT
);
CREATE TABLE supervisor_leases (
  resource TEXT PRIMARY KEY,
  owner TEXT,
  approval_id TEXT,
  fence INTEGER NOT NULL DEFAULT 0,
  target_commit TEXT,
  acquired_at TEXT,
  expires_at TEXT,
  released_at TEXT,
  -- acquire 當下發的一次性憑證：renew／release 要出示它。owner 與 fence 是公開欄位
  -- （`lease status` 就看得到），只靠它們等於誰都能把別人正在換 binary 的窗口收掉。
  -- 只在 acquire 的回應裡出現一次，不進任何唯讀輸出。升級前既有的列是 NULL（見 SPEC §18.10）。
  lease_token TEXT,
  detail_json TEXT NOT NULL DEFAULT '{}'
);
CREATE TABLE supervisor_notes (
  id TEXT PRIMARY KEY,
  supervisor_id TEXT NOT NULL,
  kind TEXT NOT NULL,
  body TEXT NOT NULL,
  version INTEGER NOT NULL DEFAULT 1,
  created_at TEXT NOT NULL
);
CREATE TABLE supervisor_requests (
  id TEXT PRIMARY KEY,
  supervisor_id TEXT NOT NULL,
  -- 'web' | 'native' | 'api': where the user's words came in from.
  source TEXT NOT NULL DEFAULT 'api',
  -- Stable id of that source (turn / message id). NULL when the caller had none — never a
  -- hash of the text, because two identical asks are two asks.
  source_key TEXT,
  text TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'open',
  created_at TEXT NOT NULL
);
CREATE TABLE supervisor_reviews (
  id TEXT PRIMARY KEY,
  supervisor_id TEXT NOT NULL,
  assignment_id TEXT NOT NULL,
  -- accept | block | followup | fail | cancel
  decision TEXT NOT NULL,
  -- Status the assignment was in when the decision was taken, so a replayed decision is
  -- recognisable as one.
  from_status TEXT NOT NULL,
  to_status TEXT NOT NULL,
  actor TEXT NOT NULL,
  source TEXT NOT NULL DEFAULT 'api',
  reason TEXT,
  evidence TEXT,
  -- The follow-up assignment this decision created, when the decision was `followup`.
  followup_assignment_id TEXT,
  created_at TEXT NOT NULL
);
CREATE TABLE supervisor_roles (
  -- 'patrol' | 'responder'。巡檢的 bot／模型／遠端入口仍在 `supervisors`；這一列只放它的喚醒統計。
  role TEXT PRIMARY KEY,
  bot_id TEXT,
  project_id TEXT,
  cwd TEXT,
  identity TEXT NOT NULL DEFAULT 'cc0',
  model TEXT NOT NULL DEFAULT 'opus',
  effort TEXT NOT NULL DEFAULT 'high',
  desired_running INTEGER NOT NULL DEFAULT 0,
  -- '' | 'waiting_quota'：黏著的覆寫，跟巡檢的 `supervisors.status` 同義。
  status TEXT NOT NULL DEFAULT '',
  status_detail TEXT,
  quota_reset_at TEXT,
  watchdog_attempts INTEGER NOT NULL DEFAULT 0,
  watchdog_next_at TEXT,
  watchdog_gave_up_at TEXT,
  watchdog_last_error TEXT,
  last_notify_at TEXT,
  -- 額度或送不出去時，下一次可以再試的時間（有界退避）。
  notify_next_at TEXT,
  last_wake_at TEXT,
  last_wake_reason TEXT,
  wakes INTEGER NOT NULL DEFAULT 0,
  events_delivered INTEGER NOT NULL DEFAULT 0,
  duplicates INTEGER NOT NULL DEFAULT 0,
  merged INTEGER NOT NULL DEFAULT 0,
  persona_text TEXT,
  persona_version INTEGER NOT NULL DEFAULT 0,
  persona_hash TEXT,
  persona_source TEXT,
  persona_updated_at TEXT,
  persona_seed_hash TEXT,
  -- 進入 `waiting_quota` 的時間。只有**這之後**答完的回合才能拿來證明額度回來了。
  waiting_since TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE supervisors (
  id TEXT PRIMARY KEY,
  bot_id TEXT,
  project_id TEXT,
  cwd TEXT,
  identity TEXT NOT NULL DEFAULT 'cc0',
  effort TEXT NOT NULL DEFAULT 'low',
  -- `fable` | `opus`: the candidate currently in use, updated only *after* the switch applied.
  active_model TEXT NOT NULL DEFAULT 'fable',
  -- Bumped on every model switch / re-setup; an older controller sees the mismatch and stops.
  generation INTEGER NOT NULL DEFAULT 0,
  -- Sticky override: 'waiting_quota' | 'failed' | '' (derive from the run).
  status TEXT NOT NULL DEFAULT '',
  status_detail TEXT,
  -- How many automatic candidate switches happened inside the current cooldown window.
  fallback_tries INTEGER NOT NULL DEFAULT 0,
  cooldown_until TEXT,
  quota_reset_at TEXT,
  -- remote_*：Remote Control 的舊狀態欄，2026-10-12（#1477）起不讀不寫；欄位留著，舊 binary 的 SELECT 與
  -- ops 腳本的 INSERT 才不會壞（拿掉要升 SCHEMA_VERSION，沒有收益）。
  remote_status TEXT NOT NULL DEFAULT 'unknown',
  remote_url TEXT,
  summary TEXT,
  summary_version INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
, desired_running INTEGER NOT NULL DEFAULT 0, watchdog_attempts INTEGER NOT NULL DEFAULT 0, watchdog_next_at TEXT, last_notify_at TEXT, persona_text TEXT, persona_version INTEGER NOT NULL DEFAULT 0, persona_hash TEXT, persona_source TEXT, persona_updated_at TEXT, persona_seed_hash TEXT, remote_source TEXT, remote_observed_at TEXT, remote_session_id TEXT, remote_actor TEXT, remote_evidence TEXT, watchdog_gave_up_at TEXT, watchdog_last_error TEXT);
CREATE TABLE turns (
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
, resend_count INTEGER NOT NULL DEFAULT 0, delivery_verified INTEGER NOT NULL DEFAULT 1, flush_retries INTEGER NOT NULL DEFAULT 0, next_flush_at TEXT, auto_resend INTEGER NOT NULL DEFAULT 1, claimed_from_queue INTEGER NOT NULL DEFAULT 0, rollout_waits INTEGER NOT NULL DEFAULT 0, rollout_wait_key TEXT, delivered_at TEXT, restamp_pending INTEGER NOT NULL DEFAULT 0, quota_hold TEXT, awaits_start INTEGER NOT NULL DEFAULT 0, start_error TEXT, awaits_idle INTEGER NOT NULL DEFAULT 0, source_event_id TEXT, cache_ttl_secs INTEGER NOT NULL DEFAULT 300, stop_reason TEXT, claude_submit_event_id TEXT, agy_not_idle_at INTEGER);
CREATE TABLE voice_transcription_requests (
    request_id TEXT PRIMARY KEY,
    fingerprint BLOB NOT NULL,
    completed INTEGER NOT NULL DEFAULT 0 CHECK (completed IN (0, 1))
);
CREATE INDEX agy_image_marks_open ON agy_image_marks(created_at) WHERE state = 'open';
CREATE INDEX agy_images_created ON agy_images(created_at);
CREATE INDEX api_bot_attempts_created ON api_bot_attempts(created_at);
CREATE INDEX api_bot_attempts_provider_created ON api_bot_attempts(provider, created_at);
CREATE INDEX api_bot_attempts_turn ON api_bot_attempts(turn_id);
CREATE INDEX api_bot_join_receipts_pending ON api_bot_join_receipts(created_at, session_id, turn_id) WHERE state = 'pending';
CREATE UNIQUE INDEX api_bot_one_live_session ON api_bot_sessions(bot_id) WHERE retired_at IS NULL;
CREATE INDEX attachments_msg ON attachments(message_id);
CREATE UNIQUE INDEX bots_name_project_live ON bots(project_id, name) WHERE deleted_at IS NULL;
CREATE INDEX child_credentials_pane ON child_credentials(host, herdr_session, pane_id);
CREATE UNIQUE INDEX cli_updates_one_running ON cli_updates(host) WHERE status = 'running';
CREATE INDEX context_lost_notices_bot_session ON context_lost_notices(bot_id, native_session_id);
CREATE UNIQUE INDEX hook_events_dedupe
           ON hook_events(bot_id, dedupe_key) WHERE dedupe_key IS NOT NULL;
CREATE INDEX hook_events_pending ON hook_events(processed_at, next_attempt_at);
CREATE INDEX idx_api_bot_rejected_responses_bot ON api_bot_rejected_responses(bot_id, id);
CREATE INDEX idx_ledger_events_item
    ON ledger_events(item_id, created_at);
CREATE UNIQUE INDEX idx_ledger_items_project_code
    ON ledger_items(project_id, code_no);
CREATE INDEX idx_ledger_items_project_status_owner
    ON ledger_items(project_id, status, owner_bot_id, due_at);
CREATE INDEX idx_ledger_items_relay_req
    ON ledger_items(relay_request_id)
    WHERE relay_request_id IS NOT NULL;
CREATE INDEX idx_ledger_items_source_msg
    ON ledger_items(source_message_id)
    WHERE source_message_id IS NOT NULL;
CREATE UNIQUE INDEX idx_ledger_items_source_msg_ordinal
    ON ledger_items(project_id, source_message_id, ordinal)
    WHERE source_message_id IS NOT NULL;
CREATE INDEX idx_lineage_claims_line ON lineage_claims(project_id, line, state);
CREATE UNIQUE INDEX idx_lineage_claims_open_resume ON lineage_claims(project_id, line) WHERE mode = 'resume' AND state = 'open';
CREATE UNIQUE INDEX idx_lineage_sessions_checkpoint ON lineage_sessions(project_id, line) WHERE state = 'checkpoint';
CREATE INDEX idx_lineage_sessions_line ON lineage_sessions(project_id, line, state);
CREATE UNIQUE INDEX intents_one_open ON intents(kind, subject_id) WHERE status IN ('pending','running');
CREATE INDEX judge_shadow_assignment ON judge_shadow(assignment_id);
CREATE INDEX judge_shadow_at ON judge_shadow(at);
CREATE INDEX judge_shadow_bot_verdict_at ON judge_shadow(bot_id, regex_verdict, at);
CREATE INDEX judge_shadow_run_verdict ON judge_shadow(run_id, regex_verdict);
CREATE INDEX late_proof_pending_expires ON late_proof_pending(expires_at);
CREATE INDEX live_apply_debts_bot ON live_apply_debts(bot_id);
CREATE INDEX messages_assistant_unread ON messages(conversation_id, created_at, turn_id, id) WHERE role = 'assistant';
CREATE INDEX messages_conv_time ON messages(conversation_id, created_at);
CREATE INDEX messages_group ON messages(group_id) WHERE group_id IS NOT NULL;
CREATE INDEX messages_system_conv ON messages(conversation_id, created_at) WHERE role = 'system';
CREATE INDEX messages_turn ON messages(turn_id);
CREATE INDEX messages_with_attachments ON messages(id) WHERE attachments_json IS NOT NULL;
CREATE UNIQUE INDEX projects_host_path_live ON projects(host, path) WHERE deleted_at IS NULL;
CREATE INDEX idx_quota_samples_at ON quota_samples(at);
CREATE INDEX relay_requests_source ON relay_requests(from_bot_id,created_at);
CREATE INDEX relay_requests_target_state ON relay_requests(to_bot_id,state);
CREATE INDEX release_triage_issue_creates_by_created_at ON release_triage_issue_creates(created_at);
CREATE INDEX release_triage_issue_creates_by_row ON release_triage_issue_creates(kind, version);
CREATE INDEX runs_bot_started ON runs(bot_id, started_at);
CREATE UNIQUE INDEX runs_one_active ON runs(bot_id) WHERE state IN ('starting','running','stopping');
CREATE INDEX runs_pane ON runs(pane_id);
CREATE UNIQUE INDEX schedule_occ_one_open ON schedule_occurrences(schedule_id) WHERE status IN ('pending','queued');
CREATE UNIQUE INDEX schedule_occ_request ON schedule_occurrences(schedule_id, client_request_id) WHERE client_request_id IS NOT NULL;
CREATE UNIQUE INDEX schedule_occ_trigger_once ON schedule_occurrences(schedule_id, scheduled_for) WHERE source = 'scheduled';
CREATE INDEX schedule_occ_turn ON schedule_occurrences(turn_id) WHERE turn_id IS NOT NULL;
CREATE UNIQUE INDEX schedules_create_key ON schedules(project_id, create_crid) WHERE create_crid IS NOT NULL;
CREATE INDEX schedules_project ON schedules(project_id, deleted_at);
CREATE INDEX supervisor_approvals_open ON supervisor_approvals(status, created_at);
CREATE UNIQUE INDEX supervisor_approvals_request
  ON supervisor_approvals(supervisor_id, client_request_id) WHERE client_request_id IS NOT NULL;
CREATE INDEX supervisor_assignments_created
  ON supervisor_assignments(supervisor_id, created_at DESC, id DESC);
CREATE UNIQUE INDEX supervisor_assignments_crid
  ON supervisor_assignments(supervisor_id, client_request_id);
CREATE INDEX supervisor_assignments_open
  ON supervisor_assignments(status) WHERE status IN ('queued','delivered','unknown');
CREATE INDEX supervisor_assignments_turn ON supervisor_assignments(turn_id);
CREATE UNIQUE INDEX supervisor_inbox_key ON supervisor_inbox(supervisor_id, event_key);
CREATE INDEX supervisor_inbox_open ON supervisor_inbox(state) WHERE state != 'handled';
CREATE INDEX supervisor_inbox_role_open
  ON supervisor_inbox(role, state) WHERE state != 'handled';
CREATE INDEX supervisor_inbox_sup_state ON supervisor_inbox(supervisor_id, state);
CREATE UNIQUE INDEX supervisor_incidents_open
  ON supervisor_incidents(supervisor_id, kind, resource) WHERE status='open';
CREATE INDEX supervisor_incidents_recent ON supervisor_incidents(first_seen_at);
CREATE UNIQUE INDEX supervisor_requests_source
  ON supervisor_requests(supervisor_id, source_key) WHERE source_key IS NOT NULL;
CREATE INDEX supervisor_reviews_assignment
  ON supervisor_reviews(assignment_id, created_at);
CREATE INDEX turns_active_status ON turns(status, conversation_id) WHERE status IN ('queued', 'in_flight');
CREATE UNIQUE INDEX turns_claude_submit_event ON turns(claude_submit_event_id) WHERE claude_submit_event_id IS NOT NULL;
CREATE UNIQUE INDEX turns_client_req ON turns(conversation_id, client_request_id) WHERE client_request_id IS NOT NULL;
CREATE INDEX turns_conv_time ON turns(conversation_id, created_at);
CREATE INDEX turns_keep_warm ON turns(conversation_id, completed_at) WHERE (client_request_id LIKE 'keep-warm:%' OR client_request_id LIKE 'keepalive:%');
CREATE UNIQUE INDEX turns_native ON turns(native_session_id, native_turn_id) WHERE native_turn_id IS NOT NULL;
CREATE UNIQUE INDEX turns_one_in_flight ON turns(run_id) WHERE status = 'in_flight';
CREATE UNIQUE INDEX turns_one_queued_daemon ON turns(conversation_id) WHERE status='queued' AND queue_class='daemon';
CREATE UNIQUE INDEX turns_one_queued_relay ON turns(conversation_id) WHERE status='queued' AND queue_class='relay';
CREATE INDEX turns_queued_lane ON turns(conversation_id) WHERE status = 'queued';
CREATE INDEX turns_run_time ON turns(run_id, created_at);
CREATE UNIQUE INDEX turns_source_event ON turns(source_event_id) WHERE source_event_id IS NOT NULL;
CREATE TRIGGER api_bot_attempts_provider_immutable BEFORE UPDATE OF provider ON api_bot_attempts
           WHEN OLD.provider IS NOT NEW.provider
         BEGIN SELECT RAISE(ABORT, 'api_bot_attempts.provider is immutable'); END;
CREATE TRIGGER child_credential_bot_deleted AFTER DELETE ON bots BEGIN UPDATE child_credentials SET state='revoked' WHERE child_bot_id=OLD.id OR parent_bot_id=OLD.id; END;
CREATE TRIGGER child_credential_bot_unlinked AFTER UPDATE OF managed_by,parent_bot_id,deleted_at ON bots WHEN NEW.managed_by<>'child' OR NEW.parent_bot_id IS NOT OLD.parent_bot_id OR NEW.deleted_at IS NOT NULL BEGIN UPDATE child_credentials SET state='revoked' WHERE child_bot_id=NEW.id; END;
CREATE TRIGGER child_credential_run_closed AFTER UPDATE OF state ON runs WHEN NEW.state IN ('stopped','exited') BEGIN UPDATE child_credentials SET state='revoked' WHERE run_id=NEW.id; END;
CREATE TRIGGER child_credential_run_deleted AFTER DELETE ON runs BEGIN UPDATE child_credentials SET state='revoked' WHERE run_id=OLD.id; END;
CREATE TRIGGER claude_idle_receipt_on_work AFTER UPDATE OF agent_status, state ON runs
           WHEN (OLD.agent_status IS NOT NEW.agent_status AND NEW.agent_status <> 'idle')
             OR (OLD.state = 'running' AND NEW.state <> 'running')
         BEGIN
           DELETE FROM claude_idle_receipts WHERE run_id=NEW.id;
         END;
CREATE TRIGGER messages_keep_warm_mark AFTER INSERT ON messages
               WHEN NEW.turn_id IS NOT NULL AND EXISTS (SELECT 1 FROM turns t WHERE t.id = NEW.turn_id AND (t.client_request_id LIKE 'keep-warm:%' OR t.client_request_id LIKE 'keepalive:%'))
             BEGIN
               UPDATE messages SET keep_warm = 1 WHERE id = NEW.id;
             END;
CREATE TRIGGER relay_named_cluster_key_on_insert AFTER INSERT ON relay_requests
        WHEN NEW.cluster IS NOT NULL AND substr(NEW.cluster,1,5) <> 'auto:' AND NEW.cluster_key IS NULL
        BEGIN
          UPDATE relay_requests SET cluster_key = (SELECT json_object('project_id', project_id, 'kind', kind,
              'model', coalesce(model,''), 'effort', coalesce(effort,''), 'identity', coalesce(identity,'')) FROM bots WHERE id=NEW.to_bot_id)
          WHERE id=NEW.id;
        END;
CREATE TRIGGER remote_bot_dir_purge_owed_on_bot_delete AFTER UPDATE OF deleted_at ON bots
  WHEN OLD.deleted_at IS NULL AND NEW.deleted_at IS NOT NULL
BEGIN
  INSERT INTO remote_bot_dir_purges (bot_id, host, purged_at, attempts, last_error, next_attempt_at, updated_at)
  SELECT NEW.id, p.host,
         CASE WHEN p.host = 'local' THEN strftime('%Y-%m-%dT%H:%M:%fZ', 'now') END,
         0, NULL, NULL, strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
    FROM projects p
   WHERE p.id = NEW.project_id
  ON CONFLICT(bot_id, host) DO UPDATE SET
    purged_at = CASE WHEN excluded.host = 'local' THEN remote_bot_dir_purges.purged_at ELSE NULL END,
    attempts = CASE WHEN excluded.host = 'local' THEN remote_bot_dir_purges.attempts ELSE 0 END,
    last_error = CASE WHEN excluded.host = 'local' THEN remote_bot_dir_purges.last_error ELSE NULL END,
    next_attempt_at = CASE WHEN excluded.host = 'local' THEN remote_bot_dir_purges.next_attempt_at ELSE NULL END,
    updated_at = excluded.updated_at;
END;
CREATE TRIGGER runs_agent_status_since AFTER UPDATE OF agent_status ON runs
           WHEN OLD.agent_status IS NOT NEW.agent_status
         BEGIN
           UPDATE runs SET agent_status_since = strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id = NEW.id;
         END;
CREATE TRIGGER schedule_retry_deadline BEFORE UPDATE OF status ON turns
WHEN OLD.status = 'queued' AND NEW.status = 'in_flight' AND EXISTS (
  SELECT 1 FROM schedule_occurrences o JOIN schedules s ON s.id = o.schedule_id
  WHERE o.turn_id = NEW.id AND o.status = 'queued' AND o.attempt_no > 1
    AND (o.attempt_no > s.retry_count + 1 OR julianday('now') > julianday(o.scheduled_for) + s.retry_deadline_mins / 1440.0)
)
BEGIN SELECT RAISE(ABORT, 'schedule_retry_deadline'); END;
CREATE TRIGGER supervisor_assignments_status_transition
           BEFORE UPDATE OF status ON supervisor_assignments
           WHEN OLD.status IS NOT NEW.status
            AND NOT ((OLD.status='queued' AND NEW.status='delivered')
                 OR (OLD.status='queued' AND NEW.status='unknown')
                 OR (OLD.status='queued' AND NEW.status='awaiting_review')
                 OR (OLD.status='queued' AND NEW.status='blocked')
                 OR (OLD.status='queued' AND NEW.status='quota_blocked')
                 OR (OLD.status='queued' AND NEW.status='completed')
                 OR (OLD.status='queued' AND NEW.status='failed')
                 OR (OLD.status='queued' AND NEW.status='cancelled')
                 OR (OLD.status='queued' AND NEW.status='superseded')
                 OR (OLD.status='delivered' AND NEW.status='delivered')
                 OR (OLD.status='delivered' AND NEW.status='unknown')
                 OR (OLD.status='delivered' AND NEW.status='awaiting_review')
                 OR (OLD.status='delivered' AND NEW.status='blocked')
                 OR (OLD.status='delivered' AND NEW.status='quota_blocked')
                 OR (OLD.status='delivered' AND NEW.status='completed')
                 OR (OLD.status='delivered' AND NEW.status='failed')
                 OR (OLD.status='delivered' AND NEW.status='cancelled')
                 OR (OLD.status='delivered' AND NEW.status='superseded')
                 OR (OLD.status='unknown' AND NEW.status='delivered')
                 OR (OLD.status='unknown' AND NEW.status='unknown')
                 OR (OLD.status='unknown' AND NEW.status='awaiting_review')
                 OR (OLD.status='unknown' AND NEW.status='blocked')
                 OR (OLD.status='unknown' AND NEW.status='quota_blocked')
                 OR (OLD.status='unknown' AND NEW.status='completed')
                 OR (OLD.status='unknown' AND NEW.status='failed')
                 OR (OLD.status='unknown' AND NEW.status='cancelled')
                 OR (OLD.status='unknown' AND NEW.status='superseded')
                 OR (OLD.status='awaiting_review' AND NEW.status='blocked')
                 OR (OLD.status='awaiting_review' AND NEW.status='completed')
                 OR (OLD.status='awaiting_review' AND NEW.status='failed')
                 OR (OLD.status='awaiting_review' AND NEW.status='cancelled')
                 OR (OLD.status='awaiting_review' AND NEW.status='superseded')
                 OR (OLD.status='blocked' AND NEW.status='blocked')
                 OR (OLD.status='blocked' AND NEW.status='completed')
                 OR (OLD.status='blocked' AND NEW.status='failed')
                 OR (OLD.status='blocked' AND NEW.status='cancelled')
                 OR (OLD.status='blocked' AND NEW.status='superseded')
                 OR (OLD.status='quota_blocked' AND NEW.status='queued')
                 OR (OLD.status='quota_blocked' AND NEW.status='blocked')
                 OR (OLD.status='quota_blocked' AND NEW.status='completed')
                 OR (OLD.status='quota_blocked' AND NEW.status='failed')
                 OR (OLD.status='quota_blocked' AND NEW.status='cancelled')
                 OR (OLD.status='quota_blocked' AND NEW.status='superseded'))
         BEGIN
           SELECT RAISE(ABORT, 'illegal assignment status transition');
         END;
CREATE TRIGGER turns_status_transition BEFORE UPDATE OF status ON turns
           WHEN OLD.status IS NOT NEW.status
            AND NOT ((OLD.status='queued' AND NEW.status='in_flight')
                 OR (OLD.status='queued' AND NEW.status='failed')
                 OR (OLD.status='in_flight' AND NEW.status='queued')
                 OR (OLD.status='in_flight' AND NEW.status='completed')
                 OR (OLD.status='in_flight' AND NEW.status='completed_fallback')
                 OR (OLD.status='in_flight' AND NEW.status='failed')
                 OR (OLD.status='completed_fallback' AND NEW.status='completed'))
         BEGIN
           SELECT RAISE(ABORT, 'illegal turn status transition');
         END;
