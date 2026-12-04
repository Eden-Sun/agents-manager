import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { fakeApi, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { toRun } from '../api/normalize'
import { ChatPanel } from './ChatPanel'

before(setupDom)
afterEach(async () => { await unmountAll(); resetStoreForTest() })
after(teardownDom)

function seed(kind: string, agentStatus: string) {
  fakeApi(() => undefined)
  useStore.setState({
    connected: true, defaultConnected: true, selectedBotId: 'bq1',
    bots: [{ id: 'bq1', name: 'bq', kind, project_id: 'pq1', herdr_session: 'default' }],
    projects: [{ id: 'pq1', path: '/tmp/queued-interrupt', host: 'local' }],
    runs: { bq1: toRun({ id: 'rq1', bot_id: 'bq1', state: 'running', agent_status: agentStatus }) },
    turns: { bq1: { tq1: { id: 'tq1', run_id: 'rq1', status: 'queued', awaitsIdle: true, delivery: 'ok', created_at: '2026-12-04T00:00:00Z' } } },
    drafts: {}, messages: { bq1: [{ id: 'mq1', turn_id: 'tq1', role: 'user', content: '等一下再做', attachments: [] }] },
  } as never)
}

function queuedHint(): HTMLElement | null {
  return document.querySelector<HTMLElement>('.composer-queued-idle')
}

function escButton(): HTMLButtonElement | undefined {
  return [...document.querySelectorAll<HTMLButtonElement>('.composer-queued-idle button')].find((b) => b.textContent === 'ESC 中斷')
}

test('CLI bot 執行中且有排隊訊息：排隊提示旁出現 ESC 中斷，文字說明會等它停下來', async () => {
  seed('claude', 'working')
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  assert.ok(escButton(), 'ESC 中斷 should show next to the queued hint')
  assert.match(queuedHint()!.textContent ?? '', /會等它停下來/)
})

test('排隊的 ESC 中斷呼叫 interruptBot', async () => {
  seed('claude', 'working')
  let calls: string[] = []
  useStore.setState({ interruptBot: async (botId: string) => { calls.push(botId) } } as never)
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  escButton()!.click()
  assert.deepEqual(calls, ['bq1'])
})

test('claude-api 不顯示排隊中的 ESC 中斷', async () => {
  seed('claude-api', 'working')
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  assert.equal(escButton(), undefined)
})

test('Bot 不在 working 時不顯示排隊中的 ESC 中斷', async () => {
  seed('claude', 'idle')
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  assert.equal(escButton(), undefined)
  assert.doesNotMatch(queuedHint()?.textContent ?? '', /會等它停下來/)
})
