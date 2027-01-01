
import { turboPatch } from '../lib/turbo.ts'
import type { QuotaForecast,
  LedgerItem,
  ReplyQuote,
  LedgerItemStatus,
  RuntimeSettings,
  BackgroundTask,
  BotLimitHit,
  BlockedReason,
  SessionCron,
  HostBaseline,
  HostBaselinePlan,
  HostBaselineApplyResult,
  HostBaselineBackups,
  HostBaselineRestoreResult,
  BaselineAction,
  BaselineViewAction,
  BaselineApplyItemResult,
  MemOwner,
  MemProcess,
  MemProcesses,
  MemSnapshot,
  AgentStatus,
  AppState,
  Attachment,
  Bot,
  BotKind,
  BotManagedBy,
  BotVoiceCall,
  HostShell,
  Host,
  HerdrVersion,
  Identity,
  IdentityStatusMap,
  InstallToolResult,
  Issue,
  IssueDetail,
  IssueLabel,
  KindQuota,
  Lamp,
  Message,
  ModelInfo,
  QuotaMap,
  QuotaLimitHit,
  QuotaResetCredit,
  QuotaResetCredits,
  ToolMap,
  ToolStatus,
  MessageRole,
  MessageSource,
  MessagesPage,
  Project,
  Run,
  RunState,
  PromptCacheInfo,
  ResumeCacheInfo,
  StatusInfo,
  TerminalSnapshot,
  TerminalSource,
  Turn,
  TurnDelivery,
  TurnOrigin,
  TurnStatus,
 ProjectSubmodule } from './types.ts'
import {
  UNKNOWN_HERDR,
  BOT_KINDS,
  CREATABLE_KINDS,
  hostOfQuotaKey,
  TOOL_UNKNOWN,
} from './types.ts'
import { identityRowKey } from '../store/identityRows'
import { byTime } from '../store/lists'
import { markRelayTracked } from '../lib/relayTracked'
import { claudeContextReading } from '../lib/claudeContext'
import { resolveBucketlessLimit } from '../lib/limitBucket'
import { autoCompactLimit } from '../lib/compactHint'

type Rec = Record<string, unknown>

const isRec = (v: unknown): v is Rec => typeof v === 'object' && v !== null && !Array.isArray(v)

function readMark(v: unknown): { at: string; id: string; seq?: number } | null {
  if (!isRec(v) || typeof v.at !== 'string' || !v.at) return null
  const mark = { at: v.at, id: typeof v.id === 'string' ? v.id : '' }
  return typeof v.seq === 'number' && Number.isFinite(v.seq) ? { ...mark, seq: v.seq } : mark
}

function str(v: unknown, fallback = ''): string {
  if (typeof v === 'string') return v
  if (typeof v === 'number' || typeof v === 'boolean') return String(v)
  return fallback
}

function asRecords(v: unknown): Record<string, unknown>[] | null {
  return Array.isArray(v) ? v.filter((x): x is Record<string, unknown> => typeof x === 'object' && x !== null && !Array.isArray(x)) : null
}

function toBackgroundTasks(v: unknown): BackgroundTask[] | null {
  return (
    asRecords(v)?.map((t) => ({
      id: typeof t.id === 'string' ? t.id : '',
      type: typeof t.type === 'string' && t.type !== '' ? t.type : 'unknown',
      status: typeof t.status === 'string' ? t.status : '',
      description: typeof t.description === 'string' ? t.description : '',
      ...(typeof t.command === 'string' ? { command: t.command } : {}),
    })) ?? null
  )
}

function toAgyWaiting(v: unknown): Run['agy_waiting'] {
  if (!isRec(v)) return null
  const tasks = Math.max(0, Math.floor(num(v.tasks)))
  return tasks > 0 ? { tasks, reported_at: optStr(v.reported_at), held: optStr(v.held) } : null
}

function toSessionCrons(v: unknown): SessionCron[] | null {
  return (
    asRecords(v)?.map((c) => ({
      id: typeof c.id === 'string' ? c.id : '',
      schedule: typeof c.schedule === 'string' ? c.schedule : '',
      recurring: c.recurring === true,
      prompt: typeof c.prompt === 'string' ? c.prompt : '',
    })) ?? null
  )
}

function optStr(v: unknown): string | null {
  return typeof v === 'string' && v.length > 0 ? v : null
}

function bool(v: unknown, fallback = false): boolean {
  if (typeof v === 'boolean') return v
  if (typeof v === 'number') return v !== 0
  if (typeof v === 'string') return v === 'true' || v === '1'
  return fallback
}

function num(v: unknown, fallback = 0): number {
  if (typeof v === 'number' && Number.isFinite(v)) return v
  if (typeof v === 'string' && v.trim() !== '' && Number.isFinite(Number(v))) return Number(v)
  return fallback
}

function numOrNull(v: unknown): number | null {
  return typeof v === 'number' && Number.isFinite(v) ? v : null
}

function pick(o: Rec, ...keys: string[]): unknown {
  for (const k of keys) if (o[k] !== undefined && o[k] !== null) return o[k]
  return undefined
}

function arr(v: unknown): unknown[] {
  return Array.isArray(v) ? v : []
}

function oneOf<T extends string>(v: unknown, allowed: readonly T[], fallback: T): T {
  const s = typeof v === 'string' ? v : ''
  return (allowed as readonly string[]).includes(s) ? (s as T) : fallback
}

const RUN_STATES = ['starting', 'running', 'stopping', 'stopped', 'exited'] as const
const AGENT_STATUSES = ['idle', 'working', 'blocked', 'unknown'] as const
const TURN_STATUSES = ['queued', 'in_flight', 'completed', 'completed_fallback', 'failed'] as const
const DELIVERIES = ['pending', 'ok', 'unknown', 'failed'] as const
const ORIGINS = ['web', 'external'] as const
const ROLES = ['user', 'assistant', 'system'] as const
const SOURCES = ['web', 'hook', 'transcript', 'terminal_fallback', 'system', 'share'] as const
const SENT_VIA = ['send_now', 'supplement', ''] as const

export function toHerdrVersion(v: unknown): HerdrVersion {
  if (!isRec(v)) return UNKNOWN_HERDR
  const nullableStr = (x: unknown) => (typeof x === 'string' && x.trim() ? x : null)
  const protocol = pick(v, 'protocol')
  const supported = pick(v, 'protocol_supported')
  return {
    server_version: nullableStr(pick(v, 'server_version')),
    protocol: typeof protocol === 'number' ? protocol : null,
    protocol_supported: typeof supported === 'boolean' ? supported : null,
    cli_version: nullableStr(pick(v, 'cli_version')),
    mismatch: pick(v, 'mismatch') === true,
  }
}

export function toHostBaseline(v: unknown): HostBaseline | null {
  if (!isRec(v)) return null
  const raw = pick(v, 'issues')
  const issues = Array.isArray(raw)
    ? raw.flatMap((i) => {
        if (!isRec(i)) return []
        const id = str(pick(i, 'id'))
        if (!id) return []
        const note = optStr(pick(i, 'note'))
        return [{ id, severity: pick(i, 'severity') === 'critical' ? ('critical' as const) : ('warn' as const), message: str(pick(i, 'message')), ...(note ? { note } : {}) }]
      })
    : null
  const rawFixable = pick(v, 'fixable')
  const fixable = Array.isArray(rawFixable) && rawFixable.every((x) => typeof x === 'string') ? (rawFixable as string[]) : []
  const rawActions = pick(v, 'actions')
  const actions: BaselineViewAction[] = Array.isArray(rawActions)
    ? rawActions.flatMap((a) => {
        if (!isRec(a)) return []
        const id = str(pick(a, 'id'))
        const kind = pick(a, 'kind')
        if (!id || (kind !== 'write' && kind !== 'install' && kind !== 'manual')) return []
        return [{ id, kind, command: optStr(pick(a, 'command')) ?? undefined, reason: optStr(pick(a, 'reason')) ?? undefined }]
      })
    : []
  return { issues, checked_at: str(pick(v, 'checked_at')), os: optStr(pick(v, 'os')), stale: pick(v, 'stale') === true, error: optStr(pick(v, 'error')), fixable, actions }
}

