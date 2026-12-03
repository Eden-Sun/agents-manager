import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act } from 'react'
import { rawTransport } from '../api'
import { ApiError, type Run, type Turn } from '../api/types'
import { setLangOverride } from '../lib/i18n'
import { resetStoreForTest, useStore } from '../store/store'
import { click, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { BotRecheckStatus } from './BotRecheckStatus'

const request = rawTransport.request
before(() => {
  setupDom()
  setLangOverride('zh-TW')
})
afterEach(async () => {
  rawTransport.request = request
  await unmountAll()
  resetStoreForTest()
})
after(async () => {
  setLangOverride(null)
  await teardownDom()
})

for (const reason of ['cannot_resume', 'restart_run_changed']) {
  test(`重查復原綁定受診斷的 run，${reason} 時只送一次嚴格重啟`, async () => {
    const calls: string[] = []
    const notifications: string[] = []
    let restart: (() => void) | undefined
    const run = { id: 'r1', bot_id: 'bot', state: 'running', agent_status: 'idle', composer_unreadable: true } as Run
    rawTransport.request = async (_method, path) => {
      if (path.endsWith('/recheck-status')) return { outcome: 'unreadable', suggest: 'restart', run_id: 'r1' }
      if (path.includes('/restart')) {
        calls.push(path)
        throw new ApiError(409, { reason }, 'conflict')
      }
      throw new Error(`unexpected request: ${path}`)
    }
    useStore.setState({
      runs: { bot: run },
      refreshState: async () => {},
      notify: (level, message, action) => {
        if (level === 'error') notifications.push(message)
        if (action) restart = action.run
      },
    })
    const statusArea = document.createElement('div')
    document.body.append(statusArea)
    await mount(<BotRecheckStatus botId="bot" botName="Test" canRestart statusArea={statusArea} />)
    await click(statusArea.querySelector('button')!)
    await until(() => Boolean(restart), '重查提示出現復原操作')
    if (reason === 'restart_run_changed') {
      await act(async () => useStore.setState({ runs: { bot: { ...run, id: 'r2' } } }))
    }
    await act(async () => restart?.())
    const confirm = [...document.querySelectorAll('[role="alertdialog"] button')].find(
      (b) => b.textContent?.trim() === '重啟並接回對話',
    )
    assert.ok(confirm)
    await click(confirm)
    await until(() => notifications.length === 1, '復原失敗有說明')
    assert.deepEqual(calls, ['/bots/bot/restart?resume=native&expected_run_id=r1'])
    statusArea.remove()
  })
}

test('回合看不出進度時由使用者解除，換了回合就不代為中止', async () => {
  const aborted: string[] = []
  const seen: string[] = []
  let unlock: (() => void) | undefined
  const turn = (id: string) => ({ [id]: { id, run_id: 'r1', status: 'in_flight', created_at: '2026-12-03T00:00:00Z' } as Turn })
  rawTransport.request = async () => ({ outcome: 'turn_open', reason: 'turn_unconfirmed', run_id: 'r1', turn_id: 't1' })
  useStore.setState({
    runs: { bot: { id: 'r1', bot_id: 'bot', state: 'running', agent_status: 'idle' } as Run },
    turns: { bot: turn('t1') },
    refreshState: async () => {},
    abortBot: async (id) => aborted.push(id) > 0,
    notify: (_level, message, action) => {
      seen.push(message)
      if (action) unlock = action.run
    },
  })
  const statusArea = document.createElement('div')
  document.body.append(statusArea)
  await mount(<BotRecheckStatus botId="bot" botName="Test" canRestart statusArea={statusArea} />)
  await click(statusArea.querySelector('button')!)
  await until(() => Boolean(unlock), '提示帶解除卡對話')
  assert.deepEqual(aborted, [])
  await act(async () => unlock?.())
  assert.deepEqual(aborted, ['bot'])
  await act(async () => useStore.setState({ turns: { bot: turn('t2') } }))
  await act(async () => unlock?.())
  assert.deepEqual(aborted, ['bot'])
  assert.equal(seen.at(-1), '這個回合已經變了，請重新偵測狀態。')
  statusArea.remove()
})
