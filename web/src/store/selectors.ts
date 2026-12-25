import { isApiKind } from '../components/kindMeta'
import { agyWaiting } from '../lib/agyWaiting'
import { unknownLock } from './deliveryUnknown'
import * as api from '../api'
import { lampOf, toToolMap } from '../api/normalize'
import { BOT_KINDS, type Bot, type BotKind, type Host, type Identity, type IdentityStatusMap, LOCAL_HOST, type Lamp, type Project, type QuotaMap, type ToolMap, type Turn } from '../api/types'
import { quotaForIdentity, weeklyOnlyKind } from './quotaLookup'
import { LEGACY_USER_QUEUE_LIMIT, queuedSendsFor } from './queuedSend'
import { startingSendLabel, startingSends } from './startingSend'
import { handedOffReason, handedOffTo } from '../lib/handoff'
import { t } from '../lib/i18n'
import { leftPct } from '../lib/quotaLeft'
import type { ComposerState, LiveReply, StoreState } from './store'

export function hostOfProject(state: StoreState, projectId: string | null): Host | null {
  const project = state.projects.find((p) => p.id === projectId)
  if (!project || project.host === 'local') return null
  return state.hosts.find((h) => h.name === project.host) ?? null
}

export function hostOfBot(state: StoreState, botId: string | null): Host | null {
  const bot = state.bots.find((b) => b.id === botId)
  return bot ? hostOfProject(state, bot.project_id) : null
}

export function projectHostName(state: StoreState, projectId: string | null): string {
  return state.projects.find((p) => p.id === projectId)?.host ?? 'local'
}

export function botLamp(state: StoreState, botId: string): Lamp {
  const host = hostOfBot(state, botId)
  if (host !== null) return lampOf(state.runs[botId], host.connected)
  const bot = state.bots.find((b) => b.id === botId)
  if (bot && projectHostName(state, bot.project_id) !== 'local') return 'disconnected'
  const connected = bot?.herdr_session === 'default' ? state.defaultConnected : state.connected
  return lampOf(state.runs[botId], connected)
}

export type QuotaWarningWindow = '5h' | '7d' | '週'

export interface QuotaWarning {
  critical: boolean
  pct: number
  window: QuotaWarningWindow
}

export function botQuotaWarning(
  quota: QuotaMap,
  kind: BotKind,
  identity: string | null,
  host: string = LOCAL_HOST,
  identities: readonly Identity[] = [],
): QuotaWarning | null {
  const q = quotaForIdentity(quota, host, kind, identity, identities)
  if (!q) return null
  const five = q.five_hour?.critical ? { pct: leftPct(q.five_hour.used_pct), window: '5h' as const } : null
  const sevenWindow: QuotaWarningWindow = weeklyOnlyKind(kind) ? '週' : '7d'
  const seven = q.seven_day?.critical
    ? { pct: leftPct(q.seven_day.used_pct), window: sevenWindow }
    : null
  if (!five && !seven) return null
  const worse = five && seven ? (five.pct <= seven.pct ? five : seven) : (five ?? seven)!
  return { critical: true, pct: worse.pct, window: worse.window }
}

export interface QuotaLevel {
  level: 'warn' | 'crit'
  pct: number
  window: string
}

export function botQuotaLevel(
  quota: QuotaMap,
  kind: BotKind,
  identity: string | null,
  host: string = LOCAL_HOST,
  model: string | null = null,
  identities: readonly Identity[] = [],
): QuotaLevel | null {
  const q = quotaForIdentity(quota, host, kind, identity, identities)
  if (!q) return null
  const onFable = (model ?? '').toLowerCase().includes('fable')
  const pick = (w: { used_pct: number; low: boolean; critical: boolean } | null | undefined, name: string) =>
    w && (w.low || w.critical)
      ? { level: (w.critical ? 'crit' : 'warn') as 'warn' | 'crit', pct: leftPct(w.used_pct), window: name }
      : null
  const hits = [pick(q.five_hour, '5h'), pick(q.seven_day, weeklyOnlyKind(kind) ? '週' : '7d'), onFable ? pick(q.fable, 'F') : null].filter(
    (x): x is QuotaLevel => x !== null,
  )
  if (hits.length === 0) return null
  return hits.sort((a, b) => (a.level === b.level ? a.pct - b.pct : a.level === 'crit' ? -1 : 1))[0]
}