export function toHost(v: unknown): Host | null {
  if (!isRec(v)) return null
  const name = str(pick(v, 'name'))
  if (!name) return null
  return {
    name,
    ssh: str(pick(v, 'ssh')),
    ssh_port: num(pick(v, 'ssh_port'), 22),
    herdr_session: str(pick(v, 'herdr_session'), 'agents-manager'),
    remote_path: str(pick(v, 'remote_path')),
    connected: bool(pick(v, 'connected'), false),
    error: optStr(pick(v, 'error')),
    disconnected_since: optStr(pick(v, 'disconnected_since')),
    ...(pick(v, 'shared_session') === true ? { shared_session: true } : {}),
    attach_command:
      str(pick(v, 'attach_command')) ||
      `herdr --remote ${str(pick(v, 'ssh'))} --session ${str(pick(v, 'herdr_session'), 'agents-manager')}`,
    herdr: toHerdrVersion(pick(v, 'herdr')),
    tools: toToolMap(pick(v, 'tools')),
    baseline: toHostBaseline(pick(v, 'baseline')),
    identity_status: toIdentityStatusMap(pick(v, 'identities')),
    claude_login_expires_at: toClaudeLoginExpiresAt(pick(v, 'claude_login_expires_at')),
  }
}

export function toClaudeLoginExpiresAt(raw: unknown): Record<string, number> {
  if (!isRec(raw)) return {}
  const out: Record<string, number> = {}
  for (const [k, v] of Object.entries(raw)) {
    if (typeof v === 'number' && Number.isFinite(v) && v > 0) out[k] = v
  }
  return out
}
export function toIdentityStatusMap(raw: unknown): IdentityStatusMap {
  const root = isRec(raw) ? raw : {}
  const out: IdentityStatusMap = {}
  for (const [key, v] of Object.entries(root)) {
    if (!isRec(v)) continue
    const li = pick(v, 'logged_in')
    out[key] = {
      name: str(pick(v, 'name')) || key,
      kind: oneOf<BotKind>(v.kind, BOT_KINDS, 'claude'),
      logged_in: typeof li === 'boolean' ? li : null,
      reason: optStr(pick(v, 'reason')),
      checked_at: optStr(pick(v, 'checked_at')),
      basis: optStr(pick(v, 'basis')),
      account: optStr(pick(v, 'account')),
      plan: optStr(pick(v, 'plan')),
      source: str(pick(v, 'source')) === 'shell' ? 'shell' : 'config',
      config_dir: optStr(pick(v, 'config_dir')),
      login_needed: toLoginNeeded(v.login_needed),
    }
  }
  return out
}

function toLoginNeeded(raw: unknown): { since: string; via: string } | null {
  if (!isRec(raw)) return null
  const since = optStr(raw.since)
  return since ? { since, via: str(raw.via) } : null
}

export function toToolMap(raw: unknown): ToolMap {
  const root = isRec(raw) ? raw : {}
  const hasReportedTools = Object.keys(root).length > 0
  const one = (v: unknown, absent?: ToolStatus): ToolStatus => {
    if (!isRec(v)) return absent ?? TOOL_UNKNOWN
    const li = pick(v, 'logged_in')
    const qe = pick(v, 'quota_error')
    const reason = isRec(qe) ? str(pick(qe, 'reason')) : ''
    return {
      installed: bool(pick(v, 'installed'), true),
      path: optStr(pick(v, 'path')),
      version: optStr(pick(v, 'version')),
      logged_in: typeof li === 'boolean' ? li : null,
      ...(isRec(qe) && reason ? { quota_error: { reason, message: str(pick(qe, 'message')), at: str(pick(qe, 'at')) } } : {}),
    }
  }
  const out = {} as ToolMap
  const missingMuse: ToolStatus = { installed: false, path: null, version: null, logged_in: null }
  for (const k of BOT_KINDS) out[k] = one(root[k], k === 'muse' && hasReportedTools ? missingMuse : undefined)
  out['muse-claude'] = { installed: out.claude.installed, path: out.claude.path, version: out.claude.version, logged_in: null }
  out['claude-api'] = { installed: true, path: null, version: null, logged_in: null }
  out['openai-api'] = { installed: true, path: null, version: null, logged_in: null }
  return out
}

export function toInstallResult(raw: unknown): InstallToolResult {
  return { turn_id: isRec(raw) ? str(pick(raw, 'turn_id')) : '' }
}

export function hostArray(v: unknown): unknown[] {
  if (Array.isArray(v)) return v
  if (isRec(v)) return Object.entries(v).map(([name, val]) => (isRec(val) ? { name, ...val } : { name }))
  return []
}

export function toProject(v: unknown): Project | null {
  if (!isRec(v)) return null
  const id = str(pick(v, 'id'))
  if (!id) return null
  const path = str(pick(v, 'path'))
  return {
    id,
    path,
    mode: v.mode === 'expert' ? 'expert' : 'parent_child',
    label: str(pick(v, 'label'), path.split('/').pop() ?? id),
    workspace_id: optStr(v.workspace_id),
    host: str(pick(v, 'host'), 'local') || 'local',
    github: (() => {
      const g = pick(v, 'github')
      if (!isRec(g)) return null
      const owner = str(pick(g, 'owner'))
      const repo = str(pick(g, 'repo'))
      if (!owner || !repo) return null
      return { owner, repo, url: str(pick(g, 'url')) || `https://github.com/${owner}/${repo}` }
    })(),
    created_at: str(v.created_at),
    role_policy: isRec(v.role_policy) ? (v.role_policy as Record<string, RuntimeSettings>) : {},
    specialist_dispatch: typeof pick(v, 'specialist_dispatch') === 'boolean' ? (pick(v, 'specialist_dispatch') as boolean) : undefined,
    work_mode: typeof pick(v, 'work_mode') === 'boolean' ? (pick(v, 'work_mode') as boolean) : undefined,
    deputy: isRec(v.deputy) && str(v.deputy.bot_id) ? { bot_id: str(v.deputy.bot_id), after_sec: numOrNull(v.deputy.after_sec) } : null,
  }
}

