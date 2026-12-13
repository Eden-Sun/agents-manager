import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { fakeApi, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { toRun } from '../api/normalize'
import { ChatPanel } from './ChatPanel'

before(setupDom)
afterEach(async () => { await unmountAll(); resetStoreForTest() })
after(teardownDom)

function seed(kind: string, supported: boolean) {
  const requests = fakeApi(() => undefined)
  useStore.setState({
    connected: true, defaultConnected: true, selectedBotId: 'bi1',
    bots: [{ id: 'bi1', name: 'bi', kind, project_id: 'pi1', herdr_session: 'default' }],
    projects: [{ id: 'pi1', path: '/tmp/queued-insert', host: 'local' }],
    runs: { bi1: toRun({ id: 'ri1', bot_id: 'bi1', state: 'running', agent_status: 'working', send_now_supported: supported }) },
    turns: { bi1: { ti1: { id: 'ti1', run_id: 'ri1', status: 'queued', awaitsIdle: true, queue_class: 'user', delivery: 'pending', created_at: '2026-12-13T00:00:00Z' } } },
    drafts: {}, messages: { bi1: [{ id: 'mi1', turn_id: 'ti1', role: 'user', content: '這句要現在送', attachments: [] }] },
  } as never)
  return requests
}

function insertButton(): HTMLButtonElement | undefined {
  return [...document.querySelectorAll<HTMLButtonElement>('.composer-queued-idle button')].find((b) => b.textContent === '現在插入')
}

test('能插隊的 bot：排隊那列有「現在插入」，按下送 send-now 帶目前 run', async () => {
  const requests = seed('claude', true)
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  const btn = insertButton()
  assert.ok(btn)
  btn.click()
  await until(() => requests.some((r) => r.method === 'POST' && r.path.endsWith('/turns/ti1/send-now')), 'send-now request')
  const sent = requests.find((r) => r.path.endsWith('/turns/ti1/send-now'))
  assert.deepEqual(sent?.body, { expect_run_id: 'ri1' })
  assert.equal(useStore.getState().turns.bi1.ti1.status, 'queued', '送出前不先刪本機排隊列，等 daemon 的狀態')
})

test('不能插隊的 bot 不顯示「現在插入」', async () => {
  seed('claude', false)
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  assert.equal(insertButton(), undefined)
})

test('claude-api 不顯示「現在插入」', async () => {
  seed('claude-api', true)
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  assert.equal(insertButton(), undefined)
})
