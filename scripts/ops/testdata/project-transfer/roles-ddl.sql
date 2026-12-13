
CREATE TABLE IF NOT EXISTS supervisor_roles (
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
CREATE INDEX IF NOT EXISTS supervisor_inbox_role_open
  ON supervisor_inbox(role, state) WHERE state != 'handled';
