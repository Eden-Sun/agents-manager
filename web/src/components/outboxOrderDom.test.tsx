import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { click, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { OutboxFiles } from './OutboxFiles'

const realFetch = globalThis.fetch
const realSetInterval = globalThis.setInterval
const realClearInterval = globalThis.clearInterval
let filesPayload: Array<Record<string, unknown>> = []
const json = (body: unknown) => new Response(JSON.stringify(body), { status: 200, headers: { 'content-type': 'application/json' } })

before(async () => {
  await setupDom()
  globalThis.fetch = (() =>
    Promise.resolve(
      json({
        dir: '/tmp/outbox-a',
        reason: null,
        ttl_secs: 3600,
        kept: false,
        files: filesPayload,
      }),
    )) as typeof fetch
  globalThis.setInterval = ((() => 1) as unknown) as typeof setInterval
  globalThis.clearInterval = (() => {}) as typeof clearInterval
})

afterEach(async () => {
  await unmountAll()
  filesPayload = []
})

after(async () => {
  globalThis.fetch = realFetch
  globalThis.setInterval = realSetInterval
  globalThis.clearInterval = realClearInterval
  resetStoreForTest()
  await teardownDom()
})

const bots = [{ id: 'a', name: 'alpha', parent_bot_id: null, managed_by: 'user', project_id: 'p1', kind: 'claude', identity: null }]

test('OutboxFiles orders by landed, displays landed time, and moves overwritten file to the top', async () => {
  const t1 = Date.parse('2026-12-28T01:05:00Z') / 1000
  const t2 = Date.parse('2026-12-28T02:10:00Z') / 1000
  const t3 = Date.parse('2026-12-28T03:25:00Z') / 1000
  filesPayload = [
    { name: 'first.txt', size: 100, modified: t1, landed: t1, remaining_secs: 3000 },
    { name: 'second.txt', size: 200, modified: t1 - 7200, landed: t2, remaining_secs: 3500 },
  ]
  useStore.setState({ selectedProjectId: null, selectedBotId: 'a', userTimeZone: 'UTC', bots, previews: {} } as never)
  await mount(<OutboxFiles />)
  await until(() => document.querySelectorAll('.outbox-item').length === 2, 'initial 2 rows')

  let items = [...document.querySelectorAll('.outbox-item')]
  assert.deepEqual(items.map((el) => el.querySelector('.outbox-name')!.textContent), ['second', 'first'])
  assert.ok(items[0].querySelector('.outbox-meta-time')!.textContent?.includes('02:10'))
  assert.ok(items[1].querySelector('.outbox-meta-time')!.textContent?.includes('01:05'))

  filesPayload = [
    { name: 'first.txt', size: 150, modified: t1, landed: t3, remaining_secs: 3600 },
    { name: 'second.txt', size: 200, modified: t1 - 7200, landed: t2, remaining_secs: 3400 },
  ]
  await click(document.querySelector<HTMLButtonElement>('.outbox-refresh')!)
  await until(() => document.querySelector('.outbox-item .outbox-name')?.textContent === 'first', 'overwritten row moves to top')

  items = [...document.querySelectorAll('.outbox-item')]
  assert.deepEqual(items.map((el) => el.querySelector('.outbox-name')!.textContent), ['first', 'second'])
  assert.ok(items[0].querySelector('.outbox-meta-time')!.textContent?.includes('03:25'))
})
