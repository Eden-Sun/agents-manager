import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { click, mockApi, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import type { Bot, Project } from '../api/types'
import { BotRowMenu } from './BotRowMenu'

before(setupDom)
afterEach(async () => {
  await unmountAll()
})
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const project = (over: Partial<Project> = {}) =>
  ({ id: 'p1', label: 'proj', path: '/p1', host: 'local', mode: 'expert', workspace_id: null, github: null, created_at: '', deputy: null, ...over }) as unknown as Project
const bot = (id: string, role: Bot['role'], over: Partial<Bot> = {}) =>
  ({
    id, name: id, project_id: 'p1', kind: 'codex', role, model: null, effort: null, fast: false, identity: null, persona: null,
    args: [], env: {}, autostart: false, inject_hooks: true, auto_approve: false, managed_by: 'user', parent_bot_id: null,
    primary: false, primary_position: 0, needs_restart: false, cwd: null, share_profile: null, share_enabled: false,
    agent_name: null, manager_use: true, created_at: '', ...over,
  }) as unknown as Bot

function seed(p: Project) {
  const reqs = mockApi({
    async request() {
      return {}
    },
    async upload() {
      return {}
    },
  })
  const notices: string[] = []
  useStore.setState({
    projects: [p],
    bots: [bot('mgr', 'manager'), bot('adv', 'advisor'), bot('spc', 'specialist'), bot('spc2', 'specialist'), bot('exe', 'executor')],
    runs: {},
    busy: {},
    refreshState: async () => {},
    notify: (_kind: string, text: string) => notices.push(text),
  } as never)
  return { reqs, notices }
}

async function openMenu(id: string) {
  await mount(<BotRowMenu botId={id} />)
  await click(document.querySelector<HTMLButtonElement>(`button[aria-label="${id} 的操作"]`)!)
}
const item = (label: string) =>
  [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((b) => b.textContent?.trim() === label)
const patches = (reqs: { method: string; path: string; body: unknown }[]) =>
  reqs.filter((r) => r.method === 'PATCH' && r.path.endsWith('/projects/p1')).map((r) => r.body)

test('專家的「⋯」有「設為副管理者」；點一下就送 PATCH，門檻用預設 180 秒', async () => {
  const { reqs, notices } = seed(project())
  await openMenu('spc')
  const btn = item('設為副管理者')!
  assert.ok(btn, '有選項')
  assert.equal(item('取消副管理者'), undefined)
  assert.match(btn.title, /代收排隊中的請求/)
  await click(btn)
  await until(() => patches(reqs).length === 1, 'deputy patch')
  assert.deepEqual(patches(reqs), [{ deputy: { bot_id: 'spc', after_sec: 180 } }])
  assert.equal(document.querySelector('[role="alertdialog"]'), null, '不另開確認框')
  await until(() => notices.length === 1, 'notice')
  assert.match(notices[0], /spc 已設為副管理者/)
})

test('已有別的副管理者：提示會取代誰，並沿用存的門檻', async () => {
  const { reqs } = seed(project({ deputy: { bot_id: 'adv', after_sec: 90 } }))
  await openMenu('spc')
  const btn = item('設為副管理者')!
  assert.match(btn.title, /會取代目前的 adv/)
  await click(btn)
  await until(() => patches(reqs).length === 1, 'deputy patch')
  assert.deepEqual(patches(reqs), [{ deputy: { bot_id: 'spc', after_sec: 90 } }])
})

test('自己已是副管理者：改顯示「取消副管理者」，送 deputy=null', async () => {
  const { reqs, notices } = seed(project({ deputy: { bot_id: 'spc', after_sec: 90 } }))
  await openMenu('spc')
  assert.equal(item('設為副管理者'), undefined)
  await click(item('取消副管理者')!)
  await until(() => patches(reqs).length === 1, 'deputy patch')
  assert.deepEqual(patches(reqs), [{ deputy: null }])
  await until(() => notices.length === 1, 'notice')
  assert.match(notices[0], /spc 不再是副管理者/)
})

for (const id of ['mgr', 'adv', 'exe']) {
  test(`${id} 的「⋯」沒有副管理者選項`, async () => {
    seed(project({ deputy: { bot_id: 'adv', after_sec: 90 } }))
    await openMenu(id)
    assert.ok(item('設定…'), '選單有打開')
    assert.equal(item('設為副管理者'), undefined)
    assert.equal(item('取消副管理者'), undefined)
  })
}

test('非專家模式的專案：專家角色也沒有這個選項', async () => {
  seed(project({ mode: 'parent_child' }))
  await openMenu('spc')
  assert.ok(item('設定…'), '選單有打開')
  assert.equal(item('設為副管理者'), undefined)
})
