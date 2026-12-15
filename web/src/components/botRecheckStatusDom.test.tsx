import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act } from 'react'
import { rawTransport } from '../api'
import { ApiError, type Bot, type Run, type Turn } from '../api/types'
import { setLangOverride } from '../lib/i18n'
import { resetStoreForTest, useStore } from '../store/store'
import { click, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { BotRecheckAction, BotRecheckStatus } from './BotRecheckStatus'

const request = rawTransport.request
before(async () => {
  await setupDom()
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
        return 0
      },
    })
    const statusArea = document.createElement('div')
    document.body.append(statusArea)
    await mount(<BotRecheckStatus botId="bot" botName="Test" canRestart statusArea={statusArea} />)
    assert.equal(document.querySelector('.bot-recheck-menu'), null)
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

test('解除卡對話把受診斷的 run 與回合交給後端，前端還沒更新也不會中止別的回合', async () => {
  const aborts: string[] = []
  const seen: string[] = []
  let unlock: (() => void) | undefined
  let backendTurn = 't1'
  rawTransport.request = async (_method, path) => {
    if (path.endsWith('/recheck-status')) return { outcome: 'turn_open', reason: 'turn_unconfirmed', run_id: 'r1', turn_id: 't1' }
    aborts.push(path)
    if (new URLSearchParams(path.split('?')[1]).get('expected_turn_id') !== backendTurn) {
      throw new ApiError(409, { reason: 'abort_target_changed' }, 'conflict')
    }
    return { aborted: ['t1'], keys_sent: true }
  }
  useStore.setState({
    bots: [{ id: 'bot', name: 'Test', kind: 'claude' } as Bot],
    runs: { bot: { id: 'r1', bot_id: 'bot', state: 'running', agent_status: 'idle' } as Run },
    turns: { bot: { t1: { id: 't1', run_id: 'r1', status: 'in_flight', created_at: '2026-12-03T00:00:00Z' } as Turn } },
    refreshState: async () => {},
    notify: (_level, message, action) => {
      seen.push(message)
      if (action) unlock = action.run
      return 0
    },
  })
  const statusArea = document.createElement('div')
  document.body.append(statusArea)
  await mount(
    <>
      <BotRecheckStatus botId="bot" botName="Test" canRestart statusArea={statusArea} />
      <BotRecheckAction botId="bot" />
    </>,
  )
  assert.equal(statusArea.querySelector('button'), null)
  const button = document.querySelector<HTMLButtonElement>('.live-recheck')
  assert.ok(button)
  await click(button)
  await until(() => Boolean(unlock), '提示帶解除卡對話')
  assert.deepEqual(aborts, [])
  backendTurn = 't2'
  await act(async () => unlock?.())
  await until(() => seen.at(-1) === '這個回合已經變了，請重新偵測狀態。', '後端已換回合')
  backendTurn = 't1'
  await act(async () => unlock?.())
  await until(() => seen.at(-1) === '已解除這個回合', '同一回合才解除')
  assert.deepEqual(aborts, Array(2).fill('/bots/bot/abort?expected_run_id=r1&expected_turn_id=t1'))
  statusArea.remove()
})

test('對話內 progressing 的重新偵測按鈕對 API bot 與未啟動 bot 不顯示', async () => {
  useStore.setState({
    bots: [
      { id: 'api', name: 'Api', kind: 'claude-api' } as Bot,
      { id: 'stopped', name: 'Stopped', kind: 'claude' } as Bot,
    ],
    runs: {
      api: { id: 'r-api', bot_id: 'api', state: 'running', agent_status: 'working' } as Run,
      stopped: { id: 'r-stop', bot_id: 'stopped', state: 'stopped', agent_status: 'idle' } as Run,
    },
  })
  await mount(
    <>
      <BotRecheckAction botId="api" />
      <BotRecheckAction botId="stopped" />
    </>,
  )
  assert.equal(document.querySelector('.live-recheck'), null)
})
