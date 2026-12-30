import test from 'node:test'
import assert from 'node:assert/strict'
import { toPromptCache, toStatusInfo } from '../api/normalize'
import { apiRewriteUsd, cacheLabel, cacheView, coldChipShort, coldChipText, coldPlaceholder, coldWarning, contextFallback, contextTokens, type CacheInput } from './composerCost'
import { fiveHourLeft } from './fiveHourLeft'
import { tokenCountLabel } from './contextSize'

const NOW = Date.parse('2026-10-04T12:00:00Z')
const nowS = Math.floor(NOW / 1000)
const ago = (m: number) => new Date(NOW - m * 60_000).toISOString()
const status = { context_used_pct: 45, context_used_tokens: 450_000, context_size: 1_000_000 }
const base: CacheInput = { kind: 'claude', status, lastApiAt: ago(10), ttlSecs: 3600, nowMs: NOW, working: false }

const pcJson = (over: Record<string, unknown> = {}) => ({
  context_window: { used_percentage: 45, context_window_size: 1_000_000, total_input_tokens: 450_000 },
  prompt_cache: {
    warm: true, expires_at: nowS + 25 * 60, ttl: '1h', hit_ratio: 0.994, recache_tokens_if_cold: 459_258, misses: 0,
    miss_causes: {}, last_miss_cause: null, cache_write_tokens: 434_165, requests: 213, caching_observed: true, ...over,
  },
})
const viaPc = (over: Record<string, unknown> = {}, extra: Partial<CacheInput> = {}) => ({ ...base, status: toStatusInfo(pcJson(over)), ...extra })
const daemonPc = (over: Record<string, unknown> = {}) =>
  toPromptCache({
    source: 'rollout_estimate', warm: true, expires_at: nowS + 20 * 60, ttl_secs: 3600, recache_tokens_if_cold: 17_667, hit_ratio: 0.739,
    caching_observed: true, context_used_pct: 6.8, context_used_tokens: 17_667, context_size: 258_400, ...over,
  })
const codex = (over: Record<string, unknown> = {}, extra: Partial<CacheInput> = {}): CacheInput => ({
  kind: 'codex', status: null, promptCache: daemonPc(over), lastApiAt: null, ttlSecs: 3600, nowMs: NOW, working: false, ...extra,
})

test('tokenCountLabel / contextTokens', () => {
  assert.equal(tokenCountLabel(450_000), '450k')
  assert.equal(tokenCountLabel(1_250_000), '1.3M')
  assert.equal(tokenCountLabel(800), '800')
  assert.equal(tokenCountLabel(999_499), '999k')
  assert.equal(tokenCountLabel(999_500), '1.0M')
  assert.equal(tokenCountLabel(999_999), '1.0M')
  assert.equal(tokenCountLabel(1_000_000), '1.0M')
  assert.equal(tokenCountLabel(9_949_999), '9.9M')
  assert.equal(tokenCountLabel(9_950_000), '10.0M')
  assert.equal(contextTokens(status), 450_000)
  assert.equal(contextTokens({ context_used_pct: 50, context_used_tokens: null, context_size: 200_000 }), 100_000)
  assert.equal(contextTokens({ context_used_pct: 50, context_used_tokens: null, context_size: null }), null)
  assert.equal(contextTokens(null), null)
  assert.equal(contextTokens({ context_used_pct: 10, context_used_tokens: 999_999, context_size: 200_000 }), 20_000)
  assert.equal(contextTokens({ context_used_pct: 57, context_used_tokens: 285_000, context_size: 1_000_000 }), 285_000)
  assert.equal(
    coldWarning(cacheView({ ...base, status: { context_used_pct: 57, context_used_tokens: 285_000, context_size: 1_000_000 }, lastApiAt: ago(120) })),
    '快取已過期，送出這則會重寫約 285k',
  )
})

test('muse API 快取是永快取：不倒數、不警示，訂閱版照常倒數', () => {
  const api = cacheView({ ...base, kind: 'muse-claude', model: 'muse-ember-1.1-api', lastApiAt: ago(120), ttlSecs: 3600 })!
  assert.equal(api.state, 'api')
  assert.equal(cacheLabel(api), '永快取 · 不過期')
  assert.equal(coldWarning(api), null)
  const runtimeNamed = cacheView({ ...base, model: 'muse-ember-1.1', lastApiAt: ago(120) })!
  assert.equal(runtimeNamed.state, 'api')
  assert.equal(cacheView({ ...base, kind: 'claude', model: 'claude-opus-5-5', lastApiAt: ago(120) })!.state, 'cold')
  assert.equal(apiRewriteUsd(1_000_000, 'claude-opus-5-6', 300, false), 5)
  assert.equal(apiRewriteUsd(1_000_000, 'claude-opus-5-6', 3600, false), 8)
})