export function toBot(v: unknown, projectId?: string): Bot | null {
  if (!isRec(v)) return null
  const id = str(pick(v, 'id'))
  if (!id) return null
  const args = arr(pick(v, 'args')).map((a) => str(a))
  return {
    id,
    project_id: str(pick(v, 'project_id'), projectId ?? ''),
    name: str(pick(v, 'name'), id),
    role: v.role === 'manager' || v.role === 'executor' || v.role === 'advisor' || v.role === 'specialist' || v.role === 'scheduler' ? v.role : null,
    scheduled: v.scheduled === true,
    track: optStr(v.track),
    runtime_override: isRec(v.runtime_override) ? (v.runtime_override as RuntimeSettings) : null,
    keep_warm_rounds_max: numOrNull(v.keep_warm_rounds_max),
    keep_warm_rounds_left: numOrNull(v.keep_warm_rounds_left),
    manager_use: v.manager_use === undefined ? true : Boolean(v.manager_use),
    cluster: optStr(v.cluster),
    role_pending: bool(v.role_pending),
    policy_pending: typeof v.policy_pending === 'boolean' ? v.policy_pending : undefined,
    daemon_url_pending: bool(v.daemon_url_pending),
    runtime_role_policy: optStr(v.runtime_role_policy),
    kind: oneOf<BotKind>(v.kind, CREATABLE_KINDS, 'claude'),
    model: optStr(pick(v, 'model')),
    effort: optStr(pick(v, 'effort')),
    fast: bool(pick(v, 'fast'), false),
    persona: (() => {
      const x = pick(v, 'persona')
      return typeof x === 'string' && x.trim() ? x : null
    })(),
    args,
    autostart: bool(v.autostart),
    inject_hooks: bool(v.inject_hooks, true),
    auto_approve: bool(v.auto_approve, true),
    identity: (() => {
      const i = pick(v, 'identity')
      return typeof i === 'string' && i.trim() ? i : null
    })(),
    env: envMap(pick(v, 'env')),
    managed_by: oneOf<BotManagedBy>(pick(v, 'managed_by'), ['user', 'child'], 'user'),
    parent_bot_id: optStr(pick(v, 'parent_bot_id')),
    create_request_id: optStr(pick(v, 'create_request_id')),
    primary: bool(pick(v, 'primary')),
    needs_restart: bool(pick(v, 'needs_restart')),
    live_apply_deferred: bool(pick(v, 'live_apply_deferred')),
    ...turboPatch(v),
    primary_position: (() => {
      const n = pick(v, 'primary_position')
      return typeof n === 'number' && Number.isFinite(n) && n >= 0 ? Math.floor(n) : 0
    })(),
    cwd: optStr(pick(v, 'cwd')),
    share_profile: ((p) => (p === 'restricted' || p === 'trusted' ? p : null))(pick(v, 'share_profile')),
    share_enabled: bool(pick(v, 'share_enabled')),
    voiceCall: toBotVoiceCall(pick(v, 'voice_call')),
    ...(() => {
      const x = pick(v, 'preview')
      if (x === undefined) return {}
      if (!isRec(x)) return { preview: null }
      const st = pick(x, 'status')
      const port = pick(x, 'port')
      return {
        preview: {
          status: st === 'starting' || st === 'running' || st === 'failed' ? st : ('off' as const),
          port: typeof port === 'number' && port > 0 ? Math.floor(port) : null,
        },
      }
    })(),
    herdr_session: optStr(pick(v, 'herdr_session')),
    agent_name: optStr(pick(v, 'agent_name')),
    limit_hit: toBotLimitHit(pick(v, 'limit_hit')),
    ...(() => {
      const n = pick(v, 'unread')
      const m = pick(v, 'read_mark')
      return {
        unread: typeof n === 'number' && Number.isFinite(n) && n >= 0 ? Math.floor(n) : undefined,
        read_mark: readMark(m),
      }
    })(),
    created_at: str(v.created_at),
  }
}

export function mergeBotPatch(bot: Bot, v: Record<string, unknown>): Bot {
  const next: Bot = { ...bot }
  if ('name' in v) next.name = str(pick(v, 'name'), bot.name)
  if ('role' in v) {
    next.role = v.role === 'manager' || v.role === 'executor' || v.role === 'advisor' || v.role === 'specialist' || v.role === 'scheduler' ? v.role : null
  }
  if ('track' in v) next.track = optStr(v.track)
  if ('runtime_override' in v) next.runtime_override = isRec(v.runtime_override) ? (v.runtime_override as RuntimeSettings) : null
  if ('keep_warm_rounds_max' in v) next.keep_warm_rounds_max = numOrNull(v.keep_warm_rounds_max)
  if ('keep_warm_rounds_left' in v) next.keep_warm_rounds_left = numOrNull(v.keep_warm_rounds_left)
  if ('manager_use' in v) next.manager_use = v.manager_use === undefined ? true : Boolean(v.manager_use)
  if ('cluster' in v) next.cluster = optStr(v.cluster)
  if ('role_pending' in v) next.role_pending = bool(v.role_pending)
  if ('policy_pending' in v) next.policy_pending = typeof v.policy_pending === 'boolean' ? v.policy_pending : undefined
  if ('daemon_url_pending' in v) next.daemon_url_pending = bool(v.daemon_url_pending)
  if ('runtime_role_policy' in v) next.runtime_role_policy = optStr(v.runtime_role_policy)
  if ('model' in v) next.model = optStr(pick(v, 'model'))
  if ('effort' in v) next.effort = optStr(pick(v, 'effort'))
  if ('fast' in v) next.fast = bool(pick(v, 'fast'), false)
  if ('persona' in v) {
    const x = pick(v, 'persona')
    next.persona = typeof x === 'string' && x.trim() ? x : null
  }
  if ('args' in v) next.args = arr(pick(v, 'args')).map((a) => str(a))
  if ('autostart' in v) next.autostart = bool(v.autostart)
  if ('inject_hooks' in v) next.inject_hooks = bool(v.inject_hooks, true)
  if ('auto_approve' in v) next.auto_approve = bool(v.auto_approve, true)
  if ('identity' in v) {
    const i = pick(v, 'identity')
    next.identity = typeof i === 'string' && i.trim() ? i : null
  }
  if ('env' in v) next.env = envMap(pick(v, 'env'))
  if ('managed_by' in v) next.managed_by = oneOf<BotManagedBy>(pick(v, 'managed_by'), ['user', 'child'], bot.managed_by)
  if ('parent_bot_id' in v) next.parent_bot_id = optStr(pick(v, 'parent_bot_id'))
  if ('primary' in v) next.primary = bool(pick(v, 'primary'))
  if ('primary_position' in v) {
    const n = pick(v, 'primary_position')
    if (typeof n === 'number' && Number.isFinite(n) && n >= 0) next.primary_position = Math.floor(n)
  }
  if ('needs_restart' in v) next.needs_restart = bool(pick(v, 'needs_restart'))
  if ('live_apply_deferred' in v) next.live_apply_deferred = bool(pick(v, 'live_apply_deferred'))
  if ('share_enabled' in v) next.share_enabled = bool(pick(v, 'share_enabled'))
  if ('voice_call' in v) next.voiceCall = toBotVoiceCall(pick(v, 'voice_call'))
  Object.assign(next, turboPatch(v))
  return next
}

export function toBotVoiceCall(v: unknown): BotVoiceCall | null {
  if (!isRec(v)) return null
  return { ready: v.ready === true, reason: optStr(v.reason) }
}

export function toBotLimitHit(v: unknown): BotLimitHit | null {
  if (!isRec(v)) return null
  const message = v.message
  const until = v.until
  if (typeof message !== 'string') return null
  if (until !== undefined && until !== null && typeof until !== 'string') return null
  const bucket = optStr(v.bucket)
  const base = { message, until: typeof until === 'string' ? until : null }
  return bucket ? { ...base, bucket } : base
}

export function envMap(v: unknown): Record<string, string> {
  let raw: unknown = v
  if (typeof raw === 'string') {
    try {
      raw = JSON.parse(raw)
    } catch {
      return {}
    }
  }
  if (!isRec(raw)) return {}
  const out: Record<string, string> = {}
  for (const [k, val] of Object.entries(raw)) if (k) out[k] = str(val)
  return out
}

export function toIdentity(v: unknown): Identity | null {
  if (!isRec(v)) return null
  const name = str(pick(v, 'name'))
  if (!name) return null
  const rawArgs = pick(v, 'args')
  const host = str(pick(v, 'host'))
  return {
    name,
    kind: oneOf<BotKind>(v.kind, BOT_KINDS, 'claude'),
    host: host || null,
    env: envMap(pick(v, 'env')),
    args: Array.isArray(rawArgs) ? rawArgs.map((a) => str(a)) : [],
  }
}

function toCodexWarnings(v: unknown): number | undefined {
  let raw: unknown = v
  if (typeof raw === 'string') {
    try {
      raw = JSON.parse(raw) as unknown
    } catch {
      return undefined
    }
  }
  const n = isRec(raw) ? raw.codex_warnings : undefined
  return typeof n === 'number' && Number.isInteger(n) && n > 0 ? n : undefined
}

