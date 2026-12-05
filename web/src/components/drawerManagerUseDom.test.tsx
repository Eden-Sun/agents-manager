import test, { after, afterEach, before, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { useState } from 'react'
import { click, fakeApi, mount, settle, setupDom, teardownDom, unmountAll, type FakeRequest } from '../testing/domHarness'
import { useStore } from '../store/store'
import { drawerShouldClose } from '../lib/drawerNav'
import type { Bot, Project } from '../api/types'
import { Sidebar } from './Sidebar'

afterEach(unmountAll)
before(setupDom)
after(teardownDom)

const project: Project = { id: 'p1', label: 'proj', path: '/p1', host: 'local', mode: 'expert', workspace_id: null, github: null, created_at: '' } as unknown as Project

const bot = (id: string, over: Partial<Bot> = {}): Bot =>
  ({
    id, name: `bot-${id}`, project_id: 'p1', kind: 'claude', identity: null, model: 'haiku', effort: null,
    args: [], env: {}, autostart: false, inject_hooks: true, auto_approve: false, managed_by: 'user',
    parent_bot_id: null, primary: false, primary_position: 0, cwd: null,
    role: 'executor', manager_use: true, track: null, runtime_override: null, cluster: null, ...over,
  }) as unknown as Bot

let requests: FakeRequest[] = []

beforeEach(() => {
  try { window.localStorage.clear() } catch {  }
  requests = fakeApi((req) => (req.method === 'PATCH' ? { needs_restart: false } : undefined))
  useStore.setState({
    projects: [project],
    bots: [bot('m', { role: 'manager' }), bot('a', { role: 'advisor' }), bot('x1', { cluster: 'haiku' }), bot('x2', { cluster: 'haiku' })],
    runs: {},
    selectedProjectId: 'p1',
    selectedBotId: 'm',
    busy: {},
  } as never)
})

function Shell() {
  const [open, setOpen] = useState(true)
  return (
    <aside className={`sidebar${open ? ' open' : ''}`} data-open={open ? '1' : '0'} onClickCapture={(e) => { if (open && drawerShouldClose(e.target)) setOpen(false) }}>
      <Sidebar />
    </aside>
  )
}
const isOpen = () => document.querySelector('aside.sidebar')!.getAttribute('data-open') === '1'
const rowOf = (id: string) => document.querySelector<HTMLElement>(`.bot-row[data-bot-id="${id}"]`)!

test('點成員列 ⋯ 的停派：抽屜不收、選取不變、PATCH manager_use=false', async () => {
  await mount(<Shell />)
  await settle()
  await click(rowOf('a').querySelector<HTMLButtonElement>('.head-menu-btn')!)
  await settle()
  await click([...document.querySelectorAll<HTMLButtonElement>('.head-menu-item')].find((b) => b.textContent === '停派')!)
  await settle()
  assert.equal(isOpen(), true, '抽屜仍開著')
  assert.notEqual(useStore.getState().selectedBotId, 'a', '沒選到該 bot')
  const patches = requests.filter((r) => r.method === 'PATCH' && (r.body as { manager_use?: boolean }).manager_use === false)
  assert.equal(patches.length, 1)
})

test('群集列的整組選單：不收抽屜', async () => {
  await mount(<Shell />)
  await settle()
  const box = document.querySelector<HTMLButtonElement>('.bot-cluster-row .bot-cluster-menu')!
  assert.ok(box)
  await click(box)
  await settle()
  assert.equal(isOpen(), true)
  assert.equal(useStore.getState().selectedBotId, 'm')
})

test('群集標題列（含空白處）與展開鈕：不收抽屜', async () => {
  await mount(<Shell />)
  await settle()
  const row = document.querySelector<HTMLElement>('.bot-cluster-row')!
  await click(row)
  await settle()
  assert.equal(isOpen(), true, '點空白處不收')
  await click(row.querySelector<HTMLButtonElement>('.bot-cluster-main')!)
  await settle()
  assert.equal(isOpen(), true, '點展開鈕不收')
  assert.equal(document.querySelector('.bot-cluster-main')!.getAttribute('aria-expanded'), 'true')
  assert.equal(useStore.getState().selectedBotId, 'm')
})

test('群集展開後點成員列：選取並收抽屜', async () => {
  await mount(<Shell />)
  await settle()
  await click(document.querySelector<HTMLButtonElement>('.bot-cluster-main')!)
  await settle()
  await click(rowOf('x1'))
  await settle()
  assert.equal(isOpen(), false)
  assert.equal(useStore.getState().selectedBotId, 'x1')
})

test('已停派折疊列：不收抽屜', async () => {
  useStore.setState({
    bots: [bot('m', { role: 'manager' }), bot('x1', { cluster: 'haiku' }), bot('x2', { cluster: 'haiku' }), bot('y1', { cluster: 'sonnet', manager_use: false }), bot('y2', { cluster: 'sonnet', manager_use: false })],
  } as never)
  await mount(<Shell />)
  await settle()
  await click(document.querySelector<HTMLButtonElement>('.bot-cluster-paused-fold')!)
  await settle()
  assert.equal(isOpen(), true)
  assert.equal(document.querySelector('.bot-cluster-paused-fold')!.getAttribute('aria-expanded'), 'true')
})

test('對照：點 bot 列本身仍然收抽屜並選取', async () => {
  await mount(<Shell />)
  await settle()
  await click(rowOf('a'))
  await settle()
  assert.equal(isOpen(), false)
  assert.equal(useStore.getState().selectedBotId, 'a')
})
