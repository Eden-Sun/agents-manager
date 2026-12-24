import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { click, fakeApi, mount, settle, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import type { Bot } from '../api/types'
import { BotSettingsPanel } from './BotSettingsPanel'
import { Sidebar } from './Sidebar'
import { UnreadChip } from './UnreadChip'

before(setupDom)
afterEach(unmountAll)
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const mk = (id: string, name: string, primary = false) =>
  ({
    id, name, project_id: 'p1', kind: 'claude', model: 'opus', effort: 'medium', fast: false, identity: null, persona: null,
    live_apply_deferred: false, needs_restart: false, managed_by: 'user', manager_use: true, primary, primary_position: 0,
    parent_bot_id: null, args: [], env: {}, autostart: false, inject_hooks: true, auto_approve: false, cwd: null,
  }) as unknown as Bot

function SettingsPanel() {
  const open = useStore((s) => s.settingsBotId === 'b1')
  return open ? <BotSettingsPanel botId="b1" /> : null
}

const text = () => document.body.textContent ?? ''
const buttonByText = (label: string) =>
  [...document.querySelectorAll<HTMLButtonElement>('button')].find((b) => b.textContent?.trim().startsWith(label))!

function setup(bots: Bot[]) {
  fakeApi()
  useStore.setState({
    projects: [{ id: 'p1', label: 'proj-p1', path: '/p1', host: 'local' }],
    bots, hosts: [], identities: [], runs: {}, busy: {}, botOrder: {}, projectOrder: [], botUnread: {}, hiddenBotIds: [],
    connected: true, defaultConnected: true, socket: 'open', selectedProjectId: null, supervisorProjectId: null,
    sidePanes: {}, unownedPanes: [], selectedBotId: 'b1', settingsBotId: 'b1', refreshState: async () => {},
  } as never)
}

test('有未儲存變更時點側邊欄別的 bot 列：先彈「放棄未儲存的變更？」、不換 bot', async () => {
  setup([mk('b1', 'one'), mk('b2', 'two')])
  await mount(<><Sidebar /><SettingsPanel /></>)
  await settle()
  await click(buttonByText('High'))
  await click(document.querySelector<HTMLElement>('.bot-row[data-bot-id="b2"]')!)
  await until(() => text().includes('放棄未儲存的變更？'), '確認框出現')
  assert.equal(useStore.getState().selectedBotId, 'b1', '沒有換 bot')
  assert.equal(useStore.getState().settingsBotId, 'b1', '設定卡還在')
})

test('沒有未儲存變更：點側邊欄別的 bot 列照常換 bot', async () => {
  setup([mk('b1', 'one'), mk('b2', 'two')])
  await mount(<><Sidebar /><SettingsPanel /></>)
  await settle()
  await click(document.querySelector<HTMLElement>('.bot-row[data-bot-id="b2"]')!)
  assert.equal(useStore.getState().selectedBotId, 'b2')
  assert.ok(!text().includes('放棄未儲存的變更？'))
})

test('有未儲存變更時點主力晶片別的 bot：先彈「放棄未儲存的變更？」、不換 bot', async () => {
  setup([mk('b1', 'one'), mk('b2', 'two', true)])
  await mount(<><UnreadChip /><SettingsPanel /></>)
  await settle()
  await click(buttonByText('High'))
  await click(document.querySelector<HTMLElement>('.unread-chip[data-bot-id="b2"]')!)
  await until(() => text().includes('放棄未儲存的變更？'), '確認框出現')
  assert.equal(useStore.getState().selectedBotId, 'b1', '沒有換 bot')
  assert.equal(useStore.getState().settingsBotId, 'b1', '設定卡還在')
})