export function toStatusInfo(v: unknown): StatusInfo | null {
  let raw: unknown = v
  if (typeof raw === 'string') {
    if (!raw.trim()) return null
    try {
      raw = JSON.parse(raw) as unknown
    } catch {
      return null
    }
  }
  if (!isRec(raw) || Object.keys(raw).join() === 'codex_warnings') return null
  const ctx = isRec(raw.context_window) ? raw.context_window : {}
  const limits = isRec(raw.rate_limits) ? raw.rate_limits : {}
  const five = isRec(limits.five_hour) ? limits.five_hour : {}
  const seven = isRec(limits.seven_day) ? limits.seven_day : {}
  const model = isRec(raw.model) ? raw.model : {}
  const cost = isRec(raw.cost) ? raw.cost : {}
  const workspace = isRec(raw.workspace) ? raw.workspace : {}
  const numOrNull = (x: unknown): number | null => (typeof x === 'number' && Number.isFinite(x) ? x : null)
  const claudeCtx = typeof raw.version === 'string' && raw._agm_statusline !== true ? claudeContextReading(ctx, raw.version) : null
  return {
    account_email: optStr(raw.account_email),
    account_warning: optStr(raw.account_warning),
    model_name: optStr(pick(model, 'display_name')),
    model_id: optStr(pick(model, 'id')),
    effort: optStr(isRec(raw.effort) ? pick(raw.effort, 'level') : undefined),
    thinking: isRec(raw.thinking) ? bool(pick(raw.thinking, 'enabled')) : false,
    fast_mode: typeof raw.fast_mode === 'boolean' ? raw.fast_mode : null,
    context_used_pct: claudeCtx ? claudeCtx.pct : numOrNull(pick(ctx, 'used_percentage')),
    context_used_tokens: claudeCtx ? claudeCtx.tokens : numOrNull(pick(ctx, 'total_input_tokens')),
    context_size: numOrNull(pick(ctx, 'context_window_size')),
    context_limit_tokens: typeof raw.version === 'string' && raw._agm_statusline !== true ? autoCompactLimit(numOrNull(pick(ctx, 'total_input_tokens')), numOrNull(pick(ctx, 'used_percentage')), raw.version) : null,
    context_unknown: raw._agm_context_unknown === true,
    five_hour_pct: numOrNull(pick(five, 'used_percentage')),
    five_hour_resets_at: numOrNull(pick(five, 'resets_at')),
    seven_day_pct: numOrNull(pick(seven, 'used_percentage')),
    seven_day_resets_at: numOrNull(pick(seven, 'resets_at')),
    cost_usd: numOrNull(pick(cost, 'total_cost_usd')),
    cwd: optStr(pick(workspace, 'current_dir')) ?? optStr(raw.cwd),
    version: optStr(raw.version),
    session_name: optStr(raw.session_name),
    prompt_cache: toPromptCache(raw.prompt_cache),
  }
}

function ttlSecsOf(v: unknown): number | null {
  if (typeof v === 'number' && v > 0) return v
  const m = typeof v === 'string' ? /^(\d+)\s*([smh])$/.exec(v.trim()) : null
  return m ? Number(m[1]) * { s: 1, m: 60, h: 3600 }[m[2] as 's' | 'm' | 'h'] : null
}

export function toPromptCache(v: unknown): PromptCacheInfo | undefined {
  if (!isRec(v)) return undefined
  const num = (x: unknown): number | null => (typeof x === 'number' && Number.isFinite(x) ? x : null)
  const flag = (x: unknown): boolean | null => (typeof x === 'boolean' ? x : null)
  return {
    warm: flag(v.warm),
    expires_at: num(v.expires_at),
    ttl_secs: ttlSecsOf(v.ttl_secs ?? v.ttl),
    recache_tokens_if_cold: num(v.recache_tokens_if_cold),
    cold_five_hour_pct: num(v.cold_five_hour_pct),
    cold_seven_day_pct: num(v.cold_seven_day_pct),
    cold_usd: num(v.cold_usd),
    warm_usd: num(v.warm_usd),
    caching_observed: flag(v.caching_observed),
    source: v.source === 'statusline' || v.source === 'rollout_estimate' ? v.source : null,
    hit_ratio: num(v.hit_ratio),
    context_used_pct: num(v.context_used_pct),
    context_used_tokens: num(v.context_used_tokens),
    context_size: num(v.context_size),
  }
}

export function toResumeCache(v: unknown): ResumeCacheInfo | null {
  if (!isRec(v) || typeof v.likely_expired !== 'boolean') return null
  const num = (x: unknown): number | null => (typeof x === 'number' && Number.isFinite(x) && x >= 0 ? x : null)
  return { likely_expired: v.likely_expired, estimated_cache_write_usd: num(v.estimated_cache_write_usd), context_tokens: num(v.context_tokens) }
}

export function toBlockedReason(v: unknown): BlockedReason | null {
  if (!isRec(v)) return null
  const code = typeof v.code === 'string' ? v.code.trim() : ''
  const text = typeof v.text === 'string' ? v.text.trim() : ''
  return code && text ? { code, text } : null
}

export function toRun(v: unknown, botId?: string): Run | null {
  if (!isRec(v)) return null
  const id = str(pick(v, 'id'))
  const bot_id = str(pick(v, 'bot_id'), botId ?? '')
  if (!id || !bot_id) return null
  return {
    id,
    bot_id,
    state: oneOf<RunState>(pick(v, 'state'), RUN_STATES, 'running'),
    agent_status: oneOf<AgentStatus>(pick(v, 'agent_status'), AGENT_STATUSES, 'unknown'),
    workspace_id: optStr(v.workspace_id),
    pane_id: optStr(v.pane_id),
    adopted: bool(v.adopted),
    herdr_session: optStr(pick(v, 'herdr_session')),
    agent_title: optStr(pick(v, 'agent_title')),
    status_line: optStr(pick(v, 'status_line')),
    status: toStatusInfo(pick(v, 'status_json')),
    codex_warnings: toCodexWarnings(pick(v, 'status_json')),
    send_now_supported: v.send_now_supported === true,
    update_notice: optStr(pick(v, 'update_notice')),
    background_jobs: v.background_jobs === null ? null : Math.max(0, Math.floor(num(pick(v, 'background_jobs')))),
    background_since: optStr(pick(v, 'background_since')),
    background_stuck: bool(pick(v, 'background_stuck')),
    composer_unreadable: bool(pick(v, 'composer_unreadable')),
    agy_waiting: toAgyWaiting(v.agy_waiting),
    blocked_reason: toBlockedReason(v.blocked_reason),
    prompt_suggestion: optStr(v.prompt_suggestion),
    compacting_since: optStr(pick(v, 'compacting_since')),
    background_tasks: toBackgroundTasks(v.background_tasks),
    session_crons: toSessionCrons(v.session_crons),
    turn_error: optStr(pick(v, 'turn_error')),
    turn_error_kind: optStr(pick(v, 'turn_error_kind')),
    runtime_model: optStr(pick(v, 'runtime_model')),
    runtime_effort: optStr(pick(v, 'runtime_effort')),
    runtime_fast: pick(v, 'runtime_fast') == null ? null : bool(pick(v, 'runtime_fast')),
    runtime_identity: typeof pick(v, 'runtime_identity') === 'string' ? (pick(v, 'runtime_identity') as string) : null,
    native_session_id: optStr(v.native_session_id),
    transcript_path: optStr(v.transcript_path),
    started_at: str(v.started_at),
    ended_at: optStr(v.ended_at),
    agent_status_since: optStr(pick(v, 'agent_status_since')),
    last_api_at: optStr(pick(v, 'last_api_at')),
    cache_kept_warm_at: optStr(pick(v, 'cache_kept_warm_at')),
    cache_compacted: bool(pick(v, 'cache_compacted')),
    keep_warm_skip: bool(pick(v, 'keep_warm_skip')),
    keep_warm_replied_at: optStr(pick(v, 'keep_warm_replied_at')),
    prompt_cache: toPromptCache(v.prompt_cache) ?? null,
    resume_cache: toResumeCache(v.resume_cache),
    cache_ttl_secs: typeof v.cache_ttl_secs === 'number' && v.cache_ttl_secs > 0 ? v.cache_ttl_secs : null,
  }
}