test('toStatusInfo：解出 prompt_cache 精簡欄位（ttl "1h" → 3600）；沒有這塊為 undefined', () => {
  const s = toStatusInfo(pcJson())!
  assert.equal(s.prompt_cache?.warm, true)
  assert.equal(s.prompt_cache?.expires_at, nowS + 1500)
  assert.equal(s.prompt_cache?.ttl_secs, 3600)
  assert.equal(s.prompt_cache?.recache_tokens_if_cold, 459_258)
  assert.equal(toStatusInfo({ context_window: { used_percentage: 5 } })!.prompt_cache, undefined)
})

test('claude 熱：狀態列「熱（剩 25 分）」、輸入框不警示', () => {
  const v = cacheView(viaPc())!
  assert.equal(cacheLabel(v), '熱（剩 25 分）')
  assert.equal(coldWarning(v), null)
  assert.equal(cacheLabel(cacheView(viaPc({}, { lastApiAt: ago(500), ttlSecs: null }))!), '熱（剩 25 分）')
  assert.equal(cacheLabel(cacheView(viaPc({ expires_at: nowS + 30 }))!), '熱（剩 1 分）')
})

test('claude 冷（warm=false）：狀態列「已冷」、輸入框警示寫 recache_tokens_if_cold', () => {
  const v = cacheView(viaPc({ warm: false, expires_at: nowS - 65 * 60 }))!
  assert.equal(cacheLabel(v), '已冷')
  assert.equal(coldWarning(v), '快取已過期，送出這則會重寫約 459k')
})

test('claude warm=true 但 expires_at 已過（statusLine 閒置不重送）以時間為準＝冷', () => {
  assert.equal(cacheView(viaPc({ warm: true, expires_at: nowS - 600 }))!.state, 'cold')
})

test('回合進行中一律熱、不警示', () => {
  const v = cacheView(viaPc({ warm: false, expires_at: nowS - 3600 }, { working: true }))!
  assert.equal(v.state, 'hot')
  assert.equal(cacheLabel(v), '熱')
  assert.equal(coldWarning(v), null)
  assert.equal(coldWarning(cacheView(codex({ warm: false }, { working: true }))), null)
})

test('缺 recache_tokens_if_cold：退用 context token 數；都沒有就寫整段 context', () => {
  assert.equal(coldWarning(cacheView(viaPc({ warm: false, recache_tokens_if_cold: null, expires_at: nowS - 3600 }))), '快取已過期，送出這則會重寫約 450k')
  const s = toStatusInfo({ prompt_cache: { warm: false, expires_at: 1, ttl: '1h' } })!
  assert.equal(coldWarning(cacheView({ ...base, status: s })), '快取已過期，送出這則會重寫整段 context')
})

test('剛壓縮／resume（context_unknown）且沒有數字：警示改說下一回合才知道大小', () => {
  const s = toStatusInfo({ _agm_context_invalidated: 'x', _agm_context_unknown: true, prompt_cache: { warm: false, expires_at: 1, ttl: '1h' } })!
  assert.equal(s.context_unknown, true)
  assert.equal(coldWarning(cacheView({ ...base, status: s })), '快取已過期；剛壓縮或接回過，context 大小下一回合才知道')
})

test('沒有 prompt_cache（舊版 claude）才退回 last_api_at＋ttl 推算', () => {
  const s = toStatusInfo({ context_window: { used_percentage: 45, total_input_tokens: 450_000 } })!
  const cold = cacheView({ ...base, status: s, lastApiAt: ago(125) })!
  assert.equal(cold.state, 'cold')
  assert.equal(coldWarning(cold), '快取已過期，送出這則會重寫約 450k')
  assert.equal(cacheLabel(cacheView({ ...base, status: s, lastApiAt: ago(10) })!), '熱（剩 50 分）')
  assert.equal(coldWarning(cacheView({ ...base, status: s, lastApiAt: ago(500), working: true })), null)
  assert.equal(cacheView({ ...base, status: s, lastApiAt: null }), null)
})