export function orderedProjects(state: { projects: Project[]; projectOrder: string[] }): Project[] {
  if (state.projectOrder.length === 0) return state.projects
  const rank = new Map(state.projectOrder.map((id, i) => [id, i]))
  const known = state.projects.filter((p) => rank.has(p.id)).sort((a, b) => rank.get(a.id)! - rank.get(b.id)!)
  const added = state.projects.filter((p) => !rank.has(p.id))
  return [...known, ...added]
}

export function botsOfProject(
  state: { bots: Bot[]; botOrder: Record<string, string[]> },
  projectId: string,
): Bot[] {
  const list = state.bots.filter((b) => b.project_id === projectId)
  const order = state.botOrder[projectId]
  if (!order || order.length === 0) return list
  const rank = new Map(order.map((id, i) => [id, i]))
  const known = list.filter((b) => rank.has(b.id)).sort((a, b) => rank.get(a.id)! - rank.get(b.id)!)
  const added = list.filter((b) => !rank.has(b.id))
  return [...known, ...added]
}

export function orderedBotIds(state: {
  projects: Project[]
  projectOrder: string[]
  bots: Bot[]
  botOrder: Record<string, string[]>
  hiddenBotIds?: readonly string[]
}): string[] {
  const hidden = new Set(state.hiddenBotIds ?? [])
  const out: string[] = []
  for (const p of orderedProjects(state)) {
    const list = botsOfProject(state, p.id).filter((b) => !hidden.has(b.id))
    const ids = new Set(list.map((b) => b.id))
    const emit = (id: string) => {
      for (const c of list) {
        if (c.parent_bot_id !== id || out.includes(c.id)) continue
        out.push(c.id)
        emit(c.id)
      }
    }
    for (const b of list) {
      if (b.parent_bot_id && ids.has(b.parent_bot_id)) continue
      if (!out.includes(b.id)) out.push(b.id)
      emit(b.id)
    }
  }
  for (const b of state.bots) if (!hidden.has(b.id) && !out.includes(b.id)) out.push(b.id)
  return out
}

export function adjacentBotId(
  state: {
    projects: Project[]
    projectOrder: string[]
    bots: Bot[]
    botOrder: Record<string, string[]>
    hiddenBotIds?: readonly string[]
  },
  from: string | null,
  dir: -1 | 1,
): string | null {
  const ids = orderedBotIds(state)
  if (ids.length === 0) return null
  const at = from ? ids.indexOf(from) : -1
  if (at < 0) return dir === 1 ? ids[0] : ids[ids.length - 1]
  return ids[(at + dir + ids.length) % ids.length]
}

export function botSearchText(state: StoreState, bot: Bot): string {
  const project = state.projects.find((p) => p.id === bot.project_id)
  const run = state.runs[bot.id] ?? null
  return [
    bot.name,
    bot.kind,
    bot.identity ?? '預設',
    bot.model ?? '',
    bot.persona ?? '',
    run?.agent_title ?? '',
    project?.label ?? '',
    project?.path ?? '',
    project?.host === LOCAL_HOST ? '本機 local' : (project?.host ?? ''),
  ]
    .join(' ')
    .toLowerCase()
}

export function botMatches(state: StoreState, bot: Bot, query: string): boolean {
  const terms = query.trim().toLowerCase().split(/\s+/).filter(Boolean)
  if (terms.length === 0) return true
  const hay = botSearchText(state, bot)
  return terms.every((t) => hay.includes(t))
}

export function inFlightTurn(state: StoreState, botId: string): Turn | null {
  const run = state.runs[botId]
  const map = state.turns[botId] ?? {}
  for (const t of Object.values(map)) {
    if (t.status !== 'in_flight') continue
    if (run && t.run_id && t.run_id !== run.id) continue
    return t
  }
  return null
}

export function unknownDeliveryTurn(state: StoreState, botId: string): Turn | null {
  const map = state.turns[botId] ?? {}
  for (const t of Object.values(map)) {
    if (t.delivery === 'unknown' && t.status === 'in_flight') return t
  }
  return null
}