export function toTurn(v: unknown, botId?: string): Turn | null {
  if (!isRec(v)) return null
  const id = str(pick(v, 'id'))
  if (!id) return null
  return {
    id,
    conversation_id: str(v.conversation_id),
    run_id: optStr(v.run_id),
    bot_id: optStr(v.bot_id) ?? botId ?? null,
    origin: oneOf<TurnOrigin>(v.origin, ORIGINS, 'web'),
    status: oneOf<TurnStatus>(v.status, TURN_STATUSES, 'failed'),
    delivery: oneOf<TurnDelivery>(v.delivery, DELIVERIES, 'pending'),
    unverified: v.delivery_verified === 0,
    autoResend: v.auto_resend !== 0,
    awaitsStart: v.awaits_start === 1 || v.awaits_start === true,
    awaitsIdle: v.awaits_idle === 1 || v.awaits_idle === true,
    startError: optStr(v.start_error),
    client_request_id: optStr(v.client_request_id),
    queue_class: optStr(v.queue_class),
    created_at: str(v.created_at),
    completed_at: optStr(v.completed_at),
  }
}

export function toAttachments(v: unknown): Attachment[] {
  let raw: unknown = v
  if (typeof raw === 'string') {
    if (!raw.trim()) return []
    try {
      raw = JSON.parse(raw) as unknown
    } catch {
      return []
    }
  }
  const out: Attachment[] = []
  for (const item of arr(raw)) {
    if (!isRec(item)) continue
    const id = str(item.id)
    if (!id) continue
    out.push({
      id,
      name: str(item.name, id),
      mime: str(item.mime, 'image/png'),
      size: num(item.size),
      path: str(item.path),
    })
  }
  return out
}

export function toLedgerItem(v: unknown): LedgerItem | null {
  if (!isRec(v)) return null
  const id = str(pick(v, 'id'))
  if (!id) return null
  const codeNo = num(pick(v, 'code_no'))
  return {
    id,
    code: str(pick(v, 'code')) || (codeNo ? `L${codeNo}` : id),
    code_no: codeNo,
    project_id: str(pick(v, 'project_id')),
    source_message_id: optStr(pick(v, 'source_message_id')),
    ordinal: num(pick(v, 'ordinal')),
    title: str(pick(v, 'title')),
    status: oneOf<LedgerItemStatus>(pick(v, 'status'), ['untriaged', 'answered', 'following', 'clarifying', 'done', 'cancelled', 'merged'], 'untriaged'),
    owner_bot_id: optStr(pick(v, 'owner_bot_id')),
    deliverable: str(pick(v, 'deliverable')),
    next_step: str(pick(v, 'next_step')),
    wait_for: optStr(pick(v, 'wait_for')),
    due_at: optStr(pick(v, 'due_at')),
    merged_into_id: optStr(pick(v, 'merged_into_id')),
    close_reason: optStr(pick(v, 'close_reason')),
    deploy_sha: optStr(pick(v, 'deploy_sha')),
    deploy_state: pick(v, 'deploy_state') === 'pending' || pick(v, 'deploy_state') === 'live' ? (pick(v, 'deploy_state') as 'pending' | 'live') : null,
    version: num(pick(v, 'version')),
    updated_at: str(pick(v, 'updated_at')),
  }
}

export function toReplyQuote(v: unknown): ReplyQuote | null {
  if (!isRec(v)) return null
  const message_id = str(pick(v, 'message_id'))
  const quote = str(pick(v, 'quote'))
  if (!message_id || !quote) return null
  return { message_id, who: str(pick(v, 'who')) === 'assistant' ? 'assistant' : 'user', when: str(pick(v, 'when')), quote }
}

export function toMessage(v: unknown, botId?: string): Message | null {
  if (!isRec(v)) return null
  const id = str(pick(v, 'id'))
  if (!id) return null
  return {
    id,
    conversation_id: str(v.conversation_id),
    turn_id: optStr(v.turn_id),
    bot_id: optStr(v.bot_id) ?? botId ?? null,
    role: oneOf<MessageRole>(v.role, ROLES, 'system'),
    content: str(pick(v, 'content')),
    source: oneOf<MessageSource>(v.source, SOURCES, 'system'),
    incomplete: bool(v.incomplete),
    group_id: optStr(pick(v, 'group_id')),
    attachments: toAttachments(pick(v, 'attachments_json')),
    relay_from: optStr(pick(v, 'relay_from')),
    relay_unverified: bool(pick(v, 'relay_unverified')),
    relay_from_name: optStr(pick(v, 'relay_from_name')),
    via_cluster: optStr(pick(v, 'via_cluster')),
    assignee_bot_id: optStr(pick(v, 'assignee_bot_id')),
    assignee_name: optStr(pick(v, 'assignee_name')),
    relay_from_deleted: bool(pick(v, 'relay_from_deleted')),
    relay_from_project_id: optStr(pick(v, 'relay_from_project_id')),
    terminal_snapshot: optStr(pick(v, 'terminal_snapshot')),
    created_at: str(v.created_at),
    rewound_at: optStr(pick(v, 'rewound_at')),
    sent_via: oneOf<'send_now' | 'supplement' | ''>(pick(v, 'sent_via'), SENT_VIA, '') || null,
    seq: num(pick(v, 'seq')) || undefined,
    ledger_items: Array.isArray(pick(v, 'ledger_items')) ? (pick(v, 'ledger_items') as unknown[]).map(toLedgerItem).filter((x): x is LedgerItem => x !== null) : undefined,
    ...(pick(v, 'keep_warm') === true ? { keep_warm: true } : {}),
    ...(toReplyQuote(pick(v, 'reply_quote')) ? { reply_quote: toReplyQuote(pick(v, 'reply_quote')) } : {}),
  }
}

export function sortByTime<T extends { created_at: string; id: string; seq?: number }>(items: T[]): T[] {
  return [...items].sort(byTime)
}

export function toHostBaselineSync(raw: unknown): Record<string, 'off' | 'ask' | 'auto'> {
  const out: Record<string, 'off' | 'ask' | 'auto'> = {}
  if (!isRec(raw)) return out
  for (const [host, mode] of Object.entries(raw)) out[host] = mode === 'ask' || mode === 'auto' ? mode : 'off'
  return out
}

