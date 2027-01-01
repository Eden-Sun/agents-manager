import { mockActiveRelayRequests } from './mockRelayRequests'
import { mockOpenAiBalance } from './mockOpenAiBalance'
import { mockGeminiBalance, mockPutGeminiAnchor } from './mockGeminiBalance'

import { withdrawnNote } from '../lib/turnEndNote'
import { mockBuildSlots, type MockBuildScene } from './mockBuildSlots'
import { BOT_NAME_HINT, isValidBotName } from '../lib/botName'
import { ApiError, BOT_KINDS, isClaudeHarness } from './types'
import { toToolMap } from './normalize'
import type { BotKind, RuntimeSettings } from './types'
import { abortError } from './transport'
import { mockTranslateMessage, mockTranslateRecord, mockTranslateRecords } from './mockTranslateRecord'
import { mockTranslateEcho, surveyEnScreen, TWO_ASK_QUESTIONS, twoAskKeys, twoAskScreen, twoAskStart, type TwoAskState } from './mockTwoAsk'
import { mockTranslateOn } from './claudeApi'
import { resetTranslateReady } from '../components/useTranslateReady'
import { CODEX_ASYNC_QUESTIONS, codexAsyncKeys, codexAsyncScreen, codexAsyncStart, type CodexAsyncState } from './mockCodexAsync'
import { MockReleaseTriage } from './mockReleaseTriage'
import { MockShares } from './mockShare'
import { MockHerdrUpdate, type MockHerdrOpts } from './mockHerdrUpdate'
import { later, sleep } from './mockClock'
import { MockServerDrafts } from './mockServerDrafts'
import { MockServerSchedules } from './mockServerSchedules'
import { MockTurbo } from './mockTurbo'
import { MockIntegrationUpdates } from './mockIntegrationUpdates'
import type { HttpMethod, SocketHandlers, Transport, UploadOptions } from './transport'
import { MockComposerDrafts } from './mockComposerDraft'
import { L } from './mockText'
import { onMockCallTalk, seedMockCallTalk } from './mockCallTalk'
import { readmeAsk, readmeChat, readmeDone } from './mockReadmeScene'
import { DEFAULT_USER_TIME_ZONE, isValidTimeZone, utcOffsetLabel } from '../lib/timeZone'
import { hasCodeIn } from '../lib/charCodes'
import { localClock } from '../lib/replyQuote'
import { MOCK_WAV_BYTES, mockClipBlob, mockWavBlob } from './mockClip'

const mockTinyAskScreen = () => [
  '',
  L('❯ 1. 內網 http (Recommended)', '❯ 1. Internal http (Recommended)'),
  L('     改 console：production 允許連私有網段的 http。流量留在 VPC 內、不出公網。', '     Change the console: let production use http on private ranges. Traffic stays inside the VPC.'),
  L('  2. 公網 https，拿掉 IP 白名單', '  2. Public https, drop the IP allowlist'),
  L('     prod 改用 https://rpa-hub.example.com，並拿掉 IP 白名單，只靠 API key＋限流。', '     Move prod to https://rpa-hub.example.com and drop the IP allowlist; rely on the API key and rate limiting only.'),
  L('↓ 3. 公網 https＋固定出口 IP', '↓ 3. Public https + fixed egress IP'),
  L('     Cloud NAT 改用固定 IP，把該 IP 加進白名單。安全面最好，但最慢。', '     Use a fixed IP on Cloud NAT and allowlist it. Best for security, but slowest.'),
  '──────────────────────────────────────────────────────────────',
  '  5. Chat about this',
  '',
  'Enter to select · ↑/↓ to navigate · Esc to cancel',
]

const MOCK_BULLET_ASK_SCREEN = [
  '✻ Cooked for 21s · done 01:40',
  '',
  '──────────────────────────────────────────────────────────────',
  '  Try the new fullscreen renderer?',
  '',
  '  · Flicker-free output',
  '  · Mouse support – click to move your cursor or expand results',
  '  · Selected text auto-copies to your clipboard',
  '',
  '❯ 1. Yes, try it',
  '  2. Not now',
  '',
  '  Enter to confirm · Esc to cancel',
]

const mockTinyAskQuestions = () => [
  {
    question: L('prod console 連 prod RPA 要走哪條路？（現在失敗是因為 console 規定 RPA 位址必須 https，我設了內網 http）', 'Which route should the prod console take to the prod RPA? (It fails now because the console requires an https RPA address and I set an internal http one)'),
    header: L('連線方式', 'Connection'),
    multiSelect: false,
    options: [
      { label: L('內網 http (Recommended)', 'Internal http (Recommended)'), description: L('改 console：production 允許連私有網段的 http。流量留在 VPC 內、不出公網。', 'Change the console: let production use http on private ranges. Traffic stays inside the VPC.') },
      { label: L('公網 https，拿掉 IP 白名單', 'Public https, drop the IP allowlist'), description: L('prod 改用 https，並拿掉 IP 白名單，只靠 API key＋限流。', 'Move prod to https and drop the IP allowlist; rely on the API key and rate limiting only.') },
      { label: L('公網 https＋固定出口 IP', 'Public https + fixed egress IP'), description: L('Cloud NAT 改用固定 IP，把該 IP 加進白名單。安全面最好，但最慢。', 'Use a fixed IP on Cloud NAT and allowlist it. Best for security, but slowest.') },
    ],
  },
]

const MOCK_TINY_ASK_JEV = {
  ledger_id: 'mock-ask-1',
  model: 'jev-1.14.0',
  threshold: 0.7,
  margin: 0.15,
  questions: [{ index: 0, scores: [0.84, 0.12, 0.05], suggested: 0 }],
}

const MOCK_TWO_ASK_JEV = { ...MOCK_TINY_ASK_JEV, questions: [{ index: 0, scores: [0.91, 0.08], suggested: 0 }] }

function toKind(v: unknown): BotKind {
  return BOT_KINDS.includes(v as BotKind) || v === 'claude-api' || v === 'openai-api' ? (v as BotKind) : 'claude'
}

type Rec = Record<string, unknown>

let counter = 0
function ulid(prefix: string): string {
  counter += 1
  return `${prefix}_${Date.now().toString(36)}${counter.toString(36).padStart(3, '0')}`
}
const now = () => new Date().toISOString()

function withQuotaFlags(q: Rec | null): Rec | null {
  if (!q) return q
  const out: Rec = { ...q }
  for (const k of ['five_hour', 'seven_day', 'fable']) {
    const w = q[k]
    if (!w || typeof w !== 'object') continue
    const remaining = Math.max(0, 100 - Number((w as Rec).used_pct))
    out[k] = { ...(w as Rec), low: remaining < 30, critical: remaining < 5 }
  }
  return out
}

const WORKSPACE_COLUMNS = 185

const MOCK_AGY_LOGIN_URL = 'https://accounts.google.com/o/oauth2/auth?access_type=offline&client_id=mock.apps.googleusercontent.com&response_type=code&state=mock'
const MOCK_CODEX_DEVICE_URL = 'https://auth.openai.com/codex/device'
const MOCK_CODEX_DEVICE_CODE = 'MOCK-7K2Q'
const MOCK_LOGIN_URL =
  'https://claude.com/cai/oauth/authorize?code=true&client_id=00000000-0000-0000-0000-000000000000&response_type=code&redirect_uri=https%3A%2F%2Fplatform.claude.com%2Foauth%2Fcode%2Fcallback&scope=user%3Ainference&code_challenge=FAKEchallengeFAKEchallengeFAKEchallenge00&code_challenge_method=S256&state=FAKEstateFAKEstateFAKEstateFAKEstate000'

interface MockRun {
  send_now_supported: boolean
  id: string
  bot_id: string
  state: 'starting' | 'running' | 'stopping' | 'stopped' | 'exited'
  agent_status: 'idle' | 'working' | 'blocked' | 'unknown'
  workspace_id: string | null
  pane_id: string | null
  own_tab: boolean
  adopted: number
  native_session_id: string | null
  transcript_path: string | null
  status: Record<string, unknown> | null
  status_json?: Record<string, unknown> | null
  prompt_cache?: Record<string, unknown> | null
  resume_cache?: Record<string, unknown> | null
  status_line: string | null
  update_notice: string | null
  turn_error: string | null
  runtime_model: string | null
  runtime_effort: string | null
  runtime_fast: boolean
  runtime_identity: string | null
  started_at: string
  ended_at: string | null
  agent_status_since: string | null
  composer_unreadable?: boolean
  prompt_suggestion?: string | null
  last_api_at?: string | null
  cache_ttl_secs?: number | null
  cache_kept_warm_at?: string | null
  cache_compacted?: boolean
  keep_warm_skip?: boolean
  keep_warm_replied_at?: string | null
  background_jobs?: number
  background_since?: string | null
  background_stuck?: boolean
  background_tasks?: { id: string; type: string; status: string; description: string }[]
  agy_waiting?: { tasks: number; reported_at: string; held: string | null } | null
}

const MOCK_CACHE_AGE_MIN = [3, 48, 57, 30, 50, 75]

function setAgentStatus(run: MockRun, status: MockRun['agent_status']) {
  if (run.agent_status === status) return
  if (run.agent_status === 'working' && run.cache_ttl_secs) run.last_api_at = now()
  run.agent_status = status
  run.agent_status_since = now()
  if (status !== 'idle') run.prompt_suggestion = null
}

function mockClaudeContext(): { context_window: Record<string, unknown>; version: string } {
  const raw = typeof sessionStorage === 'undefined' ? null : sessionStorage.getItem('mock_claude_ctx')
  const over = raw ? (JSON.parse(raw) as { total_input_tokens: number; used_percentage: number; version: string }) : null
  if (!over) return { context_window: { used_percentage: 26, total_input_tokens: 263000, context_window_size: 1000000 }, version: '2.1.263' }
  return { context_window: { used_percentage: over.used_percentage, total_input_tokens: over.total_input_tokens, context_window_size: 1000000 }, version: over.version }
}

function mockSessionOverride(key: string): { used: number; size: number; pct?: number; left?: number; idle?: number } | null {
  const raw = typeof sessionStorage === 'undefined' ? null : sessionStorage.getItem(key)
  return raw ? (JSON.parse(raw) as { used: number; size: number; pct?: number; left?: number; idle?: number }) : null
}

function claudeStatusJson(cwd: string): Record<string, unknown> {
  const inHours = (h: number) => Math.floor(Date.now() / 1000) + h * 3600
  const claude = mockClaudeContext()
  return {
    account_email: 'someone@example.com',
    model: { id: 'claude-opus-5', display_name: 'Opus 5' },
    effort: { level: 'high' },
    thinking: { enabled: true },
    context_window: claude.context_window,
    rate_limits: {
      five_hour: { used_percentage: 85, resets_at: inHours(0.17) },
      seven_day: { used_percentage: 27, resets_at: inHours(20) },
    },
    cost: { total_cost_usd: 18.67 },
    workspace: { current_dir: cwd },
    version: claude.version,
  }
}

interface MockTurn {
  id: string
  conversation_id: string
  run_id: string
  bot_id: string
  origin: 'web' | 'external'
  status: 'queued' | 'in_flight' | 'completed' | 'completed_fallback' | 'failed'
  delivery: 'pending' | 'ok' | 'unknown' | 'failed'
  client_request_id: string | null
  created_at: string
  completed_at: string | null
  awaits_start?: number
  awaits_idle?: number
  start_error?: string | null
  queue_class?: string
}

function mockLaneRank(t: MockTurn): number {
  return t.queue_class === 'user' ? 0 : t.queue_class === 'relay' ? 1 : 2
}

interface MockMessage {
  id: string
  rewound_at?: string | null
  conversation_id: string
  turn_id: string | null
  bot_id: string
  role: 'user' | 'assistant' | 'system'
  content: string
  source: 'web' | 'hook' | 'transcript' | 'terminal_fallback' | 'system' | 'share'
  incomplete: number
  group_id: string | null
  attachments_json: string | null
  relay_from: string | null
  via_cluster?: string
  assignee_bot_id?: string
  assignee_name?: string
  sent_via?: 'send_now' | 'supplement' | null
  keep_warm?: boolean
  reply_quote?: { message_id: string; who: 'user' | 'assistant'; when: string; quote: string } | null
  created_at: string
}

interface MockBot {
  id: string
  project_id: string
  name: string
  kind: BotKind
  voice_call?: { ready: boolean; reason: string | null } | null
  role?: 'manager' | 'executor' | 'advisor' | 'specialist' | 'scheduler' | null
  track?: string | null
  runtime_override?: RuntimeSettings | null
  role_pending?: boolean
  daemon_url_pending?: boolean
  manager_use?: boolean
  model: string | null
  effort: string | null
  fast: number
  persona: string | null
  args_json: string
  autostart: number
  inject_hooks: number
  auto_approve: number
  identity: string | null
  env_json: string
  managed_by: 'user' | 'child'
  parent_bot_id?: string
  cwd: string | null
  share_profile?: 'restricted' | 'trusted'
  is_primary?: number
  primary_position?: number
  created_at: string
}

interface MockIdentity {
  name: string
  kind: BotKind
  env: Record<string, string>
  args: string[]
}

interface MockProject {
  id: string
  role_policy?: Record<string, RuntimeSettings>
  path: string
  label: string
  mode?: 'parent_child' | 'expert'
  workspace_id: string | null
  host: string
  github: { owner: string; repo: string; url: string } | null
  handed_off_to?: string | null
  deputy?: { bot_id: string; after_sec: number } | null
  specialist_dispatch?: boolean
  work_mode?: boolean
  created_at: string
}

const issues = (): Rec[] => [
  { number: 42, title: L('群組聊天：刪掉的 bot 歷史不再出現在合併時間軸', 'Group chat: history of deleted bots no longer appears in the merged timeline'), state: 'open', labels: [{ name: 'bug', color: 'd73a4a' }, { name: 'group-chat', color: '0e8a16' }], author: 'edansun', updated_at: inHours(-3), body: L('重現步驟：\n1. 在群組視圖送 `@all` \n2. 刪掉其中一個 bot\n3. 重新整理\n\n預期：歷史仍在；實際：只剩存活 bot 的訊息。\n\n相關：`GET /projects/:id/messages` 只合併現存 bot。', 'Steps to reproduce:\n1. Send `@all` in the group view\n2. Delete one of the bots\n3. Refresh\n\nExpected: history stays; actual: only messages from live bots remain.\n\nRelated: `GET /projects/:id/messages` only merges existing bots.') },
  { number: 41, title: L('即時輸出前幾幀是 TUI 雜訊（✢ Improvising…）', 'Live output\'s first few frames are TUI noise (✢ Improvising…)'), state: 'open', labels: [{ name: 'daemon', color: '1d76db' }, { name: 'polish', color: 'fbca04' }], author: 'edansun', updated_at: inHours(-9), body: L('`turn_progress` 的前 1–2 幀會帶 Claude Code 的 spinner 文字，應在 daemon 端過濾。', 'The first 1–2 frames of `turn_progress` carry Claude Code\'s spinner text; the daemon should filter them.') },
  { number: 40, title: L('Bot 設定：codex 模型 / effort / fast 從 `GET /api/models` 取', 'Bot settings: take codex model / effort / fast from `GET /api/models`'), state: 'open', labels: [{ name: 'enhancement', color: 'a2eeef' }, { name: 'web', color: '5319e7' }], author: 'edansun', updated_at: inHours(-20), body: L('目前是靜態清單。改為 API 驅動，失敗退回靜態清單。', 'It is a static list today. Make it API-driven and fall back to the static list on failure.') },
  { number: 39, title: L('主機面板顯示三個 kind 的工具偵測徽章', 'Host panel shows tool-detection badges for the three kinds'), state: 'open', labels: [{ name: 'enhancement', color: 'a2eeef' }], author: 'mac-builder-bot', updated_at: inHours(-30), body: L('已安裝 ✓ / 未安裝 ✗ / 未登入 !，附「安裝」按鈕。', 'Installed ✓ / not installed ✗ / not logged in !, with an "Install" button.') },
  { number: 38, title: L('額度徽章：低於 20% 用警示色', 'Quota badge: warning color below 20%'), state: 'open', labels: [{ name: 'web', color: '5319e7' }, { name: 'good first issue', color: '7057ff' }], author: 'edansun', updated_at: inHours(-50), body: L('剩餘 = 100 − used_pct。', 'Remaining = 100 − used_pct.') },
  { number: 37, title: L('長訊息不要預先收合', 'Don\'t pre-collapse long messages'), state: 'closed', labels: [{ name: 'web', color: '5319e7' }], author: 'edansun', updated_at: inHours(-60), body: L('已在 v3.9 UI polish 移除 isLong / clamped。', 'Removed isLong / clamped in the v3.9 UI polish.') },
  { number: 35, title: L('hash 式 herdr agent name', 'hash-style herdr agent name'), state: 'closed', labels: [{ name: 'daemon', color: '1d76db' }], author: 'edansun', updated_at: inHours(-100), body: L('`<project slug>-<bot id 尾 6 碼>`。', '`<project slug>-<last 6 chars of bot id>`.') },
  { number: 33, title: L('grok kind：hook 不走 argv', 'grok kind: hooks don\'t go through argv'), state: 'closed', labels: [{ name: 'daemon', color: '1d76db' }, { name: 'grok', color: '000000' }], author: 'edansun', updated_at: inHours(-140), body: L('改寫入 `<GROK_HOME>/hooks/agents-manager.json`。', 'Now written to `<GROK_HOME>/hooks/agents-manager.json`.') },
]

interface MockHost {
  name: string
  ssh: string
  ssh_port: number
  herdr_session: string
  remote_path: string
  connected: boolean
  error: string | null
  disconnected_since: string | null
  tools: Record<Exclude<BotKind, 'muse-claude'>, MockTool>
  identities: Record<string, MockIdentityStatus>
}

interface MockSyncItem {
  name: string
  kind: BotKind
  source: 'shell' | 'config'
  local_env: Record<string, string>
  alias_line: string | null
  status: 'missing' | 'different'
  can_apply: boolean
  remote_env: Record<string, string> | null
  note: string | null
}

interface MockTool {
  installed: boolean
  path: string | null
  version: string | null
  logged_in: boolean | null
}

interface MockShell {
  host: string
  pane_id: string
  tab_id: string
  workspace_id: string
  cwd: string
  created_at: string
  lines: string[]
  typed: string
}

interface MockGh {
  installed: boolean
  path: string
  logged_in: boolean
  account: string | null
  accounts: { login: string; active: boolean; ok: boolean }[]
  pending: {
    user_code: string
    verification_uri: string
    verification_uri_complete: string | null
    expires_in: number
    started: number
  } | null
  error: string | null
}

function mockGhLoggedIn(): MockGh {
  return {
    installed: true,
    path: '/opt/homebrew/bin/gh',
    logged_in: true,
    account: 'example-dev',
    accounts: [{ login: 'example-dev', active: true, ok: true }],
    pending: null,
    error: null,
  }
}

function mockGhNeedsSwitch(): MockGh {
  return {
    installed: true,
    path: '/opt/homebrew/bin/gh',
    logged_in: false,
    account: 'eddysun-alt',
    accounts: [
      { login: 'eddysun-alt', active: true, ok: false },
      { login: 'example-dev', active: false, ok: true },
    ],
    pending: null,
    error: null,
  }
}

interface MockIdentityStatus {
  name: string
  kind: BotKind
  logged_in: boolean | null
  reason?: string
  account?: string
  plan?: string
  source: 'config' | 'shell'
  config_dir?: string
  env?: Record<string, string>
}

const TOOLS_ALL_OK: Record<Exclude<BotKind, 'muse-claude'>, MockTool> = {
  claude: { installed: true, path: '/opt/homebrew/bin/claude', version: '2.1.40', logged_in: true },
  codex: { installed: true, path: '/opt/homebrew/bin/codex', version: '0.68.0', logged_in: true },
  grok: { installed: true, path: '/Users/me/.local/bin/grok', version: '1.0.13', logged_in: null },
  agy: { installed: true, path: '/Users/me/.local/bin/agy', version: '1.2.16', logged_in: null },
  muse: { installed: true, path: '/Users/me/.local/bin/muse', version: '1.0.0', logged_in: null },
  'claude-api': { installed: true, path: null, version: null, logged_in: null },
  'openai-api': { installed: true, path: null, version: null, logged_in: null },
}

const CLAUDE_EFFORTS = ['low', 'medium', 'high', 'xhigh', 'max']

const models = (): Record<BotKind, Rec[]> => ({
  claude: [
    { id: 'opus', display_name: 'Opus', description: L('最強推理', 'Strongest reasoning'), is_default: false, default_effort: null, efforts: CLAUDE_EFFORTS, service_tiers: [] },
    { id: 'sonnet', display_name: 'Sonnet', description: L('速度與品質平衡', 'Balance of speed and quality'), is_default: true, default_effort: null, efforts: CLAUDE_EFFORTS, service_tiers: [] },
    { id: 'haiku', display_name: 'Haiku', description: L('最快、最省', 'Fastest and cheapest'), is_default: false, default_effort: null, efforts: CLAUDE_EFFORTS, service_tiers: [] },
    { id: 'fable', display_name: 'Fable', description: 'Fable 5.1', is_default: false, default_effort: null, efforts: CLAUDE_EFFORTS, service_tiers: [] },
  ],
  codex: [
    {
      id: 'gpt-6-luna',
      display_name: 'GPT-6 Luna',
      description: L('快速、經濟，適合一般工作', 'Fast and economical, for everyday work'),
      is_default: false,
      default_effort: 'low',
      efforts: ['low', 'medium', 'high', 'xhigh'],
      service_tiers: [
        { id: 'default', name: 'Standard', description: L('一般佇列', 'Standard queue') },
        { id: 'priority', name: 'Fast', description: L('優先佇列，較快但額度消耗較高', 'Priority queue: faster but uses more quota') },
      ],
    },
    {
      id: 'gpt-6-sol',
      display_name: 'GPT-6 Sol',
      description: L('寫程式與日常工作的全能模型', 'All-round model for coding and daily work'),
      is_default: false,
      default_effort: 'medium',
      efforts: ['low', 'medium', 'high', 'xhigh', 'max', 'ultra'],
      service_tiers: [
        { id: 'default', name: 'Standard', description: L('一般佇列', 'Standard queue') },
        { id: 'priority', name: 'Fast', description: L('優先佇列，較快但額度消耗較高', 'Priority queue: faster but uses more quota') },
      ],
    },
    {
      id: 'gpt-6-astra',
      display_name: 'GPT-6 Astra',
      description: L('規格審視 / 深度推理（無 fast tier）', 'Spec review / deep reasoning (no fast tier)'),
      is_default: true,
      default_effort: 'low',
      efforts: ['high', 'xhigh'],
      service_tiers: [{ id: 'default', name: 'Standard', description: L('一般佇列', 'Standard queue') }],
    },
  ],
  grok: [
    { id: 'grok-4.7', display_name: 'Grok 4.7', description: L('grok CLI 預設', 'grok CLI default'), is_default: true, default_effort: 'high', efforts: ['low', 'medium', 'high', 'xhigh'], service_tiers: [] },
    { id: 'grok-4.7-build-fast', display_name: 'Grok 4.7 Fast', description: L('較快變體', 'Faster variant'), is_default: false, default_effort: 'high', efforts: ['low', 'medium', 'high', 'xhigh'], service_tiers: [] },
    { id: 'grok-4.6', display_name: 'Grok 4.6', description: L('上一代', 'Previous generation'), is_default: false, default_effort: 'high', efforts: ['low', 'medium', 'high', 'xhigh'], service_tiers: [] },
    { id: 'grok-4.5', display_name: 'Grok 4.5', description: L('上一代', 'Previous generation'), is_default: false, default_effort: 'high', efforts: ['low', 'medium', 'high'], service_tiers: [] },
  ],
  agy: [
    { id: 'gemini-4-argon-high', display_name: 'gemini-4-argon-high', description: '', is_default: false, default_effort: null, efforts: [], service_tiers: [] },
    { id: 'gemini-3.8-flash-medium', display_name: 'gemini-3.8-flash-medium', description: '', is_default: true, default_effort: null, efforts: [], service_tiers: [] },
    { id: 'gemini-4-neon-xhigh', display_name: 'gemini-4-neon-xhigh', description: '', is_default: false, default_effort: null, efforts: [], service_tiers: [] },
    { id: 'gemini-4-hydrogen-low', display_name: 'gemini-4-hydrogen-low', description: '', is_default: false, default_effort: null, efforts: [], service_tiers: [] },
    { id: 'gemini-3.8-flash-high', display_name: 'gemini-3.8-flash-high', description: '', is_default: false, default_effort: null, efforts: [], service_tiers: [] },
    { id: 'gemini-4-argon-low', display_name: 'gemini-4-argon-low', description: '', is_default: false, default_effort: null, efforts: [], service_tiers: [] },
    { id: 'gemini-4-neon-low', display_name: 'gemini-4-neon-low', description: '', is_default: false, default_effort: null, efforts: [], service_tiers: [] },
    { id: 'gemini-4-hydrogen-high', display_name: 'gemini-4-hydrogen-high', description: '', is_default: false, default_effort: null, efforts: [], service_tiers: [] },
    { id: 'gemini-3.8-flash-low', display_name: 'gemini-3.8-flash-low', description: '', is_default: false, default_effort: null, efforts: [], service_tiers: [] },
    { id: 'gemini-4-argon-medium', display_name: 'gemini-4-argon-medium', description: '', is_default: false, default_effort: null, efforts: [], service_tiers: [] },
    { id: 'gemini-4-neon-high', display_name: 'gemini-4-neon-high', description: '', is_default: false, default_effort: null, efforts: [], service_tiers: [] },
    { id: 'gemini-4-hydrogen-xhigh', display_name: 'gemini-4-hydrogen-xhigh', description: '', is_default: false, default_effort: null, efforts: [], service_tiers: [] },
    { id: 'gemini-4-neon-medium', display_name: 'gemini-4-neon-medium', description: '', is_default: false, default_effort: null, efforts: [], service_tiers: [] },
    { id: 'gemini-4-hydrogen-medium', display_name: 'gemini-4-hydrogen-medium', description: '', is_default: false, default_effort: null, efforts: [], service_tiers: [] },
    { id: 'claude-opus-5-5-low', display_name: 'claude-opus-5-5-low', description: '', is_default: false, default_effort: null, efforts: [], service_tiers: [] },
    { id: 'claude-opus-5-5-medium', display_name: 'claude-opus-5-5-medium', description: '', is_default: false, default_effort: null, efforts: [], service_tiers: [] },
    { id: 'claude-opus-5-5-high', display_name: 'claude-opus-5-5-high', description: '', is_default: false, default_effort: null, efforts: [], service_tiers: [] },
    { id: 'claude-sonnet-5-5-low', display_name: 'claude-sonnet-5-5-low', description: '', is_default: false, default_effort: null, efforts: [], service_tiers: [] },
    { id: 'claude-sonnet-5-5-medium', display_name: 'claude-sonnet-5-5-medium', description: '', is_default: false, default_effort: null, efforts: [], service_tiers: [] },
    { id: 'claude-sonnet-5-5-high', display_name: 'claude-sonnet-5-5-high', description: '', is_default: false, default_effort: null, efforts: [], service_tiers: [] },
  ],
  muse: [
    { id: 'muse-wonder-1.0', plan_blocked: 'Muse Code Everyday Usage', display_name: 'muse-wonder-1.0', description: '', is_default: true, default_effort: 'high', efforts: ['minimal', 'low', 'medium', 'high', 'xhigh', 'max'], service_tiers: [] },
    { id: 'muse-wonder-1.0-contributor', plan_blocked: 'Muse Code Everyday Usage', display_name: 'muse-wonder-1.0-contributor', description: '', is_default: false, default_effort: 'high', efforts: ['minimal', 'low', 'medium', 'high', 'xhigh', 'max'], service_tiers: [] },
    { id: 'muse-ember-1.1', display_name: 'muse-ember-1.1', description: '', is_default: false, default_effort: 'high', efforts: ['minimal', 'low', 'medium', 'high', 'xhigh', 'max'], service_tiers: [] },
    { id: 'muse-ember-1.0', plan_blocked: 'Muse Code Everyday Usage', display_name: 'muse-ember-1.0', description: '', is_default: false, default_effort: 'high', efforts: ['minimal', 'low', 'medium', 'high', 'xhigh', 'max'], service_tiers: [] },
    { id: 'muse-spark-1.3', plan_blocked: 'Muse Code Everyday Usage', display_name: 'muse-spark-1.3', description: '', is_default: false, default_effort: 'high', efforts: ['minimal', 'low', 'medium', 'high', 'xhigh', 'max'], service_tiers: [] },
    { id: 'muse-spark-1.3-contributor', plan_blocked: 'Muse Code Everyday Usage', display_name: 'muse-spark-1.3-contributor', description: '', is_default: false, default_effort: 'high', efforts: ['minimal', 'low', 'medium', 'high', 'xhigh', 'max'], service_tiers: [] },
    { id: 'muse-spark-1.2', plan_blocked: 'Muse Code Everyday Usage', display_name: 'muse-spark-1.2', description: '', is_default: false, default_effort: 'high', efforts: ['minimal', 'low', 'medium', 'high', 'xhigh'], service_tiers: [] },
    { id: 'muse-spark-1.2-contributor', plan_blocked: 'Muse Code Everyday Usage', display_name: 'muse-spark-1.2-contributor', description: '', is_default: false, default_effort: 'high', efforts: ['minimal', 'low', 'medium', 'high', 'xhigh'], service_tiers: [] },
  ],
  'muse-claude': [
    { id: 'muse-ember-1.1-api', display_name: 'Ember 1.1（API）', description: '', is_default: true, default_effort: 'high', efforts: CLAUDE_EFFORTS, service_tiers: [] },
  ],
  'openai-api': [
    { id: 'gpt-6.2-astra', display_name: 'GPT-6.2 Astra', description: '', is_default: true, default_effort: 'medium', efforts: ['low', 'medium', 'high', 'xhigh', 'max'], service_tiers: [] },
    { id: 'gpt-6.2-sol', display_name: 'GPT-6.2 Sol', description: '', is_default: false, default_effort: 'medium', efforts: ['low', 'medium', 'high', 'xhigh', 'max'], service_tiers: [] },
    { id: 'gpt-6-luna', display_name: 'GPT-6 Luna', description: '', is_default: false, default_effort: 'medium', efforts: ['none', 'low', 'medium', 'high', 'xhigh', 'max'], service_tiers: [] },
  ],
  'claude-api': [
    { id: 'claude-opus-5-6', display_name: 'Claude Opus 5.6', description: '', is_default: true, default_effort: 'high', efforts: ['low', 'medium', 'high', 'xhigh', 'max'], service_tiers: [] },
    { id: 'claude-opus-5-5', display_name: 'Claude Opus 5.5', description: '', is_default: false, default_effort: 'high', efforts: ['low', 'medium', 'high', 'xhigh', 'max'], service_tiers: [{ id: 'fast', name: 'fast', description: L('speed=fast（單價 2 倍）', 'speed=fast (2x price)') }] },
    { id: 'claude-fable-5-2', display_name: 'Claude Fable 5.2', description: '', is_default: false, default_effort: 'high', efforts: ['low', 'medium', 'high', 'xhigh', 'max'], service_tiers: [{ id: 'fast', name: 'fast', description: L('speed=fast（單價 2 倍）', 'speed=fast (2x price)') }] },
  ],
})

const CLAUDE_BUILTIN_DEFAULT_EFFORT = 'medium'

const CLAUDE_ACCOUNT_EFFORT: Record<string, { global?: string; overrides?: Record<string, string> }> = {
  '': { global: 'high', overrides: { opus: 'low' } },
  cc0: { global: 'high', overrides: { opus: 'low' } },
  cc1: { global: 'medium' },
  cc2: {},
}

function claudeModelsForIdentity(identity: string): Rec[] {
  const cfg = CLAUDE_ACCOUNT_EFFORT[identity] ?? CLAUDE_ACCOUNT_EFFORT['']
  return models().claude.map((m) => {
    const builtin = CLAUDE_BUILTIN_DEFAULT_EFFORT
    const account = cfg.overrides?.[String(m.id)] ?? cfg.global ?? null
    return { ...m, default_effort: builtin, account_default_effort: account !== builtin ? account : null }
  })
}

function lostCursor(reason: 'before_message_gone' | 'before_message_not_in_conversation', messageId: string): ApiError {
  return new ApiError(404, { error: 'not_found', what: 'before message', reason, message_id: messageId }, 'not found')
}

function hoursAgo(h: number): string {
  return new Date(Date.now() - h * 3600_000).toISOString()
}

function inHours(h: number): string {
  return new Date(Date.now() + h * 3600_000).toISOString()
}

const replies = () => [
  L(
    '好的，我看了一下 `src/api/transport.ts`：token 會在 `GET /api/session` 之後快取，後續 REST 都帶 `X-AM-Token`。\n\n需要我把重連的退避上限調整成 30 秒嗎？',
    "Sure, I looked at `src/api/transport.ts`: the token is cached after `GET /api/session`, and every later REST call carries `X-AM-Token`.\n\nWant me to raise the reconnect backoff cap to 30 seconds?",
  ),
  L(
    '已完成。修改重點：\n\n1. `runs_one_active` 部分唯一索引避免重複啟動\n2. per-bot mutex 包住 start / stop / prompt\n3. hook 早於 RPC 回應時仍能配對 in-flight Turn\n\n測試都過了。',
    'Done. Key changes:\n\n1. A partial unique index `runs_one_active` prevents duplicate starts\n2. A per-bot mutex wraps start / stop / prompt\n3. A hook that arrives before the RPC response still matches the in-flight Turn\n\nAll tests pass.',
  ),
  L(
    '這段的問題在於 `agent.start` 是非同步的，socket 立刻回 `launch_pending:true`，所以必須接 `agent.wait {until:[idle,done,blocked]}` 才能確定就緒。',
    'The catch here is that `agent.start` is asynchronous: the socket returns `launch_pending:true` right away, so you need `agent.wait {until:[idle,done,blocked]}` to know it is ready.',
  ),
  'PONG',
  '```\n1\n```',
]

function mockUploadProgress(name: string, total: number, { signal, onProgress }: UploadOptions): Promise<void> {
  const perTick = /slow/i.test(name) ? 20 * 1024 : 800 * 1024
  const stall = /stall/i.test(name)
  const fail = /fail/i.test(name)
  const limit = Math.floor(total * (stall ? 0.25 : fail ? 0.4 : 1))
  return new Promise((resolve, reject) => {
    if (signal?.aborted) return reject(abortError())
    let loaded = 0
    const timer = setInterval(() => {
      loaded = Math.min(limit, loaded + perTick)
      onProgress?.(loaded, total)
      if (loaded < limit || stall) return
      clearInterval(timer)
      if (fail) reject(new ApiError(502, { error: 'upstream', message: 'mock: 寫入附件失敗' }, 'POST attachments failed (502)'))
      else resolve()
    }, 100)
    signal?.addEventListener(
      'abort',
      () => {
        clearInterval(timer)
        reject(abortError())
      },
      { once: true },
    )
  })
}

