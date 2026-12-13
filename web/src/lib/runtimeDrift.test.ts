import test from 'node:test'
import assert from 'node:assert/strict'
import type { Bot, Run } from '../api/types.ts'
import { effortLabel, effortShort } from '../api/types.ts'
import { driftFieldsLabel, driftLine, driftTitle, isFastOnlyDrift, quotaIdentity, runtimeDrift, runtimeKnown } from './runtimeDrift.ts'

const bot = (over: Partial<Bot> = {}): Bot =>
  ({ id: 'b1', kind: 'codex', model: 'gpt-5.6-luna', effort: 'high', fast: true, identity: null, ...over }) as Bot

const run = (over: Partial<Run> = {}): Run =>
  ({
    id: 'r1',
    bot_id: 'b1',
    state: 'running',
    agent_status: 'idle',
    runtime_model: 'gpt-5.6-luna',
    runtime_effort: 'high',
    runtime_fast: true,
    runtime_identity: '',
    ...over,
  }) as Run

test('設定與 runtime 一致時什麼都不標', () => {
  assert.deepEqual(runtimeDrift(bot(), run()), [])
})

test('codex 改了強度沒重啟：標出實際在跑的那個值', () => {
  const d = runtimeDrift(bot({ effort: 'high' }), run({ runtime_effort: 'xhigh' }))
  assert.equal(d.length, 1)
  assert.equal(d[0].field, 'effort')
  assert.equal(d[0].running, 'Xhigh')
  assert.equal(d[0].configured, 'High')
  assert.match(driftTitle(d), /重啟/)
})

test('模型與 fast 也一起比，清成 CLI 預設同樣算不一致', () => {
  const d = runtimeDrift(bot({ model: null, fast: false, needs_restart: true }), run())
  assert.deepEqual(
    d.map((x) => x.field),
    ['model', 'fast'],
  )
  assert.equal(d[0].configured, '（CLI 預設）')
})

test('#940：設定是 CLI 預設（null）又沒有待重啟：runtime 記的實際值不算落差', () => {
  assert.deepEqual(runtimeDrift(bot({ kind: 'claude', model: null, effort: null, fast: false, needs_restart: false }), run({ runtime_model: 'claude-fable-5-1', runtime_effort: null, runtime_fast: false })), [])
  const d = runtimeDrift(bot({ effort: null, fast: false, needs_restart: false }), run({ runtime_effort: 'high', runtime_fast: true }))
  assert.deepEqual(d.map((x) => x.field), ['fast'])
  assert.deepEqual(
    runtimeDrift(bot({ model: 'gpt-6-luna', needs_restart: false }), run({ runtime_model: 'gpt-6.1-sol' })).map((x) => x.field),
    ['model'],
  )
  assert.deepEqual(runtimeDrift(bot({ effort: 'low', needs_restart: false }), run({ runtime_effort: 'high' })).map((x) => x.field), ['effort'])
})

test('fast 只有 codex 會變成啟動旗標，其他 kind 不比', () => {
  assert.deepEqual(runtimeDrift(bot({ kind: 'grok', fast: false }), run({ runtime_fast: true })), [])
})

test('身份相同時不標 drift，即使其他 runtime 欄位未知', () => {
  const actual = run({ runtime_model: null, runtime_effort: null, runtime_fast: null, runtime_identity: 'cc1' })
  assert.equal(runtimeKnown(actual), true)
  assert.deepEqual(runtimeDrift(bot({ identity: 'cc1' }), actual), [])
})

test('身份不同時標出實際帳號與設定帳號', () => {
  const d = runtimeDrift(
    bot({ kind: 'claude', identity: 'cc1' }),
    run({ runtime_model: null, runtime_effort: null, runtime_fast: null, runtime_identity: '' }),
  )
  assert.equal(d.length, 1)
  assert.equal(d[0].field, 'identity')
  assert.equal(d[0].label, '帳號')
  assert.equal(d[0].running, 'cc0')
  assert.equal(d[0].configured, 'cc1')
})

test('runtime_identity 為 null 時身份未知，不猜也不標 drift', () => {
  const unknown = run({ runtime_model: null, runtime_effort: null, runtime_fast: null, runtime_identity: null })
  assert.equal(runtimeKnown(unknown), false)
  assert.deepEqual(runtimeDrift(bot({ identity: 'cc1' }), unknown), [])
})

