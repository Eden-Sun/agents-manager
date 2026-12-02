import test, { after, afterEach, before, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { act, mockApi, mount, setupDom, teardownDom, unmountAll, fakeWebSocket } from '../testing/domHarness'
import { virtualTime } from '../testing/virtualTime'
import { sharedMock, virtualMockTime } from '../testing/sharedMock'
import { resetStoreForTest, useStore } from '../store/store'
import { HostShellPanel } from './HostShellPanel'

virtualMockTime()
const opened: string[] = []
afterEach(async () => {
  await unmountAll()
  for (const pane of opened.splice(0)) await mock.request('DELETE', `/hosts/local/shells/${encodeURIComponent(pane)}?confirm=true`).catch(() => {})
})
before(setupDom)
after(() => {
  resetStoreForTest()
  teardownDom()
})
beforeEach(() => {
  fakeWebSocket()
  localStorage.removeItem('am.shellKeySyncOff')
  localStorage.removeItem('am.shellKeySyncOn')
})

const mock = sharedMock

const setVisibility = (v: string) => Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => v })
const showPage = () =>
  act(async () => {
    setVisibility('visible')
    document.dispatchEvent(new Event('visibilitychange'))
  })
afterEach(() => {
  delete (document as unknown as { visibilityState?: string }).visibilityState
})

async function openShell() {
  const requests = mockApi(mock)
  await useStore.getState().refreshState()
  const shell = (await mock.request('POST', '/hosts/local/shells', {})) as { pane_id: string; cwd: string }
  opened.push(shell.pane_id)
  const reads = () => requests.filter((r) => r.method === 'GET' && r.path.includes('/terminal')).length
  return { shell, reads }
}

test('分頁在背景時不輪詢快照，回前景立刻補讀', async () => {
  const { shell, reads } = await openShell()
  await import('./HostShellXterm')
  const vt = virtualTime()
  try {
    await mount(<HostShellPanel host="local" paneId={shell.pane_id} cwd={shell.cwd} embedded />)
    await vt.waitFor(() => reads() >= 2, '終端掛上後開始輪詢')

    setVisibility('hidden')
    const n0 = reads()
    await vt.tick(2500)
    assert.equal(reads(), n0, '背景不該再讀快照')

    await showPage()
    assert.equal(reads(), n0 + 1, '回前景要立刻補讀一次')
  } finally {
    vt.restore()
  }
})

test('快照模式：回前景時前一趟還沒回來，等它回來就補讀，不等下一個輪詢間隔', async () => {
  const { shell, reads } = await openShell()
  localStorage.setItem('am.shellKeySyncOff', JSON.stringify([`local/${shell.pane_id}`]))
  const answer = globalThis.fetch
  let release = () => {}
  const held = new Promise<void>((resolve) => (release = resolve))
  globalThis.fetch = (async (...args: Parameters<typeof fetch>) => {
    const res = await answer(...args)
    if (String(args[0]).includes('/terminal') && reads() === 1) await held
    return res
  }) as typeof fetch
  const vt = virtualTime()
  try {
    await mount(<HostShellPanel host="local" paneId={shell.pane_id} cwd={shell.cwd} embedded />)
    assert.equal(reads(), 1)

    setVisibility('hidden')
    await vt.tick(2500)
    await showPage()
    assert.equal(reads(), 1, '前一趟還在路上，不同時讀兩趟')

    release()
    for (let i = 0; i < 20 && reads() < 2; i++) await vt.tick(0)
    assert.equal(reads(), 2, '前一趟回來後立刻補讀')
  } finally {
    vt.restore()
  }
})