export function toState(raw: unknown): AppState {
  const root = isRec(raw) ? raw : {}
  const hosts: Host[] = []
  const identities: Identity[] = []
  const projects: Project[] = []
  const bots: Bot[] = []
  const runs: Run[] = []
  const turns: Turn[] = []
  let sawBot = false
  let sawQueuedTurns = false

  const session = str(pick(root, 'herdr_session'), 'agents-manager')
  let attachCommand = `herdr --session ${session}`
  let localTools = toToolMap(undefined)
  let localHerdr = UNKNOWN_HERDR
  let localBaseline: HostBaseline | null = null
  let localIdentityStatus: IdentityStatusMap = {}
  let localClaudeLoginExpiresAt: Record<string, number> | null = null
  for (const h of hostArray(pick(root, 'hosts'))) {
    const host = toHost(h)
    if (!host) continue
    if (host.name === 'local') {
      if (isRec(h) && str(h.attach_command)) attachCommand = str(h.attach_command)
      localTools = host.tools
      localHerdr = host.herdr
      localBaseline = host.baseline
      localIdentityStatus = host.identity_status
      localClaudeLoginExpiresAt = host.claude_login_expires_at ?? null
      continue
    }
    if (!hosts.some((x) => x.name === host.name)) hosts.push(host)
  }

  for (const i of arr(pick(root, 'identities'))) {
    const ident = toIdentity(i)
    if (ident && !identities.some((x) => identityRowKey(x) === identityRowKey(ident))) identities.push(ident)
  }

  for (const p of arr(pick(root, 'projects'))) {
    const project = toProject(p)
    if (!project) continue
    projects.push(project)
    if (isRec(p)) {
      for (const b of arr(pick(p, 'bots'))) collectBot(b, project.id)
    }
  }
  for (const b of arr(pick(root, 'bots'))) collectBot(b)

  for (const r of arr(pick(root, 'runs'))) {
    const run = toRun(r)
    if (run) runs.push(run)
  }
  for (const t of arr(pick(root, 'turns'))) {
    const turn = toTurn(t)
    if (turn) turns.push(turn)
  }

  function collectBot(b: unknown, projectId?: string) {
    const bot = toBot(b, projectId)
    if (!bot || bots.some((x) => x.id === bot.id)) return
    sawBot = true
    bots.push(bot)
    if (isRec(b)) {
      const embedded = pick(b, 'run')
      const run = toRun(embedded, bot.id)
      if (run && !runs.some((x) => x.id === run.id)) runs.push(run)
      const t = toTurn(pick(b, 'in_flight_turn'), bot.id)
      if (t && !turns.some((x) => x.id === t.id)) turns.push(t)
      const queuedList = pick(b, 'queued_turns')
      if (Array.isArray(queuedList)) {
        sawQueuedTurns = true
        for (const raw of queuedList) {
          const qt = toTurn(raw, bot.id)
          if (qt && !turns.some((x) => x.id === qt.id)) turns.push(qt)
        }
      }
      const queued = toTurn(pick(b, 'queued_turn'), bot.id)
      if (queued && !turns.some((x) => x.id === queued.id)) turns.push(queued)
    }
  }

  return {
    daemon_seq: num(pick(root, 'daemon_seq'), 0),
    codex_reset: pick(root, 'codex_reset'),
    restart_batch: 'restart_batch' in root ? str(pick(root, 'restart_batch')) || null : undefined,
    cli_updates:
      'cli_updates' in root
        ? arr(pick(root, 'cli_updates')).flatMap((v) => (isRec(v) ? [{ update_id: str(pick(v, 'update_id')), host: str(pick(v, 'host')) }] : []))
        : undefined,
    update_chains:
      'update_chains' in root ? arr(pick(root, 'update_chains')).flatMap((v) => (isRec(v) ? [{ chain_id: str(pick(v, 'chain_id')) }] : [])) : undefined,
    herdr_updates:
      'herdr_updates' in root
        ? arr(pick(root, 'herdr_updates')).flatMap((v) =>
            isRec(v) ? [{ update_id: str(pick(v, 'update_id')), host: str(pick(v, 'host')), target_version: str(pick(v, 'target_version')), phase: str(pick(v, 'phase')), started_at: str(pick(v, 'started_at')) }] : [],
          )
        : undefined,
    deploy_wait: 'deploy_wait' in root ? (root as Record<string, unknown>).deploy_wait : undefined,
    connected: bool(pick(root, 'connected'), true),
    default_connected: bool(pick(root, 'default_connected'), false),
    attach_command: attachCommand,
    platform: str(pick(root, 'platform')),
    herdr: localHerdr,
    tools: localTools,
    baseline: localBaseline,
    host_baseline_sync: toHostBaselineSync(pick(root, 'host_baseline_sync')),
    identity_status: localIdentityStatus,
    claude_login_expires_at: localClaudeLoginExpiresAt,
    hosts,
    identities,
    projects,
    bots,
    runs,
    turns,
    user_queue_limit: sawBot ? (sawQueuedTurns ? 3 : 1) : undefined,
  }
}

export function toMessages(raw: unknown, botId: string): Message[] {
  const list = Array.isArray(raw) ? raw : isRec(raw) ? arr(pick(raw, 'messages')) : []
  const out: Message[] = []
  for (const m of list) {
    const msg = toMessage(m, botId)
    if (msg) out.push(msg)
  }
  return sortByTime(out)
}

export function toMessagesPage(raw: unknown, botId: string): MessagesPage {
  const o = isRec(raw) ? raw : {}
  const turns: Turn[] = []
  for (const t of arr(pick(o, 'turns'))) {
    const turn = toTurn(t, botId)
    if (turn) turns.push(turn)
  }
  return {
    bot_id: str(pick(o, 'bot_id'), botId),
    conversation_id: str(pick(o, 'conversation_id')),
    messages: markRelayTracked(toMessages(raw, botId), Object.fromEntries(turns.map((t) => [t.id, t]))),
    turns,
    has_more: bool(pick(o, 'has_more')),
  }
}

export function lampOf(run: Run | undefined | null, connected: boolean): Lamp {
  if (!connected) return 'disconnected'
  if (!run) return 'offline'
  switch (run.state) {
    case 'starting':
      return 'starting'
    case 'stopping':
      return 'stopping'
    case 'stopped':
    case 'exited':
      return 'offline'
    default:
      return run.agent_status === 'idle'
        ? 'idle'
        : run.agent_status === 'working'
          ? 'working'
          : run.agent_status === 'blocked'
            ? 'blocked'
            :
              justStarted(run)
              ? 'starting'
              : 'unknown'
  }
}

function justStarted(run: Run): boolean {
  const t = Date.parse(run.started_at)
  return Number.isNaN(t) ? false : Date.now() - t < 90_000
}

export function toTerminal(raw: unknown, source: TerminalSource): TerminalSnapshot {
  if (typeof raw === 'string')
    return { text: raw, revision: null, truncated: false, source, pane_id: null, columns: null, rows: null }
  const o = isRec(raw) ? raw : {}
  const text = str(pick(o, 'text'))
  const rev = pick(o, 'revision')
  return {
    text,
    ...(o.run_id !== undefined ? { run_id: optStr(o.run_id) } : {}),
    revision: rev === undefined ? null : num(rev, 0),
    truncated: bool(o.truncated),
    source: oneOf<TerminalSource>(pick(o, 'source'), ['visible', 'recent_unwrapped'], source),
    pane_id: optStr(pick(o, 'pane_id')),
    columns: o.columns === undefined || o.columns === null ? null : num(o.columns, 0) || null,
    rows: o.rows === undefined || o.rows === null ? null : num(o.rows, 0) || null,
  }
}

export function toHostShell(raw: unknown, fallbackHost: string): HostShell {
  const o = isRec(raw) ? raw : {}
  return {
    host: str(pick(o, 'host'), fallbackHost),
    pane_id: str(pick(o, 'pane_id')),
    tab_id: str(pick(o, 'tab_id')),
    workspace_id: str(pick(o, 'workspace_id')),
    cwd: str(pick(o, 'cwd')),
    created_at: str(pick(o, 'created_at')),
  }
}

export function toHostShells(raw: unknown, fallbackHost: string): HostShell[] {
  const o = isRec(raw) ? raw : {}
  return arr(o.shells)
    .map((s) => toHostShell(s, fallbackHost))
    .filter((s) => s.pane_id)
}

export function frameBotId(data: unknown): string | null {
  if (!isRec(data)) return null
  const direct = optStr(pick(data, 'bot_id'))
  if (direct) return direct
  for (const key of ['message', 'turn', 'run', 'bot']) {
    const nested = data[key]
    if (isRec(nested)) {
      const id = optStr(pick(nested, 'bot_id', key === 'bot' ? 'id' : '__none'))
      if (id) return id
    }
  }
  return null
}

export function unwrap(data: unknown, key: string): unknown {
  if (isRec(data) && isRec(data[key])) return data[key]
  return data
}

export { isRec, num, str, bool, optStr, pick, arr }

export interface ModelsResponse {
  models: ModelInfo[]
  source?: string | null
  source_host?: string | null
  stale?: boolean
}

export function toModelsResponse(raw: unknown): ModelsResponse {
  const root = isRec(raw) ? raw : {}
  return {
    models: toModels(raw),
    source: optStr(pick(root, 'source')),
    source_host: optStr(pick(root, 'source_host')),
    stale: bool(pick(root, 'stale'), false),
  }
}

