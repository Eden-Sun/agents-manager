import type { Candidate, ExecutorRule, RuleAccount, RuleFields, RuleTarget } from '../api/executorRules'
import { msg, t, tr } from '../lib/i18n'

export const USE_LABELS = { first: msg('優先用'), normal: msg('正常用'), sparing: msg('省著用'), never: msg('不使用') } as const

const DROP_LABELS: Record<string, string> = {
  never: msg('設為不使用'),
  model_denied: msg('模型被排除'),
  under_reserve: msg('低於保留量'),
  small_tasks_only: msg('只接小任務'),
  five_hour_exhausted: msg('5 小時額度用完'),
  seven_day_exhausted: msg('7 天額度用完'),
  limit_hit: msg('已撞到用量上限'),
  safety_stop: msg('連續失敗暫停派工'),
  account_unknown: msg('讀不到帳號'),
  disabled: msg('已停用派工'),
  quota_blocked: msg('額度用盡'),
  not_allowed: msg('目前不能派'),
  not_eligible: msg('目前不能派'),
}

const COMPILE_ERRORS: Record<string, string> = {
  disabled: msg('「挑人規則轉換」用途沒有開'),
  no_key: msg('沒有可用的 API key'),
  budget: msg('已達花費上限'),
  rate_limited: msg('超過每小時次數'),
  bad_reply: msg('模型的回覆看不懂'),
  models_unavailable: msg('拿不到模型清單'),
}

export const compileErrorText = (code: string) => (Object.hasOwn(COMPILE_ERRORS, code) ? tr(COMPILE_ERRORS[code]) : code)

export const dropText = (code: string) => (Object.hasOwn(DROP_LABELS, code) ? tr(DROP_LABELS[code]) : code)

export const targetId = (r: RuleTarget) => `${r.key}|${r.pool}|${r.model ?? ''}`

export function poolText(pool: string): string {
  if (pool === 'claude_gpt') return t('Claude／GPT 額度池')
  if (pool.startsWith('cold:')) return t('{model} 冷備額度', { model: pool.slice(5) })
  return t('主要額度')
}

export function matchesModel(model: string, want: string): boolean {
  const m = model.toLowerCase()
  const w = want.toLowerCase()
  return m === w || m.split('-').includes(w)
}

export function missingModels(fields: RuleFields, models: string[]): string[] {
  const wanted = [fields.prefer_model, fields.near_reset?.model].filter((w): w is string => !!w)
  return [...new Set(wanted)].filter((w) => !models.some((m) => matchesModel(m, w)))
}

export interface RuleCardData {
  target: RuleTarget
  account: RuleAccount | undefined
  rule: ExecutorRule | undefined
}

export function ruleCards(accounts: RuleAccount[], rules: ExecutorRule[]): RuleCardData[] {
  const plain = accounts.map((a) => ({
    target: { key: a.key, pool: a.pool },
    account: a,
    rule: rules.find((r) => r.key === a.key && r.pool === a.pool && !r.model),
  }))
  const scoped = rules
    .filter((r) => r.model)
    .map((r) => ({ target: { key: r.key, pool: r.pool, model: r.model }, account: accounts.find((a) => a.key === r.key && a.pool === r.pool), rule: r }))
  return [...plain, ...scoped].sort((a, b) => targetId(a.target).localeCompare(targetId(b.target)))
}

export const candidateName = (list: Candidate[], id: string | undefined) => (id ? list.find((c) => c.bot_id === id)?.name || id : t('沒有'))