const MOCK_REPORT_HTML = `<!doctype html><html><head><meta charset="utf-8"><title>Sales report</title>
<script src="https://cdn.jsdelivr.net/npm/chart.js@4.4.1/dist/chart.umd.min.js"></script></head>
<body style="font-family:sans-serif"><h1>Sales report</h1><canvas id="c" width="480" height="240"></canvas>
<p id="status">loading chart.js…</p>
<script>
window.addEventListener('load', function () {
  var ok = typeof Chart !== 'undefined';
  document.getElementById('status').textContent = ok ? 'chart.js loaded' : 'chart.js NOT loaded';
  if (ok) new Chart(document.getElementById('c'), { type: 'bar', data: { labels: ['Q1', 'Q2', 'Q3', 'Q4'], datasets: [{ label: 'Revenue', data: [12, 19, 8, 15], backgroundColor: '#3b82f6' }] }, options: { animation: false } });
});
</script></body></html>`

export class MockTransport implements Transport {
  readonly mock = true

  private hosts: MockHost[] = []
  private localTools: Record<Exclude<BotKind, 'muse-claude'>, MockTool> = {
    claude: { ...TOOLS_ALL_OK.claude },
    codex: { ...TOOLS_ALL_OK.codex, logged_in: false },
    grok: { installed: false, path: null, version: null, logged_in: null },
    agy: { ...TOOLS_ALL_OK.agy, logged_in: true },
    muse: { installed: false, path: null, version: null, logged_in: null },
    'claude-api': { ...TOOLS_ALL_OK['claude-api'] },
    'openai-api': { ...TOOLS_ALL_OK['openai-api'] },
  }
  private disabledIdentities: string[] = []
  private disabledKinds: { host: string; kind: string }[] = []

  private localIdentityStatus: Record<string, MockIdentityStatus> = {
    cc0: { name: 'cc0', kind: 'claude', logged_in: true, account: 'me@example.com', plan: 'max', source: 'config' },
    cc1: { name: 'cc1', kind: 'claude', logged_in: false, source: 'config' },
    cx1: { name: 'cx1', kind: 'codex', logged_in: false, source: 'config' },
    ag1: { name: 'ag1', kind: 'agy', logged_in: false, source: 'config' },
    cc2: {
      name: 'cc2',
      kind: 'claude',
      logged_in: true,
      account: 'me+2@example.com',
      plan: 'pro',
      source: 'shell',
      config_dir: '/Users/me/.claude-cc2',
    },
    ccdev: {
      name: 'ccdev',
      kind: 'claude',
      logged_in: null,
      source: 'shell',
      config_dir: '/Users/me/.claude-ccdev',
    },
  }
  private readonly resetTarget = new Date(Date.now() + 830 * 60_000).toISOString()
  private quota: Record<string, Rec | null> = {
    claude: { five_hour: { used_pct: 18, resets_at: inHours(2.4) }, seven_day: { used_pct: 97, resets_at: inHours(3.1) }, fable: { used_pct: 100, resets_at: inHours(3.1) }, plan: 'Max 20x', updated_at: now(), host: 'local' },
    'claude:cc1': {
      five_hour: { used_pct: 85, resets_at: inHours(1.1), observed_at: hoursAgo(2) },
      seven_day: { used_pct: 30, resets_at: inHours(120), observed_at: now() },
      plan: 'Pro',
      updated_at: now(),
      host: 'local',
    },
    'claude:cc2': { five_hour: { used_pct: 95, resets_at: inHours(0.4) }, seven_day: { used_pct: 51, resets_at: inHours(88) }, plan: 'Pro', updated_at: now(), host: 'local' },
    codex: {
      five_hour: { used_pct: 63, resets_at: inHours(3.2) },
      seven_day: { used_pct: 88, resets_at: inHours(41) },
      week_ratio: { value: 6.5, low: 6.2, high: 6.8, at: now() },
      reset_credits: {
        available: 2,
        title: 'Full reset (Weekly + 5 hr)',
        expires_at: inHours(30),
        credits: [
          { id: 'mock-credit-1', title: 'Full reset (Weekly + 5 hr)', status: 'available', granted_at: hoursAgo(690), expires_at: inHours(30) },
          { id: 'mock-credit-2', title: 'Full reset (Weekly + 5 hr)', status: 'available', granted_at: hoursAgo(5), expires_at: inHours(715) },
        ],
      },
      plan: 'Plus',
      updated_at: now(),
      host: 'local',
    },
    grok: null,
    muse: {
      five_hour: { used_pct: 1, resets_at: inHours(4.5) },
      seven_day: { used_pct: 84, resets_at: inHours(43) },
      plan: null,
      updated_at: now(),
      host: 'local',
    },
    agy: {
      five_hour: { used_pct: 43, resets_at: inHours(3) },
      seven_day: { used_pct: 82, resets_at: inHours(44) },
      claude_gpt_five_hour: { used_pct: 12, resets_at: inHours(4) },
      claude_gpt_weekly: { used_pct: 92, resets_at: inHours(12) },
      week_ratio: { value: 4, low: 3.9, high: 4.1, at: now() },
      claude_gpt_week_ratio: { value: 5.2, low: 4.9, high: 5.6, at: now() },
      plan: 'Pro',
      updated_at: now(),
      host: 'local',
    },
  }
  private identities: MockIdentity[] = [
    { name: 'cc0', kind: 'claude', env: {}, args: [] },
    { name: 'cc1', kind: 'claude', env: { CLAUDE_CONFIG_DIR: '$HOME/.claude-ccompany' }, args: [] },
  ]
  private projects: MockProject[] = []
  private bots: MockBot[] = []
  private updateRestart: string[] = []
  private baseSnapshots = new Map<string, string>()
  private timeZone = DEFAULT_USER_TIME_ZONE
  private deletedBots: { bot: MockBot; deleted_at: string }[] = []
  private runs: MockRun[] = []
  private upstreamItems: Rec[] = []
  private deferredLive = new Set<string>()
  private turns: MockTurn[] = []
  private messages: MockMessage[] = []
  private conversations = new Map<string, string>()
  private blobs = new Map<string, Blob>()

  readonly releaseTriage = new MockReleaseTriage()
  readonly shares = new MockShares(
    (id) => {
      const b = this.bots.find((x) => x.id === id)
      return b ? b.share_profile != null : null
    },
    (id, enabled, allowEmbed) => this.emit('bot_share_changed', { bot_id: id, enabled, allow_embed: allowEmbed }),
    (id) => this.bots.find((x) => x.id === id)?.share_profile === 'trusted',
  )
  readonly serverDrafts = new MockServerDrafts()
  readonly serverSchedules = new MockServerSchedules(
    (botId, projectId) => this.bots.some((b) => b.id === botId && b.project_id === projectId && b.managed_by === 'user' && !b.parent_bot_id && !b.share_profile),
  )
  buildScene: MockBuildScene = 'idle'
  readonly integrationUpdates = new MockIntegrationUpdates()
  externalAccess = false
  dangerousRmAuto = false
  autoUpdate = { claude: false, codex: true, agy: false, grok: false }
  readonly turbo = new MockTurbo(() => this.bots, (id) => this.activeRun(id))
  stopHooks: { host: string; identity: string | null; codex_home: string; status: string; kill_guard: string }[] = [
    { host: 'local', identity: null, codex_home: '/home/me/.codex', status: 'trusted', kill_guard: 'trusted' },
    { host: 'm4p', identity: null, codex_home: '/Users/me/.codex', status: 'untrusted', kill_guard: 'not_installed' },
  ]
  readonly herdrUpdate = new MockHerdrUpdate({
    emit: (type, data) => this.emit(type, data),
    liveBots: (host) =>
      this.bots.flatMap((x) => {
        const run = this.activeRun(x.id)
        const on = this.projects.find((p) => p.id === x.project_id)?.host ?? 'local'
        return run && on === host ? [{ bot_id: x.id, name: x.name, parent_bot_id: x.parent_bot_id ?? null, run_id: run.id }] : []
      }),
    setUpstream: (item) => {
      this.upstreamItems = [...this.upstreamItems.filter((old) => old.kind !== 'herdr'), item]
      this.emit('upstream_update', item)
    },
    hostKnown: (host) => host === 'local' || this.hosts.some((h) => h.name === host),
    startLocal: () => {
      for (const x of this.bots) if (!this.activeRun(x.id) && (this.projects.find((p) => p.id === x.project_id)?.host ?? 'local') === 'local') this.start(x.id)
    },
  })

  readonly composerDrafts = new MockComposerDrafts()

  private faults: { method: HttpMethod; pattern: RegExp; status: number; body: Rec }[] = []
  failNext(method: HttpMethod, pattern: string, status: number, body: Rec = {}) {
    this.faults.push({ method, pattern: new RegExp(pattern), status, body })
  }

  private shells = new Map<string, MockShell>()
  private tracedScreens = new Map<string, MockShell>()
  private shellSeq = 0

  private gh = new Map<string, MockGh>()

  private foreignPanes = 5

  private seq = 0
  private connected = true
  private handlers: SocketHandlers | null = null
  private socketOpen = false
  private replyIndex = 0

  constructor() {
    if (typeof window !== 'undefined' && new URLSearchParams(window.location.search).has('fc')) {
      this.quota = {
        claude: { five_hour: { used_pct: 20, resets_at: inHours(3), forecast: { verdict: 'ample', left_pct: 80, hours_to_reset: 3, need_pct: 30 } }, seven_day: { used_pct: 50, resets_at: inHours(80), forecast: { verdict: 'ample', left_pct: 50, hours_to_reset: 80, need_pct: 24 } }, fable: { used_pct: 62, resets_at: inHours(80), forecast: { verdict: 'watch', left_pct: 38, hours_to_reset: 80, need_pct: 27 } }, forecast: { main: { verdict: 'ample', window: 'seven_day' }, fable: { verdict: 'watch', window: 'fable' } }, plan: 'Max 20x', updated_at: now(), host: 'local' },
        'claude:cc1': { five_hour: { used_pct: 100, resets_at: inHours(2), forecast: { verdict: 'short', left_pct: 0, hours_to_reset: 2 } }, seven_day: { used_pct: 71, resets_at: inHours(100), forecast: { verdict: 'watch', left_pct: 29, hours_to_reset: 100, need_pct: 21 } }, limit_hit: { message: 'usage limit reached', until: inHours(2), at: now(), bucket: 'five_hour' }, forecast: { main: { verdict: 'short', window: 'five_hour', limit_hit: true } }, plan: 'Max 20x', updated_at: now(), host: 'local' },
        'claude:research-nightly-batch-runner': { five_hour: { used_pct: 35, resets_at: inHours(4), forecast: { verdict: 'unknown', reason: 'old_reading' } }, seven_day: { used_pct: 44, resets_at: inHours(90), forecast: { verdict: 'unknown', reason: 'old_reading' } }, forecast: { main: { verdict: 'unknown', window: 'seven_day' } }, plan: 'Max 20x', updated_at: now(), host: 'local' },
        codex: { five_hour: { used_pct: 40, resets_at: inHours(3.5), forecast: { verdict: 'ample', left_pct: 60, hours_to_reset: 3.5, need_pct: 12 } }, seven_day: { used_pct: 74, resets_at: inHours(100), forecast: { verdict: 'short', left_pct: 26, hours_to_reset: 100, need_pct: 190, runout_hours: 13, provisional: true } }, forecast: { main: { verdict: 'short', window: 'seven_day', provisional: true } }, plan: 'Max 20x', updated_at: now(), host: 'local' },
      }
      this.identities = [
        { name: 'cc0', kind: 'claude', env: {}, args: [] },
        { name: 'cc1', kind: 'claude', env: {}, args: [] },
        { name: 'research-nightly-batch-runner', kind: 'claude', env: {}, args: [] },
      ]
    }
    if (typeof localStorage !== 'undefined' && localStorage.getItem('am-mock-hit') === '1') {
      const agy = this.quota.agy as Rec
      const resets = inHours(0.65)
      agy.seven_day = { used_pct: 98.78, resets_at: resets }
      agy.limit_hit = { message: 'hit', bucket: 'gemini_weekly', until: new Date(Date.parse(resets) + 500).toISOString(), at: now() }
    }
    if (typeof localStorage !== 'undefined' && localStorage.getItem('am-mock-out') === '1') {
      const codex = this.quota.codex as Rec
      codex.five_hour = { used_pct: 100, resets_at: inHours(0.9) }
      const cc1 = this.quota['claude:cc1'] as Rec
      cc1.five_hour = { used_pct: 100, resets_at: inHours(2) }
      const agy = this.quota.agy as Rec
      agy.five_hour = { used_pct: 100, resets_at: inHours(3) }
    }
    const p: MockProject = {
      id: ulid('proj'),
      path: '/Users/me/project/agents-manager',
      label: 'agents-manager',
      workspace_id: 'ws_demo',
      host: 'local',
      github: { owner: 'edansun', repo: 'agents-manager', url: 'https://github.com/edansun/agents-manager' },
      created_at: now(),
    }
    this.projects.push(p)
    this.bots.push({
      id: ulid('bot'),
      project_id: p.id,
      name: 'am-claude',
      kind: 'claude',
      voice_call: { ready: true, reason: null },
      model: null,
      effort: null,
      fast: 0,
      persona: L('你是 agents-manager 的 PM。回覆用繁體中文，先給結論再列理由；改動前先說明影響範圍。', 'You are the PM of agents-manager. Reply with the conclusion first, then the reasons; explain the blast radius before changing anything.'),
      args_json: '[]',
      autostart: 1,
      inject_hooks: 1,
      auto_approve: 1,
      identity: null,
      env_json: '{}',
      is_primary: 1,
      managed_by: 'user',
      cwd: null,
      created_at: now(),
    })
    this.bots.push({
      id: ulid('bot'),
      project_id: p.id,
      name: 'am-muse-claude',
      kind: 'muse-claude',
      model: 'muse-ember-1.1-api',
      effort: 'high',
      fast: 0,
      persona: null,
      args_json: '[]',
      autostart: 1,
      inject_hooks: 1,
      auto_approve: 1,
      identity: null,
      env_json: '{}',
      managed_by: 'user',
      cwd: null,
      created_at: now(),
    })
    this.bots.push({
      id: ulid('bot'),
      project_id: p.id,
      name: 'am-api',
      kind: 'claude-api',
      model: 'claude-opus-5-5',
      effort: 'high',
      fast: 0,
      persona: null,
      args_json: '[]',
      autostart: 0,
      inject_hooks: 1,
      auto_approve: 1,
      identity: null,
      env_json: '{}',
      managed_by: 'user',
      cwd: null,
      created_at: now(),
    })
    this.bots.push({
      id: ulid('bot'),
      project_id: p.id,
      name: 'am-claude-2',
      kind: 'claude',
      voice_call: { ready: true, reason: null },
      model: null,
      effort: null,
      fast: 0,
      persona: null,
      args_json: '[]',
      autostart: 0,
      inject_hooks: 1,
      auto_approve: 1,
      identity: null,
      env_json: '{}',
      is_primary: 1,
      managed_by: 'user',
      cwd: null,
      created_at: now(),
    })
    this.bots.push({
      id: ulid('bot'),
      project_id: p.id,
      name: 'am-claude-kid',
      kind: 'claude',
      model: null,
      effort: null,
      fast: 0,
      persona: null,
      args_json: '[]',
      autostart: 0,
      inject_hooks: 0,
      auto_approve: 1,
      identity: null,
      env_json: '{}',
      managed_by: 'child',
      parent_bot_id: this.bots[0].id,
      cwd: null,
      created_at: now(),
    })
    this.bots.push({
      id: ulid('bot'),
      project_id: p.id,
      name: 'am-codex',
      kind: 'codex',
      model: null,
      effort: null,
      fast: 0,
      persona: null,
      args_json: '[]',
      autostart: 0,
      inject_hooks: 1,
      auto_approve: 1,
      identity: null,
      env_json: '{}',
      is_primary: 1,
      managed_by: 'user',
      cwd: null,
      created_at: now(),
    })
    this.bots.push({
      id: ulid('bot'),
      project_id: p.id,
      name: 'am-agy',
      kind: 'agy',
      model: null,
      effort: null,
      fast: 0,
      persona: null,
      args_json: '[]',
      autostart: 1,
      inject_hooks: 1,
      auto_approve: 1,
      identity: null,
      env_json: '{}',
      is_primary: 1,
      managed_by: 'user',
      cwd: null,
      created_at: now(),
    })
    this.bots.push({
      id: ulid('bot'),
      project_id: p.id,
      name: 'am-grok',
      kind: 'grok',
      model: null,
      effort: null,
      fast: 0,
      persona: null,
      args_json: '[]',
      autostart: 0,
      inject_hooks: 1,
      auto_approve: 1,
      identity: null,
      env_json: '{}',
      is_primary: 1,
      managed_by: 'user',
      cwd: null,
      created_at: now(),
    })
    for (const [name, kind, ago] of [['am-old-review', 'codex', 3_600_000], ['scratch-claude', 'claude', 86_400_000 * 2]] as const) {
      this.deletedBots.push({
        bot: {
          id: ulid('bot'), project_id: p.id, name, kind, model: null, effort: null, fast: 0, persona: null, args_json: '[]', autostart: 0, inject_hooks: 1, auto_approve: 1, identity: null,
          env_json: '{}', is_primary: 1, managed_by: 'user', cwd: null, created_at: now(),
        },
        deleted_at: new Date(Date.now() - ago).toISOString(),
      })
    }
    this.seedLongHistory(p.id)
    onMockCallTalk((botId, callId, startedAt, content) => this.putCallTalk(botId, callId, startedAt, content))
    const caller = this.bots.find((b) => b.voice_call?.ready)
    if (caller) seedMockCallTalk(caller.id)
    this.seedGroupRelay(p.id)
    this.seedSharedBot()
    this.seedExpertDemoProject()
    this.seedCrossProjectRelay(p.id)
    installDevHelpers(this)
  }

  private seedSharedBot() {
    const p: MockProject = {
      id: ulid('proj'), path: '/Users/me/.local/share/agents-manager/shared-bots/support', label: L('客服分享', 'Support share'), workspace_id: null, host: 'local', github: null, created_at: now(),
    }
    this.projects.push(p)
    const bot: MockBot = {
      id: ulid('bot'), project_id: p.id, name: 'support-bot', kind: 'claude', model: null, effort: null, fast: 0, persona: L('你是產品客服，回答要簡短。', 'You are product support. Keep answers short.'), args_json: '[]',
      autostart: 0, inject_hooks: 1, auto_approve: 0, identity: null, env_json: '{}', managed_by: 'user', cwd: null, share_profile: 'restricted', created_at: now(),
    }
    this.bots.push(bot)
    this.shares.seed(bot.id)
    const base = { conversation_id: this.conv(bot.id), turn_id: null, bot_id: bot.id, incomplete: 0 }
    this.addMessage({ ...base, role: 'user', source: 'web', content: L('這顆是給客戶用的，先自我介紹一下。', 'This one is for customers. Introduce yourself first.') })
    this.addMessage({ ...base, role: 'assistant', source: 'hook', content: L('你好，我是產品客服助理，可以回答安裝與帳號相關的問題，也可以看你上傳的設定檔。', "Hi, I'm the product support assistant. I can answer install and account questions, and look at config files you upload.") })
    this.addMessage({ ...base, role: 'user', source: 'share', content: L('我的 config.toml 裝完之後一直說 port 被佔用，幫我看一下', 'After installing, my config.toml keeps saying the port is in use. Can you take a look?'), attachments_json: JSON.stringify([{ id: 'att_share_demo', name: 'config.toml', mime: 'text/plain', size: 412, path: 'inbox/config.toml' }]) })
    this.addMessage({ ...base, role: 'assistant', source: 'hook', content: L('看了你的設定：`listen = "127.0.0.1:7788"` 跟另一個服務撞了。改成 `7789` 之後重開就好，我把改好的檔放在「bot 給你的檔案」裡。', 'I read your config: `listen = "127.0.0.1:7788"` collides with another service. Change it to `7789` and restart. I put the fixed file under "Files from the bot".') })
  }

  private seedExpertDemoProject() {
    const p: MockProject = {
      id: ulid('proj'),
      path: '/Users/me/project/expert-sample',
      label: L('專家模式示範', 'Expert Sample'),
      mode: 'expert',
      workspace_id: null,
      host: 'local',
      github: null,
      created_at: now(),
    }
    this.projects.push(p)

    const mgr: MockBot = {
      id: ulid('bot'),
      project_id: p.id,
      name: 'expert-mgr',
      kind: 'claude',
      role: 'manager',
      model: 'claude-3-7-sonnet',
      effort: null,
      fast: 0,
      persona: L('專家專案總管', 'Project Manager'),
      args_json: '[]',
      autostart: 1,
      inject_hooks: 1,
      auto_approve: 1,
      identity: null,
      env_json: '{}',
      is_primary: 1,
      managed_by: 'user',
      cwd: null,
      created_at: now(),
    }
    this.bots.push(mgr)

    const child: MockBot = {
      id: ulid('bot'),
      project_id: p.id,
      name: 'expert-mgr-child',
      kind: 'claude',
      role: null,
      model: null,
      effort: null,
      fast: 0,
      persona: null,
      args_json: '[]',
      autostart: 0,
      inject_hooks: 1,
      auto_approve: 1,
      identity: null,
      env_json: '{}',
      managed_by: 'child',
      parent_bot_id: mgr.id,
      cwd: null,
      created_at: now(),
    }
    this.bots.push(child)

    const adv: MockBot = {
      id: ulid('bot'),
      project_id: p.id,
      name: 'expert-adv',
      kind: 'codex',
      role: 'advisor',
      model: 'gpt-5-turbo',
      effort: null,
      fast: 0,
      persona: L('技術架構顧問', 'Architecture Advisor'),
      args_json: '[]',
      autostart: 0,
      inject_hooks: 1,
      auto_approve: 1,
      identity: null,
      env_json: '{}',
      managed_by: 'user',
      cwd: null,
      created_at: now(),
    }
    this.bots.push(adv)

    const exec1: MockBot = {
      id: ulid('bot'),
      project_id: p.id,
      name: 'expert-exec-1',
      kind: 'claude',
      role: 'executor',
      role_pending: true,
      model: 'claude-3-5-haiku',
      effort: null,
      fast: 0,
      persona: null,
      args_json: '[]',
      autostart: 0,
      inject_hooks: 1,
      auto_approve: 1,
      identity: null,
      env_json: '{}',
      managed_by: 'user',
      cwd: null,
      created_at: now(),
    }
    this.bots.push(exec1)
    const clusterIds = [exec1.id]
    for (const n of [2, 3]) {
      const twin: MockBot = { ...exec1, id: ulid('bot'), name: `expert-haiku-${n}`, role_pending: false, manager_use: false }
      this.bots.push(twin)
      clusterIds.push(twin.id)
    }
    later(() => {
      for (const id of clusterIds) this.start(id)
      later(() => {
        const run = this.activeRun(clusterIds[1])
        if (run && run.state === 'running') {
          setAgentStatus(run, 'working')
          this.emitBotStatus(clusterIds[1])
        }
      }, 3000)
    }, 50)

    const member = this.bots.find((b) => b.id === clusterIds[1])
    if (member) {
      const via = { via_cluster: this.clusterOf(member) ?? 'haiku', assignee_bot_id: member.id, assignee_name: member.name }
      const mk = { turn_id: null, role: 'user' as const, source: 'web' as const, incomplete: 0 }
      const askTurn = ulid('turn')
      const verdictTurn = ulid('turn')
      const noticeTurn = ulid('turn')
      this.addMessage({ ...mk, turn_id: askTurn, bot_id: member.id, conversation_id: this.conv(member.id), content: L('幫我把 README 的安裝步驟核對一遍', 'Please double-check the install steps in the README'), relay_from: mgr.id, ...via })
      this.addMessage({ ...mk, turn_id: askTurn, role: 'assistant', source: 'hook', bot_id: member.id, conversation_id: this.conv(member.id), content: L('【回報】README 安裝步驟核對完成\n\n## 細節\n\n- 第 2 步的指令少了 `--build-web`\n- 其餘步驟照做可以跑起來', 'Report: README install steps checked\n\n## Details\n\n- Step 2 is missing `--build-web`\n- The remaining steps work as written') })
      this.addMessage({ ...mk, turn_id: verdictTurn, bot_id: member.id, conversation_id: this.conv(member.id), content: L('請 review 這個 PR 的版面與測試', 'Please review the layout and tests in this PR'), relay_from: mgr.id, ...via })
      this.addMessage({ ...mk, turn_id: verdictTurn, role: 'assistant', source: 'hook', bot_id: member.id, conversation_id: this.conv(member.id), content: L('## Verdict\n\n---\n\n折疊回報的展開列原本塞在右下角浮動角標裡，會蓋住動作列並截斷文字；移回底部列左側後桌機與手機都清楚。\n\n## Details\n\n- 略過開頭標題與分隔線，合併成一行摘要\n- 收合時隱藏動作列，展開後完整顯示', '## Verdict\n\n---\n\nMoving the expand toggle out of the floating corner pill clears the action row and uses the full bubble width on desktop and phone.\n\n## Details\n\n- Skips leading headings and horizontal rules for a meaningful summary\n- Hides the action row while folded and restores it on expand') })
      this.addMessage({ ...mk, turn_id: noticeTurn, bot_id: mgr.id, conversation_id: this.conv(mgr.id), content: L('[daemon 請求結果通知，不是新請求]\n目標的這一回合已回覆。', '[daemon 請求結果通知，不是新請求]\nThe target turn has replied.'), relay_from: member.id, ...via })
      this.addMessage({ ...mk, turn_id: noticeTurn, role: 'assistant', source: 'hook', bot_id: mgr.id, conversation_id: this.conv(mgr.id), content: L('README 的安裝步驟核對完了，結論如下。\n\n## 要改的地方\n\n- 第 2 步補上 `--build-web`\n- 其餘步驟不用動', 'The README install steps are checked; here is the conclusion.\n\n## What to change\n\n- Add `--build-web` to step 2\n- Leave the other steps as they are') })
      const mgrTurn = (crid: string | null): string => {
        const turn: MockTurn = { id: ulid('turn'), conversation_id: this.conv(mgr.id), run_id: this.activeRun(mgr.id)?.id ?? '', bot_id: mgr.id, origin: 'web', status: 'completed', delivery: 'ok', client_request_id: crid, created_at: now(), completed_at: now(), queue_class: 'relay' }
        this.turns.push(turn)
        return turn.id
      }
      const pushTurn = mgrTurn(null)
      this.addMessage({ ...mk, turn_id: pushTurn, bot_id: mgr.id, conversation_id: this.conv(mgr.id), content: L('補充：設定頁的錯字也修好了。', 'One more thing: the typos on the settings page are fixed too.'), relay_from: member.id })
      this.addMessage({ ...mk, turn_id: pushTurn, role: 'assistant', source: 'hook', bot_id: mgr.id, conversation_id: this.conv(mgr.id), content: L('設定頁與 README 都處理完了。\n\n## 請你決定\n\n- 要不要今天一起發布\n- 發布說明用哪一版', 'The settings page and the README are both done.\n\n## Your call\n\n- Whether to release both today\n- Which release note to use') })
      const requestTurn = mgrTurn(`relay-request:${ulid('req')}`)
      this.addMessage({ ...mk, turn_id: requestTurn, bot_id: mgr.id, conversation_id: this.conv(mgr.id), content: L('請確認發布說明的範圍，回覆結果。', 'Please confirm the scope of the release note and reply with the result.'), relay_from: member.id })
      this.addMessage({ ...mk, turn_id: requestTurn, role: 'assistant', source: 'hook', bot_id: mgr.id, conversation_id: this.conv(mgr.id), content: L('【回報】發布說明的範圍確認完成\n\n## 細節\n\n- 只寫設定頁與 README\n- 其他改動留到下一版', 'Report: release note scope confirmed\n\n## Details\n\n- Cover only the settings page and the README\n- Leave other changes for the next release') })
    }

    const exec2: MockBot = {
      id: ulid('bot'),
      project_id: p.id,
      name: 'expert-exec-2',
      kind: 'grok',
      role: 'executor',
      model: null,
      effort: null,
      fast: 0,
      persona: null,
      args_json: '[]',
      autostart: 0,
      inject_hooks: 1,
      auto_approve: 1,
      identity: null,
      env_json: '{}',
      managed_by: 'user',
      manager_use: false,
      cwd: null,
      created_at: now(),
    }
    this.bots.push(exec2)

    const unassigned: MockBot = {
      id: ulid('bot'),
      project_id: p.id,
      name: 'expert-unassigned',
      kind: 'claude',
      role: null,
      model: null,
      effort: null,
      fast: 0,
      persona: null,
      args_json: '[]',
      autostart: 0,
      inject_hooks: 1,
      auto_approve: 1,
      identity: null,
      env_json: '{}',
      managed_by: 'user',
      cwd: null,
      created_at: now(),
    }
    this.bots.push(unassigned)

    const specialist: MockBot = {
      id: ulid('bot'),
      project_id: p.id,
      name: 'expert-spec-infra',
      kind: 'claude',
      role: 'specialist',
      track: 'infra',
      model: null,
      effort: null,
      fast: 0,
      persona: null,
      args_json: '[]',
      autostart: 0,
      inject_hooks: 1,
      auto_approve: 1,
      identity: null,
      env_json: '{}',
      managed_by: 'user',
      cwd: null,
      created_at: now(),
    }
    this.bots.push(specialist)
  }

  private clusterOf(b: MockBot): string | null {
    if (b.role !== 'executor' || b.parent_bot_id) return null
    const key = (x: MockBot) => [x.kind, x.model ?? '', x.effort ?? '', x.identity ?? ''].join('\u0000')
    const peers = this.bots.filter((x) => x.project_id === b.project_id && x.role === 'executor' && !x.parent_bot_id && key(x) === key(b))
    if (peers.length < 2) return null
    const short = (b.model ?? b.kind).replace(/^claude-(\d+-)*/, '').replace(/[^a-z0-9.-]+/gi, '-').toLowerCase() || b.kind
    return short
  }

  private seedCrossProjectRelay(projectId: string) {
    const target = this.bots.find((b) => b.project_id === projectId)
    const from = this.bots.find((b) => b.project_id !== projectId && b.name === 'expert-mgr')
    if (!target || !from) return
    const base = { conversation_id: this.conv(target.id), turn_id: null, bot_id: target.id, source: 'web' as const, incomplete: 0 }
    this.addMessage({
      ...base,
      role: 'user',
      content: L('請把手機聊天畫面的三個問題整理一下：跨專案派工標示、訊息動作選單出界、表格擠成直排。每項寫清楚原因、影響、修法與驗收方式，做完回報 commit。這段刻意寫長一點，讓預覽被截斷、出現「展開全文」按鈕，方便核對選單不會蓋住它。', 'Please sort out the three phone chat issues: cross-project relay labels, the message action menu overflowing, and tables squeezed into one column. For each, write the cause, impact, fix and how to verify, then report the commit. This is deliberately long so the preview is truncated and shows the expand button.'),
      relay_from: from.id,
    })
    this.addMessage({
      ...base,
      role: 'assistant',
      source: 'hook',
      content: L('| 項目 | 原因 | 影響 | 修法 |\n|---|---|---|---|\n| 派工標示 | 只用 bot 名稱，跨專案同名就分不出來 | 看不出是誰派的 | 跨專案加專案縮寫 |\n| ⋯ 選單 | 固定靠右對齊往左長 | 靠左訊息的選單出畫面 | 依按鈕位置選方向 |\n| 表格 | 儲存格沒有最小寬度 | 手機上一字一行 | 外層可捲動＋最小寬度 |', '| Item | Cause | Impact | Fix |\n|---|---|---|---|\n| Relay label | Uses only the bot name, so same names across projects collide | You cannot tell who sent it | Prefix the project initial across projects |\n| ⋯ menu | Always right-aligned, grows left | Menu leaves the screen for left messages | Pick direction from the button position |\n| Table | Cells have no minimum width | One character per line on phones | Scrollable wrapper plus min width |'),
    })
    const turn: MockTurn = { id: ulid('turn'), conversation_id: base.conversation_id, run_id: this.activeRun(target.id)?.id ?? '', bot_id: target.id, origin: 'web', status: 'completed', delivery: 'ok', client_request_id: `relay-request:${ulid('req')}`, created_at: now(), completed_at: now(), queue_class: 'relay' }
    this.turns.push(turn)
    this.addMessage({
      ...base,
      turn_id: turn.id,
      role: 'user',
      content: L('工作 D4：把手機聊天畫面的回報也收起來。\n\n1. 先確認哪些訊息算回報。\n2. 收合後只留第一行。\n3. 做完回報 commit 與驗證方式。', 'Task D4: fold reports in the phone chat view too.\n\n1. Decide which messages count as reports.\n2. Keep only the first line when folded.\n3. Report the commit and how it was verified.'),
      relay_from: from.id,
    })
    this.addMessage({
      ...base,
      turn_id: turn.id,
      role: 'assistant',
      source: 'hook',
      content: L('【回報 expert-mgr】工作 D4 完成：回報預設收成一行，commit `abc1234`。\n\n## 做了什麼\n\n- **判定**：這一回合是別的 bot 派來的，回覆就是回報。\n- **收合**：只留第一行，底下可以展開全文。\n- **例外**：回合還在跑、或這則是回給使用者的，都不收。\n\n## 怎麼驗的\n\n| 項目 | 結果 |\n|---|---|\n| 單元測試 | 通過 |\n| 桌機與手機真畫面 | 通過 |\n\n## 還沒做\n\n沒有。', '[Report to expert-mgr] Task D4 done: reports fold to one line by default, commit `abc1234`.\n\n## What changed\n\n- **Rule**: the turn was started by another bot, so the answer is a report.\n- **Fold**: only the first line stays, with a control to expand.\n- **Exceptions**: a turn still running, or an answer to the user, is never folded.\n\n## How it was checked\n\n| Item | Result |\n|---|---|\n| Unit tests | pass |\n| Desktop and phone screens | pass |\n\n## Not done\n\nNothing.'),
    })
  }

  private seedGroupRelay(projectId: string) {
    const target = this.bots.find((b) => b.project_id === projectId)
    const agm = this.bots.find((b) => b.project_id === projectId && b.id !== target?.id)
    if (!target) return
    const base = {
      conversation_id: this.conv(target.id),
      turn_id: null,
      bot_id: target.id,
      role: 'user' as const,
      source: 'web' as const,
      incomplete: 0,
    }
    this.addMessage({ ...base, content: L('先看一下 README 的安裝步驟還對不對', 'First check whether the install steps in the README are still right'), group_id: ulid('grp') })
    this.addMessage({
      ...base,
      content: L('任務 01M2C：先把設定頁的錯字修掉，做完回報，我會派 reviewer。', 'Task 01M2C: fix the typos on the settings page first, report when done, and I will assign a reviewer.'),
      group_id: ulid('grp'),
      relay_from: agm?.id ?? 'daemon',
    })
  }

  private seedLongHistory(projectId: string) {
    const target = this.bots.find((b) => b.project_id === projectId)
    if (!target) return
    const base = {
      conversation_id: this.conv(target.id),
      bot_id: target.id,
      source: 'web' as const,
      incomplete: 0,
    }
    for (let i = 1; i <= 120; i++) {
      const turnId = ulid('turn')
      this.addMessage({ ...base, turn_id: turnId, role: 'user', content: L(`第 ${i} 輪：把這段的測試補上`, `Round ${i}: add tests for this part`) })
      this.addMessage({ ...base, turn_id: turnId, role: 'assistant', content: L(`第 ${i} 輪：補好了，兩條都綠。`, `Round ${i}: done, both tests are green.`) })
    }
  }

