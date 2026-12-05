import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import type { Bot, Run } from '../api/types'
import { LowPriorityButton, LowPriorityChip } from './LowPriorityControls'

afterEach(async () => {
  await unmountAll()
  resetStoreForTest()
})
before(setupDom)
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

function seed(bot: Partial<Bot>, run: Partial<Run> | null = null) {
  const b = { id: 'b1', name: 'lead', kind: 'claude', role: 'executor', project_id: 'p1', limit_hit: null, low_priority: null, ...bot } as unknown as Bot
  useStore.setState({ bots: [b], runs: run ? { b1: { id: 'r1', state: 'running', agent_status: 'idle', ...run } as unknown as Run } : {} })
}

const fiveHour = { message: "You've hit your 5-hour limit", until: '2026-12-05T12:00:00Z', at: '2026-12-05T10:00:00Z', bucket: 'five_hour' }

test('撞 5 小時才出「以低優先權繼續」，七天撞限不出', async () => {
  seed({ limit_hit: fiveHour })
  await mount(<LowPriorityButton botId="b1" />)
  const btn = document.querySelector<HTMLButtonElement>('button.lp-btn')
  assert.equal(btn?.textContent, '以低優先權繼續')
  assert.equal(btn?.disabled, false)
})

test('七天撞限、沒撞限、非 claude 都不出按鈕', async () => {
  for (const bot of [{ limit_hit: { ...fiveHour, bucket: 'seven_day' } }, { limit_hit: null }, { kind: 'codex', limit_hit: fiveHour }] as Partial<Bot>[]) {
    seed(bot)
    await mount(<LowPriorityButton botId="b1" />)
    assert.equal(document.querySelector('button.lp-btn'), null, JSON.stringify(bot))
    await unmountAll()
  }
})

test('忙著的時候「以低優先權繼續」停用；低優先權中的按鈕是停止，不停用', async () => {
  seed({ limit_hit: fiveHour }, { agent_status: 'working' })
  await mount(<LowPriorityButton botId="b1" />)
  assert.equal(document.querySelector<HTMLButtonElement>('button.lp-btn')?.disabled, true)
  await unmountAll()
  seed({ low_priority: { active: true, until: '2026-12-05T12:00:00Z', waiting: false, exhausted: false } }, { agent_status: 'working' })
  await mount(<LowPriorityButton botId="b1" />)
  const stop = document.querySelector<HTMLButtonElement>('button.lp-btn')
  assert.equal(stop?.textContent, '停止低優先權')
  assert.equal(stop?.disabled, false)
})

test('狀態晶片：低優先權中顯示到期與等待算力；本週額度用完只說明', async () => {
  seed({ low_priority: { active: true, until: '2026-12-05T12:00:00Z', waiting: true, exhausted: false } })
  await mount(<LowPriorityChip botId="b1" />)
  const text = document.querySelector('.lp-chip')?.textContent ?? ''
  assert.match(text, /低優先權・到 /)
  assert.match(text, /等待算力/)
  await unmountAll()
  seed({ limit_hit: fiveHour, low_priority: { active: false, until: null, waiting: false, exhausted: true } })
  await mount(<LowPriorityChip botId="b1" />)
  assert.equal(document.querySelector('.lp-chip-out')?.textContent, '本週低優先權額度已用完')
  assert.equal(document.querySelector('button.lp-btn'), null, '用完就不給按鈕')
})

test('撞 5 小時：晶片同時給「以低優先權繼續」按鈕', async () => {
  seed({ limit_hit: fiveHour })
  await mount(<LowPriorityChip botId="b1" />)
  assert.equal(document.querySelector('.lp-chip-offer')?.textContent?.includes('5 小時額度已用完'), true)
  assert.equal(document.querySelector<HTMLButtonElement>('button.lp-btn')?.textContent, '以低優先權繼續')
})
