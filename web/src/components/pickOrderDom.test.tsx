import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act } from 'react'
import { click, mount, setupDom, settle, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest } from '../store/store'
import { rawTransport, installMockTransport } from '../api/index'
import { resetMockExecutorRules, setOrderSaveFails } from '../api/mockExecutorRules'
import { PickRulesPanel } from './PickRulesPanel'

const original = rawTransport

before(() => {
  setupDom()
  installMockTransport({ mock: true } as Parameters<typeof installMockTransport>[0])
})
afterEach(async () => {
  await unmountAll()
  setOrderSaveFails(false)
  resetMockExecutorRules()
})
after(() => {
  installMockTransport(original as Parameters<typeof installMockTransport>[0])
  resetStoreForTest()
  teardownDom()
})

const listed = () => [...document.querySelectorAll<HTMLElement>('.pick-order-row')].map((li) => li.dataset.testid?.replace('pick-order-', '') ?? '')
const testid = (id: string) => document.querySelector<HTMLButtonElement>(`[data-testid="${id}"]`)

async function openPanel() {
  await mount(<PickRulesPanel />)
  await settle(0)
  assert.deepEqual(listed(), ['use', 'state', 'quota_pace', 'prefer_model'])
}

test('moving, adding, removing and resetting the order saves and re-reads it', async () => {
  await openPanel()
  await click(testid('pick-order-down-use')!)
  await settle(0)
  assert.deepEqual(listed(), ['state', 'use', 'quota_pace', 'prefer_model'])
  const select = testid('pick-order-add') as unknown as HTMLSelectElement
  await act(async () => {
    select.value = 'near_reset'
    select.dispatchEvent(new Event('change', { bubbles: true }))
  })
  await settle(0)
  assert.deepEqual(listed(), ['state', 'use', 'quota_pace', 'prefer_model', 'near_reset'])
  await click(testid('pick-order-remove-near_reset')!)
  await settle(0)
  assert.deepEqual(listed(), ['state', 'use', 'quota_pace', 'prefer_model'])
  await click(testid('pick-order-reset')!)
  await settle(0)
  assert.deepEqual(listed(), ['use', 'state', 'quota_pace', 'prefer_model'])
})

test('remove is offered only for near_reset and queue, and a failed save keeps the old order', async () => {
  await openPanel()
  assert.equal(testid('pick-order-remove-use'), null)
  assert.equal(testid('pick-order-remove-prefer_model'), null)
  setOrderSaveFails(true)
  await click(testid('pick-order-up-prefer_model')!)
  await settle(0)
  const alert = document.querySelector<HTMLElement>('.pick-order [role="alert"]')
  assert.match(alert?.textContent ?? '', /儲存失敗/)
  assert.deepEqual(listed(), ['use', 'state', 'quota_pace', 'prefer_model'])
})