  session(): Promise<string> {
    return Promise.resolve('mock-ui-token')
  }

  async upload(path: string, file: Blob, opts: UploadOptions = {}): Promise<unknown> {
    await this.session()
    const name = new URLSearchParams(path.split('?')[1] ?? '').get('name') || 'image'
    await mockUploadProgress(name, file.size, opts)
    const id = ulid('att')
    this.blobs.set(id, file)
    return {
      id,
      name,
      mime: file.type || 'image/png',
      size: file.size,
      path: `/Users/me/project/agents-manager/.agents-manager/attachments/${id}.png`,
    }
  }

  async blobUrl(path: string): Promise<string> {
    const out = /^\/bots\/([^/]+)\/outbox\/file\?path=(.+)$/.exec(path)
    if (out) {
      const name = new URLSearchParams(path.split('?')[1]).get('path') ?? ''
      if (this.outboxDeleted.get(decodeURIComponent(out[1]))?.has(name)) {
        throw new ApiError(404, { error: 'not_found', what: 'file' }, 'File is already gone')
      }
      if (/\.mp4$/i.test(name)) return URL.createObjectURL(mockClipBlob())
      if (/\.wav$/i.test(name)) return URL.createObjectURL(mockWavBlob())
      if (/\.(png|jpe?g|gif|webp)$/i.test(name)) {
        const tall = /tall/i.test(name)
        const w = tall ? 240 : 640
        const h = tall ? 640 : 280
        const svg = `<svg xmlns="http://www.w3.org/2000/svg" width="${w}" height="${h}"><rect width="${w}" height="${h}" fill="#1e293b"/><rect x="12" y="12" width="${w - 24}" height="${h - 24}" rx="12" fill="#3b82f6" fill-opacity="0.28" stroke="#60a5fa" stroke-width="3"/><text x="${w / 2}" y="${h / 2}" text-anchor="middle" font-size="22" font-family="sans-serif" fill="#e2e8f0">${name.replace(/[<&]/g, '')}</text></svg>`
        return URL.createObjectURL(new Blob([svg], { type: 'image/svg+xml' }))
      }
      if (/\.html?$/i.test(name)) return URL.createObjectURL(new Blob([MOCK_REPORT_HTML], { type: 'application/octet-stream' }))
      return URL.createObjectURL(new Blob([`（mock）${name} 的內容\n`], { type: 'text/plain' }))
    }
    const local = path.match(/^\/bots\/[^/]+\/local-image\?path=(.*)$/)
    if (local) {
      const p = decodeURIComponent(local[1])
      if (p.includes('missing')) throw new ApiError(404, { error: 'not_found', what: 'image' }, 'not found')
      const svg = `<svg xmlns="http://www.w3.org/2000/svg" width="320" height="120"><rect width="320" height="120" fill="#dbeafe"/><text x="12" y="64" font-size="14" fill="#1e3a8a">${p.replace(/[<&]/g, '')}</text></svg>`
      return URL.createObjectURL(new Blob([svg], { type: 'image/svg+xml' }))
    }
    const id = decodeURIComponent(path.replace('/attachments/', ''))
    const blob = this.blobs.get(id)
    if (!blob) throw new ApiError(404, { error: 'not_found', reason: 'unknown attachment' }, 'not found')
    return URL.createObjectURL(blob)
  }

  openSocket(handlers: SocketHandlers): () => void {
    this.handlers = handlers
    handlers.onStatus('connecting')
    later(() => {
      if (this.handlers !== handlers) return
      this.socketOpen = true
      handlers.onStatus('open')
    }, 120)
    const drift = setInterval(() => {
      if (this.handlers !== handlers) return clearInterval(drift)
      const q = this.quota.codex
      if (!q) return
      const fh = q.five_hour as Rec
      fh.used_pct = Math.min(100, Number(fh.used_pct) + 1)
      q.updated_at = now()
      this.emit('quota_updated', { kind: 'codex', host: 'local', quota: withQuotaFlags(q) })
    }, 20000)
    return () => {
      clearInterval(drift)
      if (this.handlers === handlers) {
        this.handlers = null
        this.socketOpen = false
      }
    }
  }

  async request(method: HttpMethod, path: string, body?: unknown): Promise<unknown> {
    await sleep(60)
    if (method === 'POST' && path === '/pending-questions/translate') return mockTranslateEcho(body)
    const fault = this.faults.findIndex((f) => f.method === method && f.pattern.test(path))
    if (fault >= 0) {
      const [f] = this.faults.splice(fault, 1)
      throw new ApiError(f.status, f.body, `mock fault ${f.status}`)
    }
    const [rawPath, query] = path.split('?')
    const q = new URLSearchParams(query ?? '')
    const b = (body ?? {}) as Rec
    const seg = rawPath.split('/').filter(Boolean)
    if (method === 'POST' && seg.length === 3 && seg[0] === 'messages' && seg[2] === 'translate') return mockTranslateMessage()
    if (method === 'GET' && seg.length === 3 && seg[0] === 'messages' && seg[2] === 'translate-record') return mockTranslateRecord(decodeURIComponent(seg[1]))
    if (method === 'GET' && rawPath === '/translate-records') return mockTranslateRecords(q)
    if (method === 'GET' && rawPath === '/claude-api/balance') return { configured: true, anchor: { usd: 98.14, at: '2026-11-02T05:52:10.209Z' }, spent_usd: 74.85, remaining_usd: 23.29, estimate: true, uncertain_usd: 0, remaining_floor_usd: 23.29, as_of: new Date().toISOString() }
    if (method === 'GET' && rawPath === '/openai-api/balance') return mockOpenAiBalance()
    if (method === 'GET' && rawPath === '/gemini-api/balance') return mockGeminiBalance()
    if (method === 'PUT' && rawPath === '/gemini-api/balance-anchor') return mockPutGeminiAnchor(b)

    if (method === 'POST' && seg.length === 4 && seg[0] === 'bots' && seg[2] === 'base-snapshot' && seg[3] === 'build') {
      const id = decodeURIComponent(seg[1])
      if (!this.baseSnapshots.has(id)) this.baseSnapshots.set(id, new Date().toISOString())
      const at = this.baseSnapshots.get(id) ?? new Date().toISOString()
      return { locked: true, session_id: `mock-base-${id}`, locked_at: at, build: null }
    }
    if (seg.length === 3 && seg[0] === 'bots' && seg[2] === 'base-snapshot') {
      const id = decodeURIComponent(seg[1])
      if (method === 'PUT') this.baseSnapshots.set(id, new Date().toISOString())
      else if (method === 'DELETE') this.baseSnapshots.delete(id)
      const at = this.baseSnapshots.get(id)
      return at ? { locked: true, session_id: `mock-base-${id}`, locked_at: at } : { locked: false }
    }
    if (method === 'GET' && rawPath === '/state') return this.state()
    if (method === 'POST' && rawPath === '/deploy/wait/escalate') {
      const interruptCall = b.interrupt_call === true
      this.mockDeployWait = {
        ...this.mockDeployWait,
        user_escalated: true,
        interrupt_call: this.mockDeployWait.interrupt_call || interruptCall,
        escalates_at: null,
        rev: this.mockDeployWait.rev + 1,
      }
      return { ...this.mockDeployWait }
    }
    if (method === 'POST' && rawPath === '/deploy/wait/dismiss') {
      this.mockDeployWait = { ...this.mockDeployWait, dismissed: true, rev: this.mockDeployWait.rev + 1 }
      return { ...this.mockDeployWait }
    }
    if (method === 'GET' && rawPath === '/kind-prefs') {
      return { disabled: this.disabledKinds.map((d) => ({ ...d })) }
    }
    if (method === 'PUT' && seg[0] === 'kinds' && seg[2] === 'disabled') {
      const host = typeof b.host === 'string' ? b.host : ''
      const kind = seg[1] ?? ''
      const disabled = b.disabled === true
      const at = this.disabledKinds.findIndex((d) => d.host === host && d.kind === kind)
      if (disabled && at < 0) this.disabledKinds.push({ host, kind })
      if (!disabled && at >= 0) this.disabledKinds.splice(at, 1)
      return { host, kind, disabled }
    }
    if (rawPath === '/settings/time-zone' && (method === 'GET' || method === 'PUT')) {
      if (method === 'PUT') {
        const z = typeof b.time_zone === 'string' ? b.time_zone : ''
        if (!isValidTimeZone(z)) throw new ApiError(400, { error: 'bad_time_zone' }, 'bad time zone')
        this.timeZone = z
      }
      return { time_zone: this.timeZone, utc_offset: utcOffsetLabel(this.timeZone) }
    }
    if (method === 'GET' && rawPath === '/upstream-updates') return { items: this.upstreamItems }
    { const r = this.releaseTriage.handle(method, rawPath, q, b); if (r !== undefined) return r }
    { const r = this.serverDrafts.handle(method, rawPath, b, (t, d) => this.emit(t, d)); if (r !== undefined) return r }
    { const r = this.serverSchedules.handle(method, rawPath, b, (t, d) => this.emit(t, d)); if (r !== undefined) return r }
    if (method === 'GET' && rawPath === '/relay-requests') return mockActiveRelayRequests(q.get('from'), this.bots)
    if (method === 'GET' && rawPath === '/build-slots') return mockBuildSlots(this.buildScene, this.bots.map((x) => x.id))
    { const r = this.integrationUpdates.handle(method, rawPath, seg, b); if (r !== undefined) return r }
    { const r = this.shares.handle(method, rawPath, b); if (r !== undefined) return r }
    { const m = rawPath.match(/^\/bots\/([^/]+)\/api-usage$/); if (method === 'GET' && m) return this.apiUsage(decodeURIComponent(m[1])) }
    { const m = rawPath.match(/^\/bots\/([^/]+)\/read$/); if (method === 'POST' && m) return { bot_id: decodeURIComponent(m[1]), read_mark: { at: this.readMarkAt(b), id: typeof b.message_id === 'string' ? b.message_id : '' }, unread: 0 } }
    if (method === 'PUT' && /^\/panes\/[^/]+\/alias$/.test(rawPath)) {
      this.seedPanes()
      const pane = decodeURIComponent(rawPath.split('/')[2])
      const row = this.panes.find(p => p.pane_id === pane && p.host === (q.get('host') ?? 'local'))
      if (!row) throw new ApiError(404, { error: 'not_found' }, 'pane not found')
      row.alias = String((body as { alias?: string })?.alias ?? '').trim() || null
      this.emit('panes_changed', { host: row.host })
      return this.paneRow(row)
    }
    if (method === 'GET' && rawPath === '/panes') return { panes: q.get('unowned') === '1' ? this.unownedPanes() : this.allPanes() }
    { const m = rawPath.match(/^\/panes\/([^/]+)\/(focus|close|adopt)$/); if (method === 'POST' && m) {
        const pane = decodeURIComponent(m[1])
        if (m[2] === 'close') {
          const row = this.panes.find((p) => p.pane_id === pane)
          if (row?.kind === 'service' && q.get('confirm') !== 'true') {
            throw new ApiError(409, { error: 'conflict', reason: 'service_pane', pane: row }, 'service pane needs confirm')
          }
          this.panes = this.panes.filter((p) => p.pane_id !== pane)
          this.tracedScreens.delete(`${String(row?.host ?? 'local')}/${pane}`)
          return { closed: true }
        }
        return { ok: true, pane_id: pane }
      } }
    if (method === 'POST' && rawPath === '/order') return this.saveOrder(b)
    if (method === 'POST' && rawPath === '/fs/dirs') return this.makeDir(b)
    if (method === 'GET' && rawPath === '/fs/dirs') {
      return this.dirs(q.get('path') ?? '', q.get('host') ?? '', q.get('hidden') === '1')
    }
    if (method === 'GET' && rawPath === '/models') return this.models(q.get('kind') ?? '', q.get('host') ?? '', q.get('identity') ?? '')
    if (method === 'GET' && rawPath === '/quota') return { kinds: Object.fromEntries(Object.entries(this.quota).map(([k, v]) => [k, withQuotaFlags(v)])) }
    if (method === 'GET' && rawPath === '/mem') return this.mem()
    if (method === 'GET' && rawPath === '/hosts/lost-bots') return this.lostBots()
    if (method === 'GET' && rawPath === '/mem/processes') return this.memProcesses(q.get('host') ?? 'local')
    if (method === 'POST' && rawPath === '/mem/processes/kill') return this.killMemProcess(b)
    if (method === 'GET' && rawPath === '/mem/processes/pane') return this.memPane(q.get('host') ?? 'local', q.get('pane_id') ?? '')
    if (method === 'POST' && seg[0] === 'hosts' && seg[2] === 'tools' && seg[3] === 'install') return this.installTool(seg[1], b)
    if (method === 'POST' && seg[0] === 'hosts' && seg[2] === 'cli-update' && seg.length === 3) return this.cliUpdate(decodeURIComponent(seg[1]), b)
    if (method === 'POST' && seg[0] === 'update-chain' && seg.length === 1) return this.updateChain(Array.isArray(b.installs) ? (b.installs as Rec[]) : [])
    if (method === 'POST' && seg[0] === 'hosts' && seg[2] === 'herdr-update' && seg.length === 3) return this.herdrUpdate.start(decodeURIComponent(seg[1]), b)
    if (rawPath === '/settings/external-access' && (method === 'GET' || method === 'PUT')) {
      if (method === 'PUT') this.externalAccess = b.enabled === true
      return { enabled: this.externalAccess, available: this.externalAccess, urls: this.externalAccess ? ['http://192.168.1.42:7788', 'http://100.85.42.11:7788'] : [] }
    }
    if (method === 'GET' && rawPath === '/settings/auto-update') return { ...this.autoUpdate }
    if (method === 'PUT' && rawPath === '/settings/auto-update') {
      for (const k of ['claude', 'codex', 'agy', 'grok'] as const) if (typeof b[k] === 'boolean') this.autoUpdate[k] = b[k]
      return { ...this.autoUpdate }
    }
    if (rawPath === '/settings/dangerous-rm') {
      if (method === 'PUT' && typeof b.auto_approve === 'boolean') this.dangerousRmAuto = b.auto_approve
      return { auto_approve: this.dangerousRmAuto }
    }
    if (method === 'GET' && rawPath === '/settings/turbo') return this.turbo.settings()
    if (method === 'PUT' && rawPath === '/settings/turbo') {
      const out = this.turbo.update(b)
      for (const bot of this.bots) if (this.activeRun(bot.id)) this.emitBotStatus(bot.id)
      return out
    }
    if (method === 'GET' && rawPath === '/codex/stop-hook') return { enabled: true, entries: this.stopHooks }
    if (method === 'POST' && rawPath === '/codex/stop-hook/trust') {
      const row = this.stopHooks.find((e) => e.host === b.host && e.identity === (b.identity ?? null))
      if (!row) throw new ApiError(404, { error: 'not_found' }, 'codex identity not found')
      row.status = 'trusted'
      row.kill_guard = 'trusted'
      return row
    }
    if (method === 'POST' && seg[0] === 'hosts' && seg[2] === 'tools' && seg[3] === 'refresh') return this.refreshTools(seg[1])
    if (method === 'GET' && seg[0] === 'hosts' && seg[2] === 'identities' && seg[3] === 'sync-plan' && seg.length === 4) return this.identitySyncPlan(decodeURIComponent(seg[1]))
    if (method === 'POST' && seg[0] === 'hosts' && seg[2] === 'identities' && seg[3] === 'sync' && seg.length === 4) {
      return this.identitySync(decodeURIComponent(seg[1]), Array.isArray(b.names) ? b.names.map(String) : [], b.dry_run === true)
    }
    if (method === 'POST' && seg[0] === 'hosts' && seg[2] === 'identities' && seg[4] === 'login') return this.loginIdentity(seg[1], decodeURIComponent(seg[3]))
    if (method === 'DELETE' && seg[0] === 'hosts' && seg[2] === 'shell-identities' && seg.length === 4) {
      return this.deleteShellIdentity(decodeURIComponent(seg[1]), decodeURIComponent(seg[3]), q.get('kind') ?? '')
    }
    if (method === 'POST' && seg[0] === 'hosts' && seg[2] === 'agy' && seg[3] === 'logout' && seg.length === 4) return this.logoutAgy(decodeURIComponent(seg[1]))
    if (method === 'POST' && seg[0] === 'hosts' && seg[2] === 'identities' && seg[4] === 'recheck') return { logged_in: null }
    if (method === 'POST' && seg[0] === 'hosts' && seg[2] === 'kinds' && seg[4] === 'logout' && seg.length === 5) return this.logoutKindDefault(decodeURIComponent(seg[1]), decodeURIComponent(seg[3]))
    if (method === 'POST' && seg[0] === 'hosts' && seg[2] === 'kinds' && seg[4] === 'prelogin-update' && seg.length === 5) return this.preloginUpdate(decodeURIComponent(seg[1]), decodeURIComponent(seg[3]))
    if (method === 'POST' && seg[0] === 'hosts' && seg[2] === 'agy' && seg[3] === 'install' && seg.length === 4) return this.installAgy(decodeURIComponent(seg[1]))
    if (method === 'POST' && seg[0] === 'hosts' && seg[2] === 'identities' && seg[4] === 'logout') return this.logoutIdentity(seg[1], decodeURIComponent(seg[3]))
    if (method === 'DELETE' && seg[0] === 'bots' && seg[2] === 'outbox' && seg[3] === 'file' && seg.length === 4) {
      const id = decodeURIComponent(seg[1])
      const name = q.get('path')
      if (!name || !this.outbox(id).files.some((file) => file.name === name)) {
        throw new ApiError(404, { error: 'not_found', reason: 'outbox_file_gone' }, 'File is already gone')
      }
      let deleted = this.outboxDeleted.get(id)
      if (!deleted) this.outboxDeleted.set(id, deleted = new Set())
      deleted.add(name)
      return undefined
    }
    if (method === 'POST' && seg[0] === 'bots' && seg[2] === 'outbox' && seg[3] === 'ticket' && seg.length === 4) {
      const name = typeof body === 'object' && body !== null && 'name' in body ? String(body.name) : ''
      return { url: await this.blobUrl(`/bots/${seg[1]}/outbox/file?path=${encodeURIComponent(name)}`) }
    }
    if (method === 'POST' && seg[0] === 'bots' && seg[2] === 'outbox' && seg[3] === 'file-page' && seg.length === 4) {
      const name = typeof body === 'object' && body !== null && 'name' in body ? String(body.name) : ''
      return { url: await this.blobUrl(`/bots/${seg[1]}/outbox/file?path=${encodeURIComponent(name)}`) }
    }
    if (method === 'GET' && seg[0] === 'bots' && seg[2] === 'outbox' && seg.length === 3) {
      return this.outbox(decodeURIComponent(seg[1]))
    }
    if (method === 'GET' && seg[0] === 'bots' && seg[2] === 'outbox' && seg[3] === 'expired' && seg.length === 4) {
      return this.outboxExpired(decodeURIComponent(seg[1]))
    }
    if (method === 'POST' && seg[0] === 'bots' && seg[2] === 'outbox' && seg[3] === 'expired' && seg[4] === 'restore' && seg.length === 5) {
      return this.restoreOutboxExpired(decodeURIComponent(seg[1]), String(b.name ?? ''))
    }
    if (method === 'GET' && seg[0] === 'identity-prefs') return { disabled: this.disabledIdentities, agy_kickstart_disabled: [] }
    if (method === 'PUT' && seg[0] === 'identities' && seg[2] === 'disabled') {
      return this.setIdentityDisabled(decodeURIComponent(seg[1]), String(b.kind ?? ''), Boolean(b.disabled), String(b.host ?? 'local'))
    }
    if (method === 'PUT' && seg[0] === 'identities' && seg[2] === 'agy-kickstart') {
      return { host: String(b.host ?? 'local'), identity: decodeURIComponent(seg[1]), enabled: Boolean(b.enabled) }
    }
    if (seg[0] === 'hosts' && seg[2] === 'gh' && method === 'GET' && seg.length === 3) return this.ghStatus(seg[1])
    if (seg[0] === 'hosts' && seg[2] === 'gh' && seg[3] === 'login' && method === 'POST') return this.ghLogin(seg[1], b)
    if (seg[0] === 'hosts' && seg[2] === 'gh' && seg[3] === 'cancel' && method === 'POST') return this.ghCancel(seg[1])
    if (seg[0] === 'hosts' && seg[2] === 'shells') {
      const host = decodeURIComponent(seg[1])
      const pane = seg[3] ? decodeURIComponent(seg[3]) : ''
      if (method === 'GET' && seg[4] === 'login' && seg.length === 5) return this.loginStatus(host, pane)
      if (method === 'POST' && seg[4] === 'login' && seg[5] === 'code') return this.loginCode(host, pane, String(b.code ?? ''))
      if (method === 'POST' && !pane) return this.openShell(host, String(b.cwd ?? ''))
      if (method === 'GET' && !pane) return { host, shells: this.shellsOf(host), max: 8 }
      if (method === 'DELETE' && pane && seg.length === 4) return this.closeShell(host, pane)
      if (method === 'GET' && seg[4] === 'terminal') {
        return this.shellTerminal(host, pane, q.get('source') ?? 'visible', Number(q.get('lines') ?? 200))
      }
      const echo = (r: unknown) => (q.get('echo') === 'ansi' ? { terminal: this.shellTerminal(host, pane, 'visible', 200) } : r)
      if (method === 'POST' && seg[4] === 'text') return echo(this.shellText(host, pane, String(b.text ?? ''), b.enter !== false))
      if (method === 'POST' && seg[4] === 'keys') return echo(this.shellKeys(host, pane, b.keys))
    }

    if (method === 'POST' && rawPath === '/identities') return this.addIdentity(b)
    if (seg[0] === 'identities' && seg.length === 2 && method === 'DELETE') return this.deleteIdentity(decodeURIComponent(seg[1]))
    if (method === 'POST' && rawPath === '/hosts') return this.addHost(b)
    if (seg[0] === 'hosts' && seg.length === 2 && method === 'DELETE') return this.deleteHost(seg[1])
    if (seg[0] === 'hosts' && seg[2] === 'reconnect' && method === 'POST') return this.reconnectHost(seg[1])

    if (method === 'POST' && rawPath === '/projects') return this.addProject(b)
    if (method === 'DELETE' && seg[0] === 'projects' && seg.length === 2) return this.deleteProject(seg[1])
    if (method === 'PATCH' && seg[0] === 'projects' && seg.length === 2) return this.patchProject(seg[1], b)
    if (method === 'PUT' && seg[0] === 'projects' && seg[2] === 'work-mode') return this.setWorkMode(seg[1], b)
    if (method === 'POST' && seg[0] === 'projects' && seg[2] === 'bots') return this.addBot(seg[1], b)
    if (method === 'GET' && seg[0] === 'projects' && seg[2] === 'submodules') return { project_id: seg[1], submodules: [] }
    if (method === 'GET' && seg[0] === 'projects' && seg[2] === 'issues') return this.issues(seg[1], seg[3], q)
    if (method === 'GET' && seg[0] === 'projects' && seg[2] === 'deleted-bots' && seg.length === 3) {
      return { bots: this.deletedBots.filter((d) => d.bot.project_id === seg[1] && d.bot.managed_by === 'user' && !d.bot.parent_bot_id).map((d) => ({ id: d.bot.id, name: d.bot.name, kind: d.bot.kind, model: d.bot.model, deleted_at: d.deleted_at })) }
    }
    if (method === 'GET' && seg[0] === 'projects' && seg[2] === 'lineage' && seg[3] === 'stats') return this.lineageStats(seg[1])
    if (method === 'GET' && seg[0] === 'projects' && seg[2] === 'lineage') return { project_id: seg[1], sessions: [] }

    if (seg[0] === 'bots' && seg[1] === 'update-restart' && seg.length === 2) {
      const ids: string[] = Array.isArray(b?.bot_ids) ? b.bot_ids.filter((v: unknown): v is string => typeof v === 'string') : []
      if (method === 'POST') this.updateRestart = [...new Set([...this.updateRestart, ...ids])]
      if (method === 'DELETE') this.updateRestart = ids.length === 0 ? [] : this.updateRestart.filter((x) => !ids.includes(x))
      return { bot_ids: this.updateRestart }
    }
    if (method === 'POST' && seg[0] === 'bots' && seg[1] === 'restart-idle' && seg.length === 2) {
      return this.restartIdle()
    }

    if (method === 'POST' && seg[0] === 'bots' && seg[2] === 'restore' && seg.length === 3) return this.restoreBot(seg[1])

    if (seg[0] === 'bots' && seg.length >= 2) {
      const botId = seg[1]
      const action = seg[2]
      if (method === 'PATCH' && !action) return this.patchBot(botId, b)
      if (method === 'DELETE' && !action) return this.deleteBot(botId)
      if (method === 'GET' && action === 'messages') return this.messagesOf(botId, q)
      if (method === 'POST' && action === 'keep-warm' && seg[3] === 'skip' && seg.length === 4) return this.setKeepWarmSkip(botId, b)
      if (action === 'preview' && seg[3] === 'ticket' && seg.length === 4 && method === 'POST') return this.previewTicket(botId)
      if (action === 'preview' && seg.length === 3) {
        if (method === 'GET') return this.previewOf(botId)
        if (method === 'POST') return this.startPreview(botId, b)
        if (method === 'DELETE') return this.stopPreview(botId)
      }
      if (method === 'GET' && action === 'terminal') {
        return this.terminal(botId, q.get('source') ?? 'visible', Number(q.get('lines') ?? 40), q.get('format') === 'ansi')
      }
      if (method === 'GET' && action === 'composer-draft') return { ...this.composerDrafts.snapshot(botId), run_id: this.activeRun(botId)?.id ?? null }
      if (method === 'GET' && action === 'pending-question') return this.pendingQuestion(botId)
      if (method === 'POST') {
        if (seg.length === 3 && ['start', 'stop', 'restart', 'recheck-status', 'keys', 'text', 'interrupt', 'login', 'abort'].includes(action)) this.refuseHandedOff(botId)
        if ((action === 'start' || action === 'restart') && seg.length === 3) {
          const parent = this.bots.find((x) => x.id === botId)?.parent_bot_id
          if (parent) {
            throw new ApiError(
              409,
              {
                error: 'conflict',
                reason: 'child_restart_forbidden',
                bot_id: botId,
                parent_bot_id: parent,
                message: '子 agent 一律由父 bot 用 herdr 重開；被軟刪的先 POST /api/bots/{id}/restore（§10.4a）',
              },
              'child_restart_forbidden',
            )
          }
        }
        const restartRun = action === 'restart' ? q.get('expected_run_id') : null
        if (restartRun && this.activeRun(botId)?.id !== restartRun) {
          throw new ApiError(409, { reason: 'restart_run_changed' }, 'conflict')
        }
        const hasSession = restartRun ? !!this.activeRun(botId)?.native_session_id
          : this.runs.some((r) => r.bot_id === botId && r.native_session_id)
        if ((action === 'start' || action === 'restart') && q.get('resume') === 'native' && !hasSession) {
          throw new ApiError(
            409,
            { error: 'conflict', reason: 'cannot_resume', resumed: false, resume_reason: 'no_session_id', bot_id: botId },
            'cannot_resume',
          )
        }
        if (action === 'start') {
          const r = this.start(botId)
          this.flushWaiting(botId)
          return r
        }
        if (action === 'stop') return this.stop(botId)
        if (action === 'restart') {
          const result = this.restart(botId)
          return restartRun ? { ...result, resumed: true } : result
        }
        if (action === 'recheck-status' && seg.length === 3) return this.recheckStatus(botId)
        if (action === 'rewind') return this.rewind(botId, b)
        if (action === 'fork') return this.fork(botId, b)
        if (action === 'promote') return this.promote(botId, b)
        if (action === 'interrupt') return this.interrupt(botId, b)
    if (action === 'abort') return this.abort(botId, q.get('expected_run_id'), q.get('expected_turn_id'))
        if (action === 'login') return this.login(botId)
        if (action === 'prompt') return this.prompt(botId, b)
        if (action === 'suggestion' && seg[3] === 'accept') return this.acceptSuggestion(botId, b)
        if (action === 'keys') return this.keys(botId, b)
        if (action === 'text') return this.text(botId, b)
        if (action === 'pane' && seg[3] === 'move-to-tab') return this.movePaneToTab(botId)
      }
    }

    if (method === 'POST' && seg[0] === 'turns' && seg[2] === 'abandon') return this.abandon(seg[1])
    if (method === 'POST' && seg[0] === 'turns' && seg[2] === 'withdraw') return this.withdraw(seg[1])
    if (method === 'POST' && seg[0] === 'turns' && seg[2] === 'send-now') return this.sendTurnNow(seg[1], b)

    throw new ApiError(404, { reason: `mock: no route for ${method} ${rawPath}` }, 'not found')
  }

  private issues(projectId: string, number: string | undefined, q: URLSearchParams) {
    const p = this.projects.find((x) => x.id === projectId)
    if (!p) throw new ApiError(404, { error: 'not_found', what: 'project' }, 'not found')
    if (!p.github) throw new ApiError(400, { error: 'bad_request', message: 'project has no GitHub remote' }, 'bad request')
    const list: Rec[] = issues().map((i) => ({ ...i, url: `${p.github?.url}/issues/${String(i.number)}` }))
    if (number) {
      const one = list.find((i) => String(i.number) === number)
      if (!one) throw new ApiError(404, { error: 'not_found', what: 'issue' }, 'not found')
      return { issue: one }
    }
    const query = (q.get('q') ?? '').trim().toLowerCase()
    if (query === 'gh-error') {
      throw new ApiError(502, { error: 'upstream', message: 'gh: To get started with GitHub CLI, please run: gh auth login' }, 'upstream')
    }
    const state = q.get('state') ?? 'open'
    const limit = Number(q.get('limit') ?? 30) || 30
    return {
      project_id: projectId,
      github: p.github,
      issues: list
        .filter((i) => (state === 'all' ? true : i.state === state))
        .filter((i) => !query || `#${String(i.number)} ${String(i.title)}`.toLowerCase().includes(query))
        .slice(0, limit)
        .map((i) => ({ ...i, body: undefined, body_excerpt: String(i.body).split('\n')[0].slice(0, 120) })),
    }
  }

  private models(kind: string, host: string, identity: string) {
    if (!BOT_KINDS.includes(kind as BotKind) && kind !== 'claude-api' && kind !== 'openai-api') {
      throw new ApiError(400, { error: 'bad_request', message: 'kind must be claude, codex or grok' }, 'bad request')
    }
    const remote = host && host !== 'local' ? this.host(host) : null
    if (remote && !remote.connected) {
      throw new ApiError(502, { error: 'upstream', message: `主機 ${remote.name} 未連線` }, 'upstream')
    }
    const list = kind === 'claude' ? claudeModelsForIdentity(identity) : models()[kind as BotKind]
    return { kind, host: remote?.name ?? 'local', models: list }
  }

  private static readonly INSTALL_CMD: Record<string, string> = {
    claude: 'curl -fsSL https://claude.ai/install.sh | bash',
    codex: 'npm i -g @openai/codex',
    grok: 'curl -fsSL https://x.ai/cli/install.sh | bash',
  }

  private installFail = new Map<string, 'error' | 'timeout' | 'superseded'>()
  setInstallFail(kind: string, mode: 'error' | 'timeout' | 'superseded' | null) {
    if (mode) this.installFail.set(kind, mode)
    else this.installFail.delete(kind)
  }

  private installToolInShell(host: string, kind: BotKind, install_id: string) {
    const shell = this.openShell(host, '')
    const pane = this.shell(host, shell.pane_id)
    const cmd = MockTransport.INSTALL_CMD[kind]
    pane.lines.push(`${pane.cwd.split('/').pop() ?? '~'} % ${cmd}`, `Downloading ${kind}…`)
    const remote = host !== 'local' ? this.host(host) : null
    const tools = remote ? remote.tools : this.localTools
    const fail = this.installFail.get(kind)
    later(() => {
      if (fail) {
        pane.lines.push(fail === 'timeout' ? `curl: (28) Operation timed out` : `curl: (6) Could not resolve host`, '')
        this.emit('tool_install_done', { host, kind, install_id, outcome: fail === 'timeout' ? 'timeout' : fail === 'superseded' ? 'superseded' : 'failed', installed: false, pane_id: fail === 'superseded' ? '' : shell.pane_id, pane_kept: fail !== 'superseded', timed_out: fail === 'timeout' })
        return
      }
      pane.lines.push(`✔ ${kind} 1.0.13 installed to /usr/local/bin/${kind}`, '')
      ;(tools as Record<string, MockTool>)[kind] = { installed: true, path: `/usr/local/bin/${kind}`, version: '1.0.13', logged_in: false }
      this.emit('host_changed', { name: host, connected: true, error: null, tools })
      this.shells.delete(`${host}/${shell.pane_id}`)
      this.emit('tool_install_done', { host, kind, install_id, outcome: 'installed', installed: true, pane_id: shell.pane_id, pane_kept: false, timed_out: false })
    }, 2500)
    return { pane_id: shell.pane_id, cwd: shell.cwd, mode: 'shell', install_id }
  }

  private finishCliLogin(host: string, kind: BotKind) {
    const remote = host !== 'local' ? this.host(host) : null
    const tools = remote ? remote.tools : this.localTools
    ;(tools as Record<string, MockTool>)[kind] = { ...(tools as Record<string, MockTool>)[kind], logged_in: true }
    this.emit('host_changed', { name: host, connected: true, error: null, tools })
  }

  freshStart() {
    this.runs.length = 0
    this.turns.length = 0
    this.messages.length = 0
    this.bots.length = 0
    this.projects.length = 0
    for (const k of BOT_KINDS) if (k !== 'muse-claude') this.localTools[k] = { installed: false, path: null, version: null, logged_in: null }
    for (const k of Object.keys(this.localIdentityStatus)) delete this.localIdentityStatus[k]
    this.emit('host_changed', { name: 'local', connected: true, error: null, tools: this.localTools, identities: this.localIdentityStatus })
    this.forceResync()
  }

  private platform = 'linux'
  private localHerdrRow = { server_version: '0.9.1' as string | null, protocol: 22, protocol_supported: true, cli_version: '0.9.1' as string | null, mismatch: false }

  windowsDemo(herdr: string | null = null, connected = false) {
    this.freshStart()
    this.platform = 'windows'
    this.connected = connected
    this.localHerdrRow = { ...this.localHerdrRow, server_version: connected ? herdr : null, cli_version: herdr }
    this.forceResync()
  }

  windowsFirstOpen() {
    this.windowsDemo()
    this.localTools.claude = { installed: true, path: 'C:\\bin\\claude.exe', version: '2.1.329 (Claude Code)', logged_in: true }
    this.localTools.codex = { installed: true, path: 'C:\\bin\\codex.exe', version: 'codex-cli 0.144.4', logged_in: true }
    this.localTools.agy = { installed: true, path: 'C:\\bin\\agy.exe', version: '1.5.22', logged_in: null }
    this.identities.length = 0
    const codex = this.quota.codex
    for (const k of Object.keys(this.quota)) delete this.quota[k]
    Object.assign(this.quota, { claude: null, codex: codex ? { ...codex, five_hour: null } : null, grok: null, agy: null })
    this.forceResync()
  }