export function toModels(raw: unknown): ModelInfo[] {
  const root = isRec(raw) ? raw : {}
  return arr(pick(root, 'models'))
    .filter(isRec)
    .map((m) => {
      const id = str(pick(m, 'id'))
      return {
        id,
        display_name: str(pick(m, 'display_name'), id),
        description: str(pick(m, 'description')),
        is_default: bool(pick(m, 'is_default'), false),
        default_effort: optStr(pick(m, 'default_effort')),
        account_default_effort: optStr(pick(m, 'account_default_effort')),
        efforts: arr(pick(m, 'efforts')).map((e) => str(e)).filter(Boolean),
        context_window: numOrNull(pick(m, 'context_window')),
        service_tiers: arr(pick(m, 'service_tiers'))
          .filter(isRec)
          .map((t) => ({ id: str(pick(t, 'id')), name: str(pick(t, 'name'), str(pick(t, 'id'))), description: str(pick(t, 'description')) })),
        plan_blocked: optStr(pick(m, 'plan_blocked')),
      }
    })
    .filter((m) => m.id)
}

function toQuotaWindow(v: unknown): KindQuota['five_hour'] {
  if (!isRec(v)) return null
  return {
    forecast: isRec(v.forecast) ? (v.forecast as unknown as QuotaForecast) : undefined,
    used_pct: Math.max(0, Math.min(100, num(pick(v, 'used_pct'), 0))),
    resets_at: optStr(pick(v, 'resets_at')),
    observed_at: optStr(pick(v, 'observed_at')),
    low: bool(pick(v, 'low'), false),
    critical: bool(pick(v, 'critical'), false),
  }
}

function toWeekRatio(v: unknown): KindQuota['week_ratio'] {
  if (!isRec(v)) return null
  const value = num(pick(v, 'value'), 0)
  if (!(value > 0)) return null
  return { value, low: num(pick(v, 'low'), value), high: num(pick(v, 'high'), value), at: str(pick(v, 'at')) }
}

function toResetCredits(v: unknown): QuotaResetCredits | null {
  if (!isRec(v)) return null
  const available = num(pick(v, 'available'), 0)
  const raw = pick(v, 'credits')
  const credits: QuotaResetCredit[] = Array.isArray(raw)
    ? raw.filter(isRec).map((c) => ({
        id: str(pick(c, 'id')),
        title: optStr(pick(c, 'title')),
        status: str(pick(c, 'status'), 'available'),
        granted_at: optStr(pick(c, 'granted_at')),
        expires_at: optStr(pick(c, 'expires_at')),
      }))
    : []
  return { available, title: optStr(pick(v, 'title')), expires_at: optStr(pick(v, 'expires_at')), credits }
}

function toLimitHit(v: unknown): QuotaLimitHit | null {
  if (!isRec(v)) return null
  const message = str(pick(v, 'message'))
  if (!message) return null
  return { message, until: optStr(pick(v, 'until')), at: str(pick(v, 'at')), bucket: optStr(pick(v, 'bucket')) }
}

function kindOfQuotaKey(key: string | undefined): string | null {
  if (!key) return null
  const seg = key.slice(key.indexOf('/') + 1)
  return seg.split(':')[0] || null
}

export function toKindQuota(v: unknown, key?: string): KindQuota | null {
  if (!isRec(v)) return null
  const fiveHour = toQuotaWindow(pick(v, 'five_hour'))
  const sevenDay = toQuotaWindow(pick(v, 'seven_day'))
  const hit = toLimitHit(pick(v, 'limit_hit'))
  if (hit && !hit.bucket) {
    hit.bucket = resolveBucketlessLimit({
      bucket: hit.bucket,
      until: hit.until,
      fiveHour,
      sevenDay,
      kind: kindOfQuotaKey(key),
    })
  }
  return {
    five_hour: fiveHour,
    seven_day: sevenDay,
    fable: toQuotaWindow(pick(v, 'fable')),
    argon_weekly: toQuotaWindow(pick(v, 'argon_weekly')),
    claude_gpt_five_hour: toQuotaWindow(pick(v, 'claude_gpt_five_hour')),
    claude_gpt_weekly: toQuotaWindow(pick(v, 'claude_gpt_weekly')),
    week_ratio: toWeekRatio(pick(v, 'week_ratio')),
    claude_gpt_week_ratio: toWeekRatio(pick(v, 'claude_gpt_week_ratio')),
    reset_credits: toResetCredits(pick(v, 'reset_credits')),
    limit_hit: hit,
    plan: optStr(pick(v, 'plan')),
    updated_at: str(pick(v, 'updated_at')),
    stale: bool(pick(v, 'stale'), false),
    host: str(pick(v, 'host'), hostOfQuotaKey(key ?? '')),
    error_reason: optStr(pick(v, 'error_reason')),
    held_bots: toHeldBots(pick(v, 'held_bots')),
    forecast: isRec(v.forecast) ? (v.forecast as unknown as KindQuota['forecast']) : undefined,
    reset_offer_snoozed_until: 'reset_offer_snoozed_until' in v ? optStr(pick(v, 'reset_offer_snoozed_until')) : undefined,
  }
}

function toHeldBots(v: unknown): string[] | undefined {
  if (!Array.isArray(v)) return undefined
  return v.filter((x): x is string => typeof x === 'string')
}

export function toQuota(raw: unknown): QuotaMap {
  const root = isRec(raw) ? raw : {}
  const kinds = isRec(root.kinds) ? root.kinds : root
  const out: QuotaMap = {}
  for (const [k, v] of Object.entries(kinds)) out[k] = toKindQuota(v, k)
  return out
}

