import type { Candidate, ExecutorRule, OrderFields, OrderProposal, PickOrderName, RuleAccount, RulePut, RuleShadow, RulesView, ShadowRow, ShadowSummary } from './executorRules'
import { ApiError } from './types'

const accounts: RuleAccount[] = [
  { key: 'claude:cc0', host: 'local', kind: 'claude', identity: 'cc0', pool: 'main', models: ['claude-opus-5-6', 'claude-sonnet-5-6'], left_pct: 62, hours_to_reset: 51.5 },
  { key: 'claude:cc1', host: 'local', kind: 'claude', identity: 'cc1', pool: 'main', models: ['claude-sonnet-5-6'], left_pct: 18, hours_to_reset: 7.2 },
  { key: 'agy:ag0', host: 'local', kind: 'agy', identity: 'ag0', pool: 'main', models: ['gemini-3.8-flash-low'], left_pct: null, hours_to_reset: null },
]

const seed = (): ExecutorRule[] => [
  { key: 'claude:cc0', pool: 'main', text: '主要開發帳號，正常使用', fields: {}, edited: [], compiled: true },
  { key: 'claude:cc1', pool: 'main', text: '先別動；快重置時才優先用，用 Opus', fields: { near_reset: { hours: 12, model: 'opus' } }, edited: ['near_reset'], compiled: true },
  { key: 'agy:ag0', pool: 'main', text: 'Gemini 額度只給 Neon', fields: { prefer_model: 'neon', not_understood: ['其他帳號用完再說'] }, edited: [], compiled: false },
]

const candidate = (name: string, over: Partial<Candidate>): Candidate => ({ bot_id: name, name, key: 'claude:cc0', pool: 'main', model: 'claude-sonnet-5-6', state: 'idle', class: 'normal', ...over })

const candidates = (): Candidate[] => [
  candidate('son-clau-1', { key: 'claude:cc1', class: 'first', near_reset: true, left_pct: 18, hours_to_reset: 7.2 }),
  candidate('opu-clau-1', { model: 'claude-opus-5-6', state: 'busy', left_pct: 62, hours_to_reset: 51.5 }),
  candidate('fla-L-agy-1', { key: 'agy:ag0', model: 'gemini-3.8-flash-low', class: undefined, drop: 'model_denied' }),
]

const shadowRows = (): ShadowRow[] => [
  { id: 2, at: '2026-12-28T02:12:00Z', project_id: 'p1', target: 'for:x', actual_bot_id: 'opu-clau-1', rule_bot_id: 'son-clau-1', idle_alternative_bot_id: 'opu-clau-1', candidates: candidates() },
  { id: 1, at: '2026-12-28T01:40:00Z', project_id: 'p1', target: 'bot:auto', actual_bot_id: 'son-clau-1', rule_bot_id: 'son-clau-1', candidates: candidates() },
]

let rules = seed()
let rows = shadowRows()
let savedOrder: string[] = []
let orderSaveFails = false
let orderReadsHeld: Promise<void> | null = null
let legacyRules = false
let compilerOn = true
let proposeRoute = true
let proposalHeld: Promise<void> | null = null
const ORDER_NAMES: PickOrderName[] = ['use', 'state', 'quota_pace', 'prefer_model', 'near_reset', 'queue']
const DEFAULT_ORDER: PickOrderName[] = ['use', 'state', 'quota_pace', 'prefer_model']

export function setOrderSaveFails(fails: boolean): void {
  orderSaveFails = fails
}

export function holdOrderReads(): () => void {
  let release: () => void = () => undefined
  orderReadsHeld = new Promise<void>((resolve) => {
    release = resolve
  })
  return () => {
    orderReadsHeld = null
    release()
  }
}

export function setLegacyRules(on: boolean): void {
  legacyRules = on
}

function withDefaults(order: string[]): string[] {
  const effective = [...order]
  for (const name of DEFAULT_ORDER) if (!effective.includes(name)) effective.push(name)
  return effective
}

function orderView(): OrderFields {
  return { order: savedOrder, order_effective: withDefaults(savedOrder), order_names: ORDER_NAMES }
}

export function setCompilerEnabled(on: boolean): void {
  compilerOn = on
}

export function setProposeRoute(on: boolean): void {
  proposeRoute = on
}