  private installTool(hostName: string, b: Rec) {
    const kind = String(b.kind ?? '')
    if (!BOT_KINDS.includes(kind as BotKind)) {
      throw new ApiError(400, { error: 'bad_request', message: 'kind must be claude, codex or grok' }, 'bad request')
    }
    const remote = hostName && hostName !== 'local' ? this.host(hostName) : null
    if (b.via_bot_id === undefined || b.via_bot_id === null) return this.installToolInShell(hostName || 'local', kind as BotKind, typeof b.install_id === 'string' ? b.install_id : crypto.randomUUID())
    const botId = String(b.via_bot_id ?? '')
    const bot = this.bots.find((x) => x.id === botId)
    const project = bot ? this.projects.find((p) => p.id === bot.project_id) : undefined
    if (!bot || !project || project.host !== (remote?.name ?? 'local')) {
      throw new ApiError(404, { error: 'not_found', what: 'via_bot_id (on that host)' }, 'not found')
    }
    if (!this.activeRun(botId)) {
      throw new ApiError(409, { error: 'conflict', reason: 'via bot is not running' }, 'conflict')
    }
    const text =
      `請在這台主機安裝並登入 ${kind} CLI：\n` +
      `1. 安裝（brew / npm / 官方安裝腳本擇一）\n2. 執行 \`${kind} login\` 完成登入（會顯示 URL，請貼給我）\n3. 回報 \`${kind} --version\``
    const reply =
      `已安裝 ${kind}（mock）。\n\n` +
      '```\n' + `$ ${kind} --version\n${kind} 1.0.13\n` + '```\n\n' +
      `登入請開啟 https://example.invalid/login?device=MOCK-${kind.toUpperCase()}`
    const res = this.prompt(botId, { text, client_request_id: ulid('cr') }, null, reply)
    const tools = remote ? remote.tools : this.localTools
    later(() => {
      ;(tools as Record<string, MockTool>)[kind] = { installed: true, path: `/usr/local/bin/${kind}`, version: '1.0.13', logged_in: true }
      this.emit('host_changed', { name: remote?.name ?? 'local', connected: true, error: null, tools })
    }, 3500)
    return { turn_id: res.turn_id }
  }

  private memPane(host: string, paneId: string) {
    const lines = [
      `$ claude --dangerously-skip-permissions`,
      '',
      '> 幫我看一下 web/src/store/store.ts 的 refreshState 為什麼會清掉草稿',
      '',
      '⏺ 我看了 store.ts，refreshState 會整批換掉 bots slice……',
      '',
      '╭──────────────────────────────────────────────╮',
      '│ >                                            │',
      '╰──────────────────────────────────────────────╯',
      `  ${host} · ${paneId}`,
    ]
    return { host, pane_id: paneId, source: 'visible', text: lines.join('\n'), revision: 3, truncated: false, columns: 120, rows: 40 }
  }

  private memProcesses(host: string) {
    const live = this.bots.filter((x) => this.activeRun(x.id)).slice(0, 2)
    const mb = (n: number) => n * 1024 * 1024
    const rows = [
      ...live.map((b, i) => ({
        pid: 59400 + i,
        ppid: 37845,
        rss_bytes: mb(390 - i * 40),
        exe: b.kind,
        argv: `${b.kind} --dangerously-skip-permissions`,
        pane_id: `w168:p${i + 1}`,
        socket_path: '/Users/me/.config/herdr/sessions/agents-manager/herdr.sock',
        bot_id: b.id,
        bot_name: b.name,
        project_id: b.project_id,
        owner: 'bot',
        subtree_bytes: mb(398 - i * 40),
        children: 2,
      })),
      {
        pid: 51987,
        ppid: 37845,
        rss_bytes: mb(234),
        exe: 'claude',
        argv: 'claude --dangerously-skip-permissions',
        pane_id: 'wM:pB',
        socket_path: '/Users/me/.config/herdr/herdr.sock',
        bot_id: null,
        bot_name: null,
        project_id: null,
        owner: 'pane',
        subtree_bytes: mb(234),
        children: 0,
      },
      {
        pid: 1635,
        ppid: 37845,
        rss_bytes: mb(191),
        exe: 'claude',
        argv: 'claude --resume ed714d36-ba9e-4d0f-8e8d-d0bd206329d9',
        pane_id: 'wH:pC',
        bot_id: null,
        bot_name: null,
        project_id: null,
        owner: 'pane',
        subtree_bytes: mb(203),
        children: 3,
      },
      {
        pid: 88450,
        ppid: 88031,
        rss_bytes: mb(23),
        exe: 'node',
        argv: 'node scripts/dev-proxy.mjs',
        pane_id: null,
        bot_id: null,
        bot_name: null,
        project_id: null,
        owner: 'unknown',
        subtree_bytes: mb(23),
        children: 0,
      },
    ].sort((a, b2) => b2.subtree_bytes - a.subtree_bytes)
    return { host, sampled_at: new Date().toISOString(), processes: rows }
  }

  private killMemProcess(b: Rec) {
    const host = typeof b.host === 'string' ? b.host : 'local'
    const pid = typeof b.pid === 'number' ? b.pid : -1
    const row = this.memProcesses(host).processes.find((p) => p.pid === pid)
    if (!row) throw new ApiError(400, { error: 'bad_request', message: `pid ${pid} 不在 ${host} 的 herdr 樹裡` }, 'bad request')
    if (row.owner === 'bot') {
      throw new ApiError(
        409,
        { error: 'conflict', reason: 'bot_process', message: '這是 AG Man 的 bot，請用停止 bot' },
        'conflict',
      )
    }
    this.emit('mem_updated', this.mem())
    return { host, pid, signal: typeof b.signal === 'string' ? b.signal : 'TERM', exe: row.exe, freed_bytes: row.subtree_bytes }
  }

  private panes: Array<Record<string, unknown>> = []

  private seedPanes() {
    if (this.panes.length > 0) return
    const bot = this.bots[0]
    const pid = this.projects[0]?.id ?? null
    const ago = (m: number) => new Date(Date.now() - m * 60000).toISOString()
    const row = (over: Record<string, unknown>) => ({
      host: 'local', workspace_id: 'w168', tab_id: 'w168:t39', cwd: '/Users/me/project/agents-manager',
      kind: 'shell', owned_by: 'user', owner_bot_id: null, project_id: pid, purpose: null, foreground: null,
      listen_ports: [], last_output_at: ago(5), first_seen: ago(600), last_seen: ago(0), gc_optin: false, ...over,
    })
    this.panes = [
      row({ pane_id: 'w168:p62', kind: 'service', owned_by: 'bot', owner_bot_id: bot?.id ?? null, purpose: 'dev-server',
        foreground: 'node next dev --port 3010', listen_ports: [3010], last_output_at: ago(1), first_seen: ago(180) }),
      row({ pane_id: 'w168:p63', kind: 'service', foreground: 'vim notes.md', last_output_at: ago(2), first_seen: ago(90) }),
      row({ pane_id: 'w1HJ:p4W', workspace_id: 'w1HJ', tab_id: 'w1HJ:t2K', cwd: '/Users/me/project/agents-manager/web',
        last_output_at: ago(420) }),
      row({ pane_id: 'w9:p1', workspace_id: 'w9', tab_id: 'w9:t1', cwd: '/Users/me', owned_by: 'none', project_id: null,
        first_seen: ago(3000) }),
      row({ pane_id: 'w9:p7', workspace_id: 'w9', tab_id: 'w9:t7', cwd: '/tmp', owned_by: 'none', project_id: null,
        last_output_at: ago(400), first_seen: ago(500) }),
    ]
  }

  private paneRow(p: Record<string, unknown>): Record<string, unknown> {
    return { ...p, read_only: Array.isArray(p.listen_ports) && p.listen_ports.length > 0 }
  }

  private allPanes() {
    this.seedPanes()
    return this.panes.map((p) => this.paneRow(p))
  }

  private unownedPanes() {
    const rows = this.allPanes().filter((p) => p.project_id === null)
    const scratch = rows.filter((p) => p.kind === 'shell').sort((a, b) => String(a.first_seen).localeCompare(String(b.first_seen)))[0]
    return rows.map((p) => ({ ...p, scratch: p === scratch }))
  }

  private mem() {
    const HERDR = 48 * 1024 * 1024
    const PER_BOT: Record<string, number> = { claude: 820, codex: 640, grok: 410 }
    const hosts = [{ name: 'local' as string, connected: true }, ...this.hosts.map((h) => ({ name: h.name, connected: h.connected }))]
    const rows = hosts.map((h) => {
      if (!h.connected) {
        return { host: h.name, herdr_bytes: 0, agents_bytes: 0, total_bytes: 0, processes: 0, error: '未連線' }
      }
      const pids = new Set(this.projects.filter((p) => p.host === h.name).map((p) => p.id))
      const live = this.bots.filter((b) => pids.has(b.project_id) && this.activeRun(b.id))
      const agents = live.reduce((n, b) => n + (PER_BOT[b.kind] ?? 500) * 1024 * 1024, 0)
      const processes = live.length === 0 ? 1 : 1 + live.length * 2
      return {
        host: h.name,
        herdr_bytes: HERDR,
        agents_bytes: agents,
        total_bytes: HERDR + agents,
        processes,
        error: null,
        browsers:
          h.name === 'local'
            ? [
                { name: 'Chrome', tabs: 34, bytes: 3.2 * 1024 ** 3, processes: 41 },
                { name: 'ego', tabs: 6, bytes: 700 * 1024 ** 2, processes: 9 },
              ]
            : [],
        machine:
          h.name === 'local'
            ? { total_bytes: 16 * 1024 ** 3, available_bytes: 5.5 * 1024 ** 3, cpu_pct: 23 }
            : { total_bytes: 32 * 1024 ** 3, available_bytes: 3 * 1024 ** 3, cpu_pct: 41 },
      }
    })
    return {
      total_bytes: rows.reduce((n, r) => n + r.total_bytes, 0),
      herdr_bytes: rows.reduce((n, r) => n + r.herdr_bytes, 0),
      agents_bytes: rows.reduce((n, r) => n + r.agents_bytes, 0),
      processes: rows.reduce((n, r) => n + r.processes, 0),
      hosts: rows,
      projects: this.projects
        .map((p) => {
          const live = this.bots.filter((b) => b.project_id === p.id && this.activeRun(b.id))
          return { project_id: p.id, host: p.host, panes: live.length, bytes: live.reduce((n, b) => n + (PER_BOT[b.kind] ?? 500) * 1024 * 1024, 0) }
        })
        .filter((r) => r.panes > 0),
    }
  }

  private madeDirs = new Map<string, string[]>()

  private makeDir(b: Record<string, unknown>) {
    const host = String(b.host ?? '')
    const name = String(b.name ?? '').trim()
    // eslint-disable-next-line no-control-regex
    if (!name || name === '.' || name === '..' || name.includes('/') || /[\u0000-\u001f\u007f]/.test(name)) {
      throw new ApiError(400, { error: 'bad_request', message: `folder name is not a single plain name: ${JSON.stringify(name)}` }, 'bad request')
    }
    const listing = this.dirs(String(b.parent ?? ''), host, true)
    const parent = listing.path
    if (/\/\.(ssh|gnupg|aws|kube|codex|grok|claude(-[^/]*)?)(\/|$)/.test(`${parent === '/' ? '' : parent}/${name}`)) {
      throw new ApiError(403, { error: 'forbidden', reason: 'directory_not_browsable' }, 'forbidden')
    }
    if (listing.entries.some((e) => e.name === name)) {
      throw new ApiError(409, { error: 'conflict', reason: 'already_exists', name, parent, message: `\`${name}\` already exists in ${parent}; pick another name or choose that folder` }, 'conflict')
    }
    this.madeDirs.set(parent, [...(this.madeDirs.get(parent) ?? []), name])
    const path = parent === '/' ? `/${name}` : `${parent}/${name}`
    return { path, name, parent }
  }

  private dirs(path: string, host: string, hidden = false) {
    const remote = host && host !== 'local' ? this.host(host) : null
    if (remote && !remote.connected) {
      throw new ApiError(502, { error: 'upstream', message: `主機 ${remote.name} 未連線：${remote.error ?? 'ssh 中斷'}` }, 'upstream')
    }
    const user = remote ? (remote.ssh.split('@')[0] || remote.name) : 'me'
    const home = `/Users/${user}`
    const tree: Record<string, string[]> = remote
      ? {
          '/': ['Users', 'opt', 'tmp'],
          '/Users': [user],
          [home]: ['work', 'src', 'Documents', '.config'],
          [`${home}/.config`]: [],
          [`${home}/work`]: ['api-server', 'web-client', 'scratch'],
          [`${home}/work/api-server`]: ['crates'],
          [`${home}/src`]: ['herdr'],
          [`${home}/Documents`]: [],
        }
      : {
          '/': ['Users', 'opt', 'tmp'],
          '/Users': ['me'],
          '/Users/me': ['project', 'Documents', 'Downloads', '.claude', '.config'],
          '/Users/me/.claude': ['projects'],
          '/Users/me/.config': [],
          '/Users/me/project': ['foo', 'bar', 'agents-manager'],
          '/Users/me/project/foo': ['src'],
          '/Users/me/Documents': [],
          '/Users/me/Downloads': Array.from({ length: 24 }, (_, i) => `dl-${String(i + 1).padStart(2, '0')}`),
        }
    const gitDirs = remote
      ? new Set([`${home}/work/api-server`, `${home}/work/web-client`, `${home}/src/herdr`])
      : new Set(['/Users/me/project/foo', '/Users/me/project/agents-manager'])
    const cur = path && (path in tree || this.madeDirs.has(path) || path.startsWith(`${home}/`)) ? path : home
    const kids = [...(tree[cur] ?? []), ...(this.madeDirs.get(cur) ?? [])].filter((n) => hidden || !n.startsWith('.'))
    const parent = cur === '/' ? null : cur.slice(0, cur.lastIndexOf('/')) || '/'
    return {
      path: cur,
      parent,
      home,
      entries: kids.map((name) => {
        const full = cur === '/' ? `/${name}` : `${cur}/${name}`
        return { name, path: full, git: gitDirs.has(full) }
      }),
    }
  }

  private addIdentity(b: Rec) {
    const name = String(b.name ?? '').trim()
    if (!/^[a-z][a-z0-9_-]{0,31}$/.test(name)) {
      throw new ApiError(400, { error: 'bad_request', message: 'name 必須符合 [a-z][a-z0-9_-]{0,31}' }, 'bad request')
    }
    if (this.identities.some((x) => x.name === name)) {
      throw new ApiError(409, { error: 'conflict', reason: `identity 已存在：${name}` }, 'conflict')
    }
    const env: Record<string, string> = {}
    if (b.env && typeof b.env === 'object') for (const [k, v] of Object.entries(b.env as Rec)) env[k] = String(v)
    this.identities.push({
      name,
      kind: toKind(b.kind),
      env,
      args: Array.isArray(b.args) ? b.args.map(String) : [],
    })
    this.localIdentityStatus[name] = { name, kind: toKind(b.kind), logged_in: null, source: 'config' }
    for (const h of this.hosts) h.identities[name] = { name, kind: toKind(b.kind), logged_in: null, source: 'config' }
    this.emit('identities_changed', {})
    return {}
  }

  private deleteIdentity(name: string) {
    const used = this.bots.filter((x) => x.identity === name)
    if (used.length > 0) {
      throw new ApiError(409, { error: 'conflict', reason: `仍有 ${used.length} 個 Bot 使用身份 ${name}` }, 'conflict')
    }
    this.identities = this.identities.filter((x) => x.name !== name)
    delete this.localIdentityStatus[name]
    for (const h of this.hosts) delete h.identities[name]
    this.emit('identities_changed', {})
    return {}
  }

  private identitySyncSources(): { name: string; kind: BotKind; source: 'shell' | 'config'; env: Record<string, string>; alias_line: string | null }[] {
    const config = this.identities.map((i) => ({ name: i.name, kind: i.kind, source: 'config' as const, env: { ...i.env }, alias_line: null }))
    const shell = Object.values(this.localIdentityStatus)
      .filter((st) => st.source === 'shell' && st.config_dir)
      .map((st) => {
        const dir = (st.config_dir ?? '').replace(/^\/Users\/[^/]+/, '$HOME')
        return {
          name: st.name,
          kind: st.kind,
          source: 'shell' as const,
          env: { CLAUDE_CONFIG_DIR: dir },
          alias_line: `alias ${st.name}='CLAUDE_CONFIG_DIR=${dir} claude'`,
        }
      })
    return [...config, ...shell]
  }

  private sameEnv(a: Record<string, string>, b: Record<string, string>): boolean {
    const ka = Object.keys(a)
    return ka.length === Object.keys(b).length && ka.every((k) => b[k] === a[k])
  }

  private identitySyncPlan(host: string) {
    const remote = this.host(host)
    const items: MockSyncItem[] = []
    let alreadySynced = 0
    for (const src of this.identitySyncSources()) {
      const st = remote.identities[src.name]
      if (!st) {
        items.push({ name: src.name, kind: src.kind, source: src.source, local_env: src.env, alias_line: src.alias_line, status: 'missing', can_apply: true, remote_env: null, note: null })
      } else if (st.kind === src.kind && this.sameEnv(src.env, st.env ?? {})) {
        alreadySynced += 1
      } else {
        items.push({
          name: src.name,
          kind: src.kind,
          source: src.source,
          local_env: src.env,
          alias_line: src.alias_line,
          status: 'different',
          can_apply: false,
          remote_env: st.env ?? {},
          note: '遠端已有同名身份，設定不同；請到該主機手動處理。',
        })
      }
    }
    const hasShell = items.some((i) => i.source === 'shell')
    return {
      host,
      remote_shell: hasShell ? '/bin/zsh' : null,
      remote_rc: hasShell ? '~/.zshrc' : null,
      already_synced: alreadySynced,
      items,
    }
  }

  private identitySync(host: string, names: string[], dryRun: boolean) {
    const remote = this.host(host)
    const plan = this.identitySyncPlan(host)
    let backup: string | null = null
    const results: Rec[] = names.map((name) => {
      const item = plan.items.find((i) => i.name === name)
      if (!item) throw new ApiError(400, { error: 'bad_request', reason: 'not_in_plan', name }, 'not in sync plan')
      const base = { name, kind: item.kind, source: item.source, alias_line: item.alias_line, created_dirs: [] as string[] }
      if (!item.can_apply) return { ...base, status: 'skipped', reason: 'different_settings', message: item.note }
      if (dryRun) return { ...base, status: 'would_create', reason: null, message: null }
      remote.identities[name] = { name, kind: item.kind, logged_in: false, source: 'config', env: item.local_env }
      if (item.source === 'shell') backup = `/mock/${host}/.agents-manager/shell-rc-backups/${name}.bak`
      return { ...base, status: 'created', reason: null, message: null }
    })
    if (!dryRun && results.some((r) => r.status === 'created')) {
      this.emit('host_changed', { name: host, connected: remote.connected, identities: remote.identities })
    }
    return { host, dry_run: dryRun, backup_path: backup, results }
  }

  private deleteShellIdentity(host: string, identity: string, kind: string) {
    if (kind !== 'claude' || !/^cc[0-6]$/.test(identity)) {
      throw new ApiError(400, { error: 'bad_request', reason: 'invalid_shell_identity', host, kind, identity }, 'invalid shell identity')
    }
    const identities = !host || host === 'local' ? this.localIdentityStatus : this.host(host).identities
    const status = identities[identity]
    if (!status || status.source !== 'shell' || status.kind !== 'claude') {
      throw new ApiError(
        409,
        { error: 'conflict', reason: 'identity_source_mismatch', host: host || 'local', kind, identity },
        'identity source mismatch',
      )
    }
    delete identities[identity]
    const name = host || 'local'
    this.emit('host_changed', { name, connected: true, identities })
    return {
      ok: true,
      host: name,
      kind: 'claude',
      identity,
      backup_path: `/mock/${name}/.agents-manager/shell-identity-backups/${identity}.bak`,
      warning: 'external_editor_window',
    }
  }

  private refreshTools(host: string) {
    const remote = host && host !== 'local' ? this.host(host) : null
    const tools = remote ? remote.tools : this.localTools
    const identities = remote ? remote.identities : this.localIdentityStatus
    return { name: remote?.name ?? 'local', tools: toToolMap(tools), identities, tools_checked_at: now() }
  }

  private loginIdentity(host: string, name: string) {
    const remote = host && host !== 'local' ? this.host(host) : null
    const identities = remote ? remote.identities : this.localIdentityStatus
    const st = identities[name]
    if (!st) throw new ApiError(404, { error: 'not_found', what: 'identity' }, 'identity not found')
    const shell = this.openShell(host, '')
    const pane = this.shell(host, shell.pane_id)
    const dir = st.config_dir ? `CLAUDE_CONFIG_DIR='${st.config_dir}' ` : ''
    const command = st.kind === 'claude' ? `${dir}claude auth login` : `${dir}${st.kind} login`
    if (st.kind === 'claude') {
      pane.lines.push(`${pane.cwd.split('/').pop() ?? '~'} % ${command}`, 'Opening browser to sign in…', `If the browser didn't open, visit: ${MOCK_LOGIN_URL}`, 'Paste code here if prompted >')
      this.loginPanes.set(`${host || 'local'}/${shell.pane_id}`, { identity: name, codeSent: false })
    } else if (st.kind === 'agy') {
      pane.lines.push(`${pane.cwd.split('/').pop() ?? '~'} % ${command}`, 'Select login method:', '> 1. Google OAuth', `Open: ${MOCK_AGY_LOGIN_URL}`, "If you aren't automatically redirected, paste the authorization code below:")
      this.loginPanes.set(`${host || 'local'}/${shell.pane_id}`, { identity: name, codeSent: false, kind: 'agy' })
    } else if (st.kind === 'muse') {
      pane.lines.push(`${pane.cwd.split('/').pop() ?? '~'} % ${command}`, 'To sign in, open this link in your browser and approve:', `   ${MOCK_CODEX_DEVICE_URL}`, `   ${MOCK_CODEX_DEVICE_CODE}`, '')
      this.loginPanes.set(`${host || 'local'}/${shell.pane_id}`, { identity: name, codeSent: false, kind: 'muse' })
    } else if (st.kind === 'codex') {
      pane.lines.push(`${pane.cwd.split('/').pop() ?? '~'} % ${command}`, 'Follow these steps to sign in with ChatGPT using device code authorization:', '1. Open this link in your browser and sign in to your account', `   ${MOCK_CODEX_DEVICE_URL}`, '2. Enter this one-time code (expires in 15 minutes)', `   ${MOCK_CODEX_DEVICE_CODE}`, '')
      this.loginPanes.set(`${host || 'local'}/${shell.pane_id}`, { identity: name, codeSent: false, kind: 'codex' })
    } else {
      pane.lines.push(`${pane.cwd.split('/').pop() ?? '~'} % ${command}`, '請在瀏覽器完成登入：', 'https://example.test/device?code=AM-MOCK', '登入完成，正在重新偵測…', '')
    }
    st.logged_in = true
    st.account = st.account ?? 'mock@example.com'
    this.emit('host_changed', { name: host || 'local', connected: true, identities })
    return shell
  }

  private loginStatus(host: string, pane: string) {
    const lp = this.loginPanes.get(`${host}/${pane}`)
    if (!lp || !this.shells.has(`${host}/${pane}`)) throw new ApiError(404, { error: 'not_found', what: 'login pane' }, 'login pane not found')
    if (lp.kind === 'codex') {
      return { host, pane_id: pane, identity: lp.identity, kind: 'codex', flow: 'device', url: MOCK_CODEX_DEVICE_URL, device_code: MOCK_CODEX_DEVICE_CODE, awaiting_code: false, code_sent: false, failure: null }
    }
    if (lp.kind === 'muse') {
      return { host, pane_id: pane, identity: lp.identity, kind: 'muse', flow: 'device', url: MOCK_CODEX_DEVICE_URL, device_code: MOCK_CODEX_DEVICE_CODE, awaiting_code: false, code_sent: false, failure: null }
    }
    if (lp.kind === 'agy') {
      return { host, pane_id: pane, identity: lp.identity, kind: 'agy', flow: 'code', url: MOCK_AGY_LOGIN_URL, device_code: null, awaiting_code: !lp.codeSent, code_sent: lp.codeSent, failure: null }
    }
    return { host, pane_id: pane, identity: lp.identity, kind: 'claude', flow: 'code', url: MOCK_LOGIN_URL, device_code: null, awaiting_code: !lp.codeSent, code_sent: lp.codeSent, failure: null }
  }

