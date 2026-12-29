import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { StrictMode, act } from 'react'
import { click, mount, setupDom, settle, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest } from '../store/store'
import { rawTransport, installMockTransport } from '../api/index'
import { holdProposals, resetMockExecutorRules, setCompilerEnabled, setProposeRoute } from '../api/mockExecutorRules'
import { PickRulesPanel } from './PickRulesPanel'

const original = rawTransport

before(async () => {
  await setupDom()
  installMockTransport({ mock: true } as Parameters<typeof installMockTransport>[0])
})
afterEach(async () => {
  await unmountAll()
  resetMockExecutorRules()
})
after(async () => {
  installMockTransport(original as Parameters<typeof installMockTransport>[0])
  resetStoreForTest()
  await teardownDom()
})

const listed = () => [...document.querySelectorAll<HTMLElement>('.pick-order-list > li')].map((li) => li.dataset.testid?.replace('pick-order-', '') ?? '')
const testid = (id: string) => document.querySelector<HTMLButtonElement>(`[data-testid="${id}"]`)
const input = () => document.querySelector<HTMLInputElement>('.pick-order-sentence input')
const text = () => document.querySelector('.pick-order-sentence')?.textContent ?? ''
const defaultRows = ['use', 'state', 'quota_pace', 'prefer_model']

async function typeInto(value: string) {
  await act(async () => {
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!
    setter.call(input(), value)
    input()!.dispatchEvent(new Event('input', { bubbles: true }))
  })
}

async function openPanel() {
  await mount(<PickRulesPanel />)
  await settle(0)
  assert.deepEqual(listed(), defaultRows)
}

test('a sentence becomes a proposed order with each name meaning, and nothing is saved yet', async () => {
  await openPanel()
  await typeInto('快重置的先用，再挑閒置的')
  await click(testid('pick-order-convert')!)
  await settle(0)
  const proposal = document.querySelector<HTMLElement>('[data-testid="pick-order-proposal"]')
  assert.ok(proposal)
  assert.match(proposal.textContent ?? '', /near_reset/)
  assert.match(proposal.textContent ?? '', /快重置而且還有額度的帳號優先|Accounts about to reset/)
  assert.deepEqual(listed(), defaultRows)
})

test('applying the proposal saves it, and cancelling does not', async () => {
  await openPanel()
  await typeInto('快重置的先用，再挑閒置的')
  await click(testid('pick-order-convert')!)
  await settle(0)
  await click(testid('pick-order-cancel')!)
  await settle(0)
  assert.equal(document.querySelector('[data-testid="pick-order-proposal"]'), null)
  assert.deepEqual(listed(), defaultRows)

  await click(testid('pick-order-convert')!)
  await settle(0)
  await click(testid('pick-order-apply')!)
  await settle(0)
  assert.deepEqual(listed(), ['near_reset', 'state', 'use', 'quota_pace', 'prefer_model'])
  assert.equal(input()!.value, '')
  assert.equal(document.querySelector('[data-testid="pick-order-proposal"]'), null)
})

test('a sentence that matches nothing says so and offers no apply', async () => {
  await openPanel()
  await typeInto('看心情')
  await click(testid('pick-order-convert')!)
  await settle(0)
  assert.match(text(), /這句話對不上任何已知的順序條件|does not match any known order criterion/)
  assert.equal(testid('pick-order-apply'), null)
  assert.match(text(), /看不懂的部分|Parts I can't read/)
})

test('the conversion still answers under StrictMode, which mounts, cleans up and mounts again', async () => {
  await mount(<StrictMode><PickRulesPanel /></StrictMode>)
  await settle(0)
  assert.deepEqual(listed(), defaultRows)
  await typeInto('快重置的先用，再挑閒置的')
  await click(testid('pick-order-convert')!)
  await settle(0)
  assert.ok(document.querySelector('[data-testid="pick-order-proposal"]'))
})

test('the proposal shows the whole effective order, marks added names, and says what applying removes', async () => {
  await openPanel()
  await typeInto('快重置的先用，再挑閒置的')
  await click(testid('pick-order-convert')!)
  await settle(0)
  const proposal = document.querySelector<HTMLElement>('[data-testid="pick-order-proposal"]')!
  assert.equal(proposal.querySelectorAll('li').length, 5)
  const added = [...proposal.querySelectorAll('li')].filter((li) => /沒提到|Not mentioned/.test(li.textContent ?? ''))
  assert.equal(added.length, 3)
  assert.ok(proposal.querySelector('.pick-order-added'))
  assert.doesNotMatch(proposal.textContent ?? '', /套用後會移除|Applying removes/)
  await click(testid('pick-order-apply')!)
  await settle(0)

  await typeInto('排隊少的先')
  await click(testid('pick-order-convert')!)
  await settle(0)
  const next = document.querySelector<HTMLElement>('[data-testid="pick-order-proposal"]')!
  assert.match(next.textContent ?? '', /套用後會移除：near_reset|Applying removes: near_reset/)
})

test('a disabled answer keeps the message, leaves the input open, and a retry after switching on works', async () => {
  await openPanel()
  await typeInto('快重置的先用')
  setCompilerEnabled(false)
  await click(testid('pick-order-convert')!)
  await settle(0)
  assert.match(text(), /文字轉順序目前沒有開|Text-to-order conversion is off/)
  assert.equal(input()!.disabled, false)
  setCompilerEnabled(true)
  await click(testid('pick-order-convert')!)
  await settle(0)
  assert.ok(document.querySelector('[data-testid="pick-order-proposal"]'))
})

test('an answer that arrives after the text changed is ignored', async () => {
  await openPanel()
  await typeInto('快重置')
  const release = holdProposals()
  await click(testid('pick-order-convert')!)
  await settle(0)
  assert.equal(testid('pick-order-convert')!.disabled, true)
  await typeInto('排隊少的先')
  release()
  await settle(0)
  assert.equal(document.querySelector('[data-testid="pick-order-proposal"]'), null)
  assert.equal(testid('pick-order-convert')!.disabled, false)
  assert.deepEqual(listed(), defaultRows)
})

test('a daemon without the propose route hides the box with a plain message and keeps the cards', async () => {
  setProposeRoute(false)
  await openPanel()
  await typeInto('快重置的先用')
  await click(testid('pick-order-convert')!)
  await settle(0)
  assert.notEqual(testid('pick-order-no-route'), null)
  assert.equal(input(), null)
  assert.notEqual(document.querySelector('.pick-cards'), null)
  assert.deepEqual(listed(), defaultRows)
})

test('with the text conversion switched off, the box says so and cannot send', async () => {
  setCompilerEnabled(false)
  await openPanel()
  assert.equal(input()!.disabled, true)
  assert.equal(testid('pick-order-convert')!.disabled, true)
  assert.match(text(), /文字轉順序目前沒有開|Text-to-order conversion is off/)
})
