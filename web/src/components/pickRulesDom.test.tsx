import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act } from 'react'
import { mount, setupDom, settle, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest } from '../store/store'
import { rawTransport, installMockTransport } from '../api/index'
import { resetMockExecutorRules } from '../api/mockExecutorRules'
import { PickRulesPanel } from './PickRulesPanel'

const original = rawTransport

before(() => {
  setupDom()
  installMockTransport({ mock: true } as Parameters<typeof installMockTransport>[0])
})
afterEach(async () => {
  await unmountAll()
  resetMockExecutorRules()
})
after(() => {
  installMockTransport(original as Parameters<typeof installMockTransport>[0])
  resetStoreForTest()
  teardownDom()
})

const card = (root: Element, key: string) => root.querySelector(`[data-target="${key}|main|"]`) as HTMLElement
const button = (root: Element, label: string) => [...root.querySelectorAll('button')].find((b) => b.textContent === label) as HTMLButtonElement
const click = async (el: HTMLElement) => {
  await act(async () => el.click())
  await settle()
}

test('卡片顯示額度、看不懂的內容與沒有成員的模型', async () => {
  const root = await mount(<PickRulesPanel />)
  await settle()
  assert.match(card(root, 'claude:cc0').textContent ?? '', /剩 62%.*51\.5 小時後重置/)
  assert.match(card(root, 'claude:cc1').querySelector('[data-testid="pick-missing-model"]')?.textContent ?? '', /opus/)
  const agy = card(root, 'agy:ag0')
  assert.match(agy.textContent ?? '', /額度讀數未知/)
  assert.match(agy.querySelector('[data-testid="pick-not-understood"]')?.textContent ?? '', /其他帳號用完再說/)
  assert.ok(agy.querySelector('[data-testid="pick-uncompiled"]'))
})

test('點晶片直接改欄位', async () => {
  const root = await mount(<PickRulesPanel />)
  await settle()
  await click(button(card(root, 'claude:cc0'), '省著用'))
  assert.equal(button(card(root, 'claude:cc0'), '省著用').getAttribute('aria-pressed'), 'true')
  assert.ok(button(card(root, 'claude:cc0'), '改回照文字'))
})

test('預覽順序與試跑紀錄標記會更新統計', async () => {
  const root = await mount(<PickRulesPanel />)
  await settle()
  await click(root.querySelector('[data-testid="pick-preview"]') as HTMLElement)
  assert.match(root.textContent ?? '', /小任務.*難任務/)
  await click(button(root, '試跑紀錄'))
  assert.match(root.querySelector('[data-testid="pick-summary"]')?.textContent ?? '', /共 2 次，規則和實際相同 1 次。已標記 0 次/)
  await click(button(root.querySelector('[data-testid="pick-row"]') as Element, '規則對'))
  assert.match(root.querySelector('[data-testid="pick-summary"]')?.textContent ?? '', /已標記 1 次：規則對 1/)
})