export function holdProposals(): () => void {
  let release: () => void = () => undefined
  proposalHeld = new Promise<void>((resolve) => {
    release = resolve
  })
  return () => {
    proposalHeld = null
    release()
  }
}

function proposeAnswer(text: string): OrderProposal {
  if (!compilerOn) return { order: [], order_effective: [], not_understood: [], error: 'disabled' }
  const order: PickOrderName[] = []
  if (text.includes('快重置')) order.push('near_reset', 'state')
  if (text.includes('排隊')) order.push('queue')
  const not_understood = text.includes('看心情') ? ['看心情'] : []
  if (order.length === 0) return { order: [], order_effective: [], not_understood, error: 'not_mapped' }
  return { order, order_effective: withDefaults(order), not_understood, error: '' }
}

function summary(): ShadowSummary {
  const count = (m: string) => rows.filter((r) => r.mark === m).length
  return {
    total: rows.length,
    agree: rows.filter((r) => r.actual_bot_id === r.rule_bot_id).length,
    marked: rows.filter((r) => r.mark).length,
    rule_right: count('rule'),
    actual_right: count('actual'),
    neither_right: count('neither'),
  }
}

export async function mockExecutorRules(method: string, path: string, body?: unknown): Promise<unknown> {
  const [route, query] = path.split('?')
  const same = (r: ExecutorRule, key: string, pool: string, model: string) => r.key === key && r.pool === pool && (r.model ?? '') === model
  if (route === '/executor-rules' && method === 'GET') {
    if (orderReadsHeld) await orderReadsHeld
    return { rules, accounts, compiler: { enabled: compilerOn, model: 'claude-sonnet-5-6' }, ...(legacyRules ? {} : orderView()) } satisfies RulesView
  }
  if (route === '/executor-rules' && method === 'PUT' && (body as { order?: unknown } | undefined)?.order !== undefined) {
    if (orderSaveFails) throw new Error('儲存失敗（模擬）')
    savedOrder = (body as { order: PickOrderName[] }).order
    return orderView()
  }
  if (route === '/executor-rules' && method === 'PUT') {
    const put = body as RulePut
    const old = rules.find((r) => same(r, put.key, put.pool, put.model ?? '')) ?? { key: put.key, pool: put.pool, model: put.model, text: '', fields: {}, edited: [], compiled: true }
    const changed = put.text !== undefined && put.text !== old.text
    const rule: ExecutorRule = {
      ...old,
      text: put.text ?? old.text,
      fields: put.fields ? { ...put.fields, not_understood: old.fields.not_understood } : old.fields,
      edited: put.reset_edits ? [] : put.fields ? [...new Set([...old.edited, ...Object.keys(put.fields).filter((k) => k !== 'not_understood')])] : old.edited,
      compiled: changed ? compilerOn : old.compiled,
    }
    rules = [...rules.filter((r) => !same(r, put.key, put.pool, put.model ?? '')), rule]
    return { rule, compile: changed ? { called: true, error: compilerOn ? '' : 'disabled' } : { called: false } }
  }
  if (route === '/executor-rules' && method === 'DELETE') {
    const q = new URLSearchParams(query)
    rules = rules.filter((r) => !same(r, q.get('key') ?? '', q.get('pool') ?? '', q.get('model') ?? ''))
    return { deleted: true }
  }
  if (route === '/executor-rules/order/propose' && method === 'POST') {
    if (!proposeRoute) throw new ApiError(404, {}, 'not found')
    if (proposalHeld) await proposalHeld
    return proposeAnswer((body as { text: string }).text)
  }
  if (route === '/executor-rules/preview') return { small: candidates(), hard: candidates().slice(1), order: orderView().order_effective }
  if (route === '/executor-rules/shadow') return { rows, summary: summary() } satisfies RuleShadow
  const id = Number(route.split('/').pop())
  rows = rows.map((r) => (r.id === id ? { ...r, mark: (body as { mark: ShadowRow['mark'] }).mark } : r))
  return { id, mark: (body as { mark: string }).mark }
}

export function resetMockExecutorRules(): void {
  rules = seed()
  rows = shadowRows()
  savedOrder = []
  orderSaveFails = false
  orderReadsHeld = null
  legacyRules = false
  compilerOn = true
  proposeRoute = true
  proposalHeld = null
}
