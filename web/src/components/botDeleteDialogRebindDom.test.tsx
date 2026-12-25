import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, mockApi, mount, settle, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import type { Bot } from '../api/types'
import { BotDeleteDialog } from './BotDeleteDialog'

before(setupDom)
afterEach(async () => {
  await unmountAll()
})
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const mk = (id: string, name: string) =>
  ({ id, name, project_id: 'p1', kind: 'claude', role: 'executor', managed_by: 'user', parent_bot_id: null, share_profile: null }) as unknown as Bot

function backend(deleteFails: boolean) {
  return mockApi({
    async request(method, path) {
      if (method === 'GET' && path === '/projects/p1/schedules') {
        return { schedules: [{ id: 's1', bot_id: 'b1', project_id: 'p1', name: 'nightly', open: null }] }
      }
      if (method === 'DELETE' && path === '/bots/b1') {
        if (deleteFails) throw { status: 500, body: { error: 'boom' } }
        return null
      }
      return {}
    },
    async upload() {
      return {}
    },
  })
}

async function confirmWithTarget() {
  useStore.setState({ bots: [mk('b1', 'wrk-1'), mk('b2', 'wrk-2')], projects: [], runs: {}, busy: {}, refreshState: async () => {} })
  await mount(<BotDeleteDialog botId="b1" open onClose={() => {}} />)
  await until(() => document.querySelector('select') !== null, 'rebind select')
  const select = document.querySelector('select') as HTMLSelectElement
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'value')!.set!.call(select, 'b2')
    select.dispatchEvent(new Event('change', { bubbles: true }))
  })
  const confirm = [...document.querySelectorAll<HTMLButtonElement>('[role="alertdialog"] button')].find((b) => b.textContent?.trim() === '刪除')!
  await click(confirm)
}

const rebinds = (reqs: { method: string; path: string }[]) => reqs.filter((r) => r.method === 'POST' && r.path.endsWith('/schedules/rebind'))
const deletes = (reqs: { method: string; path: string }[]) => reqs.filter((r) => r.method === 'DELETE' && r.path.endsWith('/bots/b1'))

test('a failed delete leaves the schedules on the bot', async () => {
  const reqs = backend(true)
  await confirmWithTarget()
  await until(() => deletes(reqs).length === 1, 'delete request')
  await settle(20)
  assert.equal(rebinds(reqs).length, 0)
})

test('a successful delete moves the schedules to the chosen bot', async () => {
  const reqs = backend(false)
  await confirmWithTarget()
  await until(() => rebinds(reqs).length === 1, 'rebind request')
  assert.equal(deletes(reqs).length, 1)
  assert.deepEqual((rebinds(reqs)[0] as { body?: unknown }).body, { schedule_ids: ['s1'], bot_id: 'b2' })
})