function toLabel(v: unknown): IssueLabel | null {
  if (typeof v === 'string') return v ? { name: v, color: null } : null
  if (!isRec(v)) return null
  const name = str(pick(v, 'name'))
  if (!name) return null
  const c = str(pick(v, 'color')).replace(/^#/, '')
  return { name, color: /^[0-9a-fA-F]{6}$/.test(c) ? c : null }
}

export function toIssue(v: unknown): Issue | null {
  if (!isRec(v)) return null
  const number = num(pick(v, 'number'), 0)
  if (!number) return null
  const state = str(pick(v, 'state'), 'open').toLowerCase()
  return {
    number,
    title: str(pick(v, 'title')),
    state: state === 'closed' ? 'closed' : 'open',
    labels: arr(pick(v, 'labels')).map(toLabel).filter((l): l is IssueLabel => l !== null),
    url: str(pick(v, 'url')),
    updated_at: str(pick(v, 'updated_at')),
    author: (() => {
      const a = pick(v, 'author')
      return isRec(a) ? str(pick(a, 'login')) : str(a)
    })(),
    body_excerpt: str(pick(v, 'body_excerpt')),
  }
}

export function toSubmodules(raw: unknown): ProjectSubmodule[] {
  const root = isRec(raw) ? raw : {}
  const out: ProjectSubmodule[] = []
  for (const v of arr(pick(root, 'submodules'))) {
    if (!isRec(v)) continue
    const path = str(v.path)
    if (!path) continue
    const g = v.github
    const github =
      isRec(g) && str(g.owner) && str(g.repo) ? { owner: str(g.owner), repo: str(g.repo), url: str(g.url) } : null
    out.push({ path, github })
  }
  return out
}

export function toIssues(raw: unknown): Issue[] {
  const root = isRec(raw) ? raw : {}
  const content_notice = str(pick(root, 'content_notice'))
  return arr(pick(root, 'issues'))
    .map(toIssue)
    .filter((i): i is Issue => i !== null)
    .map((issue) => content_notice ? { ...issue, content_notice } : issue)
}

export function toIssueDetail(raw: unknown): IssueDetail | null {
  const envelope = isRec(raw) ? raw : null
  const issueRaw = envelope && isRec(root_issue(envelope)) ? root_issue(envelope) : raw
  const base = toIssue(issueRaw)
  if (!base) return null
  const notice = envelope ? str(pick(envelope, 'content_notice')) : ''
  return { ...base, body: isRec(issueRaw) ? str(pick(issueRaw, 'body')) : '', ...(notice ? { content_notice: notice } : {}) }
}

function root_issue(raw: Record<string, unknown>): unknown {
  return raw.issue ?? raw
}

function toOwner(v: unknown): MemOwner {
  const s = str(v)
  return s === 'bot' || s === 'pane' || s === 'herdr' ? s : 'unknown'
}

export function toMemProcesses(v: unknown): MemProcesses {
  const r = isRec(v) ? v : {}
  const rows: MemProcess[] = arr(r.processes)
    .filter(isRec)
    .map((p) => ({
      pid: num(p.pid),
      ppid: num(p.ppid),
      rss_bytes: num(p.rss_bytes),
      exe: str(p.exe),
      argv: str(p.argv),
      pane_id: p.pane_id == null ? null : str(p.pane_id),
      socket_path: p.socket_path == null ? null : str(p.socket_path),
      bot_id: p.bot_id == null ? null : str(p.bot_id),
      bot_name: p.bot_name == null ? null : str(p.bot_name),
      project_id: p.project_id == null ? null : str(p.project_id),
      owner: toOwner(p.owner),
      subtree_bytes: num(p.subtree_bytes),
      children: num(p.children),
    }))
  return { host: str(r.host), sampled_at: str(r.sampled_at), processes: rows }
}

export function toMemSnapshot(v: unknown): MemSnapshot {
  const r = isRec(v) ? v : {}
  const n = (x: unknown): number => (typeof x === 'number' && Number.isFinite(x) && x >= 0 ? x : 0)
  const hosts = (Array.isArray(r.hosts) ? r.hosts : []).filter(isRec).map((h) => ({
    host: str(h.host),
    herdr_bytes: n(h.herdr_bytes),
    agents_bytes: n(h.agents_bytes),
    total_bytes: n(h.total_bytes),
    processes: n(h.processes),
    error: h.error == null ? null : str(h.error),
    browsers: (Array.isArray(h.browsers) ? h.browsers : []).filter(isRec).map((b) => ({
      name: str(b.name),
      tabs: n(b.tabs),
      bytes: n(b.bytes),
      processes: n(b.processes),
    })),
    machine: isRec(h.machine) && n(h.machine.total_bytes) > 0
      ? {
          total_bytes: n(h.machine.total_bytes),
          available_bytes: n(h.machine.available_bytes),
          cpu_pct: typeof h.machine.cpu_pct === 'number' && Number.isFinite(h.machine.cpu_pct) && h.machine.cpu_pct >= 0
            ? Math.min(100, h.machine.cpu_pct)
            : null,
        }
      : null,
  }))
  return {
    total_bytes: n(r.total_bytes),
    herdr_bytes: n(r.herdr_bytes),
    agents_bytes: n(r.agents_bytes),
    processes: n(r.processes),
    hosts,
    projects: (Array.isArray(r.projects) ? r.projects : []).filter(isRec).map((pm) => ({
      project_id: str(pm.project_id),
      host: str(pm.host),
      panes: n(pm.panes),
      bytes: n(pm.bytes),
    })),
  }
}

export function toHostBaselinePlan(v: unknown): HostBaselinePlan | null {
  if (!isRec(v)) return null
  const rawActions = pick(v, 'actions')
  const actions: BaselineAction[] = Array.isArray(rawActions)
    ? rawActions.flatMap((a) => {
        if (!isRec(a)) return []
        const id = str(pick(a, 'id'))
        if (!id) return []
        return [
          {
            id,
            action: str(pick(a, 'action')),
            severity: pick(a, 'severity') === 'critical' ? ('critical' as const) : ('warn' as const),
            target: str(pick(a, 'target')),
            key: optStr(pick(a, 'key')) ?? undefined,
            value: pick(a, 'value'),
            reason: optStr(pick(a, 'reason')) ?? undefined,
            command: optStr(pick(a, 'command')) ?? undefined,
          },
        ]
      })
    : []
  return {
    host: str(pick(v, 'host')),
    checked_at: str(pick(v, 'checked_at')),
    stale: pick(v, 'stale') === true,
    plan_rev: str(pick(v, 'plan_rev')),
    actions,
  }
}

export function toHostBaselineApplyResult(v: unknown): HostBaselineApplyResult | null {
  if (!isRec(v)) return null
  const rawResults = pick(v, 'results')
  const results: BaselineApplyItemResult[] = Array.isArray(rawResults)
    ? rawResults.flatMap((r) => {
        if (!isRec(r)) return []
        const id = str(pick(r, 'id'))
        if (!id) return []
        return [
          {
            id,
            result: str(pick(r, 'result')),
            reason: optStr(pick(r, 'reason')) ?? undefined,
          },
        ]
      })
    : []
  return {
    host: str(pick(v, 'host')),
    plan_rev: str(pick(v, 'plan_rev')),
    backup_id: optStr(pick(v, 'backup_id')),
    error: optStr(pick(v, 'error')),
    results,
  }
}

const HOST_BASELINE_BACKUP_ID = /^\d{8}T\d{6}Z-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/

function baselineBackupCreatedAt(id: string): string | null {
  if (!HOST_BASELINE_BACKUP_ID.test(id)) return null
  const expected = `${id.slice(0, 4)}-${id.slice(4, 6)}-${id.slice(6, 8)}T${id.slice(9, 11)}:${id.slice(11, 13)}:${id.slice(13, 15)}Z`
  const date = new Date(expected)
  if (!Number.isFinite(date.getTime()) || date.toISOString() !== expected.replace('Z', '.000Z')) return null
  return expected
}

function hostBaselineBackupFile(v: unknown): { file: string; restore: 'overwrite' | 'delete' } | null {
  if (!isRec(v)) return null
  const file = pick(v, 'file')
  const restore = pick(v, 'restore')
  const allowed =
    file === 'codex/config.toml' ||
    file === 'claude-default/settings.json' ||
    (typeof file === 'string' && /^claude-cc\d+\/settings\.json$/.test(file))
  if (!allowed || (restore !== 'overwrite' && restore !== 'delete')) return null
  return { file: file as string, restore }
}

export function toHostBaselineBackups(v: unknown): HostBaselineBackups | null {
  if (!isRec(v) || !Array.isArray(pick(v, 'backups'))) return null
  let invalid = 0
  const backups = (pick(v, 'backups') as unknown[]).flatMap((raw) => {
    if (!isRec(raw)) {
      invalid++
      return []
    }
    const backup_id = pick(raw, 'backup_id')
    if (typeof backup_id !== 'string') {
      invalid++
      return []
    }
    const created_at = baselineBackupCreatedAt(backup_id)
    const rawFiles = pick(raw, 'files')
    if (!created_at || pick(raw, 'created_at') !== created_at || !Array.isArray(rawFiles)) {
      invalid++
      return []
    }
    const files = rawFiles.map(hostBaselineBackupFile)
    if (files.length === 0 || files.some((file) => file === null)) {
      invalid++
      return []
    }
    const safeFiles = files as Array<{ file: string; restore: 'overwrite' | 'delete' }>
    if (new Set(safeFiles.map((file) => file.file)).size !== safeFiles.length) {
      invalid++
      return []
    }
    return [{ backup_id, created_at, files: safeFiles }]
  })
  const skipped = pick(v, 'skipped')
  return {
    backups,
    skipped: (typeof skipped === 'number' && Number.isSafeInteger(skipped) && skipped >= 0 ? skipped : 0) + invalid,
  }
}

export function toHostBaselineRestoreResult(v: unknown): HostBaselineRestoreResult | null {
  if (!isRec(v) || typeof pick(v, 'backup_id') !== 'string' || !HOST_BASELINE_BACKUP_ID.test(pick(v, 'backup_id') as string)) return null
  const rawFiles = pick(v, 'files')
  if (!Array.isArray(rawFiles)) return null
  const files = rawFiles.flatMap((raw) => {
    if (!isRec(raw)) return []
    const file = hostBaselineBackupFile({ file: pick(raw, 'file'), restore: 'overwrite' })?.file
    const result = pick(raw, 'result')
    if (!file || !['restored', 'deleted', 'absent', 'failed'].includes(String(result))) return []
    return [{ file, result: result as 'restored' | 'deleted' | 'absent' | 'failed' }]
  })
  return { backup_id: pick(v, 'backup_id') as string, files }
}

