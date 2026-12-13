import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { click, mount, settle, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import type { Bot, Project } from '../api/types'
import { BotSwitcher } from './BotSwitcher'

afterEach(async () => {
  await unmountAll()
})
before(setupDom)
after(() => {
  resetStoreForTest()
  teardownDom()
})

function seed() {
  resetStoreForTest()
  useStore.setState({
    projects: [
      { id: 'P1', label: 'P1', path: '/p1', host: 'mac_builder' } as Project,
      { id: 'P2', label: 'P2', path: '/p2', host: 'mac_builder' } as Project,
    ],
    bots: [
      { id: 'b1', name: 'b1', project_id: 'P1', kind: 'claude', identity: null } as Bot,
      { id: 'b2', name: 'b2', project_id: 'P1', kind: 'codex', identity: null } as Bot,
      { id: 'b3', name: 'b3', project_id: 'P1', kind: 'claude', identity: 'acct3' } as Bot,
      { id: 'c1', name: 'c1', project_id: 'P2', kind: 'claude', identity: null } as Bot,
    ],
    projectOrder: ['P2', 'P1'],
    botOrder: { P1: ['b2', 'b1', 'b3'] },
  })
}

async function openMenu() {
  await mount(<BotSwitcher botId="b1" name="b1" />)
  await click(document.querySelector<HTMLButtonElement>('.bot-switcher-btn')!)
  await settle(20)
}

test('選單照側欄的專案順序', async () => {
  seed()
  await openMenu()
  const projects = [...document.querySelectorAll('.bot-switcher-project')].map((el) => el.textContent ?? '')
  assert.equal(projects.length, 2)
  assert.ok(projects[0].includes('P2'), `第一個專案要是 P2，實際：${projects.join(' | ')}`)
  assert.ok(projects[1].includes('P1'), `第二個專案要是 P1，實際：${projects.join(' | ')}`)
})

test('專案內照拖曳後的 bot 順序', async () => {
  seed()
  await openMenu()
  const groups = [...document.querySelectorAll<HTMLElement>('.bot-switcher-group')]
  const p1 = groups.find((g) => g.getAttribute('aria-label') === 'P1')!
  const names = [...p1.querySelectorAll('.bot-switcher-name')].map((el) => el.textContent)
  assert.deepEqual(names, ['b2', 'b1', 'b3'], '照 botOrder')
})