test('不知道 runtime 就不要猜：收編的 pane、沒在跑的 run', () => {
  const unknown = run({ runtime_model: null, runtime_effort: null, runtime_fast: null, runtime_identity: null })
  assert.equal(runtimeKnown(unknown), false)
  assert.deepEqual(runtimeDrift(bot({ effort: 'low' }), unknown), [])
  assert.deepEqual(runtimeDrift(bot({ effort: 'low' }), run({ state: 'stopped' })), [])
  assert.deepEqual(runtimeDrift(bot(), null), [])
})

test('#393：只有 codex 的 fast 落差才走當場套用；混了別的欄位、或不是 codex 仍走重啟', () => {
  const r = run({ runtime_fast: true })
  const fastOnly = runtimeDrift(bot({ fast: false }), r)
  assert.deepEqual(fastOnly.map((d) => d.field), ['fast'])
  assert.equal(isFastOnlyDrift('codex', fastOnly), true)
  assert.equal(isFastOnlyDrift('claude', fastOnly), false)
  const mixed = runtimeDrift(bot({ fast: false, effort: 'low' }), r)
  assert.equal(isFastOnlyDrift('codex', mixed), false)
  assert.equal(isFastOnlyDrift('codex', []), false)
})

test('#712：codex 0.157 狀態列印顯示名 GPT-6-Luna，跟設定 gpt-6-luna 不算模型落差；只差 fast 就走當場套用', () => {
  const d = runtimeDrift(bot({ model: 'gpt-6-luna', fast: false }), run({ runtime_model: 'GPT-6-Luna', runtime_fast: true }))
  assert.deepEqual(d.map((x) => x.field), ['fast'], '截圖裡多列的「換成模型 gpt-6-luna」不該出現')
  assert.equal(isFastOnlyDrift('codex', d), true)
  assert.deepEqual(runtimeDrift(bot({ model: 'gpt-6-luna' }), run({ runtime_model: 'GPT-6-Sol' })).map((x) => x.field), ['model'])
})

test('claude 等價別名與 context 變體不觸發模型 drift；真正不符才標', () => {
  assert.deepEqual(
    runtimeDrift(bot({ kind: 'claude', model: 'sonnet' }), run({ runtime_model: 'claude-sonnet-5-5' })),
    [],
  )
  assert.deepEqual(
    runtimeDrift(bot({ kind: 'claude', model: 'claude-sonnet-5-5' }), run({ runtime_model: 'sonnet' })),
    [],
  )
  assert.deepEqual(
    runtimeDrift(bot({ kind: 'claude', model: 'sonnet' }), run({ runtime_model: 'sonnet[1m]' })),
    [],
  )
  assert.deepEqual(
    runtimeDrift(bot({ kind: 'claude', model: 'sonnet' }), run({ runtime_model: 'claude-sonnet-5-5[1m]' })),
    [],
  )
  assert.deepEqual(
    runtimeDrift(bot({ kind: 'claude', model: 'claude-sonnet-5-5' }), run({ runtime_model: 'sonnet[1m]' })),
    [],
  )
  const diffFamily = runtimeDrift(bot({ kind: 'claude', model: 'sonnet' }), run({ runtime_model: 'claude-opus-5-5' }))
  assert.deepEqual(diffFamily.map((x) => x.field), ['model'])
  assert.equal(diffFamily[0].running, 'claude-opus-5-5')
  assert.equal(diffFamily[0].configured, 'sonnet')

  const diffVer = runtimeDrift(bot({ kind: 'claude', model: 'claude-opus-4-6' }), run({ runtime_model: 'claude-opus-5-5' }))
  assert.deepEqual(diffVer.map((x) => x.field), ['model'])
})

test('muse 設定 muse-ember-1.1-api、runtime 回報 muse-ember-1.1 不算模型落差', () => {
  assert.deepEqual(
    runtimeDrift(bot({ kind: 'muse-claude', model: 'muse-ember-1.1-api', effort: null, fast: false }), run({ runtime_model: 'muse-ember-1.1', runtime_effort: null, runtime_fast: null })),
    [],
  )
  const diff = runtimeDrift(bot({ kind: 'muse-claude', model: 'muse-ember-1.1-api', effort: null, fast: false }), run({ runtime_model: 'muse-wonder-1.0', runtime_effort: null, runtime_fast: null }))
  assert.deepEqual(diff.map((x) => x.field), ['model'])
})

