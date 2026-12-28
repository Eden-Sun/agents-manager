import test, { after, afterEach, before, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { click, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { EnvShell } from './EnvShell'
import { clearRememberedTab, rememberTab } from '../lib/envTabs'

afterEach(unmountAll)
before(setupDom)
after(teardownDom)

beforeEach(() => {
  clearRememberedTab()
})

test('十二個分頁都在 DOM 裡，預設選中主機，其餘 11 個面板帶 hidden', async () => {
  const root = await mount(<EnvShell />)
  const tabs = [...root.querySelectorAll<HTMLButtonElement>('.env-nav[role="tablist"] button[role="tab"]')]
  assert.equal(tabs.length, 12)
  assert.deepEqual(
    tabs.map((t) => t.querySelector('.env-nav-label')?.textContent),
    ['環境準備', '主機', '更新檢查', '身份', '挑人規則', 'Jev 建議', '語音與翻譯', 'Claude API', 'OpenAI API', 'Gemini API', 'Meta API', '顯示'],
  )

  const selected = tabs.find((t) => t.getAttribute('aria-selected') === 'true')
  assert.ok(selected)
  assert.equal(selected.querySelector('.env-nav-label')?.textContent, '主機')

  const panels = [...root.querySelectorAll<HTMLElement>('.env-main > [role="tabpanel"]')]
  assert.equal(panels.length, 12)
  const visiblePanels = panels.filter((p) => !p.hidden)
  assert.equal(visiblePanels.length, 1)
  assert.equal(visiblePanels[0]!.id, 'env-panel-hosts')

  const hiddenPanels = panels.filter((p) => p.hidden)
  assert.equal(hiddenPanels.length, 11)
})

test('點擊切換分頁：更新 aria-selected 與 hidden，記住切換狀態', async () => {
  const root = await mount(<EnvShell />)
  const claudeTab = root.querySelector<HTMLButtonElement>('#env-tab-claude-api')
  assert.ok(claudeTab)

  await click(claudeTab)

  assert.equal(claudeTab.getAttribute('aria-selected'), 'true')
  const claudePanel = root.querySelector<HTMLElement>('#env-panel-claude-api')
  assert.ok(claudePanel && !claudePanel.hidden)

  const hostsPanel = root.querySelector<HTMLElement>('#env-panel-hosts')
  assert.ok(hostsPanel?.hidden)
})

test('記住上次停的分頁：若 session 已有記憶，初次打開直接停在該分頁', async () => {
  rememberTab('display')
  const root = await mount(<EnvShell />)

  const displayTab = root.querySelector<HTMLButtonElement>('#env-tab-display')
  assert.ok(displayTab)
  assert.equal(displayTab.getAttribute('aria-selected'), 'true')

  const displayPanel = root.querySelector<HTMLElement>('#env-panel-display')
  assert.ok(displayPanel && !displayPanel.hidden)
})