test('codex 與 claude 同一套熱冷：rollout 推估，字面加「約」；工作中不警示', () => {
  assert.equal(cacheLabel(cacheView(codex())!), '熱（約剩 20 分）')
  assert.equal(coldWarning(cacheView(codex())), null)
  const cold = cacheView(codex({ warm: false, expires_at: nowS - 30 * 60 }))!
  assert.equal(cacheLabel(cold), '已冷（約）')
  assert.match(coldWarning(cold) ?? '', /約 18k/)
  assert.equal(cacheView(codex({ warm: true, expires_at: nowS - 60 }))!.state, 'cold')
  assert.equal(coldWarning(cacheView(codex({ warm: false }, { working: true }))), null)
})

test('codex 剛壓縮完：已冷，不猜重寫幾 token', () => {
  const v = cacheView(codex({ warm: false, recache_tokens_if_cold: null, context_used_tokens: null, context_used_pct: null }))!
  assert.equal(v.state, 'cold')
  assert.equal(v.rewriteTokens, null)
})

test('codex 的 context 補進狀態列同一段格式；claude 已有 context 就不重複', () => {
  assert.deepEqual(contextFallback(codex()), { text: '18k · 7%', title: '18k / 258k' })
  assert.equal(contextFallback({ ...codex(), status }), null)
  assert.equal(contextFallback(codex({ context_used_pct: null })), null)
})

test('gpt-6.1-sol：context 整段由 StatusLineBar 畫，contextFallback 不重複；其他模型照舊', () => {
  const sol = codex({ context_used_pct: 16, context_used_tokens: 73_000, context_size: 475_000 }, { model: 'gpt-6.1-sol' })
  assert.equal(contextFallback(sol), null)
  assert.equal(contextFallback({ ...sol, model: 'GPT-6.1-Sol' }), null)
  assert.equal(contextFallback({ ...sol, promptCache: null, status: { context_used_pct: null, context_used_tokens: 73_000, context_size: null } }), null)
  assert.deepEqual(contextFallback({ ...sol, model: 'gpt-6-sol' }), { text: '73k · 16%', title: '73k / 475k' })
  assert.deepEqual(contextFallback({ ...sol, model: 'gpt-6-luna' }), { text: '73k · 16%', title: '73k / 475k' })
  assert.deepEqual(contextFallback(codex({ context_used_pct: 16, context_used_tokens: 73_000, context_size: 475_000 }, { kind: 'claude', model: 'gpt-6.1-sol' })), { text: '73k · 16%', title: '73k / 475k' })
})

test('codex 沒有 rollout 時退回 last_api_at＋ttl 推算；兩者都沒有就不猜', () => {
  assert.equal(cacheView({ ...codex(), promptCache: null, lastApiAt: ago(125) })!.state, 'cold')
  assert.equal(cacheView({ ...codex(), promptCache: null, lastApiAt: ago(10) })!.mins, 50)
  assert.equal(cacheView({ ...codex(), promptCache: null }), null)
})

test('grok（與未知 kind）：沒有快取欄、沒有警示、沒有 context 補充', () => {
  const g = { ...codex(), kind: 'grok' }
  assert.equal(cacheView(g), null)
  assert.equal(contextFallback(g), null)
  assert.equal(cacheView({ ...base, kind: undefined }), null)
})

test('冷快取的 5h 代價：整數百分比、不到 1% 寫 <1%；沒有數字就只有原本的字', () => {
  const cold = (pct: number | null, left: number | null) => cacheView(codex({ warm: false, recache_tokens_if_cold: 150_000, cold_five_hour_pct: pct }, { fiveHourLeft: left }))
  assert.equal(coldWarning(cold(6.6, 40)), '快取已過期，送出這則會重寫約 150k，約耗 5h 7%')
  assert.equal(coldWarning(cold(0.9, 40)), '快取已過期，送出這則會重寫約 150k，約耗 5h <1%')
  assert.equal(coldWarning(cold(6.6, null)), '快取已過期，送出這則會重寫約 150k，約耗 5h 7%')
  assert.equal(coldWarning(cold(null, 1)), '快取已過期，送出這則會重寫約 150k')
  assert.equal(coldChipText(cold(6.6, 40)), '快取冷 · 重寫 150k · 5h 7%')
  assert.equal(coldChipShort(cold(6.6, 40)), '快取冷 · 150k · 5h 7%')
  assert.equal(coldChipShort(cold(null, 40)), '快取冷 · 150k')
})

