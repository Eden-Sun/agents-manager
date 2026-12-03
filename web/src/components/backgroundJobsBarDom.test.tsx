import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { mount, act, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import type { Bot, Run, Turn } from '../api/types'
import { BackgroundJobsBar } from './BackgroundJobs'
import { AbandonTurnAction, LiveReplyBubble } from './ChatPanel'
import { botStateLabel } from './lampLabel'

before(setupDom)
afterEach(async () => {
  await unmountAll()
  resetStoreForTest()
})
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const bot = { id: 'b1', name: 'b1', project_id: 'p1', kind: 'claude' } as unknown as Bot
const since = new Date(Date.now() - 5 * 60_000).toISOString()
const run = {
  id: 'r1', bot_id: 'b1', state: 'running', agent_status: 'idle', background_jobs: 1, background_since: since,
  background_tasks: [{ id: 't1', type: 'shell', description: 'Watch luna children' }],
} as unknown as Run

test('摘要一行：狀態、跑多久、工作名在按鈕裡，說明句在外面；點一下展開', async () => {
  useStore.setState({ bots: [bot], runs: { b1: run }, busy: {} })
  await mount(<BackgroundJobsBar botId="b1" />)
  const bar = document.querySelector<HTMLElement>('.bg-jobs-bar')!
  const summary = bar.querySelector<HTMLButtonElement>('button.bg-jobs-summary')!
  assert.ok(summary.textContent?.includes('背景執行中（1）'))
  assert.ok(summary.textContent?.includes('5 分鐘'))
  assert.ok(summary.textContent?.includes('shell：Watch luna children'))
  const detail = bar.querySelector('.bg-jobs-detail')!
  assert.ok(!summary.contains(detail), '說明不在摘要列裡，手機才藏得掉')
  assert.ok(detail.textContent?.includes('回合已經結束'))
  assert.equal(summary.getAttribute('aria-expanded'), 'false')
  await act(async () => summary.click())
  assert.ok(bar.classList.contains('open'))
  assert.equal(summary.getAttribute('aria-expanded'), 'true')
})

const agyBot = { id: 'b1', name: 'b1', project_id: 'p1', kind: 'agy' } as unknown as Bot
const agyRun = (over: Partial<Run> = {}) =>
  ({ id: 'r1', bot_id: 'b1', state: 'running', agent_status: 'idle', background_jobs: 1, agy_waiting: { tasks: 1, reported_at: new Date().toISOString() }, ...over }) as unknown as Run
const turn = (id: string, status: string) => ({ id, run_id: status === 'queued' ? null : 'r1', status, delivery: 'ok', created_at: id }) as unknown as Turn

test('agy 閒著等背景工作：跟 claude 一樣走 BackgroundJobsBar，不額外畫對話泡泡', async () => {
  const r = agyRun()
  useStore.setState({
    bots: [agyBot],
    runs: { b1: r },
    turns: { b1: { t1: turn('t1', 'in_flight'), t2: turn('t2', 'queued') } },
  })
  await mount(
    <>
      <LiveReplyBubble botId="b1" kind="agy" abandon />
      <BackgroundJobsBar botId="b1" action={<AbandonTurnAction botId="b1" />} />
    </>,
  )
  assert.equal(document.querySelector('article.msg.live'), null, '不額外畫進行中泡泡')
  const bar = document.querySelector<HTMLElement>('.bg-jobs-bar')!
  assert.match(bar.textContent ?? '', /agy 閒置・背景工作 1 個 · 1 則訊息排隊/)
  assert.doesNotMatch(document.body.textContent ?? '', /輸出中|等待回覆/)
  assert.equal(botStateLabel('idle', r), '背景執行中（1）', '側欄與標題用同一個數字')
  const button = [...bar.querySelectorAll('button')].find((b) => b.textContent === '查看終端')!
  await act(async () => button.click())
  assert.equal(useStore.getState().rightTab, 'terminal')
})

test('agy 真的在跑時照舊畫進行中泡泡', async () => {
  useStore.setState({
    bots: [agyBot],
    runs: { b1: agyRun({ agent_status: 'working' }) },
    turns: { b1: { t1: turn('t1', 'in_flight') } },
  })
  await mount(<LiveReplyBubble botId="b1" kind="agy" />)
  assert.ok(document.querySelector('article.msg.live'))
})

test('agy 卡住超過一小時與過期資料在 BackgroundJobsBar 顯示提示', async () => {
  const old = new Date(Date.now() - 20 * 60_000).toISOString()
  useStore.setState({
    bots: [agyBot],
    runs: { b1: agyRun({ background_stuck: true, agy_waiting: { tasks: 1, reported_at: old } }) },
    turns: { b1: { t1: turn('t1', 'in_flight') } },
  })
  await mount(<BackgroundJobsBar botId="b1" />)
  const text = document.querySelector('.bg-jobs-bar')?.textContent ?? ''
  assert.match(text, /上次回報/)
  assert.match(text, /可能卡住：傳訊息請 agy 取消/)
})

test('agy 等背景工作的 BackgroundJobsBar 帶「重新偵測狀態」與「強制中止」按鈕', async () => {
  const old = new Date(Date.now() - 10 * 60_000).toISOString()
  useStore.setState({
    bots: [agyBot],
    runs: { b1: agyRun() },
    turns: { b1: { t1: { ...turn('t1', 'in_flight'), created_at: old } } },
  })
  await mount(<BackgroundJobsBar botId="b1" action={<AbandonTurnAction botId="b1" />} />)
  const actions = document.querySelector('.bg-jobs-bar .live-actions')!
  const labels = [...actions.querySelectorAll('button')].map((b) => b.textContent ?? '')
  assert.equal(labels.length, 2, JSON.stringify(labels))
  assert.equal(labels[0], '重新偵測狀態')
  assert.match(labels[1], /^強制中止/)
})