test('#541：查額度用 run 實際起來的身份，沒有 active run 才退回設定值', () => {
  assert.equal(quotaIdentity(bot({ identity: 'cc2' }), run({ runtime_identity: 'cc1' })), 'cc1')
  assert.equal(quotaIdentity(bot({ identity: 'cc2' }), run({ runtime_identity: '' })), null)
  assert.equal(quotaIdentity(bot({ identity: 'cc2' }), run({ runtime_identity: null as unknown as string })), 'cc2')
  assert.equal(quotaIdentity(bot({ identity: 'cc2' }), run({ state: 'stopped' })), 'cc2')
  assert.equal(quotaIdentity(bot({ identity: 'cc2' }), null), 'cc2')
  assert.equal(quotaIdentity(null, run({ runtime_identity: 'cc1' })), 'cc1')
  assert.equal(quotaIdentity(bot({ identity: null }), null), null)
})

test('SPEC §4.4a：runtime_effort 為 null＝未知，強度那一欄不比；其他真落差照列', () => {
  const d = runtimeDrift(bot({ model: 'gpt-6-luna', effort: 'high' }), run({ runtime_model: 'gpt-6-sol', runtime_effort: null }))
  assert.deepEqual(d.map((x) => x.field), ['model'])
})

test('SPEC §4.4a：明確 default 是 CLI 預設，跟設定 high 不同就標，並標成「（CLI 預設）」', () => {
  const d = runtimeDrift(bot({ effort: 'high', needs_restart: false }), run({ runtime_effort: 'default' }))
  assert.deepEqual(d.map((x) => [x.field, x.running, x.configured]), [['effort', '（CLI 預設）', 'High']])
  assert.equal(driftLine(d[0]), '強度 實際 （CLI 預設）、設定 High')
})

test('SPEC §4.4a：明確 default 跟設定 null（CLI 預設）一致，不標', () => {
  assert.deepEqual(runtimeDrift(bot({ effort: null, needs_restart: false }), run({ runtime_effort: 'default' })), [])
})

test('SPEC §4.4a：default 與 high 都是落差時照列，不因 null 設定被靜音', () => {
  assert.deepEqual(runtimeDrift(bot({ effort: null, needs_restart: true }), run({ runtime_effort: 'default' })), [])
  assert.deepEqual(
    runtimeDrift(bot({ effort: null, needs_restart: true }), run({ runtime_effort: 'high' })).map((x) => x.field),
    ['effort'],
  )
})

test('SPEC §4.4a：CLI 預設的標籤不寫成首字大寫的 Default', () => {
  assert.equal(effortLabel('default'), '（CLI 預設）')
  assert.equal(effortLabel('high'), 'High')
  assert.equal(effortShort('default'), '預設')
})

test('grok 在 TUI 打 /effort low：child 設定已跟上就不標，一般 bot 標出實際值', () => {
  const grok: Partial<Bot> = { kind: 'grok', model: 'grok-4.7', fast: false }
  const live = run({ runtime_model: 'grok-4.7', runtime_effort: 'low', runtime_fast: null })
  assert.deepEqual(runtimeDrift(bot({ ...grok, effort: 'low', managed_by: 'child' }), live), [])
  const d = runtimeDrift(bot({ ...grok, effort: 'high' }), live)
  assert.deepEqual(
    d.map((f) => [f.field, f.running, f.configured]),
    [['effort', 'Low', 'High']],
  )
})

test('chip 的欄位字：強度 drift 寫「強度」，不是只有 ⟳（#1903）', () => {
  const d = runtimeDrift(bot({ fast: false, effort: 'medium' }), run({ runtime_fast: false, runtime_effort: 'default' }))
  assert.deepEqual(d.map((x) => x.field), ['effort'])
  assert.equal(driftFieldsLabel(d), '強度')
  assert.equal(driftFieldsLabel(d, true), '強')
})

test('chip 的欄位字：多欄用 / 連接、順序同落差清單；fast 與帳號各自有字', () => {
  const d = runtimeDrift(bot({ model: 'gpt-5.6-sol', effort: 'medium', fast: false, identity: 'cx1' }), run({ runtime_fast: true, runtime_identity: '' }))
  assert.deepEqual(d.map((x) => x.field), ['model', 'effort', 'fast', 'identity'])
  assert.equal(driftFieldsLabel(d), '模型/強度/fast/帳號')
  assert.equal(driftFieldsLabel(d, true), '模/強/fast/帳')
  assert.equal(driftFieldsLabel([]), '')
})