test('5h 剩的不夠就直說；剛好夠、已用完、不到 1% 的邊界', () => {
  const text = (pct: number, left: number) => coldWarning(cacheView(codex({ warm: false, recache_tokens_if_cold: 150_000, cold_five_hour_pct: pct }, { fiveHourLeft: left })))
  assert.equal(text(6.6, 4), '快取已過期，送出這則會重寫約 150k，約耗 5h 7%；5h 只剩 4%，不夠')
  assert.doesNotMatch(text(6.6, 7) ?? '', /不夠/)
  assert.match(text(6.6, 6.9) ?? '', /只剩 6%，不夠/)
  assert.match(text(0.4, 0) ?? '', /只剩 0%，不夠/)
  assert.doesNotMatch(text(0.4, 1) ?? '', /不夠/)
  assert.equal(coldChipShort(cacheView(codex({ warm: false, recache_tokens_if_cold: 150_000, cold_five_hour_pct: 6.6 }, { fiveHourLeft: 4 }))), '快取冷 · 5h 只剩 4%，不夠')
})

test('claude 沒有這個數字：文字照舊', () => {
  assert.equal(coldWarning(cacheView({ ...viaPc({ warm: false }), fiveHourLeft: 1 })), '快取已過期，送出這則會重寫約 459k')
})

test('5h 剩餘：重置時間過了就算滿的；沒有 5h 窗是 null', () => {
  const w = { used_pct: 96, resets_at: new Date(NOW + 60_000).toISOString() } as never
  assert.equal(fiveHourLeft(w, NOW), 4)
  assert.equal(fiveHourLeft(w, NOW + 61_000), 100)
  assert.equal(fiveHourLeft(null, NOW), null)
})

test('Claude 沒有 5h 窗時用 7d 的數字，標明窗口，剩餘看 7d', () => {
  const v = cacheView(codex({ source: 'statusline', warm: false, recache_tokens_if_cold: 150_000, cold_seven_day_pct: 3 }, { kind: 'claude', fiveHourLeft: 90, sevenDayLeft: 2 }))
  assert.equal(coldWarning(v), '快取已過期，送出這則會重寫約 150k，約耗 7d 3%（不含壓縮）；7d 只剩 2%，不夠')
  assert.equal(coldChipShort(v), '快取冷 · 7d 只剩 2%，不夠')
})

test('Claude 不到 1% 寫一位小數；Fable 池是限制時不拿 7d 的剩餘警告', () => {
  const view = (pct: number, more: object) => cacheView(codex({ source: 'statusline', warm: false, recache_tokens_if_cold: 150_000, cold_seven_day_pct: pct }, { kind: 'claude', sevenDayLeft: 40, ...more }))
  assert.equal(coldChipShort(view(0.3, {})), '快取冷 · 150k · 7d 0.3%')
  assert.equal(coldChipShort(view(0, {})), '快取冷 · 150k · 7d <0.1%')
  const fable = view(3, { model: 'claude-fable-5-2', sevenDayLeft: 2, fableLeft: 1 })
  assert.equal(coldWarning(fable), '快取已過期，送出這則會重寫約 150k，約耗 7d 3%（不含壓縮）（非 Fable 池）')
})

test('美金：沒有百分比也寫、不到 $0.01 寫 <$0.01、沒有價格就沒有金額', () => {
  const view = (more: object) => cacheView(codex({ source: 'statusline', warm: false, recache_tokens_if_cold: 302_000, ...more }, { kind: 'claude' }))
  assert.equal(coldPlaceholder(view({ cold_usd: 4.832 }), false), '快取已冷，送出約 $4.83 等值')
  assert.equal(coldPlaceholder(view({ cold_usd: 0.004, cold_five_hour_pct: 9 }), true), '冷 5h 9% 等值<$0.01')
  assert.equal(coldWarning(view({ cold_usd: 4.832, warm_usd: 0.06 })), '快取已過期，送出這則會重寫約 302k，冷啟動約 $4.83 等值（熱的時候約 $0.06）')
  assert.equal(coldChipShort(view({ cold_usd: 4.832 })), '冷快取 · 302k · 等值 $4.83')
  assert.equal(coldChipShort(view({ cold_usd: 4.832, cold_five_hour_pct: 9 })), '冷快取 · 5h 9% · 等值 $4.83')
  assert.equal(coldPlaceholder(view({}), false), null)
})
