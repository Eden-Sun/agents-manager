import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { rawTransport } from '../api'
import { ApiError } from '../api/types'
import { useStore } from '../store/store'
import { ProjectDeletedBots } from './ProjectDeletedBots'

before(setupDom)
afterEach(unmountAll)
after(teardownDom)

const settle = () => act(async () => { await new Promise((r) => setTimeout(r, 20)) })

test('ProjectDeletedBots：列出已刪除的 bot，按還原打 restore 後重新載入', async () => {
  const orig = rawTransport.request.bind(rawTransport)
  const calls: string[] = []
  let deleted = [{ id: 'b1', name: '月報產生', kind: 'claude', model: 'opus', deleted_at: '2026-11-27T02:00:00Z' }]
  rawTransport.request = (async (method: string, path: string) => {
    calls.push(`${method} ${path}`)
    if (path === '/projects/p-1/deleted-bots') return { bots: deleted }
    if (path === '/bots/b1/restore') { deleted = []; return { bot_id: 'b1' } }
    return { projects: [], bots: [], runs: [] }
  }) as typeof rawTransport.request
  try {
    await mount(<ProjectDeletedBots projectId="p-1" />)
    await settle()
    const row = document.querySelector('.project-deleted-bot')!
    assert.match(row.textContent!, /月報產生/)
    assert.match(row.textContent!, /claude · opus/)
    const btn = row.querySelector('button')!
    await act(async () => { btn.click(); await new Promise((r) => setTimeout(r, 20)) })
    assert.ok(calls.includes('POST /bots/b1/restore'))
    assert.ok(!calls.some((c) => c.includes('/start')), '還原不自動啟動')
    assert.equal(document.querySelectorAll('.project-deleted-bot').length, 0)
    assert.match(document.body.textContent!, /沒有已刪除的 bot/)
  } finally {
    rawTransport.request = orig
  }
})

test('ProjectDeletedBots：同名衝突照 daemon 409 訊息提示，列表保留', async () => {
  const orig = rawTransport.request.bind(rawTransport)
  const notes: string[] = []
  const origNotify = useStore.getState().notify
  useStore.setState({ notify: ((_kind: string, msg: string) => { notes.push(msg) }) as typeof origNotify })
  rawTransport.request = (async (_method: string, path: string) => {
    if (path === '/projects/p-1/deleted-bots') return { bots: [{ id: 'b1', name: 'dup', kind: 'codex', model: null, deleted_at: '2026-11-27T02:00:00Z' }] }
    if (path === '/bots/b1/restore') throw new ApiError(409, { reason: 'bot name already in use in this project', name: 'dup' }, 'conflict')
    return {}
  }) as typeof rawTransport.request
  try {
    await mount(<ProjectDeletedBots projectId="p-1" />)
    await settle()
    await act(async () => { document.querySelector<HTMLButtonElement>('.project-deleted-bot button')!.click(); await new Promise((r) => setTimeout(r, 20)) })
    assert.ok(notes.some((n) => n.includes('bot name already in use')), notes.join('|'))
    assert.equal(document.querySelectorAll('.project-deleted-bot').length, 1)
  } finally {
    rawTransport.request = orig
    useStore.setState({ notify: origNotify })
  }
})
