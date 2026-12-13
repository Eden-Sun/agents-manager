import test from 'node:test'
import assert from 'node:assert/strict'
import { preloginKey, preloginNeeded, runPreloginUpdate } from './preloginUpdate.ts'
import type { PreloginUpdate } from '../api/index.ts'
import type { UpstreamItem } from '../store/upstreamUpdate.ts'

const updated: PreloginUpdate = { state: 'updated', from: '1.0.92', to: '1.0.104', reason: '已更新到 1.0.104，開始登入' }

const item = (host: string, over: Partial<UpstreamItem['hosts'][number]> = {}): UpstreamItem => ({
  kind: 'grok',
  latest: '1.0.104',
  target: '1.0.104',
  hasUpdate: false,
  hosts: [{ host, installedVersion: '1.0.92', error: null, behind: true, inUse: false, ...over }],
  notify: null,
  text: null,
})

test('only a host that is idle and behind needs the pre-login update', () => {
  assert.equal(preloginNeeded(item('local'), 'local'), true)
  assert.equal(preloginNeeded(item('local'), ''), true, '空字串視為 local')
  assert.equal(preloginNeeded(item('local', { inUse: true }), 'local'), false, '在用不更新')
  assert.equal(preloginNeeded(item('local', { behind: false }), 'local'), false, '已是最新不更新')
  assert.equal(preloginNeeded(item('local'), 'm4p'), false, '沒有這台的資料')
  assert.equal(preloginNeeded(null, 'local'), false, '沒有快照直接登入')
})

test('no request is sent unless the snapshot says idle and behind', async () => {
  let calls = 0
  const call = async () => { calls += 1; return updated }
  assert.equal(await runPreloginUpdate('local', 'grok', item('local', { inUse: true }), call, () => {}, () => {}), null)
  assert.equal(await runPreloginUpdate('local', 'grok', undefined, call, () => {}, () => {}), null)
  assert.equal(await runPreloginUpdate('local', 'herdr' as never, item('local'), call, () => {}, () => {}), null)
  assert.equal(calls, 0)
})

test('muse goes through the pre-login update like codex when idle and behind', async () => {
  let calls = 0
  const museItem: UpstreamItem = { ...item('m4p'), kind: 'muse' }
  const r = await runPreloginUpdate('m4p', 'muse', museItem, async () => { calls += 1; return updated }, () => {}, () => {})
  assert.deepEqual(r, updated)
  assert.equal(calls, 1)
})

test('an updated install notifies, refreshes that host and returns the result', async () => {
  const notes: string[] = []
  const refreshed: string[] = []
  const r = await runPreloginUpdate('m4p', 'grok', item('m4p'), async (h, k) => {
    assert.equal(h, 'm4p')
    assert.equal(k, 'grok')
    return updated
  }, (_k, text) => { notes.push(text) }, (h) => { refreshed.push(h) })
  assert.deepEqual(r, updated)
  assert.deepEqual(refreshed, ['m4p'])
  assert.equal(notes.length, 2, '開始與完成各一則')
  assert.match(notes[1] ?? '', /1\.0\.104/)
})

test('a failed, timed-out or busy update is reported but never throws', async () => {
  for (const state of ['failed', 'timeout', 'busy'] as const) {
    const notes: { kind: string; text: string }[] = []
    const host = `host-${state}`
    const r = await runPreloginUpdate(host, 'agy', item(host), async () => ({ state, from: null, to: null, reason: '原因' }), (kind, text) => { notes.push({ kind, text }) }, () => {})
    assert.equal(r?.state, state)
    assert.equal(notes.at(-1)?.kind, 'error')
    assert.match(notes.at(-1)?.text ?? '', /照常開登入/)
  }
})

test('a request that throws still resolves to null so the login can go on', async () => {
  const notes: string[] = []
  const r = await runPreloginUpdate('local', 'codex', item('local'), async () => { throw new Error('網路斷了') }, (_k, text) => { notes.push(text) }, () => {})
  assert.equal(r, null)
  assert.match(notes.at(-1) ?? '', /網路斷了/)
})

test('a second press while the first update runs shares its result and sends one request', async () => {
  let calls = 0
  let release: (v: PreloginUpdate) => void = () => {}
  const call = () => { calls += 1; return new Promise<PreloginUpdate>((resolve) => { release = resolve }) }
  const first = runPreloginUpdate('local', 'claude', item('local'), call, () => {}, () => {})
  const second = runPreloginUpdate('local', 'claude', item('local'), call, () => {}, () => {})
  release(updated)
  assert.deepEqual(await first, updated)
  assert.deepEqual(await second, updated)
  assert.equal(calls, 1)
  assert.equal(preloginKey('', 'claude'), 'local:claude')
  await runPreloginUpdate('local', 'claude', item('local'), async () => { calls += 1; return updated }, () => {}, () => {})
  assert.equal(calls, 2, '上一份結束後再按要能再跑')
})
