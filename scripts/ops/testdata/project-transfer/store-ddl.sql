
CREATE TABLE IF NOT EXISTS supervisors (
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
);
CREATE TABLE IF NOT EXISTS supervisor_requests (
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
CREATE UNIQUE INDEX IF NOT EXISTS supervisor_requests_source
  ON supervisor_requests(supervisor_id, source_key) WHERE source_key IS NOT NULL;
CREATE TABLE IF NOT EXISTS supervisor_assignments (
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
);
CREATE UNIQUE INDEX IF NOT EXISTS supervisor_assignments_crid
  ON supervisor_assignments(supervisor_id, client_request_id);
CREATE INDEX IF NOT EXISTS supervisor_assignments_open
  ON supervisor_assignments(status) WHERE status IN ('queued','delivered','unknown');
CREATE INDEX IF NOT EXISTS supervisor_assignments_turn ON supervisor_assignments(turn_id);
-- 分頁與「還欠著哪幾件」共用的排序（issue #543）。`list_assignments_page` 是
-- `WHERE supervisor_id=? ORDER BY created_at DESC, id DESC`，而 `supervisor_id` 實際上只有一個值，
-- 所以少了這個索引時 planner 會走 crid 索引把整張表掃完、再 `USE TEMP B-TREE FOR ORDER BY`：
-- 離線兩萬筆量到翻 50 頁 202ms，加上之後 13ms（變成 covering index）。這張表只增不減，
-- 而 `assign()` 的 ownership 衝突檢查與 state／handoff 的未結案清單都踩在同一條路上。
CREATE INDEX IF NOT EXISTS supervisor_assignments_created
  ON supervisor_assignments(supervisor_id, created_at DESC, id DESC);
-- Every acceptance decision, kept whole: who decided, on what grounds, from where. The
-- assignment row carries only the latest one, and a state machine without an audit trail is
-- how "AGM said it was done" becomes unfalsifiable.
CREATE TABLE IF NOT EXISTS supervisor_reviews (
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
CREATE INDEX IF NOT EXISTS supervisor_reviews_assignment
  ON supervisor_reviews(assignment_id, created_at);
CREATE TABLE IF NOT EXISTS supervisor_inbox (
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
);
CREATE UNIQUE INDEX IF NOT EXISTS supervisor_inbox_key ON supervisor_inbox(supervisor_id, event_key);
CREATE INDEX IF NOT EXISTS supervisor_inbox_open ON supervisor_inbox(state) WHERE state != 'handled';
-- 依 state 撈 `delivered`／`pending`（issue #1653）：只有一個 supervisor_id，`supervisor_inbox_key` 的前綴等於整張表；
-- `state` 又排在 `payload_json` 後面，照它篩得把每列的 payload 讀過一遍。上面的 partial 索引幫不上——SQLite 不認
-- `state='delivered'` 蘊含 `state != 'handled'`（`INDEXED BY` 直接 no query solution）。這個複合索引讓兩個等號一起下去。
CREATE INDEX IF NOT EXISTS supervisor_inbox_sup_state ON supervisor_inbox(supervisor_id, state);
-- One row per *resource* that is currently wrong, not per tick that noticed it. The partial
-- unique index is the dedupe key: a restart cannot open a second incident for the same thing,
-- and a fault that comes back after a resolve gets a new row (a new occurrence), not a silent
-- re-use of the old one.
CREATE TABLE IF NOT EXISTS supervisor_incidents (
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
CREATE UNIQUE INDEX IF NOT EXISTS supervisor_incidents_open
  ON supervisor_incidents(supervisor_id, kind, resource) WHERE status='open';
CREATE INDEX IF NOT EXISTS supervisor_incidents_recent ON supervisor_incidents(first_seen_at);
-- A rebuild / restart permission, written down instead of living in a chat message: who asked,
-- for what, against which commit, until when, and who decided.
CREATE TABLE IF NOT EXISTS supervisor_approvals (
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
);
CREATE INDEX IF NOT EXISTS supervisor_approvals_open ON supervisor_approvals(status, created_at);
-- 重送同一筆申請不該多開一列（2026-09-16：k8bw2f 對同一顆 commit 送了兩次 restart，
-- 因為它讀錯回應欄位以為沒送出去）。有帶穩定 request id 的才受這個唯一鍵約束；舊列是 NULL。
CREATE UNIQUE INDEX IF NOT EXISTS supervisor_approvals_request
  ON supervisor_approvals(supervisor_id, client_request_id) WHERE client_request_id IS NOT NULL;
-- One row per resource, ever. Holding it is `released_at IS NULL AND expires_at > now`, so a
-- holder that died releases by expiry and nothing stays locked forever. `fence` only ever goes
-- up: an old holder that wakes after its lease expired presents a stale fence and is refused,
-- even though its approval may still read "approved".
CREATE TABLE IF NOT EXISTS supervisor_leases (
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
CREATE TABLE IF NOT EXISTS supervisor_notes (
  id TEXT PRIMARY KEY,
  supervisor_id TEXT NOT NULL,
  kind TEXT NOT NULL,
  body TEXT NOT NULL,
  version INTEGER NOT NULL DEFAULT 1,
  created_at TEXT NOT NULL
);