  private loginCode(host: string, pane: string, code: string) {
    const lp = this.loginPanes.get(`${host}/${pane}`)
    if (!lp || !this.shells.has(`${host}/${pane}`)) throw new ApiError(404, { error: 'not_found', what: 'login pane' }, 'login pane not found')
    if (lp.kind === 'codex' || lp.kind === 'muse') throw new ApiError(409, { error: 'conflict', reason: 'login_code_not_used', sent: false, message: '這個身份用裝置碼登入：到登入網站輸入畫面上的碼就好，不需要貼回終端' }, 'login_code_not_used')
    if (!/^[A-Za-z0-9_.~#:/+=%-]{1,1024}$/.test(code.trim())) throw new ApiError(400, { error: 'bad_request', message: 'code 只能有英數字與 _ . ~ # : / + = % -，最長 1024 字' }, 'bad request')
    if (lp.codeSent) {
      throw new ApiError(409, { error: 'conflict', reason: 'not_awaiting_code', sent: false, retryable: true, message: '登入終端現在不在等 code，一個字都沒送' }, 'not_awaiting_code')
    }
    lp.codeSent = true
    if (code.trim().startsWith('bad')) {
      lp.codeSent = false
      return { sent: true, outcome: 'failed', message: lp.kind === 'agy' ? 'Got an error: token exchange failed: oauth2: "invalid_grant" "Malformed auth code."' : 'Login failed: Request failed with status code 400' }
    }
    this.shells.delete(`${host}/${pane}`)
    this.loginPanes.delete(`${host}/${pane}`)
    return { sent: true, outcome: 'finished', message: null }
  }

  private logoutAgy(host: string) {
    const remote = host && host !== 'local' ? this.host(host) : null
    const tools = remote ? remote.tools : this.localTools
    const removed = tools.agy.logged_in !== false
    tools.agy = { ...tools.agy, logged_in: false }
    const prefix = remote ? `${remote.name}/` : ''
    if (`${prefix}agy` in this.quota) this.quota[`${prefix}agy`] = null
    this.emit('quota_updated', { kind: `${prefix}agy`, host: remote ? remote.name : 'local', quota: null })
    this.emit('host_changed', { name: remote ? remote.name : 'local', connected: true, tools })
    return { removed }
  }

  private installAgy(host: string) {
    const remote = host && host !== 'local' ? this.host(host) : null
    const tools = remote ? remote.tools : this.localTools
    const from = tools.agy.installed ? tools.agy.version : null
    const to = '1.3.0'
    const already = from === to
    if (!already) tools.agy = { installed: true, path: '/Users/mock/.local/bin/agy', version: to, logged_in: tools.agy.installed ? tools.agy.logged_in : false }
    this.emit('host_changed', { name: remote ? remote.name : 'local', connected: true, tools })
    return { host: remote ? remote.name : 'local', platform: 'darwin_arm64', from, to, path: tools.agy.path, already_latest: already }
  }

  private agyLoginPane: string | null = null

  private finishAgyLogin(host: string) {
    const remote = host && host !== 'local' ? this.host(host) : null
    const tools = remote ? remote.tools : this.localTools
    tools.agy = { ...tools.agy, logged_in: true }
    const prefix = remote ? `${remote.name}/` : ''
    this.quota[`${prefix}agy`] = {
      five_hour: { used_pct: 3, resets_at: inHours(4) },
      seven_day: { used_pct: 2, resets_at: inHours(120) },
      plan: 'Pro',
      updated_at: now(),
      host: remote ? remote.name : 'local',
    }
    this.emit('quota_updated', { kind: `${prefix}agy`, host: remote ? remote.name : 'local', quota: withQuotaFlags(this.quota[`${prefix}agy`]) })
    this.emit('host_changed', { name: remote ? remote.name : 'local', connected: true, tools })
  }

  private logoutIdentity(host: string, name: string) {
    const remote = host && host !== 'local' ? this.host(host) : null
    const identities = remote ? remote.identities : this.localIdentityStatus
    const st = identities[name]
    if (!st) throw new ApiError(404, { error: 'not_found', what: 'identity' }, 'identity not found')
    const shell = this.openShell(host, '')
    const pane = this.shell(host, shell.pane_id)
    const dir = st.config_dir ? `CLAUDE_CONFIG_DIR='${st.config_dir}' ` : ''
    const command = st.kind === 'claude' ? `${dir}claude auth logout` : `${dir}${st.kind} logout`
    pane.lines.push(`${pane.cwd.split('/').pop() ?? '~'} % ${command}`, '已登出，憑證已清除。', '')
    st.logged_in = false
    st.account = undefined
    this.emit('host_changed', { name: host || 'local', connected: true, identities })
    return shell
  }

  private logoutKindDefault(host: string, kind: string) {
    if (kind === 'agy') return this.logoutAgy(host)
    const remote = host && host !== 'local' ? this.host(host) : null
    const tools = remote ? remote.tools : this.localTools
    const k = kind as keyof typeof tools
    if (!tools[k]) throw new ApiError(400, { error: 'bad_request', message: 'kind' }, 'bad kind')
    const shell = this.openShell(host, '')
    const pane = this.shell(host, shell.pane_id)
    pane.lines.push(`${pane.cwd.split('/').pop() ?? '~'} % ${kind === 'claude' ? 'claude auth logout' : `${kind} logout`}`, '已登出，憑證已清除。', '')
    tools[k] = { ...tools[k], logged_in: false }
    this.emit('host_changed', { name: host || 'local', connected: true, tools })
    return shell
  }

  private setIdentityDisabled(name: string, kind: string, disabled: boolean, host: string) {
    const key = `${host || 'local'}|${kind}|${name}`
    this.disabledIdentities = disabled
      ? this.disabledIdentities.includes(key)
        ? this.disabledIdentities
        : [...this.disabledIdentities, key]
      : this.disabledIdentities.filter((k) => k !== key)
    this.emit('identity_prefs_changed', { host: host || 'local', kind, identity: name, disabled })
    return { host: host || 'local', kind, identity: name, disabled }
  }

  private outboxDeleted = new Map<string, Set<string>>()
  private outboxAdded = new Map<string, Array<{ name: string; modified: number }>>()
  private outboxExpiredRestored = new Map<string, Set<string>>()

  private outboxExpiredSeeds() {
    return [
      { name: 'Q4-專案進度簡報.pdf', size: 2_457_000, age: 7_200 },
      { name: 'architecture-diagram-v3.png', size: 845_000, age: 90_000 },
      { name: 'benchmark-summary.md', size: 12_300, age: 259_200 },
    ]
  }

  private outboxExpired(botId: string) {
    const bot = this.bot(botId)
    const keepDays = 7
    if (bot.kind === 'grok' || bot.share_profile != null) return { files: [], keep_days: keepDays }
    const now = Math.floor(Date.now() / 1000)
    const restored = this.outboxExpiredRestored.get(botId)
    return {
      keep_days: keepDays,
      files: this.outboxExpiredSeeds()
        .filter((s) => !restored?.has(s.name))
        .map((s) => ({
          name: s.name,
          size: s.size,
          expired_at: now - s.age,
          delete_at: now - s.age + keepDays * 86400,
        })),
    }
  }

  private restoreOutboxExpired(botId: string, name: string) {
    const bot = this.bot(botId)
    const seed = this.outboxExpiredSeeds().find((s) => s.name === name)
    if (bot.kind === 'grok' || bot.share_profile != null || !seed || this.outboxExpiredRestored.get(botId)?.has(name)) {
      throw new ApiError(404, { error: 'not_found', what: 'file' }, 'File is already gone')
    }
    let restoredSet = this.outboxExpiredRestored.get(botId)
    if (!restoredSet) this.outboxExpiredRestored.set(botId, (restoredSet = new Set()))
    restoredSet.add(name)
    const taken = new Set(this.outbox(botId).files.map((f) => f.name))
    let restoredName = name
    if (taken.has(restoredName)) {
      const i = name.lastIndexOf('.')
      const stem = i > 0 ? name.slice(0, i) : name
      const ext = i > 0 ? name.slice(i) : ''
      let n = 2
      while (taken.has(`${stem} (${n})${ext}`)) n += 1
      restoredName = `${stem} (${n})${ext}`
    }
    const added = this.outboxAdded.get(botId) ?? []
    added.push({ name: restoredName, modified: Math.floor(Date.now() / 1000) })
    this.outboxAdded.set(botId, added)
    return { restored_name: restoredName }
  }

  private outbox(botId: string) {
    const bot = this.bot(botId)
    const ttl = 3600
    if (bot.kind === 'grok') return { files: [], ttl_secs: ttl, reason: 'outbox_remote' }
    const kept = bot.share_profile != null
    const now = Math.floor(Date.now() / 1000)
    const file = (name: string, size: number, age: number) => ({
      name,
      size,
      modified: now - age,
      expires_at: kept ? null : now - age + ttl,
      remaining_secs: kept ? null : Math.max(0, ttl - age),
    })
    return {
      dir: `/Users/me/.config/agents-manager/outbox/${botId}`,
      ttl_secs: kept ? null : ttl,
      ...(kept ? { kept: true } : {}),
      files: [
        ...(this.outboxAdded.get(botId) ?? []).map((entry) => ({
          ...file(entry.name, 141, Math.max(0, now - entry.modified)),
          modified: entry.modified,
          landed: entry.modified,
        })),
        file('sales-report.html', 1_024, 90),
        file('demo-clip.mp4', 3_522, 100),
        file('voice-note.wav', MOCK_WAV_BYTES, 110),
        file('tracking.tsv', 18_432, 120),
        file(L('出貨追蹤 v2.md', 'shipment-tracking v2.md'), 4_096, 1_500),
        file('run.log', 1_204_233, 3_300),
      ].filter((file) => !this.outboxDeleted.get(botId)?.has(file.name)),
    }
  }

  private ghKey(name: string): string {
    const n = decodeURIComponent(name || 'local')
    if (n === 'local' || !n) return 'local'
    this.host(n)
    return n
  }

  private ghOf(name: string): MockGh {
    const key = this.ghKey(name)
    let g = this.gh.get(key)
    if (!g) {
      g = key === 'local' ? mockGhLoggedIn() : mockGhNeedsSwitch()
      this.gh.set(key, g)
    }
    if (g.pending && Date.now() - g.pending.started > 1600) {
      Object.assign(g, mockGhLoggedIn(), { pending: null, error: null })
    }
    return g
  }

  private ghJson(name: string, mode: string | null) {
    const key = this.ghKey(name)
    const g = this.ghOf(key)
    const pending = g.pending
      ? {
          user_code: g.pending.user_code,
          verification_uri: g.pending.verification_uri,
          verification_uri_complete: g.pending.verification_uri_complete,
          expires_in: Math.max(0, g.pending.expires_in - Math.floor((Date.now() - g.pending.started) / 1000)),
        }
      : null
    return {
      name: key,
      installed: g.installed,
      path: g.path,
      logged_in: g.logged_in,
      account: g.account,
      accounts: g.accounts,
      mode,
      pending,
      error: g.error,
    }
  }

  private ghStatus(name: string) {
    return this.ghJson(name, null)
  }

  private ghLogin(name: string, b: Rec) {
    const key = this.ghKey(name)
    const mode = String(b.mode ?? 'auto').trim() || 'auto'
    if (!['auto', 'copy', 'device', 'switch'].includes(mode)) {
      throw new ApiError(400, { error: 'bad_request', message: `mode must be auto, copy, device or switch (got ${mode})` }, 'bad request')
    }
    const g = this.ghOf(key)
    if (!g.installed) throw new ApiError(502, { error: 'upstream', message: 'gh 未安裝（brew install gh）' }, 'upstream')
    if (mode === 'copy' && key === 'local') {
      throw new ApiError(400, { error: 'bad_request', message: 'copy 只適用遠端主機（本機請用裝置碼）' }, 'bad request')
    }
    const finish = (used: string) => {
      Object.assign(g, mockGhLoggedIn(), { pending: null, error: null })
      return this.ghJson(key, used)
    }
    if (mode === 'auto' && g.logged_in) return this.ghJson(key, 'auto')
    if ((mode === 'auto' || mode === 'switch') && g.accounts.some((a) => a.ok && !a.active)) return finish('switch')
    if ((mode === 'auto' && key !== 'local') || mode === 'copy') {
      if (!this.ghOf('local').logged_in) {
        throw new ApiError(409, { error: 'conflict', reason: 'local_gh_not_logged_in', message: '本機 gh 尚未登入，無法轉發 token；改用裝置碼' }, 'conflict')
      }
      return finish('copy')
    }
    if (mode === 'switch') {
      throw new ApiError(400, { error: 'bad_request', message: '沒有可切換的有效 gh 帳號' }, 'bad request')
    }
    g.pending = {
      user_code: 'WDJB-MJHT',
      verification_uri: 'https://github.com/login/device',
      verification_uri_complete: 'https://github.com/login/device?user_code=WDJB-MJHT',
      expires_in: 900,
      started: Date.now(),
    }
    g.error = null
    return this.ghJson(key, 'device')
  }

  private ghCancel(name: string) {
    const key = this.ghKey(name)
    const g = this.ghOf(key)
    g.pending = null
    g.error = null
    return this.ghJson(key, 'cancel')
  }

  private host(name: string): MockHost {
    const h = this.hosts.find((x) => x.name === name)
    if (!h) throw new ApiError(404, { error: 'not_found', what: 'host' }, 'host not found')
    return h
  }

  private hostMap(): Record<string, { connected: boolean; error: string | null; disconnected_since: string | null }> {
    const out: Record<string, { connected: boolean; error: string | null; disconnected_since: string | null }> = {
      local: { connected: this.connected, error: null, disconnected_since: null },
    }
    for (const h of this.hosts) out[h.name] = { connected: h.connected, error: h.error, disconnected_since: h.disconnected_since }
    return out
  }

  private dial(h: MockHost) {
    const bad = /fail|bad|unreachable|0\.0\.0\.0/i.test(h.ssh)
    h.connected = !bad
    h.disconnected_since = bad ? (h.disconnected_since ?? now()) : null
    h.error = bad ? `ssh: connect to host ${h.ssh.split('@').pop()} port ${h.ssh_port}: Operation timed out` : null
  }

  private async addHost(b: Rec) {
    const name = String(b.name ?? '').trim()
    if (!/^[a-z][a-z0-9_-]{0,31}$/.test(name)) {
      throw new ApiError(400, { error: 'bad_request', message: 'name 必須符合 [a-z][a-z0-9_-]{0,31}' }, 'bad request')
    }
    if (name === 'local') {
      throw new ApiError(400, { error: 'bad_request', message: '`local` 為保留名稱' }, 'bad request')
    }
    const ssh = String(b.ssh ?? '').trim()
    if (!ssh) throw new ApiError(400, { error: 'bad_request', message: 'ssh 目標不可為空' }, 'bad request')
    const sessionWanted = String(b.herdr_session ?? '').trim() || 'agents-manager'
    if (ssh.startsWith('-') || /\s/.test(ssh) || hasCodeIn(ssh, 0, 0x1f) || hasCodeIn(ssh, 0x7f, 0x7f)) {
      throw new ApiError(400, { error: 'bad_request', message: 'ssh target must be a host (or user@host / ssh_config alias): no leading `-`, whitespace or control characters' }, 'bad request')
    }
    if (!/^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/.test(sessionWanted)) {
      throw new ApiError(400, { error: 'bad_request', message: 'herdr_session must be 1-64 characters of [A-Za-z0-9._-], starting with a letter or digit' }, 'bad request')
    }
    const h: MockHost = {
      name,
      ssh,
      ssh_port: Number(b.ssh_port ?? 22) || 22,
      herdr_session: sessionWanted,
      remote_path: String(b.remote_path ?? ''),
      connected: false,
      error: null,
      disconnected_since: now(),
      tools: { claude: { ...TOOLS_ALL_OK.claude }, codex: { ...TOOLS_ALL_OK.codex }, grok: { installed: false, path: null, version: null, logged_in: null }, agy: { installed: false, path: null, version: null, logged_in: null }, muse: { installed: false, path: null, version: null, logged_in: null }, 'claude-api': { ...TOOLS_ALL_OK['claude-api'] }, 'openai-api': { ...TOOLS_ALL_OK['openai-api'] } },
      identities: {
        ...Object.fromEntries(
          this.identities.map((i) => [
            i.name,
            Object.keys(i.env).length === 0
              ? { name: i.name, kind: i.kind, logged_in: true, account: `${name}@example.com`, source: 'config' as const, env: i.env }
              : { name: i.name, kind: i.kind, logged_in: false, source: 'config' as const, env: i.env },
          ]),
        ),
        cc2: {
          name: 'cc2',
          kind: 'claude' as BotKind,
          logged_in: true,
          account: `ops@${name}.example.com`,
          source: 'shell' as const,
          config_dir: `/Users/${name}/.claude-ccompany`,
          env: { CLAUDE_CONFIG_DIR: '$HOME/.claude-ccompany' },
        },
      },
    }
    this.hosts = this.hosts.filter((x) => x.name !== name)
    this.hosts.push(h)
    await sleep(700)
    this.dial(h)
    this.seedHostQuota(h)
    this.emit('host_changed', { name: h.name, connected: h.connected, error: h.error })
    this.emitMem()
    return { name: h.name, connected: h.connected, error: h.error }
  }

  private seedHostQuota(h: MockHost) {
    if (!h.connected) return
    const rows: Record<string, Rec | null> = {
      [`${h.name}/claude`]: { five_hour: { used_pct: 46, resets_at: inHours(1.6) }, seven_day: { used_pct: 12, resets_at: inHours(96) }, plan: 'Max 5x', updated_at: now(), host: h.name },
      [`${h.name}/claude:cc1`]: { five_hour: { used_pct: 7, resets_at: inHours(4.1) }, seven_day: { used_pct: 71, resets_at: inHours(58) }, plan: 'Pro', updated_at: now(), host: h.name },
      [`${h.name}/claude:cc2`]: { five_hour: { used_pct: 62, resets_at: inHours(2.2) }, seven_day: { used_pct: 18, resets_at: inHours(101) }, plan: 'Max 5x', updated_at: now(), host: h.name },
      [`${h.name}/codex`]: { five_hour: { used_pct: 96, resets_at: inHours(0.7) }, seven_day: { used_pct: 33, resets_at: inHours(120) }, plan: 'Plus', updated_at: now(), host: h.name },
      [`${h.name}/grok`]: null,
    }
    Object.assign(this.quota, rows)
    for (const [kind, quota] of Object.entries(rows)) {
      this.emit('quota_updated', { kind, host: h.name, quota: withQuotaFlags(quota) })
    }
  }

  private deleteHost(name: string) {
    const h = this.host(name)
    const used = this.projects.filter((p) => p.host === h.name)
    if (used.length > 0) {
      throw new ApiError(
        409,
        {
          error: 'conflict',
          reason: `host still used by projects（仍有 ${used.length} 個 Project 使用 ${h.name}）`,
          project_id: used[0].id,
        },
        'conflict',
      )
    }
    this.hosts = this.hosts.filter((x) => x.name !== name)
    for (const k of Object.keys(this.quota)) {
      if (k.startsWith(`${name}/`)) delete this.quota[k]
    }
    this.emit('host_changed', { name, connected: false, error: 'removed' })
    this.emit('project_changed', {})
    return {}
  }

  private async reconnectHost(name: string) {
    const h = this.host(name)
    await sleep(600)
    this.dial(h)
    this.seedHostQuota(h)
    this.emit('host_changed', { name: h.name, connected: h.connected, error: h.error })
    for (const b of this.botsOnHost(h.name)) this.emitBotStatus(b.id)
    return { name: h.name, connected: h.connected, error: h.error }
  }

  private botsOnHost(name: string): MockBot[] {
    const pids = new Set(this.projects.filter((p) => p.host === name).map((p) => p.id))
    return this.bots.filter((b) => pids.has(b.project_id))
  }

  private emitMem() {
    this.emit('mem_updated', this.mem())
  }

  setHostConnected(name: string, connected: boolean, downMinutes = 23) {
    const h = this.hosts.find((x) => x.name === name)
    if (!h) return
    h.disconnected_since = connected ? null : (h.disconnected_since ?? new Date(Date.now() - downMinutes * 60_000).toISOString())
    h.connected = connected
    h.error = connected ? null : 'ssh master 已退出（mock 模擬斷線）'
    this.emit('host_changed', { name: h.name, connected: h.connected, error: h.error, disconnected_since: h.disconnected_since })
    this.emit('daemon_status', { herdr_connected: this.connected, connected: this.connected, default_connected: false, hosts: this.hostMap() })
    for (const b of this.botsOnHost(h.name)) this.emitBotStatus(b.id)
    this.emitMem()
  }

  private lostRuns: { bot_id: string; run_id: string; ended_at: string }[] = []

  async hostBackOpen(host = 'm4p'): Promise<void> {
    if (!this.hosts.some((h) => h.name === host)) await this.request('POST', '/hosts', { name: host, ssh: `me@${host}` })
    const projects = ['agents-manager', 'sample-app'].map((label): MockProject => ({
      id: ulid('proj'), path: `/Users/me/project/${label}-${host}`, label, mode: 'expert', workspace_id: null, host, github: null, created_at: now(),
    }))
    this.projects.push(...projects)
    const roster: [number, string, BotKind, MockBot['role']][] = [
      [0, 'lead', 'claude', 'manager'], [0, 'advisor', 'codex', 'advisor'], [0, 'son-M-clau-1', 'claude', 'executor'], [0, 'sol-M-code-1', 'codex', 'executor'],
      [1, 'app-lead', 'claude', 'manager'], [1, 'ios-specialist', 'claude', 'specialist'], [1, 'son-M-clau-2', 'claude', 'executor'],
    ]
    const base = this.bots.find((b) => b.role === 'manager')!
    for (const [project, name, kind, role] of roster) {
      const bot: MockBot = { ...base, id: ulid('bot'), project_id: projects[project].id, name, kind, role, model: null, autostart: 0 }
      this.bots.push(bot)
      const run_id = ulid('run')
      this.runs.push({
        send_now_supported: false, id: run_id, bot_id: bot.id, state: 'exited', agent_status: 'unknown', workspace_id: null, pane_id: null, own_tab: false, adopted: 0,
        native_session_id: ulid('sess'), transcript_path: null, status: null, status_line: null, update_notice: null, turn_error: null,
        runtime_model: null, runtime_effort: null, runtime_fast: false, runtime_identity: '', agent_status_since: now(), started_at: now(), ended_at: now(),
      })
      this.lostRuns.push({ bot_id: bot.id, run_id, ended_at: now() })
      if (name === 'sol-M-code-1') this.failNext('POST', `/bots/${bot.id}/start`, 502, { error: 'upstream', reason: 'herdr: pane split failed' })
    }
    this.forceResync()
  }

  private lostBots() {
    const byHost = new Map<string, Rec[]>()
    for (const lost of this.lostRuns) {
      const bot = this.bots.find((b) => b.id === lost.bot_id)
      const project = this.projects.find((p) => p.id === bot?.project_id)
      if (!bot || !project || this.activeRun(bot.id)) continue
      byHost.set(project.host, [...(byHost.get(project.host) ?? []), { ...lost, name: bot.name, project_id: project.id, project_label: project.label, kind: bot.kind, role: bot.role ?? null }])
    }
    return {
      hosts: [...byHost].filter(([, bots]) => bots.length >= 3).map(([host, bots]) => ({
        host, connected: this.hosts.find((h) => h.name === host)?.connected ?? host === 'local', lost_at: bots[0].ended_at, bots,
      })),
    }
  }

  hostNames(): string[] {
    return this.hosts.map((h) => h.name)
  }

  async remoteDemo(host = 'mac_builder'): Promise<string> {
    if (!this.hosts.some((h) => h.name === host)) await this.request('POST', '/hosts', { name: host, ssh: `me@${host}` })
    const h = this.hosts.find((x) => x.name === host)
    if (h) {
      this.quota[`${host}/grok`] = { five_hour: { used_pct: 12, resets_at: inHours(0.2) }, seven_day: { used_pct: 55, resets_at: inHours(80) }, plan: 'SuperGrok', updated_at: now(), host }
      h.tools.grok = { ...TOOLS_ALL_OK.grok }
      this.emit('quota_updated', { kind: 'grok', host, quota: withQuotaFlags(this.quota[`${host}/grok`]) })
    }
    const path = `/Users/me/project/sample-agents/${host}-hub`
    const pid = this.projects.find((p) => p.path === path)?.id
      ?? ((await this.request('POST', '/projects', { path, host, label: '智選hub' })) as { project_id: string }).project_id
    const name = `${host}-ops`
    const bid = this.botIdByName(name)
      ?? ((await this.request('POST', `/projects/${pid}/bots`, { name, kind: 'claude', model: 'opus', identity: 'cc0' })) as { bot_id: string }).bot_id
    if (!this.activeRun(bid)) await this.request('POST', `/bots/${bid}/start`, {})
    return bid
  }

  remoteDraft(key: string, text: string) {
    this.serverDrafts.remote(key, text, (t, d) => this.emit(t, d))
  }

  setBuildScene(scene: MockBuildScene) {
    this.buildScene = scene
    this.emit('build_slots_updated', mockBuildSlots(scene, this.bots.map((x) => x.id)))
  }

  private emit(type: string, data: unknown) {
    this.seq += 1
    if (this.handlers && this.socketOpen) this.handlers.onFrame({ seq: this.seq, type, data })
  }

  private bot(id: string): MockBot {
    const bot = this.bots.find((x) => x.id === id)
    if (!bot) throw new ApiError(404, { reason: 'bot not found' }, 'bot not found')
    return bot
  }

  private activeRun(botId: string): MockRun | undefined {
    return this.runs.find(
      (r) => r.bot_id === botId && (r.state === 'starting' || r.state === 'running' || r.state === 'stopping'),
    )
  }

  private paneColumns(run: MockRun): number {
    if (run.own_tab) return WORKSPACE_COLUMNS
    const shared =
      this.foreignPanes +
      this.runs.filter((r) => !r.own_tab && r.workspace_id === run.workspace_id && this.activeRun(r.bot_id) === r).length
    return Math.max(8, Math.floor(WORKSPACE_COLUMNS / Math.max(1, shared)))
  }

  private movePaneToTab(botId: string) {
    const run = this.activeRun(botId)
    if (!run) throw new ApiError(409, { error: 'conflict', reason: '這個 bot 沒有在跑的 pane' }, 'conflict')
    run.own_tab = true
    this.emitBotStatus(botId)
    return {}
  }

  private conv(botId: string): string {
    let c = this.conversations.get(botId)
    if (!c) {
      c = ulid('conv')
      this.conversations.set(botId, c)
    }
    return c
  }

  private emitBotStatus(botId: string) {
    const bot = this.bots.find((x) => x.id === botId)
    const project = bot ? this.projects.find((p) => p.id === bot.project_id) : undefined
    const hostName = project?.host && project.host !== 'local' ? project.host : null
    const host = hostName ? this.hosts.find((h) => h.name === hostName) : undefined
    this.emit('bot_status', {
      bot_id: botId,
      ...this.turbo.view(botId),
      voice_call: bot?.voice_call ?? null,
      run: this.activeRun(botId) ?? null,
      connected: host ? host.connected : this.connected,
      ...(hostName ? { host: hostName } : {}),
    })
    this.emit('mem_updated', this.mem())
  }

  private readMarkAt(b: Rec): string {
    if (typeof b.at === 'string') return b.at
    const hit = typeof b.message_id === 'string' ? this.messages.find((m) => m.id === b.message_id) : undefined
    return hit?.created_at ?? new Date().toISOString()
  }

  private addMessage(
    m: Omit<MockMessage, 'id' | 'created_at' | 'group_id' | 'attachments_json' | 'relay_from'> & {
      group_id?: string | null
      attachments_json?: string | null
      relay_from?: string | null
      via_cluster?: string
      assignee_bot_id?: string
      assignee_name?: string
    },
  ): MockMessage {
    const msg: MockMessage = {
      group_id: null,
      attachments_json: null,
      relay_from: null,
      ...m,
      id: ulid('msg'),
      created_at: now(),
    }
    this.messages.push(msg)
    this.emit('message_added', { bot_id: msg.bot_id, message: msg })
    return msg
  }

  private putCallTalk(botId: string, callId: string, startedAt: string, content: string) {
    const id = `call:${callId}`
    const known = this.messages.find((m) => m.id === id)
    const msg: MockMessage = known ?? {
      id, conversation_id: this.conv(botId), turn_id: null, bot_id: botId, role: 'system', source: 'system', incomplete: 0,
      group_id: null, attachments_json: null, relay_from: null, content, created_at: callId.startsWith('mock-call-') ? startedAt : now(),
    }
    msg.content = content
    if (!known) this.messages.push(msg)
    this.emit('message_added', { bot_id: botId, message: msg })
  }

  private updateTurn(turn: MockTurn, patch: Partial<MockTurn>) {
    Object.assign(turn, patch)
    this.emit('turn_updated', { bot_id: turn.bot_id, turn })
  }

  private queueDemoSeeded = false
  private queueDemoSeed() {
    if (this.queueDemoSeeded) return
    this.queueDemoSeeded = true
    const mode = typeof localStorage === 'undefined' ? '' : (localStorage.getItem('am-mock-queue') ?? '')
    if (!mode) return
    const bot = this.bots.find((b) => b.name === 'am-claude')
    if (!bot) return
    const conv = this.conv(bot.id)
    const addTurn = (status: MockTurn['status'], text: string, extra: Partial<MockTurn>) => {
      const turn: MockTurn = { id: ulid('turn'), conversation_id: conv, run_id: '', bot_id: bot.id, origin: 'web', status, delivery: status === 'queued' ? 'pending' : 'ok', client_request_id: null, created_at: now(), completed_at: null, queue_class: 'user', ...extra }
      this.turns.push(turn)
      this.addMessage({ conversation_id: conv, turn_id: turn.id, bot_id: bot.id, role: 'user', source: 'web', content: text, incomplete: 0 })
      return turn
    }
    const waiting = (startError: string | null) => {
      this.runs = this.runs.filter((r) => r.bot_id !== bot.id)
      for (const text of ['第一則等啟動的訊息', '第二則等啟動的訊息', '第三則等啟動的訊息']) addTurn('queued', text, { awaits_start: 1, start_error: startError })
    }
    if (mode === 'waiting3') waiting(null)
    else if (mode === 'crash3') waiting('run 已結束（exit status 1）')
    else if (mode === 'starting1') {
      this.runs = this.runs.filter((r) => r.bot_id !== bot.id)
      this.runs.push({
        send_now_supported: true, id: ulid('run'), bot_id: bot.id, state: 'starting', agent_status: 'unknown',
        workspace_id: 'ws_demo', pane_id: 'w1:pA', own_tab: false, adopted: 0, native_session_id: null,
        transcript_path: null, status: null, status_line: null, update_notice: null, turn_error: null,
        runtime_model: bot.model, runtime_effort: bot.effort, runtime_fast: bot.fast === 1, runtime_identity: bot.identity ?? '',
        started_at: now(), ended_at: null, agent_status_since: now(),
      })
      addTurn('queued', '等啟動後送出的訊息', { awaits_start: 1, start_error: null })
    } else if (mode === 'live2') {
      if (!this.activeRun(bot.id)) this.start(bot.id)
      const run = this.activeRun(bot.id)!
      run.state = 'running'
      run.agent_status = 'working'
      addTurn('in_flight', '正在跑的這則已經送出了', { run_id: run.id, delivery: 'ok' })
      addTurn('queued', '排隊的第一則', { awaits_idle: 1 })
      addTurn('queued', '排隊的第二則', { awaits_idle: 1 })
    } else if (mode === 'full3') {
      if (!this.activeRun(bot.id)) this.start(bot.id)
      const run = this.activeRun(bot.id)!
      run.state = 'running'
      run.agent_status = 'working'
      addTurn('in_flight', '正在跑的這則已經送出了', { run_id: run.id, delivery: 'ok' })
      addTurn('queued', '排隊的第一則', { awaits_idle: 1 })
      addTurn('queued', '排隊的第二則', { awaits_idle: 1 })
      addTurn('queued', '排隊的第三則', { awaits_idle: 1 })
    }
  }

  private mockDeployWait = {
    notified_at: new Date(Date.now() - 60_000).toISOString() as string | null,
    id: 'dw-mock-call',
    commit: '27869ed401234567',
    since: new Date(Date.now() - 4 * 60_000).toISOString(),
    waited_secs: 240,
    blockers: [{ bot_id: 'bot-am-claude', name: 'am-claude', why: 'call' }],
    escalates_at: null as string | null,
    user_escalated: false,
    interrupt_call: false,
    dismissed: false,
    phase: 'waiting',
    rev: 1,
    summary: '部署 27869ed4 等換版窗口 4 分鐘了，被 am-claude（call）擋住；已自動放寬，working 不再擋。請使用者調度：網頁 header「現在換版」或「先等」。',
  }

  phoneHoldsDeploy() {
    this.mockDeployWait = {
      ...this.mockDeployWait,
      id: 'dw-mock-phone',
      notified_at: null,
      blockers: [{ bot_id: null as unknown as string, name: '手機', why: 'phone' }],
      summary: '部署 27869ed4 等換版窗口 4 分鐘了，被 手機（phone）擋住',
    }
  }

  private state() {
    this.queueDemoSeed()
    return {
      deploy_wait: { ...this.mockDeployWait },
      codex_reset: {
        checked_at: new Date().toISOString(), upcoming: true,
        upcoming_window: { target_at: this.resetTarget, kind: 'deadline' },
        last_reset_at: null, latest: null, notice: null,
      },
      daemon_seq: this.seq,
      herdr_updates: this.herdrUpdate.rows(),
      connected: this.connected,
      default_connected: false,
      herdr_session: 'agents-manager',
      platform: this.platform,
      identities: this.identities.map((i) => ({ ...i, env: { ...i.env }, args: [...i.args] })),
      hosts: [
        {
          name: 'local',
          ssh: null,
          ssh_port: null,
          herdr_session: 'agents-manager',
          remote_path: null,
          connected: this.connected,
          error: null,
          attach_command: 'herdr --session agents-manager',
          herdr: this.localHerdrRow,
          tools: toToolMap(this.localTools),
          identities: this.localIdentityStatus,
        },
        ...this.hosts.map((h) => ({
          name: h.name,
          ssh: h.ssh,
          ssh_port: h.ssh_port,
          herdr_session: h.herdr_session,
          remote_path: h.remote_path,
          connected: h.connected,
          error: h.error,
          disconnected_since: h.disconnected_since,
          attach_command: `herdr --remote ${h.ssh}${h.ssh_port !== 22 ? ` -p ${h.ssh_port}` : ''} --session ${h.herdr_session}`,
          herdr: h.connected
            ? { server_version: '0.8.2', protocol: 20, protocol_supported: true, cli_version: '0.9.1', mismatch: true }
            : { server_version: null, protocol: null, protocol_supported: null, cli_version: null, mismatch: false },
          tools: toToolMap(h.tools),
          identities: h.identities,
        })),
      ],
      projects: this.projects.map((p) => ({
        id: p.id,
        path: p.path,
        label: p.label,
        mode: p.mode ?? 'parent_child',
        workspace_id: p.workspace_id,
        host: p.host,
        github: p.github,
        role_policy: p.role_policy ?? {},
        deputy: p.deputy ?? null,
        specialist_dispatch: p.specialist_dispatch ?? true,
        work_mode: p.work_mode ?? false,
        bots: this.bots
          .filter((b) => b.project_id === p.id)
          .map((b) => {
            const run = this.activeRun(b.id) ?? null
            const turbo = this.turbo.view(b.id)
            return {
              id: b.id,
              project_id: b.project_id,
              name: b.name,
              kind: b.kind,
              role: b.role ?? null,
              track: b.track ?? null,
              runtime_override: b.runtime_override ?? null,
              keep_warm_rounds_max: this.keepWarmRoundsOf(b),
              keep_warm_rounds_left: this.keepWarmRoundsOf(b),
              role_pending: b.role_pending ?? false,
              daemon_url_pending: b.daemon_url_pending ?? false,
              manager_use: b.manager_use ?? true,
              cluster: this.clusterOf(b),
              ...turbo,
              model: b.model,
              effort: b.effort,
              fast: b.fast === 1,
              persona: b.persona,
              args: JSON.parse(b.args_json) as string[],
              autostart: b.autostart === 1,
              inject_hooks: b.inject_hooks === 1,
              auto_approve: b.auto_approve === 1,
              identity: b.identity,
              env: JSON.parse(b.env_json) as Record<string, string>,
              managed_by: b.managed_by,
              parent_bot_id: b.parent_bot_id ?? null,
              primary: b.is_primary === 1,
              primary_position: b.primary_position ?? 0,
              cwd: b.cwd,
              share_profile: b.share_profile ?? null,
              share_enabled: this.shares.isEnabled(b.id),
              voice_call: b.voice_call ?? null,
              live_apply_deferred: this.deferredLive.has(b.id),
              needs_restart:
                run !== null &&
                !this.deferredLive.has(b.id) &&
                (run.runtime_model !== turbo.effective_model ||
                  run.runtime_effort !== b.effort ||
                  run.runtime_fast !== (b.fast === 1) ||
                  (run.runtime_identity !== null && (run.runtime_identity || null) !== b.identity)),
              agent_name: `${p.label.toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '') || 'b'}-${b.id.slice(-6).toLowerCase()}`,
              run,
              herdr_session: 'agents-manager',
              preview: (() => {
                const pv = this.previews.get(b.id)
                return pv && pv.status !== 'off' ? { status: pv.status, port: pv.port } : null
              })(),
              queued_turn: this.turns
                .filter((t) => t.bot_id === b.id && t.status === 'queued' && (t.awaits_start === 1 || t.awaits_idle === 1))
                .sort((a, z) => mockLaneRank(a) - mockLaneRank(z) || a.created_at.localeCompare(z.created_at) || a.id.localeCompare(z.id))[0] ?? null,
              queued_turns: this.turns
                .filter((t) => t.bot_id === b.id && t.status === 'queued' && (t.awaits_idle === 1 || t.awaits_start === 1) && (t.queue_class ?? 'user') === 'user')
                .sort((a, z) => a.created_at.localeCompare(z.created_at) || a.id.localeCompare(z.id)),
              unread: 0,
            }
          }),
      })),
    }
  }

  private addProject(b: Rec) {
    const path = String(b.path ?? '').trim()
    if (!path) throw new ApiError(400, { reason: 'path 不可為空' }, 'bad request')
    const canonical = path.replace(/\/+$/, '')
    if (this.projects.some((p) => p.path === canonical)) {
      throw new ApiError(409, { reason: `專案路徑已存在：${canonical}` }, 'conflict')
    }
    const host = String(b.host ?? '').trim() || 'local'
    if (host !== 'local' && !this.hosts.some((h) => h.name === host)) {
      throw new ApiError(404, { error: 'not_found', what: 'host' }, 'host not found')
    }
    const p: MockProject = {
      id: ulid('proj'),
      path: canonical,
      label: String(b.label ?? '').trim() || (canonical.split('/').pop() ?? canonical),
      workspace_id: null,
      host,
      github: /-/.test(canonical.split('/').pop() ?? '') ? { owner: 'me', repo: canonical.split('/').pop() ?? 'repo', url: `https://github.com/me/${canonical.split('/').pop() ?? 'repo'}` } : null,
      created_at: now(),
    }
    this.projects.push(p)
    this.emit('project_changed', { project_id: p.id })
    return { project_id: p.id }
  }

  private setWorkMode(id: string, b: Rec) {
    const p = this.projects.find((x) => x.id === id)
    if (p) p.work_mode = b.work_mode === true
    this.emit('project_changed', { project_id: id })
    return { project_id: id, work_mode: b.work_mode === true }
  }

  private patchProject(id: string, b: Rec) {
    const p = this.projects.find((x) => x.id === id)
    if (!p) throw new ApiError(404, { reason: 'project' }, 'not_found')
    if (b.label !== undefined) {
      const label = String(b.label ?? '').trim()
      if (!label) throw new ApiError(400, { reason: 'project label must not be empty' }, 'bad_request')
      p.label = label
    }
    if (b.mode !== undefined) {
      p.mode = b.mode === 'expert' ? 'expert' : 'parent_child'
      if (p.mode !== 'expert') p.work_mode = false
    }
    if (b.manager_bot_id !== undefined) {
      const managerId = String(b.manager_bot_id)
      for (const bot of this.bots) {
        if (bot.project_id === id) {
          if (bot.id === managerId) bot.role = 'manager'
          else if (bot.role === 'manager') bot.role = null
        }
      }
    }
    if (b.handed_off_to !== undefined) {
      const to = b.handed_off_to === null ? null : String(b.handed_off_to).trim()
      if (to === '') throw new ApiError(400, { reason: 'handed_off_to must be a non-empty host name or null' }, 'bad_request')
      p.handed_off_to = to
    }
    if (b.role_policy !== undefined) {
      p.role_policy = b.role_policy && typeof b.role_policy === 'object' ? (b.role_policy as Record<string, RuntimeSettings>) : {}
    }
    if (typeof b.specialist_dispatch === 'boolean') p.specialist_dispatch = b.specialist_dispatch
    if (b.deputy !== undefined) {
      if (b.deputy === null) {
        p.deputy = null
      } else {
        const d = b.deputy as Rec
        const botId = String(d.bot_id ?? '')
        const bot = this.bots.find((x) => x.id === botId && x.project_id === id)
        if (!bot) throw new ApiError(400, { reason: 'deputy_bot_not_found' }, 'bad_request')
        if (bot.role !== 'advisor' && bot.role !== 'specialist') throw new ApiError(400, { reason: 'deputy_role_invalid' }, 'bad_request')
        const after = d.after_sec === undefined || d.after_sec === null ? 180 : Number(d.after_sec)
        if (!Number.isFinite(after) || after < 60) throw new ApiError(400, { reason: 'deputy_after_sec_too_small', min: 60 }, 'bad_request')
        p.deputy = { bot_id: botId, after_sec: after }
      }
    }
    this.emit('project_changed', { project_id: id })
    return { project_id: id, needs_restart: false }
  }

  private apiUsageTurns = new Map<string, number>()
  private apiUsage(botId: string) {
    const bot = this.bot(botId)
    if (bot.kind !== 'claude-api') throw new ApiError(400, { error: 'bad_request', reason: 'not_api_bot' }, 'bad request')
    const n = this.apiUsageTurns.get(botId) ?? 3
    const input = 1200 * n
    const cacheRead = 9000 * n
    const cacheCreation = 2500
    const fast = bot.fast === 1
    return {
      bot_id: botId,
      attempts: { total: n + 1, recorded: n, reserved: 1, unknown: 0, failed: 0 },
      cost_microusd: { recorded: 21_400 * n, reserved: 4_163_840, unknown: 0 },
      tokens: { input, output: 480 * n, cache_read: cacheRead, cache_creation: cacheCreation },
      cache_hit_rate: cacheRead / (input + cacheRead + cacheCreation),
      last: { speed: fast ? 'fast' : 'standard', at: now(), input_tokens: 1200, output_tokens: 480, cache_read_input_tokens: 9000, cache_creation_input_tokens: 0 },
    }
  }

  private deleteProject(id: string) {
    const bots = this.bots.filter((x) => x.project_id === id)
    if (bots.some((x) => this.activeRun(x.id))) {
      throw new ApiError(409, { reason: '仍有 Bot 在執行中，請先停止' }, 'conflict')
    }
    this.projects = this.projects.filter((p) => p.id !== id)
    this.bots = this.bots.filter((x) => x.project_id !== id)
    this.emit('project_changed', { project_id: id, deleted: true })
    return null
  }

  private lineageStats(projectId: string) {
    return {
      project_id: projectId,
      lines: [
        {
          line: 'web',
          checkpoint: {
            id: 'mock-cp-1',
            project_id: projectId,
            line: 'web',
            role: 'worker',
            kind: 'codex',
            session_id: '019a16b82ea4f7062ada9d3c819e0e738',
            parent_session_id: null,
            context_tokens: 145000,
            input_tokens: 280000,
            cached_input_tokens: 238000,
            output_tokens: 6500,
            last_api_at: '2026-11-21T10:00:00.000Z',
            head_sha: 'c3e49701c4',
            state: 'checkpoint',
            summary: 'web checkpoint',
            created_at: '2026-11-21T08:00:00.000Z',
            updated_at: '2026-11-21T10:00:00.000Z',
          },
          open_claims_count: 1,
          recent_claims: [],
          tokens: {
            input_tokens: 280000,
            cached_input_tokens: 238000,
            output_tokens: 6500,
            hit_ratio: 0.85,
            saved_input_tokens: 238000,
          },
        },
      ],
    }
  }

  private addBot(projectId: string, b: Rec) {
    const name = String(b.name ?? '').trim()
    if (!isValidBotName(name)) {
      throw new ApiError(400, { reason: `name：${BOT_NAME_HINT}` }, 'bad request')
    }
    if (this.bots.some((x) => x.name === name)) {
      throw new ApiError(409, { reason: `agent name 已被使用：${name}` }, 'conflict')
    }
    if (!this.projects.some((p) => p.id === projectId)) {
      throw new ApiError(404, { reason: 'project not found' }, 'not found')
    }
    if (b.kind === 'claude-api') {
      if (typeof b.model === 'string' && b.model.trim() && !['claude-opus-5-6', 'claude-opus-5-5', 'claude-fable-5-2'].includes(b.model.trim())) throw new ApiError(400, { error: 'bad_request', reason: 'api_bot_model_unsupported' }, 'bad request')
      if (b.identity || b.autostart || b.share_profile || (Array.isArray(b.args) && b.args.length) || (b.env && Object.keys(b.env as Rec).length)) {
        throw new ApiError(400, { error: 'bad_request', reason: 'api_bot_cli_fields_unsupported' }, 'bad request')
      }
    }
    const bot: MockBot = {
      id: ulid('bot'),
      role: b.role === 'scheduler' ? 'scheduler' : null,
      project_id: projectId,
      name,
      kind: toKind(b.kind),
      model: b.kind === 'claude-api' ? (typeof b.model === 'string' && b.model.trim() ? b.model.trim() : 'claude-opus-5-6') : typeof b.model === 'string' && b.model.trim() ? b.model.trim() : null,
      effort: typeof b.effort === 'string' && b.effort.trim() ? b.effort.trim() : b.kind === 'claude-api' ? 'high' : null,
      fast: b.fast === true ? 1 : 0,
      persona: typeof b.persona === 'string' && b.persona.trim() ? b.persona.trim() : null,
      args_json: JSON.stringify(Array.isArray(b.args) ? b.args : []),
      autostart: b.autostart ? 1 : 0,
      inject_hooks: 1,
      auto_approve: b.auto_approve === false ? 0 : 1,
      identity: typeof b.identity === 'string' && b.identity.trim() ? b.identity : null,
      env_json: JSON.stringify(b.env && typeof b.env === 'object' ? b.env : {}),
      managed_by: 'user',
      cwd: typeof b.cwd === 'string' && b.cwd.trim() ? b.cwd.trim() : null,
      created_at: now(),
    }
    if (b.share_profile === 'restricted') {
      if (bot.kind !== 'claude') throw new ApiError(409, { error: 'conflict', reason: 'unsupported_kind' }, 'unsupported kind')
      bot.share_profile = 'restricted'
      bot.auto_approve = 0
      const f = (b.share_folder ?? { kind: 'new', name }) as Rec
      if (f.kind === 'existing' && !String(f.path ?? '').startsWith('/')) {
        throw new ApiError(400, { error: 'bad_request', reason: 'bad_share_folder', message: '既有資料夾要給絕對路徑' }, 'bad request')
      }
      bot.cwd = f.kind === 'existing' ? String(f.path) : `/Users/me/shared-bots/${String(f.name ?? name)}`
      if (!bot.model) bot.model = 'opus'
    } else if (b.share_profile === 'trusted') {
      if (b.confirm_trusted !== true) throw new ApiError(400, { error: 'bad_request', reason: 'confirm_trusted_required' }, 'bad request')
      if (bot.kind !== 'claude') throw new ApiError(409, { error: 'conflict', reason: 'unsupported_kind' }, 'unsupported kind')
      const f = (b.share_folder ?? null) as Rec | null
      if (f && f.kind !== 'existing') throw new ApiError(400, { error: 'bad_request', message: 'trusted share bots use an existing folder' }, 'bad request')
      bot.share_profile = 'trusted'
      bot.cwd = f ? String(f.path) : (this.projects.find((p) => p.id === projectId)?.path ?? null)
    } else if (b.share_folder) {
      throw new ApiError(400, { error: 'bad_request', message: 'share_folder is only for a share_profile' }, 'bad request')
    }
    if (bot.identity) this.checkIdentity(bot.identity, bot.kind)
    this.bots.push(bot)
    this.emit('bot_changed', { bot_id: bot.id })
    return { bot_id: bot.id, name: bot.name }
  }

  private saveOrder(b: Rec) {
    const bots = b.bots && typeof b.bots === 'object' ? (b.bots as Record<string, unknown>) : {}
    for (const [pid, ids] of Object.entries(bots)) {
      if (!Array.isArray(ids)) continue
      const rank = new Map(ids.map((id, i) => [String(id), i]))
      const mine = this.bots.filter((x) => x.project_id === pid)
      const sorted = [...mine].sort((x, y) => (rank.get(x.id) ?? Infinity) - (rank.get(y.id) ?? Infinity))
      let k = 0
      this.bots = this.bots.map((x) => (x.project_id === pid ? sorted[k++] : x))
    }
    if (Array.isArray(b.primary)) {
      const ids = b.primary.map(String)
      const unknown = ids.find((id) => !this.bots.some((x) => x.id === id))
      if (unknown) throw new ApiError(400, { error: 'bad_request', message: `unknown bot ${unknown}` }, 'bad request')
      ids.forEach((id, i) => {
        this.bots.find((x) => x.id === id)!.primary_position = i
      })
    }
    return { ok: true }
  }

  private promote(botId: string, b: Rec) {
    const bot = this.bots.find((x) => x.id === botId)
    if (!bot) throw new ApiError(404, { error: 'not_found', what: 'bot' }, 'not found')
    if (bot.managed_by !== 'child') throw new ApiError(409, { error: 'conflict', reason: 'not_child' }, 'not child')
    const wanted = typeof b.name === 'string' && b.name.trim() ? b.name.trim() : bot.name
    let name = wanted
    for (let n = 1; this.bots.some((x) => x.id !== bot.id && x.name === name); n += 1) name = `${wanted}-${n}`
    bot.name = name
    bot.managed_by = 'user'
    delete bot.parent_bot_id
    return { bot_id: bot.id, name, promoted_from: { bot_id: bot.id, session_id: 'mock-session' }, run_id: null }
  }

  private fork(botId: string, b: Rec) {
    const src = this.bots.find((x) => x.id === botId)
    if (!src) throw new ApiError(404, { error: 'not_found', what: 'bot' }, 'not found')
    const wanted = typeof b.name === 'string' && b.name.trim() ? b.name.trim() : `${src.name.slice(0, 27)}-fork`
    let name = wanted
    for (let n = 1; this.bots.some((x) => x.name === name); n += 1) name = `${wanted}-${n}`
    const created = this.addBot(src.project_id, {
      name,
      kind: src.kind,
      model: src.model,
      effort: src.effort,
      fast: src.fast === 1,
      persona: src.persona,
      args: JSON.parse(src.args_json) as unknown,
      identity: src.identity,
      env: JSON.parse(src.env_json) as unknown,
      auto_approve: src.auto_approve === 1,
      cwd: src.cwd,
    })
    this.addMessage({
      conversation_id: this.conv(created.bot_id),
      turn_id: null,
      bot_id: created.bot_id,
      role: 'system',
      content: `從 ${src.name} fork 出來：接續它到目前為止的完整對話脈絡（mock），之後各走各的。分叉前的訊息請到 ${src.name} 看。`,
      source: 'system',
      incomplete: 0,
    })
    const made = this.bots.findIndex((x) => x.id === created.bot_id)
    const [bot] = this.bots.splice(made, 1)
    this.bots.splice(this.bots.findIndex((x) => x.id === src.id) + 1, 0, bot)
    const { run_id } = this.start(created.bot_id)
    return { ...created, forked_from: { bot_id: src.id, session_id: 'mock-session' }, run_id, start_error: null }
  }

  private checkIdentity(name: string, kind: BotKind) {
    const ident = this.identities.find((x) => x.name === name)
    if (!ident) throw new ApiError(404, { error: 'not_found', what: 'identity' }, 'identity not found')
    if (ident.kind !== kind) {
      throw new ApiError(
        400,
        { error: 'bad_request', message: `identity ${ident.name} 是 ${ident.kind}，bot 是 ${kind}` },
        'bad request',
      )
    }
  }

  private patchBot(id: string, b: Rec) {
    const bot = this.bot(id)
    const run = this.activeRun(id)
    if (bot.kind === 'claude-api' && typeof b.model === 'string' && !['claude-opus-5-6', 'claude-opus-5-5', 'claude-fable-5-2'].includes(b.model.trim())) throw new ApiError(400, { error: 'bad_request', reason: 'api_bot_model_unsupported' }, 'bad request')
    if (b.name !== undefined && run) {
      throw new ApiError(
        409,
        { error: 'conflict', reason: 'cannot rename a bot with an active run', run_id: run.id, bot_id: id },
        'conflict',
      )
    }
    if (typeof b.name === 'string') {
      const name = b.name.trim()
      if (!isValidBotName(name)) {
        throw new ApiError(400, { error: 'bad_request', message: `name：${BOT_NAME_HINT}` }, 'bad request')
      }
      if (this.bots.some((x) => x.id !== id && x.name === name)) {
        throw new ApiError(409, { error: 'conflict', reason: 'bot name already in use', name }, 'conflict')
      }
      bot.name = name
    }
    if (b.identity !== undefined) {
      const name = typeof b.identity === 'string' && b.identity.trim() ? b.identity.trim() : null
      if (name) this.checkIdentity(name, bot.kind)
      bot.identity = name
    }
    if (b.effort !== undefined) {
      bot.effort = typeof b.effort === 'string' && b.effort.trim() ? b.effort.trim() : null
    }
    if (b.runtime_override !== undefined) {
      bot.runtime_override = b.runtime_override && typeof b.runtime_override === 'object' ? (b.runtime_override as RuntimeSettings) : null
    }
    if (b.track !== undefined) {
      bot.track = typeof b.track === 'string' && b.track.trim() ? b.track.trim() : null
    }
    if (b.role !== undefined) {
      bot.role =
        b.role === 'manager' || b.role === 'executor' || b.role === 'advisor' || b.role === 'specialist' || b.role === 'scheduler' ? b.role : null
      if (bot.role !== 'specialist') bot.track = null
    }
    if (bot.role === 'specialist' && !bot.track) {
      throw new ApiError(400, { error: 'track_required' }, 'bad request')
    }
    if (b.manager_use !== undefined) {
      bot.manager_use = Boolean(b.manager_use)
    }
    if (b.model !== undefined) {
      bot.model = typeof b.model === 'string' && b.model.trim() ? b.model.trim() : null
    }
    if (Array.isArray(b.args)) bot.args_json = JSON.stringify(b.args.map((a) => String(a)))
    if (b.env !== undefined) {
      const env: Record<string, string> = {}
      if (b.env && typeof b.env === 'object') for (const [k, v] of Object.entries(b.env as Rec)) env[k] = String(v)
      bot.env_json = JSON.stringify(env)
    }
    if (b.fast !== undefined) bot.fast = b.fast ? 1 : 0
    if (b.persona !== undefined) bot.persona = typeof b.persona === 'string' && b.persona.trim() ? b.persona.trim() : null
    if (b.autostart !== undefined) bot.autostart = b.autostart ? 1 : 0
    if (b.auto_approve !== undefined) bot.auto_approve = b.auto_approve ? 1 : 0
    if (b.inject_hooks !== undefined) bot.inject_hooks = b.inject_hooks ? 1 : 0
    if (b.primary !== undefined) bot.is_primary = b.primary ? 1 : 0
    this.emit('bot_changed', { bot_id: id })
    const LAUNCH_FIELDS = ['model', 'effort', 'fast', 'persona', 'args', 'identity', 'env', 'auto_approve', 'inject_hooks']
    let needs_restart = run !== undefined && LAUNCH_FIELDS.some((k) => b[k] !== undefined)
    const only = (...fields: string[]) =>
      fields.every((f) => b[f] !== undefined) && LAUNCH_FIELDS.filter((k) => !fields.includes(k)).every((k) => b[k] === undefined)
    const within = (...fields: string[]) => LAUNCH_FIELDS.filter((k) => !fields.includes(k)).every((k) => b[k] === undefined)
    let deferred = false
    if (needs_restart && bot.kind === 'codex' && within('model', 'effort', 'fast')) {
      const busy = run && (run.agent_status === 'working' || run.agent_status === 'blocked')
      const midTurn = busy && run.agent_status === 'working' && only('fast') && !this.composerDrafts.has(id)
      if (busy && !midTurn) {
        deferred = true
        needs_restart = false
        this.deferredLive.add(id)
        const runId = run.id
        later(() => {
          this.deferredLive.delete(id)
          const r = this.runs.find((x) => x.id === runId)
          if (!r) return
          r.runtime_model = bot.model
          r.runtime_effort = bot.effort
          r.runtime_fast = bot.fast === 1
          this.emitBotStatus(id)
          this.emit('bot_changed', { bot_id: id })
        }, 4000)
      } else needs_restart = false
    }
    if (needs_restart && bot.kind === 'grok' && (only('model') || only('model', 'effort')) && bot.model) needs_restart = false
    if (needs_restart && isClaudeHarness(bot.kind) && only('model') && bot.model) needs_restart = false
    if (needs_restart && isClaudeHarness(bot.kind) && only('effort') && bot.effort) needs_restart = false
    if (!needs_restart && !deferred && run) {
      if (b.model !== undefined) run.runtime_model = bot.model
      if (b.effort !== undefined) run.runtime_effort = bot.effort
      if (b.fast !== undefined) run.runtime_fast = bot.fast === 1
    }
    if (run) this.emitBotStatus(id)
    const touchedLive = bot.kind === 'codex' && run !== undefined && within('model', 'effort', 'fast') && ['model', 'effort', 'fast'].some((k) => b[k] !== undefined)
    return {
      needs_restart,
      ...(touchedLive
        ? { live_apply: { fields: ['fast'], applied: !deferred, deferred, reason: deferred ? (run?.agent_status === 'working' && only('fast') ? 'codex: busy_not_ready' : 'slash_gate: agent_busy') : null } }
        : {}),
    }
  }

  private rewind(botId: string, b: Rec) {
    const bot = this.bot(botId)
    if (!(bot.kind === 'claude' || (bot.kind === 'agy' && bot.inject_hooks === 1))) throw new ApiError(409, { reason: 'unsupported_kind', message: '只有 claude 與 AG Man 啟動的 agy 能倒回。' }, 'conflict')
    const id = typeof b.message_id === 'string' ? b.message_id : ''
    const mine = this.messages.filter((m) => m.bot_id === botId)
    const i = mine.findIndex((m) => m.id === id)
    if (i < 0) throw new ApiError(404, { error: 'not_found', what: 'message' }, 'not found')
    if (mine[i].role !== 'user') throw new ApiError(409, { reason: 'not_a_user_message', message: '只能倒回到一則使用者訊息。' }, 'conflict')
    this.composerDrafts.gateRewind(botId, b)
    const at = now()
    const hit = mine.slice(i).filter((m) => !m.rewound_at)
    for (const m of hit) m.rewound_at = at
    this.emit('messages_rewound', { bot_id: botId, message_id: id, rewound_at: at })
    return { rewound: true, message_id: id, text: mine[i].content, hidden: hit.length, pane_cleared: true }
  }

  private restart(botId: string) {
    const run = this.activeRun(botId)
    if (run) {
      const inFlight = this.turns.find((t) => t.run_id === run.id && t.status === 'in_flight')
      if (inFlight) this.updateTurn(inFlight, { status: 'failed', completed_at: now() })
      run.state = 'stopped'
      setAgentStatus(run, 'unknown')
      run.ended_at = now()
      this.emitBotStatus(botId)
      this.addMessage({
        conversation_id: this.conv(botId),
        turn_id: null,
        bot_id: botId,
        role: 'system',
        content: L('套用新設定，重新啟動中（mock）。', 'Applying the new settings and restarting (mock).'),
        source: 'system',
        incomplete: 0,
      })
    }
    return this.start(botId)
  }

  markComposerUnreadable(botId: string) {
    const run = this.activeRun(botId)
    if (!run) return
    run.composer_unreadable = true
    this.emitBotStatus(botId)
  }

  private async recheckStatus(botId: string) {
    const { kind } = this.bot(botId)
    if (kind === 'claude-api' || kind === 'openai-api') throw new ApiError(422, { error: 'recheck_requires_terminal' }, 'unprocessable')
    const run = this.activeRun(botId)
    if (!run || run.state !== 'running') throw new ApiError(409, { reason: 'no_active_run' }, 'conflict')
    await new Promise<void>((resolve) => later(resolve, 600))
    const status = { state: run.state, agent_status: run.agent_status }
    const turn = this.turns.find((t) => t.run_id === run.id && t.status === 'in_flight')
    const outcome = run.composer_unreadable || run.agent_status === 'unknown' ? 'unreadable'
      : run.agent_status === 'idle' && turn ? 'turn_open' : run.agent_status
    return {
      run_id: run.id, outcome, before: status, after: status,
      changed: { status: false, turn: false, composer_warning: false },
      turn_id: turn?.id ?? null, queued_scheduled: false,
      ...(outcome === 'unreadable' ? { suggest: 'restart', reason: 'missing_composer' } : { reason: outcome }),
    }
  }

  private cliUpdateRunning = new Set<string>()
  private cliUpdate(host: string, b: Rec) {
    const kind = String(b.kind ?? '')
    if (kind !== 'codex' && kind !== 'claude') throw new ApiError(400, { error: 'bad_request', message: 'kind 目前只收 claude 或 codex' }, 'bad request')
    if (this.cliUpdateRunning.has(host)) {
      throw new ApiError(409, { error: 'conflict', reason: 'cli_update_in_progress', host, message: `${host} 已經在安裝 ${kind}` }, 'conflict')
    }
    this.cliUpdateRunning.add(host)
    const update_id = ulid('cliup')
    const hostOf = (botId: string) => this.projects.find((p) => p.id === this.bot(botId).project_id)?.host ?? 'local'
    let targets: MockBot[]
    let from: string
    let to: string
    if (kind === 'claude') {
      const item = this.upstreamItems.find((old) => old.kind === 'claude')
      to = String(item?.target_version ?? '')
      const row = Array.isArray(item?.hosts) ? (item.hosts as Rec[]).find((entry) => entry.host === host) : undefined
      from = typeof row?.installed_version === 'string' ? row.installed_version : '讀取失敗'
      targets = this.bots.filter((x) => x.kind === 'claude' && hostOf(x.id) === host && this.activeRun(x.id)?.update_notice?.includes('需安裝'))
    } else {
      targets = this.bots.filter((x) => x.kind === 'codex' && hostOf(x.id) === host && this.activeRun(x.id)?.update_notice?.includes('需安裝'))
      const notice = targets.map((x) => this.activeRun(x.id)?.update_notice ?? '').find(Boolean) ?? ''
      ;[from = '0.155.1', to = '0.157.0'] = notice.match(/\d+(?:\.\d+)+/g) ?? []
    }
    if (!to || String(b.target_version ?? '') !== to) {
      this.cliUpdateRunning.delete(host)
      throw new ApiError(409, { error: 'conflict', reason: 'stale_target', host, current_target: to || null, message: `${host} 的 ${kind} 現在要裝的是 ${to || '未知版本'}` }, 'conflict')
    }
    const base = { update_id, host, kind, target_version: to }
    const steps: [number, string, Rec][] = [
      [200, 'checking', {}],
      [700, 'installing', { from }],
      [2600, 'verifying', { from }],
    ]
    if (kind === 'codex') steps.push([3200, 'restarting', { from, to }])
    for (const [at, phase, extra] of steps) later(() => this.emit('cli_update_progress', { ...base, phase, ...extra }), at)
    later(() => {
      for (const x of targets) {
        const run = this.activeRun(x.id)
        if (run) run.update_notice = kind === 'claude'
          ? `磁碟上已是 ${to}（這個 run 跑的是 ${from}）· 重啟套用`
          : `codex 有新版 ${to}（這個 run 跑的是 ${from}），已安裝，重啟套用`
        this.emitBotStatus(x.id)
      }
      this.cliUpdateRunning.delete(host)
      if (kind === 'claude') {
        const old = this.upstreamItems.find((entry) => entry.kind === 'claude')
        const hosts = Array.isArray(old?.hosts) ? (old.hosts as Rec[]).map((entry) => {
          if (entry.host !== host) return entry
          return { ...entry, installed_version: to, error: null, behind: false }
        }) : []
        const hasUpdate = hosts.some((entry) => entry.behind === true || (entry.installed_version !== null && entry.installed_version !== to))
        const item = { ...old, kind: 'claude', target_version: to, has_update: hasUpdate, hosts, text: hasUpdate ? old?.text ?? null : null, notify: null }
        this.upstreamItems = [...this.upstreamItems.filter((entry) => entry.kind !== 'claude'), item]
        this.emit('upstream_update', item)
        this.emit('cli_update_done', { ...base, ok: true, from, to, notices_updated: targets.length, restart: null, restart_required: true, restart_status: 'manual' })
      } else {
        const restart = this.restartIdle({ kind: 'codex', host })
        this.emit('cli_update_done', { ...base, ok: true, from, to, notices_updated: targets.length, restart })
      }
    }, kind === 'claude' ? 2800 : 3400)
    return { ...base, started: true }
  }

  private updateChain(installs: Rec[]) {
    const chain_id = ulid('chain')
    const started = installs.map((i) => this.cliUpdate(String(i.host ?? ''), { kind: i.kind, target_version: i.target_version }))
    later(() => {
      const restarts = installs.map((i) => this.restartIdle({ kind: String(i.kind), host: String(i.host) }))
      this.emit('update_chain_done', { chain_id, ok: true, restarts, scheduled: [], errors: [] })
    }, 3800)
    return { chain_id, started, rejected: [] }
  }

  private restartIdle(scope?: { kind: string; host: string }) {
    const batch_id = ulid('batch')
    const planned: { bot_id: string; name: string }[] = []
    const skipped: { bot_id: string; name: string; reason: string; reason_label: string }[] = []
    for (const bot of this.bots) {
      if (scope ? bot.kind !== scope.kind || (this.projects.find((p) => p.id === bot.project_id)?.host ?? 'local') !== scope.host : !isClaudeHarness(bot.kind)) continue
      const run = this.activeRun(bot.id)
      if (!run?.update_notice) continue
      const inFlight = this.turns.some((t) => t.run_id === run.id && t.status === 'in_flight')
      const why =
        run.state !== 'running'
          ? ['not_running', '還在啟動或關閉中']
          : run.agent_status === 'working'
            ? ['working', '正在跑，重啟會把這一回合砍掉']
            : run.agent_status === 'blocked'
              ? ['blocked', '卡在提問，等人回答']
              : run.agent_status !== 'idle'
                ? ['unknown_status', '狀態不明，不確定它在不在忙']
                : inFlight
                  ? ['turn_in_flight', '還有一回合沒收掉']
                  : null
      if (why) skipped.push({ bot_id: bot.id, name: bot.name, reason: why[0], reason_label: why[1] })
      else planned.push({ bot_id: bot.id, name: bot.name })
    }
    const total = planned.length
    const ok: { bot_id: string; name: string; run_id: string }[] = []
    planned.forEach((t, i) => {
      later(
        () => {
          this.emit('bots_restart_progress', { batch_id, index: i + 1, total, ...t, status: 'restarting' })
        },
        600 + i * 1600,
      )
      later(
        () => {
          const run_id = this.restart(t.bot_id).run_id
          ok.push({ ...t, run_id })
          this.emit('bots_restart_progress', { batch_id, index: i + 1, total, ...t, status: 'ok' })
          if (ok.length === total) this.emit('bots_restart_done', { batch_id, ok, failed: [], skipped })
        },
        1400 + i * 1600,
      )
    })
    if (total === 0) later(() => this.emit('bots_restart_done', { batch_id, ok: [], failed: [], skipped }), 300)
    return { batch_id, total, planned, skipped }
  }

  private deleteBot(id: string) {
    this.bot(id)
    const run = this.activeRun(id)
    if (run) {
      const inFlight = this.turns.find((t) => t.run_id === run.id && t.status === 'in_flight')
      if (inFlight) this.updateTurn(inFlight, { status: 'failed', completed_at: now() })
      run.state = 'stopped'
      setAgentStatus(run, 'unknown')
      run.ended_at = now()
      this.emitBotStatus(id)
    }
    const gone = this.bot(id)
    this.deletedBots.unshift({ bot: gone, deleted_at: now() })
    this.bots = this.bots.filter((x) => x.id !== id)
    this.emit('bot_changed', { bot_id: id, deleted: true })
    return {}
  }

  private restoreBot(id: string) {
    const i = this.deletedBots.findIndex((d) => d.bot.id === id)
    if (i < 0) {
      if (this.bots.some((b) => b.id === id)) throw new ApiError(409, { reason: 'bot is not deleted', bot_id: id }, 'conflict')
      throw new ApiError(404, { what: 'bot' }, 'not found')
    }
    const { bot } = this.deletedBots[i]
    const taken = this.bots.find((b) => b.project_id === bot.project_id && b.name === bot.name)
    if (taken) throw new ApiError(409, { reason: 'bot name already in use in this project', bot_id: id, name: bot.name, taken_by: taken.id }, 'conflict')
    this.deletedBots.splice(i, 1)
    this.bots.push(bot)
    this.emit('bot_changed', { bot_id: id })
    this.emit('project_changed', { project_id: bot.project_id })
    return { bot_id: id }
  }

  private start(botId: string) {
    const bot = this.bot(botId)
    const project = this.projects.find((p) => p.id === bot.project_id)
    if (project && project.host !== 'local') {
      const h = this.hosts.find((x) => x.name === project.host)
      if (!h?.connected) {
        throw new ApiError(409, { error: 'conflict', reason: `主機 ${project.host} 未連線` }, 'conflict')
      }
    }
    const existing = this.activeRun(botId)
    if (existing) throw new ApiError(409, { error: 'conflict', reason: 'active run already exists', run_id: existing.id }, 'conflict')
    const run: MockRun = {
      send_now_supported: isClaudeHarness(this.bot(botId).kind),
      id: ulid('run'),
      bot_id: botId,
      state: 'starting',
      agent_status: 'unknown',
      workspace_id: 'ws_demo',
      pane_id: `w${this.runs.length + 1}:p${String.fromCharCode(65 + (this.runs.length % 26))}`,
      own_tab: false,
      adopted: 0,
      native_session_id: null,
      transcript_path: null,
      status: null,
      status_line: null,
      update_notice: null,
      turn_error: null,
      runtime_model: bot.model,
      runtime_effort: bot.effort,
      runtime_fast: bot.fast === 1,
      runtime_identity: bot.identity ?? '',
      agent_status_since: now(),
      started_at: now(),
      ended_at: null,
    }
    this.runs.push(run)
    this.emitBotStatus(botId)
    later(() => {
      if (run.state !== 'starting') return
      run.state = 'running'
      setAgentStatus(run, 'idle')
      run.native_session_id = ulid('sess')
      if (this.bot(botId).kind !== 'grok') {
        run.cache_ttl_secs = isClaudeHarness(this.bot(botId).kind) || this.bot(botId).kind === 'codex' ? 3600 : this.bot(botId).kind === 'claude-api' ? 300 : null
        const age = (this.bot(botId).kind === 'codex' ? mockSessionOverride('mock_codex_ctx')?.idle : undefined) ?? MOCK_CACHE_AGE_MIN[this.runs.indexOf(run) % MOCK_CACHE_AGE_MIN.length]
        run.last_api_at = new Date(Date.now() - age * 60_000).toISOString()
      }
      if (this.bot(botId).kind === 'codex') {
        const cx = mockSessionOverride('mock_codex_ctx')
        run.prompt_cache = cx ? { source: 'rollout_estimate', warm: Date.parse(run.last_api_at ?? now()) + 3600_000 > Date.now(), expires_at: Math.round(Date.parse(run.last_api_at ?? now()) / 1000) + 3600, ttl_secs: 3600, recache_tokens_if_cold: cx.used, context_used_tokens: cx.used, context_size: cx.size, context_used_pct: null, cold_five_hour_pct: cx.pct ?? null } : null
        const window = this.quota.codex?.five_hour as Rec | undefined
        if (cx?.left != null && window) {
          window.used_pct = 100 - cx.left
          this.emit('quota_updated', { kind: 'codex', host: 'local', quota: withQuotaFlags(this.quota.codex) })
        }
        const warnings = typeof sessionStorage === 'undefined' ? null : sessionStorage.getItem('mock_codex_warnings')
        if (warnings) {
          run.status_json = { codex_warnings: Number(warnings) }
        }
      }
      if (this.bot(botId).kind === 'agy') {
        const ag = mockSessionOverride('mock_agy_ctx')
        run.status = ag ? { context_window: { total_input_tokens: ag.used } } : null
        run.status_json = run.status
      }
      if (isClaudeHarness(this.bot(botId).kind)) {
        run.status = claudeStatusJson(this.projects.find((p) => p.id === this.bot(botId).project_id)?.path ?? '~')
        run.status_json = run.status
        const resumed = typeof sessionStorage === 'undefined' ? null : sessionStorage.getItem('mock_resume_cache')
        run.resume_cache = resumed ? (JSON.parse(resumed) as Record<string, unknown>) : null
        run.status_line = 'tony… | OP5 | 26% | 5h 85% | 7d 27% | $18.67'
        const cl = mockSessionOverride('mock_claude_cold')
        run.prompt_cache = cl ? { source: 'statusline', warm: false, expires_at: Math.round(Date.now() / 1000) - 60, ttl_secs: 3600, recache_tokens_if_cold: cl.used, context_used_tokens: cl.used, context_size: cl.size, context_used_pct: null, cold_seven_day_pct: cl.pct ?? null, cold_usd: (cl.used / 1e6) * 16, warm_usd: (cl.used / 1e6) * 0.2 } : null
        if (this.bot(botId).name === 'am-claude') run.update_notice = 'Update installed · Restart to update'
        if (this.bot(botId).name === 'am-claude') run.prompt_suggestion = L('跑一次完整測試，確認都綠再收尾', 'Run the full test suite and wrap up once it is green')
        if (this.bot(botId).name === 'am-claude-2') {
          run.update_notice = 'Update installed · Restart to update'
          setAgentStatus(run, 'working')
        }
        if (this.bot(botId).name === 'am-claude') {
          run.turn_error = 'API Error: Connection lost mid-response. The response above may be incomplete.'
        }
      }
      this.emitBotStatus(botId)
      this.addMessage({
        conversation_id: this.conv(botId),
        turn_id: null,
        bot_id: botId,
        role: 'system',
        content: L(`Run ${run.id} 已啟動（mock）。`, `Run ${run.id} started (mock).`),
        source: 'system',
        incomplete: 0,
      })
    }, 1400)
    return { run_id: run.id }
  }

  private previews = new Map<string, { status: string; port: number | null; dir: string | null; pane_id: string | null; error: string | null; started_at: string | null; source?: string | null; pid?: number | null; command?: string | null }>()

  private previewOf(botId: string) {
    this.bot(botId)
    return { ...(this.previews.get(botId) ?? { status: 'off' }), ...this.previewHints(botId) }
  }

  private previewHost(botId: string): string {
    return this.projects.find((p) => p.id === this.bot(botId).project_id)?.host ?? 'local'
  }

  private previewTicket(botId: string) {
    const pv = this.previews.get(botId)
    if (this.previewHost(botId) === 'local' || pv?.status !== 'running') throw new ApiError(409, { error: 'conflict', reason: 'preview_not_running', bot_id: botId }, 'preview_not_running')
    return { url: `http://127.0.0.1:7800/__agm_preview/enter?t=mock-${Date.now()}`, expires_in: 60, single_preview: true }
  }

  private previewHints(botId: string) {
    const host = this.previewHost(botId)
    if (host !== 'local') {
      const dir = this.projects.find((p) => p.id === this.bot(botId).project_id)?.path ?? '/Users/me/project'
      return {
        lan: true, host, remote: true, spawn_supported: false, candidates: [], command: null,
        others: [
          { port: 5173, dir: `${dir}/web`, pid: 7101, relation: 'same_dir', kind: 'vite', repo: dir.split('/').pop() ?? null },
          { port: 3000, dir: '/Users/me/project/other-app', pid: 7102, relation: 'other', kind: 'next', repo: 'other-app' },
        ],
      }
    }
    const base = this.bot(botId).cwd ?? '/Users/me/project/agents-manager'
    const root = this.projects.find((p) => p.id === this.bot(botId).project_id)?.path ?? base
    return {
      lan: true,
      candidates: this.bot(botId).name === 'am-claude-2' ? [] : [{ dir: `${base}/web`, command: 'bunx vite' }, { dir: `${base}/apps/web`, command: 'bun run dev' }],
      others: [
        { port: 5241, dir: `${base}/web`, pid: 4101, relation: 'same_dir', kind: 'vite', repo: 'agents-manager' },
        { port: 6006, dir: `${root}/web`, pid: 4102, relation: 'same_dir', kind: 'storybook', repo: 'agents-manager' },
        { port: 3000, dir: `${root}/apps/admin-bff-hono`, pid: 4103, relation: 'same_dir', kind: 'unknown', repo: 'agents-manager' },
        { port: 5556, dir: `${root}/apps/admin-bff-hono`, pid: 4104, relation: 'same_dir', kind: 'unknown', repo: 'agents-manager' },
        { port: 4000, dir: `${root}/apps/ffi-server`, pid: 4105, relation: 'same_dir', kind: 'unknown', repo: 'agents-manager' },
        { port: 5173, dir: '/Users/me/project/agents-manager-main/web', pid: 4242, relation: 'same_repo', kind: 'vite', repo: 'agents-manager' },
        { port: 3001, dir: '/Users/me/project/sample-agents/projects/wt/webui/apps/web', pid: 4377, relation: 'other', kind: 'vite', repo: 'sample-agents' },
        { port: 3200, dir: '/Users/me/project/sample-agents/projects/wt/litware-ops', pid: 44112, relation: 'other', kind: 'next', repo: 'litware-ops' },
      ],
    }
  }

  private setPreviewState(botId: string, patch: Record<string, unknown>) {
    const cur = this.previews.get(botId) ?? { status: 'off', port: null, dir: null, pane_id: null, error: null, started_at: null }
    const next = { ...cur, ...patch }
    this.previews.set(botId, next)
    this.emit('preview_changed', { bot_id: botId, status: next.status, port: next.port })
    return next
  }

  private startPreview(botId: string, body: Record<string, unknown> = {}) {
    const bot = this.bot(botId)
    if (bot.parent_bot_id || bot.managed_by === 'child') {
      throw new ApiError(409, { reason: 'not_top_level' }, 'not_top_level')
    }
    const cur = this.previews.get(botId)
    if (cur && (cur.status === 'starting' || cur.status === 'running')) return cur
    const host = this.previewHost(botId)
    if (host !== 'local' && body.mode !== 'attach') {
      const hit = this.previewHints(botId).others.find((o) => o.relation === 'same_dir')
      if (body.mode === 'spawn' || !hit) throw new ApiError(409, { error: 'conflict', reason: 'remote_spawn_unsupported', bot_id: botId, host }, 'remote_spawn_unsupported')
      return { ...this.setPreviewState(botId, { status: 'running', port: hit.port, dir: hit.dir, pane_id: null, error: null, started_at: now(), source: 'attached', pid: hit.pid, host }), ...this.previewHints(botId) }
    }
    if (bot.name === 'am-claude-2' && body.mode !== 'attach') {
      const b = bot.cwd ?? '/Users/me/project/agents-manager'
      const tried = [b, `${b}/web`, ...['web', 'admin', 'docs', 'site', 'ui'].flatMap((n) => [`${b}/apps/${n}`, `${b}/packages/${n}`])].map((d) => `${d}/vite.config.{ts,mts,js,mjs} 或 package.json 的 dev script`)
      throw new ApiError(409, { reason: 'no_vite_config', tried }, 'no_vite_config')
    }
    if (body.mode === 'attach') {
      const port = Number(body.port)
      const other = this.previewHints(botId).others.find((o) => o.port === port)
      if (!other) throw new ApiError(409, { error: 'conflict', reason: 'not_vite', bot_id: botId, port }, 'not_vite')
      const wantPid = typeof body.pid === 'number' ? body.pid : null
      const wantDir = typeof body.dir === 'string' ? body.dir : null
      if ((wantPid !== null && wantPid !== other.pid) || (wantDir !== null && wantDir.replace(/\/+$/, '') !== other.dir.replace(/\/+$/, ''))) {
        throw new ApiError(409, { error: 'conflict', reason: 'stale_selection', bot_id: botId, port, pid: other.pid, dir: other.dir }, 'stale_selection')
      }
      return { ...this.setPreviewState(botId, { status: 'running', port, dir: other.dir, pane_id: null, error: null, started_at: now(), source: 'attached', pid: other.pid }), ...this.previewHints(botId) }
    }
    const used = new Set([...this.previews.values()].map((p) => p.port))
    let port = 5180
    while (used.has(port)) port += 1
    const dir = typeof body.dir === 'string' && body.dir ? body.dir : `${bot.cwd ?? '/Users/me/project/agents-manager'}/web`
    const starting = this.setPreviewState(botId, { status: 'starting', port, dir, pane_id: `mock-pv-${port}`, error: null, started_at: now(), source: 'spawned', pid: null, command: 'bunx vite' })
    later(() => {
      if (this.previews.get(botId)?.status === 'starting') this.setPreviewState(botId, { status: 'running' })
    }, 1200)
    return starting
  }

  private stopPreview(botId: string) {
    this.bot(botId)
    this.previews.delete(botId)
    this.emit('preview_changed', { bot_id: botId, status: 'off', port: null })
    return { status: 'off' }
  }

  private stop(botId: string) {
    const run = this.activeRun(botId)
    if (!run) return null
    run.state = 'stopping'
    this.emitBotStatus(botId)
    const inFlight = this.turns.find((t) => t.run_id === run.id && t.status === 'in_flight')
    if (inFlight) this.updateTurn(inFlight, { status: 'failed', completed_at: now() })
    later(() => {
      run.state = 'stopped'
      setAgentStatus(run, 'unknown')
      run.ended_at = now()
      this.emitBotStatus(botId)
      this.addMessage({
        conversation_id: this.conv(botId),
        turn_id: null,
        bot_id: botId,
        role: 'system',
        content: L('Bot 已停止（mock）。', 'Bot stopped (mock).'),
        source: 'system',
        incomplete: 0,
      })
    }, 700)
    return { ok: true }
  }

  private interrupt(botId: string, b: Rec = {}) {
    const run = this.activeRun(botId)
    if (!run) throw new ApiError(409, { reason: 'Bot 未在執行中' }, 'conflict')
    const inFlight = this.turns.find((t) => t.run_id === run.id && t.status === 'in_flight')
    if (typeof b.turn_id === 'string' && b.turn_id !== inFlight?.id) {
      throw new ApiError(
        409,
        { error: 'conflict', reason: 'turn_not_in_flight', turn_id: b.turn_id, in_flight_turn_id: inFlight?.id ?? null, esc_sent: false },
        'turn_not_in_flight',
      )
    }
    if (inFlight) {
      this.updateTurn(inFlight, { status: 'failed', completed_at: now() })
      this.addMessage({ conversation_id: inFlight.conversation_id, turn_id: inFlight.id, bot_id: botId, role: 'system', content: 'interrupted by user', source: 'system', incomplete: 0 })
    }
    setAgentStatus(run, 'idle')
    this.emitBotStatus(botId)
    this.addMessage({
      conversation_id: this.conv(botId),
      turn_id: null,
      bot_id: botId,
      role: 'system',
      content: L('已送出 esc（interrupt）。', 'Sent esc (interrupt).'),
      source: 'system',
      incomplete: 0,
    })
    return { ok: true }
  }

  private abort(botId: string, runId: string | null, turnId: string | null) {
    const run = this.activeRun(botId)
    if (turnId && (run?.id !== runId || !this.turns.some((t) => t.id === turnId && t.run_id === runId && t.status === 'in_flight'))) {
      throw new ApiError(409, { reason: 'abort_target_changed' }, 'conflict')
    }
    const stuck = this.turns.filter((t) => {
      if (turnId && t.id !== turnId) return false
      const conv = this.conversations.get(botId)
      if (t.conversation_id !== conv) return false
      return t.status === 'in_flight' || t.delivery === 'unknown'
    })
    for (const t of stuck) {
      this.updateTurn(t, { status: 'failed', delivery: t.delivery === 'unknown' ? 'failed' : t.delivery, completed_at: now() })
      this.addMessage({
        conversation_id: t.conversation_id,
        turn_id: t.id,
        bot_id: botId,
        role: 'system',
        content: '回合已由使用者強制中止',
        source: 'system',
        incomplete: 0,
      })
    }
    const prevStatus = run?.agent_status ?? ''
    const statusSettled = Boolean(run) && (prevStatus === 'working' || prevStatus === 'blocked' || prevStatus === 'unknown')
    if (run) {
      setAgentStatus(run, 'idle')
      this.emitBotStatus(botId)
    }
    return {
      aborted: stuck.map((t) => t.id),
      keys_sent: Boolean(run),
      key_error: run ? null : 'no active run',
      status: run ? 'idle' : '',
      status_settled: statusSettled,
    }
  }

  private login(botId: string) {
    const bot = this.bots.find((x) => x.id === botId)
    if (!bot) throw new ApiError(404, { error: 'not_found', what: 'bot' }, 'not found')
    if (bot.kind === 'codex') {
      throw new ApiError(
        400,
        { error: 'login_unsupported', kind: bot.kind, message: 'codex has no in-session login command' },
        'bad request',
      )
    }
    const run = this.activeRun(botId)
    if (!run) throw new ApiError(409, { error: 'conflict', reason: 'not_running', bot_id: botId }, 'conflict')
    if (run.state !== 'running') {
      throw new ApiError(409, { error: 'conflict', reason: 'not_running', bot_id: botId, run_id: run.id }, 'conflict')
    }
    if (run.agent_status === 'working' || run.agent_status === 'blocked') {
      throw new ApiError(409, { error: 'conflict', reason: 'agent_busy', bot_id: botId, run_id: run.id }, 'conflict')
    }
    if (this.turns.some((t) => t.run_id === run.id && t.status === 'in_flight')) {
      throw new ApiError(409, { error: 'conflict', reason: 'turn_in_flight', bot_id: botId, run_id: run.id }, 'conflict')
    }
    this.addMessage({
      conversation_id: this.conv(botId),
      turn_id: null,
      bot_id: botId,
      role: 'system',
      content: '已送出 /login，agent 會停在登入畫面，完成登入前不會工作。',
      source: 'system',
      incomplete: 0,
    })
    return { run_id: run.id, kind: bot.kind, command: '/login' }
  }

  private refuseHandedOff(botId: string) {
    const bot = this.bots.find((x) => x.id === botId)
    const to = this.projects.find((p) => p.id === bot?.project_id)?.handed_off_to
    if (!to) return
    throw new ApiError(
      409,
      {
        error: 'conflict',
        reason: 'handed_off',
        bot_id: botId,
        handed_off_to: to,
        message: `這個專案已移交給 ${to} 的 daemon 管理，這裡不替它開、關、送 prompt 或操作 pane；要收回請先清掉專案的「已移交」。`,
      },
      'handed_off',
    )
  }

  private mockReplyQuote(botId: string, raw: unknown): MockMessage['reply_quote'] {
    if (!raw || typeof raw !== 'object') return null
    const r = raw as Rec
    const target = this.messages.find((m) => m.id === r.message_id && m.bot_id === botId)
    if (!target) return null
    const quote = typeof r.quote === 'string' ? r.quote.trim() : ''
    if (!quote) return null
    return { message_id: target.id, who: target.role === 'assistant' ? 'assistant' : 'user', when: localClock(target.created_at), quote }
  }

  private prompt(botId: string, b: Rec, groupId: string | null = null, replyOverride: string | null = null) {
    this.refuseHandedOff(botId)
    if (b.cache_ttl !== undefined) {
      if (b.cache_ttl !== '5m' && b.cache_ttl !== '1h') throw new ApiError(400, { error: 'bad_request', reason: 'cache_ttl_invalid' }, 'bad request')
      if (this.bot(botId).kind !== 'claude-api') throw new ApiError(400, { error: 'bad_request', reason: 'cache_ttl_api_bot_only' }, 'bad request')
      const run = this.activeRun(botId)
      if (run) run.cache_ttl_secs = b.cache_ttl === '1h' ? 3600 : 300
    }
    const run = this.activeRun(botId)
    if (b.start_if_stopped === true && (!run || run.state === 'starting')) return this.promptStarting(botId, b)
    if (!run) throw new ApiError(409, { error: 'conflict', reason: 'bot has no active run' }, 'conflict')
    if (run.state !== 'running') {
      throw new ApiError(409, { error: 'conflict', reason: 'run is not running', state: run.state }, 'conflict')
    }
    if (run.agent_status === 'blocked' && b.queue_if_busy !== true) {
      throw new ApiError(409, { error: 'conflict', reason: 'agent is blocked; answer the prompt first' }, 'conflict')
    }
    const clientRequestId = typeof b.client_request_id === 'string' ? b.client_request_id : null
    if (clientRequestId) {
      const dup = this.turns.find((t) => t.client_request_id === clientRequestId)
      if (dup) return { turn_id: dup.id, message_id: null, delivery: dup.status === 'queued' ? 'queued' : dup.delivery }
    }
    const busy = this.turns.find((t) => t.run_id === run.id && t.status === 'in_flight')
    const wantSendNow = b.send_now === true
    const canSendNow = wantSendNow && isClaudeHarness(this.bot(botId)?.kind)
    if (busy && !canSendNow && b.queue_if_busy !== true) {
      const why = wantSendNow
        ? {
            send_now_refused: 'send_now_unsupported_kind',
            send_now_message: '插隊送出只有 claude 有（2.1.275 的 send-now 鍵）；這顆 bot 照舊排隊。',
          }
        : {}
      throw new ApiError(409, { error: 'conflict', reason: 'a turn is already in flight', turn_id: busy.id, ...why }, 'conflict')
    }
    if (run.keep_warm_replied_at || run.keep_warm_skip) {
      run.keep_warm_replied_at = null
      run.keep_warm_skip = false
      this.emitBotStatus(botId)
    }
    const interrupting = Boolean(busy && canSendNow)
    if (busy && interrupting) {
      this.updateTurn(busy, { status: 'failed', completed_at: now() })
      this.addMessage({
        conversation_id: busy.conversation_id,
        turn_id: busy.id,
        bot_id: botId,
        role: 'system',
        content: '被插隊送出打斷（claude send-now）',
        source: 'system',
        incomplete: 0,
      })
    }
    const unknown = this.turns.find((t) => t.run_id === run.id && t.delivery === 'unknown')
    if (unknown) {
      throw new ApiError(
        409,
        { error: 'conflict', reason: 'a previous turn has unknown delivery; abandon it first', turn_id: unknown.id },
        'conflict',
      )
    }

    const queueForIdle = b.queue_if_busy === true && !canSendNow && (Boolean(busy) || run.agent_status !== 'idle')
    if (queueForIdle) {
      const userQueued = this.turns
        .filter((t) => t.bot_id === botId && t.status === 'queued' && t.awaits_idle === 1 && (t.queue_class ?? 'user') === 'user')
        .sort((a, z) => a.created_at.localeCompare(z.created_at) || a.id.localeCompare(z.id))
      if (userQueued.length >= 3) {
        const oldest = userQueued[0]
        throw new ApiError(
          409,
          { error: 'conflict', reason: 'queue_slot_taken', limit: 3, queued: userQueued.length, turn_id: oldest.id, holder: { kind: 'user' } },
          'conflict',
        )
      }
      const text = this.composerDrafts.gate(botId, b)
      const attachIds = Array.isArray(b.attachments) ? b.attachments.filter((x): x is string => typeof x === 'string') : []
      const turn: MockTurn = {
        id: ulid('turn'),
        conversation_id: this.conv(botId),
        run_id: run.id,
        bot_id: botId,
        origin: 'web',
        status: 'queued',
        delivery: 'pending',
        client_request_id: clientRequestId,
        created_at: now(),
        completed_at: null,
        awaits_idle: 1,
        queue_class: 'user',
      }
      this.turns.push(turn)
      const userMsg = this.addMessage({
        conversation_id: turn.conversation_id,
        turn_id: turn.id,
        bot_id: botId,
        role: 'user',
        content: text,
        source: 'web',
        incomplete: 0,
        group_id: groupId,
        attachments_json: attachIds.length
          ? JSON.stringify(
              attachIds.map((id) => ({
                id,
                name: `image-${id.slice(-4)}.png`,
                mime: this.blobs.get(id)?.type ?? 'image/png',
                size: this.blobs.get(id)?.size ?? 0,
                path: `/Users/me/project/agents-manager/.agents-manager/attachments/${id}.png`,
              })),
            )
          : null,
      })
      this.emit('turn_updated', { bot_id: botId, turn })
      return { turn_id: turn.id, message_id: userMsg.id, delivery: 'queued' }
    }

    const text = this.composerDrafts.gate(botId, b)
    const attachIds = Array.isArray(b.attachments) ? b.attachments.filter((x): x is string => typeof x === 'string') : []
    const turn: MockTurn = {
      id: ulid('turn'),
      conversation_id: this.conv(botId),
      run_id: run.id,
      bot_id: botId,
      origin: 'web',
      status: 'in_flight',
      delivery: 'pending',
      client_request_id: clientRequestId,
      created_at: now(),
      completed_at: null,
      queue_class: 'user',
    }
    this.turns.push(turn)
    const userMsg = this.addMessage({
      conversation_id: turn.conversation_id,
      turn_id: turn.id,
      bot_id: botId,
      role: 'user',
      content: text,
      source: 'web',
      incomplete: 0,
      group_id: groupId,
      ...(interrupting ? { sent_via: 'send_now' as const } : {}),
      reply_quote: this.mockReplyQuote(botId, b.reply_quote),
      attachments_json: attachIds.length
        ? JSON.stringify(
            attachIds.map((id) => ({
              id,
              name: `image-${id.slice(-4)}.png`,
              mime: this.blobs.get(id)?.type ?? 'image/png',
              size: this.blobs.get(id)?.size ?? 0,
              path: `/Users/me/project/agents-manager/.agents-manager/attachments/${id}.png`,
            })),
          )
        : null,
    })
    this.updateTurn(turn, { delivery: 'ok' })
    setAgentStatus(run, 'working')
    this.emitBotStatus(botId)

    const lowered = text.toLowerCase()
    if (lowered.includes('twoask')) {
      this.twoAsk.set(botId, twoAskStart())
      later(() => this.enterBlocked(botId), 900)
    } else if (lowered.includes('codexasync') && this.bots.find((b) => b.id === botId)?.kind === 'codex') {
      this.codexAsync.set(botId, codexAsyncStart())
      later(() => this.enterBlocked(botId), 900)
    } else if (lowered.includes('tinyask')) {
      this.tinyAsk.add(botId)
      later(() => this.enterBlocked(botId), 900)
    } else if (lowered.includes('blocked') || lowered.includes('rm -rf')) {
      later(() => this.enterBlocked(botId), 900)
    } else if (lowered.includes('retry')) {
      const banners = [
        'API error · Retrying in 0s · attempt 1/10',
        'API error · Retrying in 4s · attempt 2/10',
      ]
      banners.forEach((alert, i) => {
        later(() => {
          if (turn.status !== 'in_flight') return
          this.emit('turn_progress', {
            bot_id: botId,
            run_id: run.id,
            turn_id: turn.id,
            text: '',
            activity: 'Retrying… (18s · ↑ 0.9k tokens)',
            alert,
            revision: i + 1,
          })
        }, 300 * (i + 1))
      })
      later(() => this.finishTurn(botId, turn, 'hook', '重試後成功了。'), 9000)
    } else if (lowered.includes('authfail')) {
      later(() => this.failTurnAuth(botId, turn), 1200)
    } else if (lowered.includes('fallback')) {
      later(() => this.finishTurn(botId, turn, 'terminal_fallback'), 2600)
    } else {
      const reply =
        replyOverride ??
        (lowered.includes('圖片')
          ? '截圖在這：\n\n![menu](docs/screenshots/project-mem/project-mem-390-menu.png)\n\n專案外的：![](/tmp/missing-shot.png)'
          : this.nextReply())
      const slow = lowered.includes('slow')
      if (lowered.includes('outbox')) {
        const list = this.outboxAdded.get(botId) ?? []
        const ts = Math.floor(Date.now() / 1000) + list.length
        if (lowered.includes('tallshot')) list.push({ name: `mobile-tall-${list.length + 1}.png`, modified: ts })
        else if (lowered.includes('shot')) list.push({ name: `dashboard-wide-${list.length + 1}.png`, modified: ts })
        else list.push({ name: `download-test-${list.length + 1}.txt`, modified: ts })
        this.outboxAdded.set(botId, list)
      }
      const frames = slow ? 4 : 3
      const thinking = ['Boogieing… (2s · ↑ 0.4k tokens)', 'Puttering… (4s · ↑ 1.2k tokens)']
      thinking.forEach((activity, i) => {
        later(() => {
          if (turn.status !== 'in_flight') return
          this.emit('turn_progress', { bot_id: botId, run_id: run.id, turn_id: turn.id, text: '', activity, revision: i + 1 })
        }, 200 * (i + 1))
      })
      const lines = reply.split('\n')
      const partial = (i: number) =>
        lines.length > 1
          ? lines.slice(0, Math.max(1, Math.ceil((lines.length * i) / (frames + 1)))).join('\n')
          : reply.slice(0, Math.max(1, Math.round((reply.length * i) / (frames + 1))))
      for (let i = 1; i <= frames; i++) {
        later(() => {
          if (turn.status !== 'in_flight') return
          this.emit('turn_progress', {
            bot_id: botId,
            run_id: run.id,
            turn_id: turn.id,
            text: partial(i),
            activity: 'Simmering… (6s · ↑ 2.1k tokens)',
            revision: thinking.length + i,
          })
        }, 500 * i)
      }
      later(() => this.finishTurn(botId, turn, 'hook', reply), slow ? 8000 : 500 * (frames + 1) + 400)
    }
    return { turn_id: turn.id, message_id: userMsg.id, delivery: 'ok' }
  }

  private promptStarting(botId: string, b: Rec) {
    const clientRequestId = typeof b.client_request_id === 'string' ? b.client_request_id : null
    const dup = clientRequestId ? this.turns.find((t) => t.client_request_id === clientRequestId) : undefined
    if (dup) return { turn_id: dup.id, message_id: null, delivery: dup.status === 'queued' ? 'queued' : dup.delivery }
    if (this.turns.some((t) => t.bot_id === botId && t.status === 'queued')) {
      throw new ApiError(409, { error: 'conflict', reason: 'a turn is already queued for this bot' }, 'conflict')
    }
    const text = String(b.text ?? '')
    const turn: MockTurn = {
      id: ulid('turn'),
      conversation_id: this.conv(botId),
      run_id: '',
      bot_id: botId,
      origin: 'web',
      status: 'queued',
      delivery: 'pending',
      client_request_id: clientRequestId,
      created_at: now(),
      completed_at: null,
      awaits_start: 1,
      start_error: null,
      queue_class: 'user',
    }
    this.turns.push(turn)
    const msg = this.addMessage({
      conversation_id: turn.conversation_id,
      turn_id: turn.id,
      bot_id: botId,
      role: 'user',
      content: text,
      source: 'web',
      incomplete: 0,
      reply_quote: this.mockReplyQuote(botId, b.reply_quote),
    })
    this.emit('turn_updated', { bot_id: botId, turn })
    later(() => {
      if (turn.status !== 'queued') return
      if (text.includes('起不來')) {
        this.updateTurn(turn, { start_error: '本機上找不到 `claude` 執行檔（mock 演啟動失敗）' })
        return
      }
      try {
        this.start(botId)
      } catch {
      }
      this.flushWaiting(botId)
    }, 600)
    return { turn_id: turn.id, message_id: msg.id, delivery: 'queued' }
  }

  private flushWaiting(botId: string) {
    const turn = this.turns
      .filter((t) => t.bot_id === botId && t.status === 'queued' && (t.awaits_start === 1 || t.awaits_idle === 1))
      .sort((a, b) => mockLaneRank(a) - mockLaneRank(b) || a.created_at.localeCompare(b.created_at) || a.id.localeCompare(b.id))[0]
    if (!turn) return
    const run = this.activeRun(botId)
    if (!run) return
    if (run.state !== 'running' || run.agent_status !== 'idle') {
      later(() => this.flushWaiting(botId), 300)
      return
    }
    this.updateTurn(turn, { status: 'in_flight', run_id: run.id, delivery: 'ok', start_error: null, awaits_start: 0, awaits_idle: 0 })
    setAgentStatus(run, 'working')
    this.emitBotStatus(botId)
    later(() => this.finishTurn(botId, turn, 'hook'), 1500)
  }

  private nextReply(): string {
    const all = replies()
    return all[this.replyIndex++ % all.length]
  }

  private finishTurn(botId: string, turn: MockTurn, source: 'hook' | 'terminal_fallback', reply = this.nextReply()) {
    if (turn.status !== 'in_flight') return
    const run = this.activeRun(botId)
    this.updateTurn(turn, {
      status: source === 'hook' ? 'completed' : 'completed_fallback',
      completed_at: now(),
    })
    this.addMessage({
      conversation_id: turn.conversation_id,
      turn_id: turn.id,
      bot_id: botId,
      role: 'assistant',
      content: source === 'hook' ? reply : reply.split('\n')[0],
      source,
      incomplete: source === 'terminal_fallback' ? 1 : 0,
    })
    if (run) {
      setAgentStatus(run, 'idle')
      this.emitBotStatus(botId)
      this.flushWaiting(botId)
    }
  }

  private failTurnAuth(botId: string, turn: MockTurn) {
    if (turn.status !== 'in_flight') return
    this.updateTurn(turn, { status: 'failed', completed_at: now() })
    this.addMessage({
      conversation_id: turn.conversation_id,
      turn_id: turn.id,
      bot_id: botId,
      role: 'system',
      content: '這一回合失敗收尾（帳號或授權）：authentication_failed',
      source: 'hook',
      incomplete: 0,
    })
    const run = this.activeRun(botId)
    if (run) {
      setAgentStatus(run, 'idle')
      this.emitBotStatus(botId)
      this.flushWaiting(botId)
    }
  }

  addEmptyEnvIdentity() {
    this.identities.push({ name: 'cc-empty', kind: 'claude', env: { CLAUDE_CONFIG_DIR: '' }, args: [] })
  }

  markLoggedOut(botId: string, identity: string) {
    const st = this.localIdentityStatus[identity]
    if (st) {
      st.logged_in = false
      st.account = undefined
      this.emit('host_changed', { name: 'local', connected: true, identities: this.localIdentityStatus })
    }
    this.bot(botId).identity = identity
    this.emit('bot_changed', { bot_id: botId })
  }

  private tinyAsk = new Set<string>()
  private twoAsk = new Map<string, TwoAskState>()
  private codexAsync = new Map<string, CodexAsyncState>()
  private bulletAsk = new Set<string>()
  private surveyEn = new Map<string, number>()

  enterBulletAsk(botId?: string): string | null {
    const running = botId && this.activeRun(botId) ? botId : this.bots.find((b) => b.kind === 'claude' && this.activeRun(b.id))?.id
    const toStart = running ? null : (botId ?? this.bots.find((b) => b.kind === 'claude')?.id)
    if (toStart) this.start(toStart)
    const id = running ?? toStart
    if (!id) return null
    this.bulletAsk.add(id)
    later(() => this.enterBlocked(id), toStart ? 2500 : 0)
    return id
  }

  private pendingQuestion(botId: string) {
    const run = this.activeRun(botId)
    if (run?.agent_status === 'blocked' && this.twoAsk.has(botId)) return { questions: this.twoAsk.get(botId)?.questions ?? TWO_ASK_QUESTIONS, jev_options: this.twoAsk.get(botId)?.questions ? null : MOCK_TWO_ASK_JEV }
    const asyncAsk = this.codexAsync.get(botId)
    if (run?.agent_status === 'blocked' && asyncAsk) return { questions: CODEX_ASYNC_QUESTIONS, jev_options: null, async_screen: { expanded: asyncAsk.expanded, count: 1 } }
    if (!run || run.agent_status !== 'blocked' || !this.tinyAsk.has(botId)) return { questions: null }
    return { questions: mockTinyAskQuestions(), jev_options: MOCK_TINY_ASK_JEV }
  }

  enterTinyAsk(botId?: string): string | null {
    let target =
      botId && this.activeRun(botId) ? botId : this.bots.find((b) => b.kind === 'claude' && this.activeRun(b.id))?.id
    const toStart = target ? null : (botId ?? this.bots.find((b) => b.kind === 'claude')?.id)
    if (toStart) {
      this.start(toStart)
      target = toStart
    }
    if (!target) return null
    const id = target
    this.tinyAsk.add(id)
    later(() => this.enterBlocked(id), toStart ? 2500 : 0)
    return id
  }

  enterCodexAsync(botId?: string): string | null {
    const running = botId && this.activeRun(botId) ? botId : this.bots.find((b) => b.kind === 'codex' && this.activeRun(b.id))?.id
    const toStart = running ? null : (botId ?? this.bots.find((b) => b.kind === 'codex')?.id)
    if (toStart) this.start(toStart)
    const id = running ?? toStart
    if (!id) return null
    this.codexAsync.set(id, codexAsyncStart())
    later(() => this.enterBlocked(id), toStart ? 2500 : 0)
    return id
  }

  enterTwoAsk(botId?: string): string | null {
    const running =
      botId && this.activeRun(botId) ? botId : this.bots.find((b) => b.kind === 'claude' && this.activeRun(b.id))?.id
    const toStart = running ? null : (botId ?? this.bots.find((b) => b.kind === 'claude')?.id)
    if (toStart) this.start(toStart)
    const id = running ?? toStart
    if (!id) return null
    this.twoAsk.set(id, twoAskStart())
    later(() => this.enterBlocked(id), toStart ? 2500 : 0)
    return id
  }

  enterRelayAsk(botId?: string): string | null {
    const id = botId && this.activeRun(botId) ? botId : this.bots.find((b) => b.kind === 'claude' && this.activeRun(b.id))?.id
    const run = id ? this.activeRun(id) : undefined
    if (!id || !run) return null
    const self = this.bots.find((b) => b.id === id)
    const from = this.bots.find((b) => b.id !== id && b.project_id === self?.project_id) ?? this.bots.find((b) => b.id !== id)
    const conversation_id = this.conv(id)
    const asked: MockTurn = { id: ulid('turn'), conversation_id, run_id: run.id, bot_id: id, origin: 'web', status: 'completed', delivery: 'ok', client_request_id: null, created_at: now(), completed_at: now(), queue_class: 'user' }
    this.turns.push(asked)
    this.addMessage({ conversation_id, turn_id: asked.id, bot_id: id, role: 'user', content: L('請把 README 的安裝步驟核對一遍', 'Please double-check the README install steps'), source: 'web', incomplete: 0 })
    this.addMessage({ conversation_id, turn_id: asked.id, bot_id: id, role: 'assistant', content: Array.from({ length: 14 }, (_, i) => L(`第 ${i + 1} 點：已核對安裝步驟，兩處要修。`, `Point ${i + 1}: install steps checked, two spots need fixing.`)).join('\n\n'), source: 'hook', incomplete: 0 })
    const relayed: MockTurn = { ...asked, id: ulid('turn'), status: 'in_flight', completed_at: null, created_at: now(), queue_class: 'relay' }
    this.turns.push(relayed)
    this.addMessage({ conversation_id, turn_id: relayed.id, bot_id: id, role: 'user', content: L('請順便把 Windows 的安裝段落也補上，做完回報。', 'Also add the Windows install section, then report back.'), source: 'web', incomplete: 0, relay_from: from?.id ?? null })
    setAgentStatus(run, 'working')
    this.emit('turn_updated', { bot_id: id, turn: relayed })
    this.emitBotStatus(id)
    later(() => {
      relayed.status = 'completed'
      relayed.completed_at = now()
      this.addMessage({ conversation_id, turn_id: relayed.id, bot_id: id, role: 'assistant', content: L('Windows 段落已補上。', 'Windows section added.'), source: 'hook', incomplete: 0 })
      setAgentStatus(run, 'idle')
      this.emit('turn_updated', { bot_id: id, turn: relayed })
      this.emitBotStatus(id)
    }, 4000)
    return id
  }

  enterSurveyEn(botId?: string): string | null {
    const running =
      botId && this.activeRun(botId) ? botId : this.bots.find((b) => b.kind === 'claude' && this.activeRun(b.id))?.id
    const toStart = running ? null : (botId ?? this.bots.find((b) => b.kind === 'claude')?.id)
    if (toStart) this.start(toStart)
    const id = running ?? toStart
    if (!id) return null
    mockTranslateOn(true)
    resetTranslateReady()
    this.surveyEn.set(id, 2)
    later(() => this.enterBlocked(id), toStart ? 2500 : 0)
    return id
  }

  enterBlocked(botId: string) {
    const run = this.activeRun(botId)
    if (!run) return
    setAgentStatus(run, 'blocked')
    this.emitBotStatus(botId)
  }

  private keys(botId: string, b: Rec) {
    const run = this.activeRun(botId)
    if (!run) throw new ApiError(409, { reason: 'Bot 未在執行中' }, 'conflict')
    const expect = b.expect_run_id
    if (typeof expect === 'string' && expect !== run.id) {
      throw new ApiError(409, { reason: 'expect_run_id 與目前 Run 不符', run_id: run.id }, 'conflict')
    }
    const keys = (Array.isArray(b.keys) ? b.keys : []).map(String)
    const survey = run.agent_status === 'blocked' ? this.surveyEn.get(botId) : undefined
    if (survey !== undefined) {
      let tab = survey
      for (const k of keys) {
        if (k === 'left' || k === 'shift+tab') tab = Math.max(0, tab - 1)
        if (k === 'right' || k === 'tab') tab = Math.min(2, tab + 1)
      }
      this.surveyEn.set(botId, tab)
      return { ok: true, keys }
    }
    const ask = run.agent_status === 'blocked' ? this.twoAsk.get(botId) : undefined
    if (ask) {
      const { state, outcome } = twoAskKeys(ask, keys)
      this.twoAsk.set(botId, state)
      if (outcome === null) return { ok: true, keys }
      this.twoAsk.delete(botId)
      keys.splice(0, keys.length, outcome === 'done' ? 'enter' : 'esc')
    }
    const asyncAsk = run.agent_status === 'blocked' ? this.codexAsync.get(botId) : undefined
    if (asyncAsk) {
      const { state, outcome } = codexAsyncKeys(asyncAsk, keys)
      if (outcome === null) {
        this.codexAsync.set(botId, state)
        return { ok: true, keys }
      }
      this.codexAsync.delete(botId)
      setAgentStatus(run, 'working')
      this.emitBotStatus(botId)
      return { ok: true, keys }
    }
    if (run.agent_status === 'blocked') {
      this.tinyAsk.delete(botId)
      this.bulletAsk.delete(botId)
      const affirm = keys.some((k) => ['y', 'enter', 'Enter'].includes(k))
      if (affirm) {
        setAgentStatus(run, 'working')
        this.emitBotStatus(botId)
        const turn = this.turns.find((t) => t.run_id === run.id && t.status === 'in_flight')
        if (turn) later(() => this.finishTurn(botId, turn, 'hook'), 1500)
        else later(() => this.setIdle(botId), 1200)
      } else if (keys.some((k) => ['n', 'esc', 'Esc', 'ctrl+c'].includes(k))) {
        const turn = this.turns.find((t) => t.run_id === run.id && t.status === 'in_flight')
        if (turn) this.updateTurn(turn, { status: 'failed', completed_at: now() })
        this.setIdle(botId)
      }
    }
    return { ok: true, keys }
  }

  private keepWarmRoundsOf(bot: { project_id: string; kind: BotKind; runtime_override?: RuntimeSettings | null }): number | null {
    const project = this.projects.find((p) => p.id === bot.project_id)
    const rounds = bot.runtime_override?.keep_warm_rounds
    if (rounds == null || project?.mode === 'expert' || !(bot.kind === 'claude' || bot.kind === 'codex')) return null
    return rounds
  }

  private setKeepWarmSkip(botId: string, b: Rec) {
    const bot = this.bots.find((x) => x.id === botId)
    if (!bot) throw new ApiError(404, { error: 'not_found', what: 'bot' }, 'not found')
    const project = this.projects.find((p) => p.id === bot.project_id)
    const warmedAdvisor = bot.is_primary !== 1 && ((this.keepWarmRoundsOf(bot) !== null) ||
      (bot.role === 'advisor' && (bot.kind === 'claude' || bot.kind === 'codex') &&
      (bot.runtime_override?.keep_warm ?? project?.role_policy?.advisor?.keep_warm) !== false && project?.work_mode === true)) &&
      this.activeRun(botId)?.state === 'running'
    if (!warmedAdvisor && (bot.is_primary !== 1 || !(isClaudeHarness(bot.kind) || bot.kind === 'codex'))) {
      throw new ApiError(400, { error: 'not_primary' }, 'bad request')
    }
    const skip = b.skip === true
    const run = this.activeRun(botId)
    if (run) {
      run.keep_warm_skip = skip
      this.emitBotStatus(botId)
    }
    return { keep_warm_skip: skip }
  }

  simulateKeepWarmReply(botId: string) {
    const run = this.activeRun(botId)
    if (!run) return
    const turn: MockTurn = {
      id: ulid('turn'),
      conversation_id: this.conv(botId),
      run_id: run.id,
      bot_id: botId,
      origin: 'web',
      status: 'completed',
      delivery: 'ok',
      client_request_id: `keep-warm:${ulid('anchor')}`,
      created_at: now(),
      completed_at: now(),
      queue_class: 'daemon',
    }
    this.turns.push(turn)
    this.addMessage({ conversation_id: turn.conversation_id, turn_id: turn.id, bot_id: botId, role: 'user', content: 'any updates', source: 'web', incomplete: 0, keep_warm: true })
    this.addMessage({ conversation_id: turn.conversation_id, turn_id: turn.id, bot_id: botId, role: 'assistant', content: L('目前沒有新進度。', 'No new progress yet.'), source: 'hook', incomplete: 0, keep_warm: true })
    this.emit('turn_updated', { bot_id: botId, turn })
    run.cache_kept_warm_at = now()
    run.keep_warm_replied_at = now()
    this.emitBotStatus(botId)
  }

  backgroundScene(botId: string, { tasks = ['背景試算腳本'], minutes = 24, stuck = false } = {}) {
    const run = this.activeRun(botId)
    if (!run) return
    setAgentStatus(run, 'idle')
    Object.assign(run, {
      background_jobs: tasks.length,
      background_since: new Date(Date.now() - minutes * 60_000).toISOString(),
      background_stuck: stuck,
      background_tasks: tasks.map((description, i) => ({ id: `bg_${i}`, type: 'shell', status: 'running', description })),
    })
    this.emitBotStatus(botId)
  }

  setCacheAge(botId: string, minutesAgo: number, compacted = false) {
    const run = this.activeRun(botId)
    if (!run?.cache_ttl_secs) return
    const at = new Date(Date.now() - minutesAgo * 60_000).toISOString()
    run.last_api_at = at
    if (run.cache_kept_warm_at) run.cache_kept_warm_at = at
    run.cache_compacted = compacted
    const pc = run.prompt_cache
    if (pc?.source === 'rollout_estimate') run.prompt_cache = { ...pc, warm: !compacted && minutesAgo < 60, expires_at: Math.round(Date.parse(at) / 1000) + 3600 }
    this.emitBotStatus(botId)
  }

  agyWaitingScene(botId: string, { tasks = 1, minutes = 2, held = null as string | null, queued = 1, english = false } = {}) {
    const bot = this.bots.find((b) => b.id === botId)
    const run = this.activeRun(botId)
    if (!bot || !run) return
    Object.assign(bot, { kind: 'agy', model: 'gemini-4-neon-high' })
    setAgentStatus(run, 'idle')
    const at = new Date(Date.now() - minutes * 60_000).toISOString()
    Object.assign(run, {
      status: null, turn_error: null, runtime_model: 'gemini-4-neon-high', background_jobs: tasks, background_since: at, background_stuck: minutes >= 60,
      agy_waiting: { tasks, reported_at: at, held },
    })
    const conversation_id = this.conv(botId)
    this.turns = this.turns.filter((t) => t.bot_id !== botId || t.status === 'completed')
    const turn = (id: string, status: MockTurn['status']) => {
      this.turns.push({ id, conversation_id, run_id: status === 'queued' ? '' : run.id, bot_id: botId, origin: 'web', status, delivery: 'ok', client_request_id: id, created_at: now(), completed_at: null, awaits_idle: status === 'queued' ? 1 : 0, queue_class: 'user' })
      return { conversation_id, turn_id: id, bot_id: botId, incomplete: 0 }
    }
    const open = turn(`agy_wait_${this.turns.length}`, 'in_flight')
    const user = { role: 'user', source: 'web' } as const
    this.addMessage({ ...open, ...user, content: english ? 'Check the release build every 2 minutes and tell me when it is done.' : '每 2 分鐘看一次 release 建置，好了跟我說。' })
    this.addMessage({ ...open, role: 'assistant', source: 'hook', content: english ? 'Timer set. First check: 41% done.' : '已排定計時器。第一次檢查：完成 41%。' })
    const suppPng = Uint8Array.from(atob('iVBORw0KGgoAAAANSUhEUgAAAUAAAAB4CAIAAAAMrLyJAAABeklEQVR4nO3TQQ0AIBDAsBOFOMQiBg98yJImFbDPZu0DRM33AuCZgSHMwBBmYAgzMIQZGMIMDGEGhjADQ5iBIczAEGZgCDMwhBkYwgwMYQaGMANDmIEhzMAQZmAIMzCEGRjCDAxhBoYwA0OYgSHMwBBmYAgzMIQZGMIMDGEGhjADQ5iBIczAEGZgCDMwhBkYwgwMYQaGMANDmIEhzMAQZmAIMzCEGRjCDAxhF4E8vWwOg442AAAAAElFTkSuQmCC'), (c) => c.charCodeAt(0))
    this.blobs.set('att_supp_demo', new Blob([suppPng], { type: 'image/png' }))
    this.addMessage({
      ...open,
      ...user,
      sent_via: 'supplement',
      content: english ? 'Also watch the test job.' : '順便也看測試那一個。',
      attachments_json: JSON.stringify([
        { id: 'att_supp_demo', name: 'supplement-shot.png', mime: 'image/png', size: suppPng.length, path: '/Users/me/project/agents-manager/.agents-manager/attachments/att_supp_demo.png' },
      ]),
    })
    this.addMessage({ ...open, role: 'assistant', source: 'hook', content: english ? 'OK, watching both now.' : '好，兩個一起看。' })
    if (queued > 0) this.addMessage({ ...turn(`agy_queue_${this.turns.length}`, 'queued'), ...user, content: english ? 'Cancel the timer, I will check it myself.' : '計時器取消，我自己看。' })
    this.forceResync()
  }

  setComposerDraft(botId: string, text: string | null) {
    this.composerDrafts.set(botId, text)
    this.emit('composer_draft', { bot_id: botId, run_id: this.activeRun(botId)?.id ?? null, present: Boolean(text) })
  }

  setPromptSuggestion(botId: string, text: string | null) {
    const run = this.activeRun(botId)
    if (!run) return
    run.prompt_suggestion = text
    this.emitBotStatus(botId)
  }

  private acceptSuggestion(botId: string, b: Rec) {
    this.refuseHandedOff(botId)
    const run = this.activeRun(botId)
    if (!run) throw new ApiError(409, { error: 'conflict', reason: 'bot has no active run' }, 'conflict')
    if (typeof b.expect_run_id === 'string' && b.expect_run_id !== run.id) {
      throw new ApiError(409, { error: 'conflict', reason: 'run mismatch', run_id: run.id, sent: false }, 'conflict')
    }
    const want = String(b.suggestion ?? '').trim()
    const now = run.agent_status === 'idle' ? (run.prompt_suggestion ?? null) : null
    if (!now) throw new ApiError(409, { error: 'conflict', reason: 'suggestion_gone', run_id: run.id, sent: false, tab_sent: false }, 'suggestion_gone')
    if (now.replace(/\s/g, '') !== want.replace(/\s/g, '')) {
      throw new ApiError(409, { error: 'conflict', reason: 'suggestion_changed', run_id: run.id, sent: false, tab_sent: false, suggestion: now }, 'suggestion_changed')
    }
    run.prompt_suggestion = null
    return this.prompt(botId, { text: now, client_request_id: b.client_request_id })
  }

  private text(botId: string, b: Rec) {
    const run = this.activeRun(botId)
    if (!run) throw new ApiError(409, { reason: 'Bot 未在執行中' }, 'conflict')
    const expect = b.expect_run_id
    if (typeof expect === 'string' && expect !== run.id) {
      throw new ApiError(409, { reason: 'expect_run_id 與目前 Run 不符', run_id: run.id }, 'conflict')
    }
    const text = String(b.text ?? '')
    if (b.record !== true) return { ok: true, text, enter: b.enter !== false }
    const turn = text.trim() ? this.turns.find((t) => t.run_id === run.id && t.status === 'in_flight') : undefined
    const attachIds = Array.isArray(b.attachments) ? b.attachments.filter((x): x is string => typeof x === 'string') : []
    const msg = turn
      ? this.addMessage({
          conversation_id: turn.conversation_id,
          turn_id: turn.id,
          bot_id: botId,
          role: 'user',
          content: text,
          source: 'web',
          incomplete: 0,
          sent_via: 'supplement',
          attachments_json: attachIds.length
            ? JSON.stringify(
                attachIds.map((id) => ({
                  id,
                  name: `image-${id.slice(-4)}.png`,
                  mime: this.blobs.get(id)?.type ?? 'image/png',
                  size: this.blobs.get(id)?.size ?? 0,
                  path: `/Users/me/project/agents-manager/.agents-manager/attachments/${id}.png`,
                })),
              )
            : null,
        })
      : null
    return { message_id: msg?.id ?? null }
  }

  private setIdle(botId: string) {
    const run = this.activeRun(botId)
    if (!run) return
    setAgentStatus(run, 'idle')
    this.emitBotStatus(botId)
    this.flushWaiting(botId)
  }

  private withdraw(turnId: string) {
    const turn = this.turns.find((t) => t.id === turnId)
    if (!turn) throw new ApiError(404, { reason: 'turn not found' }, 'not found')
    if (turn.status !== 'queued' || (turn.awaits_start !== 1 && turn.awaits_idle !== 1)) {
      throw new ApiError(409, { error: 'conflict', reason: 'turn is no longer queued', turn_id: turnId, status: turn.status }, 'conflict')
    }
    const userMessage = this.messages.find((message) => message.turn_id === turnId && message.role === 'user')
    let attachments: string[] = []
    if (userMessage?.attachments_json) {
      try {
        const parsed: unknown = JSON.parse(userMessage.attachments_json)
        if (Array.isArray(parsed)) attachments = parsed.flatMap((entry) => (entry && typeof entry === 'object' && typeof (entry as Rec).id === 'string' ? [(entry as Rec).id as string] : []))
      } catch {
        attachments = []
      }
    }
    const awaitsIdle = turn.awaits_idle === 1
    this.updateTurn(turn, { status: 'failed', delivery: 'failed', completed_at: now() })
    this.addMessage({
      conversation_id: turn.conversation_id,
      turn_id: turn.id,
      bot_id: turn.bot_id,
      role: 'system',
      content: withdrawnNote(userMessage?.content ?? '', !awaitsIdle),
      source: 'system',
      incomplete: 0,
    })
    return { text: userMessage?.content ?? '', attachments }
  }

  private sendTurnNow(turnId: string, b: Rec) {
    const turn = this.turns.find((t) => t.id === turnId)
    if (!turn) throw new ApiError(404, { error: 'not_found', what: 'turn' }, 'not found')
    const userMessage = this.messages.find((message) => message.turn_id === turnId && message.role === 'user')
    if (turn.status !== 'queued' || turn.awaits_idle !== 1 || (turn.queue_class ?? 'user') !== 'user' || userMessage?.relay_from) {
      throw new ApiError(409, { error: 'conflict', reason: 'turn_not_queued', turn_id: turnId, status: turn.status }, 'conflict')
    }
    const run = this.activeRun(turn.bot_id)
    if (!run || run.id !== b.expect_run_id) {
      throw new ApiError(409, { error: 'conflict', reason: 'superseded_run', turn_id: turnId, expected_run_id: b.expect_run_id, run_id: run?.id }, 'conflict')
    }
    this.updateTurn(turn, { status: 'failed', delivery: 'failed', completed_at: now() })
    this.addMessage({ conversation_id: turn.conversation_id, turn_id: turn.id, bot_id: turn.bot_id, role: 'system', content: '改成現在插入：這一則不再排隊，改用插隊送出，送出的是下面那一則。', source: 'system', incomplete: 0 })
    return this.prompt(turn.bot_id, { text: userMessage?.content ?? '', send_now: true, client_request_id: ulid('sendnow') })
  }

  private abandon(turnId: string) {
    const turn = this.turns.find((t) => t.id === turnId)
    if (!turn) throw new ApiError(404, { reason: 'turn not found' }, 'not found')
    if (!(turn.status === 'in_flight' || turn.delivery === 'unknown')) {
      throw new ApiError(409, { error: 'conflict', reason: 'turn is neither in-flight nor of unknown delivery', turn_id: turnId }, 'conflict')
    }
    this.updateTurn(turn, { status: 'failed', completed_at: now() })
    this.setIdle(turn.bot_id)
    return { ok: true }
  }

  private messagesOf(botId: string, q: URLSearchParams) {
    if (!this.bots.some((x) => x.id === botId) && !this.deletedBots.some((d) => d.bot.id === botId)) {
      throw new ApiError(404, { error: 'not_found', what: 'bot' }, 'not found')
    }
    const rawLimit = q.get('limit') ?? ''
    const limit = Math.min(500, Math.max(1, /^[+-]?\d+$/.test(rawLimit) ? Number(rawLimit) : 100))
    const before = q.get('before') ?? ''
    const turnId = q.get('turn_id') ?? ''
    const role = q.get('role') ?? ''
    if (role && !['user', 'assistant', 'system'].includes(role)) {
      throw new ApiError(400, { error: 'bad_request', message: `bad role \`${role}\`` }, 'bad request')
    }
    const mine = this.messages.filter((m) => m.bot_id === botId)
    let upto = mine.length
    if (before) {
      const at = mine.findIndex((m) => m.id === before)
      if (at < 0) throw lostCursor(this.messages.some((m) => m.id === before) ? 'before_message_not_in_conversation' : 'before_message_gone', before)
      upto = at
    }
    const rows = mine
      .slice(0, upto)
      .filter((m) => (!turnId || m.turn_id === turnId) && (!role || m.role === role))
    return {
      bot_id: botId,
      conversation_id: this.conv(botId),
      messages: rows.slice(Math.max(0, rows.length - limit)),
      turns: this.turns.filter((t) => t.bot_id === botId),
      has_more: rows.length > limit,
    }
  }

  private readonly loginPanes = new Map<string, { identity: string; codeSent: boolean; kind?: 'codex' | 'agy' | 'muse' }>()

  private openShell(host: string, cwd: string) {
    if (host !== 'local') {
      const h = this.host(host)
      if (!h.connected) throw new ApiError(502, { error: 'upstream', message: `host \`${host}\` is not connected` }, 'upstream')
    } else if (!this.connected) {
      throw new ApiError(502, { error: 'upstream', message: 'host `local` is not connected' }, 'upstream')
    }
    if (this.shellsOf(host).length >= 8) {
      throw new ApiError(409, { error: 'conflict', reason: 'too_many_shells', host, max: 8 }, 'conflict')
    }
    const dir = cwd.trim() || this.projects.find((p) => p.host === host)?.path || (host === 'local' ? '/Users/me' : `/Users/${host}`)
    const shell: MockShell = {
      host,
      pane_id: `w9:s${++this.shellSeq}`,
      tab_id: `w9:t${this.shellSeq}`,
      workspace_id: 'w9',
      cwd: dir,
      created_at: now(),
      lines: [`Last login: ${now().slice(11, 19)} on ttys00${this.shellSeq}`, ''],
      typed: '',
    }
    this.shells.set(`${host}/${shell.pane_id}`, shell)
    return this.shellJson(shell)
  }

  private shellJson(s: MockShell) {
    const { host, pane_id, tab_id, workspace_id, cwd, created_at } = s
    return { host, pane_id, tab_id, workspace_id, cwd, created_at }
  }

  private shellsOf(host: string) {
    return [...this.shells.values()].filter((s) => s.host === host).map((s) => this.shellJson(s))
  }

  private shell(host: string, paneId: string, access: 'view' | 'type' = 'view'): MockShell {
    const key = `${host}/${paneId}`
    const s = this.shells.get(key)
    if (s) return s
    const traced = this.allPanes().find((x) => x.host === host && x.pane_id === paneId)
    if (!traced) throw new ApiError(404, { error: 'not_found', what: 'shell' }, 'shell not found')
    if (traced.read_only && access === 'type') {
      throw new ApiError(403, { error: 'read_only_pane', kind: traced.kind, message: '這顆 pane 開著 port（dev server 之類），只能看不能打字' }, 'read only')
    }
    const screen = this.tracedScreens.get(key)
    if (screen) return screen
    const cwd = String(traced.cwd ?? '/Users/me')
    const made: MockShell = {
      host,
      workspace_id: String(traced.workspace_id ?? 'w1'),
      tab_id: String(traced.tab_id ?? 'w1:t1'),
      pane_id: paneId,
      cwd,
      created_at: String(traced.first_seen ?? new Date().toISOString()),
      lines: traced.read_only
        ? ['$ npm run dev', '', '  ▲ Next.js 15.0.0', '  - Local:   http://localhost:3010', '', ' ✓ Ready in 1.2s']
        : traced.foreground
          ? [`${cwd.split('/').pop() ?? '~'} % ${String(traced.foreground)}`, '~', '~', '"notes.md" 3L, 42B']
          : [`${cwd.split('/').pop() ?? '~'} % ls`, 'README.md  daemon  web'],
      typed: '',
    }
    this.tracedScreens.set(key, made)
    return made
  }

  private closeShell(host: string, paneId: string) {
    this.shells.delete(`${host}/${paneId}`)
    this.loginPanes.delete(`${host}/${paneId}`)
    return {}
  }

  private shellTerminal(host: string, paneId: string, source: string, lines: number) {
    const s = this.shell(host, paneId)
    const all = [...s.lines, `${s.cwd.split('/').pop() ?? '~'} % ${s.typed}`]
    const shown = all.slice(Math.max(0, all.length - lines))
    return {
      host,
      pane_id: paneId,
      cwd: s.cwd,
      source,
      text: shown.join('\n'),
      revision: this.seq,
      truncated: all.length > lines,
      columns: 120,
      rows: 30,
    }
  }

  private shellText(host: string, paneId: string, text: string, enter: boolean) {
    const s = this.shell(host, paneId, 'type')
    s.typed += text
    if (!enter) return {}
    const cmd = s.typed.trim()
    s.typed = ''
    s.lines.push(`${s.cwd.split('/').pop() ?? '~'} % ${cmd}`)
    if (cmd === 'clear') {
      s.lines = []
      return {}
    }
    const echo = /^echo\s+(.*)$/.exec(cmd)
    if (cmd === '') {
    } else if (echo) {
      s.lines.push(echo[1].replace(/^["']|["']$/g, ''))
    } else if (cmd === 'pwd') {
      s.lines.push(s.cwd)
    } else if (cmd === 'hostname') {
      s.lines.push(host === 'local' ? 'm1pro.local' : `${host}.local`)
    } else if (cmd.startsWith('ls')) {
      s.lines.push('Cargo.toml  daemon      docs        web')
    } else if (/^(claude auth|codex|grok) login$/.test(cmd)) {
      const kind = cmd.split(' ')[0] as BotKind
      s.lines.push('請在瀏覽器完成登入：', 'https://example.test/device?code=AM-MOCK', 'Login successful.')
      later(() => this.finishCliLogin(host, kind), 1500)
    } else if (cmd === 'agy' || cmd === 'AGY_CLI_DISABLE_AUTO_UPDATE=true agy') {
      s.lines.push('Antigravity CLI — please sign in', 'Open this URL to authorize:', MOCK_AGY_LOGIN_URL, 'Paste the authorization code here, then /quit to leave.')
      this.agyLoginPane = `${host}/${paneId}`
    } else if (cmd === '/quit' && this.agyLoginPane === `${host}/${paneId}`) {
      this.agyLoginPane = null
      this.finishAgyLogin(host)
    } else if (cmd === 'gh auth status') {
      s.lines.push('github.com', '  ✓ Logged in to github.com account example-dev (keyring)', '  - Active account: true')
    } else {
      s.lines.push(`zsh: command not found: ${cmd.split(/\s+/)[0]}`)
    }
    s.lines.push('')
    return {}
  }

  private shellKeys(host: string, paneId: string, keys: unknown) {
    const s = this.shell(host, paneId, 'type')
    const list = Array.isArray(keys) ? keys.map((k) => String(k)) : []
    if (list.length === 0) throw new ApiError(400, { error: 'bad_request', message: 'keys must not be empty' }, 'bad request')
    for (const k of list) {
      if (k === 'ctrl+c') {
        s.lines.push(`${s.cwd.split('/').pop() ?? '~'} % ${s.typed}^C`, '')
        s.typed = ''
      } else if (k === 'esc' || k === 'tab') {
      } else if (k === 'enter') {
        this.shellText(host, paneId, '', true)
      } else if (k === 'up' || k === 'down') {
      } else if (k === 'backspace') {
        s.typed = [...s.typed].slice(0, -1).join('')
      } else if (k === 'space') {
        s.typed += ' '
      } else if (Array.from(k).length === 1) {
        s.typed += k
      }
    }
    return {}
  }

  private terminal(botId: string, source: string, lines: number, ansi = false) {
    const bot = this.bot(botId)
    const run = this.activeRun(botId)
    const status = run?.agent_status ?? 'unknown'
    const head = [
      `$ ${bot.kind} ${JSON.parse(bot.args_json).join(' ')}`.trimEnd(),
      `  pane=${run?.pane_id ?? '-'}  run=${run?.id ?? '-'}  status=${status}`,
      '',
    ]
    const codexStatusLine =
      bot.kind === 'codex' && run
        ? [
            '',
            [run.runtime_model ?? 'gpt-5.6-luna', run.runtime_effort ?? '', run.runtime_fast ? 'fast' : '']
              .filter(Boolean)
              .join(' ') + ` · ${bot.cwd ?? '~'} · Context 0% used · 5h 100% left`,
          ]
        : []
    const twoAsk = this.twoAsk.get(botId)
    const codexAsync = this.codexAsync.get(botId)
    const body =
      status === 'blocked' && codexAsync
        ? codexAsyncScreen(codexAsync)
        : status === 'blocked' && this.surveyEn.has(botId)
        ? surveyEnScreen(this.surveyEn.get(botId) ?? 2)
        : status === 'blocked' && twoAsk
        ? twoAskScreen(twoAsk)
        : status === 'blocked' && this.tinyAsk.has(botId)
        ? mockTinyAskScreen()
        : status === 'blocked' && this.bulletAsk.has(botId)
        ? MOCK_BULLET_ASK_SCREEN
        : status === 'blocked'
        ? [
            '⏺ Bash(rm -rf ./target/debug)',
            '  ⎿  這個指令會刪除建置產物。',
            '',
            '╭──────────────────────────────────────────────╮',
            '│  是否允許執行？                               │',
            '│                                              │',
            '│  ❯ 1. Yes                                    │',
            '│    2. Yes, and don’t ask again              │',
            '│    3. No, and tell Claude what to do (esc)   │',
            '╰──────────────────────────────────────────────╯',
            '',
            '  按 y / Enter 允許，n 或 Esc 取消。',
          ]
        : status === 'working'
          ? ['⏺ 正在思考…', '  ⎿  Read(src/api/transport.ts)', '  ⎿  Grep("X-AM-Token")', '', '  ✻ Thinking… (7s)']
          : ['⏺ 已完成上一個回合。', '', '> ', '  ? for shortcuts']
    const all = [...head, ...body, ...codexStatusLine]
    const shown = all.slice(Math.max(0, all.length - lines))
    const painted = ansi ? shown.map((l) => (l.startsWith('⏺') ? `\x1b[32m${l}\x1b[0m` : l.startsWith('$ ') || l.startsWith('  pane=') ? `\x1b[1m${l}\x1b[0m` : l)) : shown
    const text = painted.join('\n')
    return {
      text,
      revision: this.seq,
      truncated: all.length > lines,
      source,
      pane_id: run?.pane_id ?? null,
      columns: run ? this.paneColumns(run) : null,
      rows: run ? 27 : null,
      ...(ansi ? { format: 'ansi' } : {}),
    }
  }

  forceResync() {
    if (this.handlers && this.socketOpen) this.handlers.onFrame({ type: 'resync' })
  }

  dropSocket() {
    if (!this.handlers) return
    const h = this.handlers
    this.socketOpen = false
    h.onStatus('closed')
    later(() => {
      if (this.handlers !== h) return
      this.socketOpen = true
      h.onStatus('open')
      h.onFrame({ type: 'resync' })
    }, 1500)
  }

  setConnected(v: boolean) {
    this.connected = v
    this.emit('daemon_status', { herdr_connected: v, connected: v, default_connected: false, hosts: this.hostMap() })
    for (const b of this.bots) this.emitBotStatus(b.id)
  }

  setRuntime(botId: string, patch: { runtime_model?: string | null; runtime_fast?: boolean; agent_status?: MockRun['agent_status'] }) {
    const run = this.runs.find((r) => r.bot_id === botId && r.state === 'running')
    if (!run) return
    Object.assign(run, patch)
    this.emitBotStatus(botId)
  }

  readmeScene() {
    const NAMES = ['am-claude', 'am-claude-2', 'am-codex', 'am-grok']
    const byName = (n: string) => this.botIdByName(n) ?? ''
    for (const n of NAMES) if (byName(n) && !this.activeRun(byName(n))) this.start(byName(n))
    this.quota.grok = { five_hour: { used_pct: 22, resets_at: inHours(1.5) }, seven_day: { used_pct: 41, resets_at: inHours(70) }, plan: 'SuperGrok', updated_at: now(), host: 'local' }
    this.quota['claude:ccdev'] = { five_hour: { used_pct: 9, resets_at: inHours(4.2) }, seven_day: { used_pct: 34, resets_at: inHours(96) }, plan: 'Max 5x', updated_at: now(), host: 'local' }
    later(() => {
      const lead = byName('am-claude')
      const done = byName('am-grok')
      const convs = new Set([lead, done].filter(Boolean).map((id) => this.conv(id)))
      this.messages = this.messages.filter((m) => !convs.has(m.conversation_id))
      let turn: string | null = null
      for (const [role, content] of readmeChat()) {
        if (role === 'user') turn = ulid('turn')
        this.addMessage({ conversation_id: this.conv(lead), bot_id: lead, turn_id: turn, role, content, source: role === 'user' ? 'web' : 'hook', incomplete: 0 })
      }
      this.addMessage({ conversation_id: this.conv(done), bot_id: done, turn_id: ulid('turn'), role: 'assistant', content: readmeDone(), source: 'hook', incomplete: 0 })
      for (const n of NAMES) {
        const run = this.activeRun(byName(n))
        if (!run) continue
        run.turn_error = null
        run.update_notice = null
        run.prompt_suggestion = null
        setAgentStatus(run, n === 'am-claude-2' || n === 'am-codex' ? 'working' : 'idle')
      }
      this.twoAsk.set(lead, twoAskStart(readmeAsk()))
      this.enterBlocked(lead)
      for (const n of NAMES) this.emitBotStatus(byName(n))
      this.forceResync()
    }, 2500)
  }

  botIdByName(name: string): string | undefined {
    return this.bots.find((b) => b.name === name)?.id
  }

  setForeignPanes(n: number) {
    this.foreignPanes = Math.max(0, Math.floor(n))
  }

  setUpdateNotice(botId: string, notice: string | null) {
    const run = this.activeRun(botId)
    if (!run) {
      this.start(botId)
      later(() => this.setUpdateNotice(botId, notice), 1500)
      return
    }
    run.update_notice = notice
    this.emitBotStatus(botId)
  }

  emitUpstreamUpdate(kind: string, latest: string, disk: string) {
    const target = latest
    const item = {
      kind, latest_version: latest, target_version: target, has_update: true, error: null, notify: 'update', notified_version: latest,
      hosts: [{ host: 'local', installed_version: disk, error: null, behind: true }],
      text: kind === 'claude'
        ? `claude 需安裝 ${target}（local：${disk} → ${target}）：需安裝到共同版本。指令：\`claude install ${target}\``
        : kind === 'grok'
          ? `grok 上游有新版 ${latest}（local 磁碟上是 ${disk}）：到那台主機執行 \`grok update\`（官方升級指令，這裡不代裝）；跑著的 grok bot 要重啟才會換版`
          : kind === 'agy'
            ? `agy 上游有新版 ${latest}（local：${disk} → ${target}）：到額度列 agy 徽章一鍵更新（從官方下載、驗 sha512），跑著的 agy bot 重啟後才換版`
            : `${kind} 上游有新版 ${latest}（local：${disk} → ${target}）：需先安裝，裝好才會出現「重啟套用」`,
    }
    this.upstreamItems = [...this.upstreamItems.filter((old) => old.kind !== kind), { ...item, notify: null }]
    this.emit('upstream_update', item)
  }

  emitIdleGrokBehind() {
    this.localTools.grok = { ...this.localTools.grok, installed: true, version: '1.0.92', logged_in: false }
    this.emit('host_changed', { name: 'local', connected: true, tools: this.localTools })
    const item = {
      kind: 'grok', latest_version: '1.0.104', target_version: '1.0.104', has_update: false, error: null, notify: null, notified_version: null,
      hosts: [{ host: 'local', installed_version: '1.0.92', error: null, behind: true, in_use: false }],
      text: null,
    }
    this.upstreamItems = [...this.upstreamItems.filter((old) => old.kind !== 'grok'), item]
    this.emit('upstream_update', item)
  }

  async preloginUpdate(host: string, kind: string) {
    const name = host || 'local'
    const item = this.upstreamItems.find((entry) => entry.kind === kind)
    const disk = (item?.hosts as Rec[] | undefined)?.find((h) => h.host === name)
    if (!item || !disk || disk.in_use !== false || disk.behind !== true) {
      return { state: 'current', from: null, to: null, reason: '已是最新，直接登入' }
    }
    const from = String(disk.installed_version ?? '')
    const to = String(item.target_version)
    await new Promise((resolve) => setTimeout(resolve, 1500))
    const tool = (this.localTools as Record<string, MockTool>)[kind]
    if (tool) (this.localTools as Record<string, MockTool>)[kind] = { ...tool, version: to }
    const next = { ...item, has_update: false, hosts: [{ host: name, installed_version: to, error: null, behind: false, in_use: true }], text: null }
    this.upstreamItems = [...this.upstreamItems.filter((old) => old.kind !== kind), next]
    this.emit('upstream_update', next)
    return { state: 'updated', from, to, reason: `已更新到 ${to}，開始登入` }
  }

  emitClaudeFleetUpdate(target = '2.1.284', hosts: { host: string; installed_version: string | null; error: string | null; behind: boolean }[] = [
    { host: 'local', installed_version: target, error: null, behind: false },
    { host: 'mac_builder', installed_version: '2.1.281', error: null, behind: true },
    { host: 'buildbox', installed_version: null, error: 'timeout', behind: true },
  ]) {
    const item = {
      kind: 'claude', latest_version: '2.1.283', target_version: target, has_update: true, error: null, notify: null, notified_version: '2.1.283',
      hosts,
      text: `claude 需安裝 ${target}（${hosts.map((host) => `${host.host}：${host.installed_version ?? host.error} → ${target}`).join('；')}）：需安裝到共同版本。指令：\`claude install ${target}\``,
    }
    this.upstreamItems = [...this.upstreamItems.filter((old) => old.kind !== 'claude'), item]
    this.emit('upstream_update', item)
  }
}

function installDevHelpers(mock: MockTransport) {
  if (typeof location !== 'undefined' && new URLSearchParams(location.search).get('mock_windows') === 'first') mock.windowsFirstOpen()
  if (typeof location !== 'undefined' && new URLSearchParams(location.search).has('mock_hostback')) void mock.hostBackOpen()
  if (typeof location !== 'undefined' && new URLSearchParams(location.search).get('mock_deploywait') === 'phone') mock.phoneHoldsDeploy()
  ;(globalThis as unknown as Rec).__amMock = {
    resync: () => mock.forceResync(),
    freshStart: () => mock.freshStart(),
    windowsDemo: (herdr?: string | null, connected?: boolean) => mock.windowsDemo(herdr, connected),
    windowsFirstOpen: () => mock.windowsFirstOpen(),
    installFail: (kind: string, mode: 'error' | 'timeout' | 'superseded' | null = 'error') => mock.setInstallFail(kind, mode),
    emptyEnvIdentity: () => mock.addEmptyEnvIdentity(),
    dropSocket: () => mock.dropSocket(),
    block: (botIdOrName: string) => mock.enterBlocked(mock.botIdByName(botIdOrName) ?? botIdOrName),
    tinyAsk: (botIdOrName?: string) => mock.enterTinyAsk(botIdOrName ? (mock.botIdByName(botIdOrName) ?? botIdOrName) : undefined),
    codexAsync: (botIdOrName?: string) =>
      mock.enterCodexAsync(botIdOrName ? (mock.botIdByName(botIdOrName) ?? botIdOrName) : undefined),
    surveyEn: (botIdOrName?: string) => mock.enterSurveyEn(botIdOrName ? (mock.botIdByName(botIdOrName) ?? botIdOrName) : undefined),
    readme: () => mock.readmeScene(),
    relayAsk: (botIdOrName?: string) => mock.enterRelayAsk(botIdOrName ? (mock.botIdByName(botIdOrName) ?? botIdOrName) : undefined),
    twoAsk: (botIdOrName?: string) => mock.enterTwoAsk(botIdOrName ? (mock.botIdByName(botIdOrName) ?? botIdOrName) : undefined),
    bulletAsk: (botIdOrName?: string) =>
      mock.enterBulletAsk(botIdOrName ? (mock.botIdByName(botIdOrName) ?? botIdOrName) : undefined),
    loggedOut: (botIdOrName: string, identity = 'cc1') => mock.markLoggedOut(mock.botIdByName(botIdOrName) ?? botIdOrName, identity),
    disconnect: () => mock.setConnected(false),
    reconnect: () => mock.setConnected(true),
    hostDown: (name: string, downMinutes?: number) => mock.setHostConnected(name, false, downMinutes),
    hostUp: (name: string) => mock.setHostConnected(name, true),
    hosts: () => mock.hostNames(),
    remoteDemo: (host?: string) => mock.remoteDemo(host),
    buildSlots: (scene: MockBuildScene) => mock.setBuildScene(scene),
    paneSqueeze: (n = 5) => mock.setForeignPanes(n),
    failNext: (method: HttpMethod, pattern: string, status: number, body: Rec = {}) => mock.failNext(method, pattern, status, body),
    suggestion: (botIdOrName: string, text: string | null) => mock.setPromptSuggestion(mock.botIdByName(botIdOrName) ?? botIdOrName, text),
    composerDraft: (botIdOrName: string, text: string | null) => mock.setComposerDraft(mock.botIdByName(botIdOrName) ?? botIdOrName, text),
    composerUnreadable: (botIdOrName: string) => mock.markComposerUnreadable(mock.botIdByName(botIdOrName) ?? botIdOrName),
    triageOff: (kind: string) => mock.releaseTriage.triageOff(kind),
    remoteDraft: (key: string, text: string) => mock.remoteDraft(key, text),
    updateNotice: (botIdOrName: string, notice: string | null) => mock.setUpdateNotice(mock.botIdByName(botIdOrName) ?? botIdOrName, notice),
    upstreamUpdate: (kind: string, latest: string, disk: string) => mock.emitUpstreamUpdate(kind, latest, disk),
    idleGrokBehind: () => mock.emitIdleGrokBehind(),
    claudeFleetUpdate: (target?: string, hosts?: { host: string; installed_version: string | null; error: string | null; behind: boolean }[]) => mock.emitClaudeFleetUpdate(target, hosts),
    herdrUpdate: (opts?: MockHerdrOpts) => mock.herdrUpdate.seed(opts),
    runtime: (botIdOrName: string, patch: { runtime_model?: string | null; runtime_fast?: boolean; agent_status?: MockRun['agent_status'] }) =>
      mock.setRuntime(mock.botIdByName(botIdOrName) ?? botIdOrName, patch),
    agyWaiting: (botIdOrName: string, opts?: Parameters<MockTransport['agyWaitingScene']>[1]) => mock.agyWaitingScene(mock.botIdByName(botIdOrName) ?? botIdOrName, opts),
    background: (botIdOrName: string, opts?: Parameters<MockTransport['backgroundScene']>[1]) =>
      mock.backgroundScene(mock.botIdByName(botIdOrName) ?? botIdOrName, opts),
    cacheAge: (botIdOrName: string, minutesAgo: number, compacted = false) => mock.setCacheAge(mock.botIdByName(botIdOrName) ?? botIdOrName, minutesAgo, compacted),
    keepWarmReply: (botIdOrName: string) => mock.simulateKeepWarmReply(mock.botIdByName(botIdOrName) ?? botIdOrName),
    patchBot: (botIdOrName: string, body: Rec) =>
      mock.request('PATCH', `/bots/${encodeURIComponent(mock.botIdByName(botIdOrName) ?? botIdOrName)}`, body),
    keepWarmSkip: (botIdOrName: string, skip = true) =>
      mock.request('POST', `/bots/${encodeURIComponent(mock.botIdByName(botIdOrName) ?? botIdOrName)}/keep-warm/skip`, { skip }),
    rename: (botIdOrName: string, name: string) =>
      mock.request('PATCH', `/bots/${encodeURIComponent(mock.botIdByName(botIdOrName) ?? botIdOrName)}`, { name }),
  }
}
