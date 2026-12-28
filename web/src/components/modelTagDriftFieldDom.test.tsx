import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { fakeApi, mount, settle, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { useStore } from '../store/store'
import { Sidebar } from './Sidebar'

before(setupDom)
afterEach(unmountAll)
after(teardownDom)

const bot = (id: string, over: Record<string, unknown> = {}) => ({
  id, name: `bot-${id}`, project_id: 'p1', kind: 'codex', identity: null, model: 'gpt-6.1-sol', effort: 'medium', fast: false, args: [], env: {},
  autostart: false, inject_hooks: true, auto_approve: false, managed_by: 'user', parent_bot_id: null, primary: false, primary_position: 0, cwd: null,
  ...over,
})
const run = (id: string, over: Record<string, unknown> = {}) => ({
  id: `r-${id}`, bot_id: id, state: 'running', agent_status: 'idle', pane_id: `w1:${id}`, started_at: '2026-10-22T00:00:00Z',
  agent_status_since: '2026-10-22T00:00:00Z', runtime_model: 'gpt-6.1-sol', runtime_effort: 'medium', runtime_fast: false, runtime_identity: '', ...over,
})

async function render(bots: unknown[], runs: Record<string, unknown>) {
  fakeApi(() => undefined)
  useStore.setState({
    projects: [{ id: 'p1', label: 'proj-p1', path: '/p1', host: 'local' }],
    bots, identities: [], runs, botOrder: {}, projectOrder: [], botUnread: {}, connected: true, defaultConnected: true, socket: 'open',
    selectedBotId: null, selectedProjectId: null, sidePanes: {}, unownedPanes: [],
  } as never)
  await mount(<Sidebar />)
  await settle()
}
const stale = (id: string) => document.querySelector<HTMLElement>(`.bot-row[data-bot-id="${id}"] .model-tag-stale`)

test('只有強度不同：⟳ 後面寫「強度」，不是只有符號', async () => {
  await render([bot('e')], { e: run('e', { runtime_effort: 'default' }) })
  assert.equal(stale('e')?.textContent, '⟳強度')
  assert.equal(stale('e')?.getAttribute('aria-label'), '需重啟才生效：強度')
  assert.ok(document.querySelector('.model-tag.stale')!.getAttribute('title')!.startsWith('需重啟才生效：強度\n'))
})

test('只有 fast 不同：寫 fast；沒有落差：不畫 ⟳', async () => {
  await render([bot('f'), bot('ok')], { f: run('f', { runtime_fast: true }), ok: run('ok') })
  assert.equal(stale('f')?.textContent, '⟳fast')
  assert.equal(stale('ok'), null)
})

test('多欄不同：窄列每欄一個字，完整欄位在 aria-label', async () => {
  await render([bot('m')], { m: run('m', { runtime_model: 'gpt-6.1-luna', runtime_effort: 'high', runtime_fast: true }) })
  assert.equal(stale('m')?.textContent, '⟳模/強/fast')
  assert.equal(stale('m')?.getAttribute('aria-label'), '需重啟才生效：模型/強度/fast')
})

test('已停止的 bot 不套用上一輪殘留的 status model_name／effort，執行中才升級顯示版本', async () => {
  await render(
    [
      bot('stopped', { kind: 'claude', model: 'opus', effort: 'high' }),
      bot('live', { kind: 'claude', model: 'opus', effort: 'medium' }),
    ],
    {
      stopped: run('stopped', {
        state: 'stopped',
        runtime_model: 'claude-opus-5-5',
        runtime_effort: 'low',
        status: { model_name: 'claude-opus-5-5', effort: 'low', thinking: true },
      }),
      live: run('live', {
        state: 'running',
        runtime_model: 'opus',
        runtime_effort: 'medium',
        status: { model_name: 'claude-opus-5-6', effort: 'medium' },
      }),
    },
  )
  const tagOf = (id: string) => document.querySelector<HTMLElement>(`.bot-row[data-bot-id="${id}"] .model-tag`)
  assert.equal(tagOf('stopped')?.querySelector('.model-tag-main')?.textContent, 'opuHigh')
  assert.doesNotMatch(tagOf('stopped')?.getAttribute('title') ?? '', /5\.5|thinking/)
  assert.equal(tagOf('live')?.querySelector('.model-tag-main')?.textContent, 'opu-5.6Medium')
})

test('啟動中帶上一輪殘留 status：不把舊 effort 配新模型，顯示設定配對', async () => {
  await render(
    [bot('s', { kind: 'claude', model: 'fable', effort: 'low' })],
    {
      s: run('s', {
        state: 'starting',
        runtime_model: null,
        runtime_effort: null,
        runtime_fast: null,
        status: { model_name: 'claude-opus-4-8', effort: 'medium', thinking: true },
      }),
    },
  )
  const tag = document.querySelector<HTMLElement>('.bot-row[data-bot-id="s"] .model-tag')!
  assert.equal(tag.querySelector('.model-tag-main')?.textContent, 'fabLow', '模型與強度都來自設定那一邊')
  assert.doesNotMatch(tag.getAttribute('title') ?? '', /thinking|opus/i, '殘留 status 的模型與 thinking 都不混進來')
  assert.equal(document.querySelectorAll('.bot-row[data-bot-id="s"] .model-tag-stale').length, 0, 'runtime 還沒回報就不畫待重啟標示')
})