export function composerState(state: StoreState, botId: string | null): ComposerState {
  const base: ComposerState = { disabled: true, reason: '', queued: false, inFlightTurnId: null, unknownTurnId: null }
  if (!botId) return { ...base, reason: t('請先在左側選擇一個 Bot') }
  const bot = state.bots.find((b) => b.id === botId)
  const handedOff = bot ? handedOffTo(state.projects, bot.project_id) : null
  if (handedOff) return { ...base, reason: handedOffReason(handedOff) }
  const hostName = bot ? projectHostName(state, bot.project_id) : 'local'
  const apiBot = isApiKind(bot?.kind)
  if (apiBot) {
  } else if (hostName !== 'local') {
    const host = hostOfBot(state, botId)
    if (!host || !host.connected) {
      return { ...base, reason: t('主機 {hostName} 離線，訊息送不出去', { hostName }) }
    }
  } else if (!(bot?.herdr_session === 'default' ? state.defaultConnected : state.connected)) {
    return { ...base, reason: t('daemon 與 herdr 的連線中斷，無法送出訊息') }
  }
  const run = state.runs[botId]
  const phoneActive = Boolean(bot?.phone && bot.phone.mode !== 'off')
  const startingList = startingSends(state.turns[botId], state.messages[botId])
  const starting = startingList[0] ?? null
  if (starting && (!run || run.state !== 'running')) {
    const waitLimit = state.userQueueLimit ?? LEGACY_USER_QUEUE_LIMIT
    const waitingTotal = startingList.length + queuedSendsFor(state, botId).length
    if (waitingTotal >= waitLimit && waitLimit > 1) {
      return { ...base, disabled: true, queued: true, starting: true, startingRun: run?.state === 'starting', autoStart: true, queueFull: true, reason: t('排隊已滿（最多 {limit} 則），送出或撤回一則後才能再排', { limit: waitLimit }) }
    }
    return { ...base, disabled: false, queued: true, starting: true, startingRun: run?.state === 'starting', autoStart: true, reason: startingSendLabel(starting, false, startingList.length).replace(/：$/, '') }
  }
  if (phoneActive && (!run || run.state !== 'running')) {
    return { ...base, disabled: false, queued: true, reason: '' }
  }
  if (!run) {
    if (apiBot) return { ...base, disabled: false, autoStart: true }
    return { ...base, disabled: false, queued: true, autoStart: true, reason: t('Bot 沒在跑：送出會先啟動它，起來後自動送出') }
  }
  if (run.state !== 'running') return { ...base, reason: t('Run 狀態為 {state}，尚無法送出訊息', { state: run.state }) }
  if (run.agent_status === 'blocked') {
    return { ...base, reason: t('agent 正在等待終端回應，請在上方面板按鍵處理') }
  }
  const unknown = unknownDeliveryTurn(state, botId)
  if (unknown) {
    const lock = unknownLock(run.agent_status)
    return { ...base, reason: lock.reason, unknownTurnId: unknown.id, unknownWorking: lock.working }
  }
  const queuedList = queuedSendsFor(state, botId)
  const queueLimit = state.userQueueLimit ?? LEGACY_USER_QUEUE_LIMIT
  const queueFull = queuedList.length >= queueLimit
  const inflight = inFlightTurn(state, botId)
  if (inflight) {
    if (queueFull && queueLimit > 1) {
      return {
        ...base,
        disabled: true,
        queued: true,
        queueFull: true,
        reason: t('排隊已滿（最多 {limit} 則），送出或撤回一則後才能再排', { limit: queueLimit }),
        inFlightTurnId: inflight.id,
      }
    }
    const waiting = agyWaiting(run, true, Date.now(), queuedList.length > 0)
    const reason = waiting?.insertable ? t('回合進行中') : waiting ? t('agy 暫時收不了，送出會先排隊') : t('這回合還在跑，送出會排到結束後')
    return { ...base, disabled: false, queued: true, supplement: waiting?.insertable ?? false, reason, inFlightTurnId: inflight.id }
  }
  if (queuedList.length > 0) {
    if (queueFull && queueLimit > 1) {
      return {
        ...base,
        disabled: true,
        queued: true,
        queueFull: true,
        reason: t('排隊已滿（最多 {limit} 則），送出或撤回一則後才能再排', { limit: queueLimit }),
      }
    }
    return { ...base, disabled: false, queued: true, reason: t('已有訊息排隊中，等它送出後再試') }
  }
  return { disabled: false, reason: '', queued: false, inFlightTurnId: null, unknownTurnId: null }
}

