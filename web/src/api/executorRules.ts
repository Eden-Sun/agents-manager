import { rawTransport } from './index'
import { ApiError } from './types'
import { mockExecutorRules } from './mockExecutorRules'

export type RuleUse = 'first' | 'normal' | 'sparing' | 'never'
export type RuleMark = 'actual' | 'rule' | 'neither' | ''

export interface NearReset {
  hours: number
  min_left_pct?: number
  model?: string
}

export interface RuleFields {
  use?: RuleUse
  reserve_pct?: number
  near_reset?: NearReset | null
  deny_models?: string[]
  prefer_model?: string
  small_tasks_only?: boolean
  not_understood?: string[]
}

export interface RuleTarget {
  key: string
  pool: string
  model?: string
}

export interface ExecutorRule extends RuleTarget {
  text: string
  fields: RuleFields
  edited: string[]
  compiled: boolean
}

export interface RuleAccount extends RuleTarget {
  host: string
  kind: string
  identity?: string
  models: string[]
  left_pct: number | null
  hours_to_reset: number | null
}

export interface RulesView {
  rules: ExecutorRule[]
  accounts: RuleAccount[]
  compiler: { enabled: boolean; model: string }
}

export interface RulePut extends RuleTarget {
  text?: string
  fields?: RuleFields
  reset_edits?: boolean
}

export interface RuleSaved {
  rule: ExecutorRule
  compile: { called: boolean; error?: string }
}

export interface Candidate {
  bot_id: string
  name?: string
  key: string
  pool: string
  model?: string
  state?: string
  class?: string
  left_pct?: number
  hours_to_reset?: number
  score?: number
  near_reset?: boolean
  rank?: number
  drop?: string
}

export interface RulePreview {
  has_rules?: boolean
  small: Candidate[]
  hard: Candidate[]
}

export interface ShadowRow {
  id: number
  at: string
  project_id: string
  target: string
  actual_bot_id?: string
  rule_bot_id?: string
  idle_alternative_bot_id?: string
  hard_rule_bot_id?: string
  mark?: RuleMark
  candidates: Candidate[]
}

export interface ShadowSummary {
  total: number
  agree: number
  marked: number
  rule_right: number
  actual_right: number
  neither_right: number
}

export interface RuleShadow {
  rows: ShadowRow[]
  summary: ShadowSummary
}

const request = <T>(method: Parameters<typeof rawTransport.request>[0], path: string, body?: unknown): Promise<T> =>
  (rawTransport.mock ? mockExecutorRules(method, path, body) : rawTransport.request(method, path, body)) as Promise<T>

export async function fetchRules(): Promise<RulesView | null> {
  try {
    const raw = await request<RulesView>('GET', '/executor-rules')
    return Array.isArray(raw?.rules) && Array.isArray(raw?.accounts) ? raw : null
  } catch (e) {
    if (e instanceof ApiError && (e.status === 404 || e.status === 405)) return null
    throw e
  }
}

export const saveRule = (patch: RulePut) => request<RuleSaved>('PUT', '/executor-rules', patch)

export const deleteRule = (r: RuleTarget) =>
  request<unknown>('DELETE', `/executor-rules?${new URLSearchParams({ key: r.key, pool: r.pool, model: r.model ?? '' })}`)

export const fetchPreview = (projectId?: string) =>
  request<RulePreview>('GET', projectId ? `/executor-rules/preview?${new URLSearchParams({ project_id: projectId })}` : '/executor-rules/preview')

export const fetchShadow = () => request<RuleShadow>('GET', '/executor-rules/shadow')

export const markShadow = (id: number, mark: RuleMark) => request<unknown>('PUT', `/executor-rules/shadow/${id}`, { mark })
