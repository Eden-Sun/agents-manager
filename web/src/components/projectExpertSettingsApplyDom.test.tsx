import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, mount, settle, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import type { Bot, Project } from '../api/types'
import { ProjectExpertSettings } from './ProjectExpertSettings'

afterEach(unmountAll)
before(setupDom)
after(() => {
  resetStoreForTest()
  teardownDom()
})

const project = { id: 'p1', label: 'p', path: '/p', host: 'local', mode: 'parent_child' } as unknown as Project
const bot = { id: 'b1', name: 'lead', project_id: 'p1', kind: 'claude', identity: null, managed_by: 'user', role: null } as unknown as Bot
const radio = (label: string) => [...document.querySelectorAll<HTMLButtonElement>('[role=radio]')].find((b) => b.textContent?.trim() === label)!
const applyBtn = () => [...document.querySelectorAll<HTMLButtonElement>('button')].find((b) => b.textContent?.trim() === '套用')

test('套用模式失敗：保留使用者選的模式與管理者，「套用」還在可以再按', async () => {
  let patches = 0
  globalThis.fetch = (async (input: string, init?: { method?: string }) => {
    if (init?.method === 'PATCH' && String(input).endsWith('/projects/p1')) {
      patches += 1
      return new Response(JSON.stringify({ error: 'boom' }), { status: 500 })
    }
    return new Response('{}', { status: 200 })
  }) as unknown as typeof fetch
  useStore.setState({ projects: [project], bots: [bot] } as never)
  await mount(<ProjectExpertSettings projectId="p1" />)
  await click(radio('專家模式'))
  const select = document.querySelector<HTMLSelectElement>('.project-expert-settings-actions select')!
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'value')!.set!.call(select, 'b1')
    select.dispatchEvent(new Event('change', { bubbles: true }))
  })
  await click(applyBtn()!)
  await until(() => patches === 1, '送出 PATCH')
  await settle(50)
  assert.equal(radio('專家模式').getAttribute('aria-checked'), 'true')
  assert.equal(document.querySelector<HTMLSelectElement>('.project-expert-settings-actions select')?.value, 'b1')
  assert.ok(applyBtn(), '「套用」還在')
})