const NO_TOOLS: ToolMap = toToolMap(undefined)
const NO_IDENTITY_STATUS: IdentityStatusMap = {}

export function toolsOfHost(state: StoreState, host: string): ToolMap {
  if (!host || host === 'local') return state.localTools
  return state.hosts.find((h) => h.name === host)?.tools ?? NO_TOOLS
}

const SHELL_IDENTITY_NAMES = ['cc0', 'cc1', 'cc2', 'cc3', 'cc4', 'cc5', 'cc6']

export function identitiesOfHost(all: Identity[], status: IdentityStatusMap, host = LOCAL_HOST): Identity[] {
  const want = host || LOCAL_HOST
  const hostless = (i: Identity) => !i.host
  const out: Identity[] = []
  const push = (i: Identity) => {
    if (!out.some((x) => x.name === i.name)) out.push(i)
  }
  for (const i of all) if (!hostless(i) && i.host === want) push(i)
  if (want === LOCAL_HOST) for (const i of all) if (hostless(i)) push(i)
  for (const st of Object.values(status)) {
    if (st.source !== 'shell') continue
    push({ name: st.name, kind: st.kind, env: st.config_dir ? { CLAUDE_CONFIG_DIR: st.config_dir } : {}, args: [] })
  }
  if (want !== LOCAL_HOST) {
    const detected = Object.keys(status).length > 0
    for (const i of all) {
      if (!hostless(i)) continue
      if (!detected && SHELL_IDENTITY_NAMES.includes(i.name)) continue
      push(i)
    }
  }
  return out
}

export function enabledIdentities(disabled: string[], host: string, list: Identity[]): Identity[] {
  if (disabled.length === 0) return list
  return list.filter((i) => !disabled.includes(api.identityPrefKey(host, i.kind, i.name)))
}

export function quotaClaimantsOf(all: Identity[], status: IdentityStatusMap, disabled: string[], host: string): Identity[] {
  return enabledIdentities(disabled, host, identitiesOfHost(all, status, host))
}

export function quotaClaimants(state: StoreState, host: string): Identity[] {
  return quotaClaimantsOf(state.identities, identityStatusOfHost(state, host), state.disabledIdentities, host)
}

export function kindDisabled(state: StoreState, host: string, kind: string): boolean {
  return state.disabledKinds.includes(api.kindPrefKey(host, kind))
}

export function identityDisabled(state: StoreState, host: string, kind: string, name: string): boolean {
  return state.disabledIdentities.includes(api.identityPrefKey(host, kind, name))
}

export function agyKickstartOn(state: StoreState, host: string, name: string): boolean {
  return !state.agyKickstartOff.includes(api.identityPrefKey(host, 'agy', name))
}

export function identityStatusOfHost(state: StoreState, host: string): IdentityStatusMap {
  if (!host || host === 'local') return state.localIdentityStatus
  return state.hosts.find((h) => h.name === host)?.identity_status ?? NO_IDENTITY_STATUS
}

export function missingTools(state: StoreState): { host: string; kind: BotKind }[] {
  const out: { host: string; kind: BotKind }[] = []
  const scan = (host: string, tools: ToolMap) => {
    for (const k of BOT_KINDS) if (k !== 'muse-claude' && !tools[k]?.installed) out.push({ host, kind: k })
  }
  scan('local', state.localTools)
  for (const h of state.hosts) if (h.connected) scan(h.name, h.tools)
  return out
}

export function runningBotsOnHost(state: StoreState, host: string): Bot[] {
  return state.bots.filter((b) => {
    if (projectHostName(state, b.project_id) !== (host || 'local')) return false
    const run = state.runs[b.id]
    return run !== null && run !== undefined && run.state === 'running'
  })
}

export function liveReplyOf(state: StoreState, botId: string): LiveReply | null {
  const live = state.liveReply[botId]
  if (!live || (!live.text.trim() && !live.activity.trim() && !live.alert.trim())) return null
  const inflight = inFlightTurn(state, botId)
  return inflight && inflight.id === live.turnId ? live : null
}
