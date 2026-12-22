import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { click, mount, settle, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { useStore } from '../store/store'
import { TurboModeSettings } from './TurboModeSettings'

const realRefreshState = useStore.getState().refreshState

afterEach(async () => {
  await unmountAll()
  useStore.setState({ identities: [], bots: [], quota: {}, refreshState: realRefreshState } as never)
})
before(async () => {
  await setupDom()
})
after(async () => {
  await teardownDom()
})

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

async function withDaemon(handle: (method: string, body: unknown) => Response, fn: () => Promise<void>) {
  const originalFetch = globalThis.fetch
  globalThis.fetch = async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === 'string' ? input : input.toString()
    if (url === '/api/session') return json({ token: 'tok-ok' })
    if (url === '/api/settings/turbo') return handle(init?.method ?? 'GET', init?.body ? JSON.parse(init.body as string) : undefined)
    return originalFetch(input, init)
  }
  try {
    await mount(<TurboModeSettings />)
    await settle()
    await fn()
  } finally {
    globalThis.fetch = originalFetch
  }
}

test('TurboModeSettings：開關與略過帳號送 PUT，顯示顆數', async () => {
  let state = { enabled: false, model: 'fable', skip_identities: [] as string[], counts: { switched: 0, waiting: 0, excluded: 0 } }
  const puts: unknown[] = []
  await withDaemon(
    (method, body) => {
      if (method === 'PUT') {
        puts.push(body)
        state = { ...state, ...(body as object), counts: { switched: 3, waiting: 2, excluded: 4 } }
      }
      return json(state)
    },
    async () => {
      const boxes = () => [...document.querySelectorAll<HTMLInputElement>('input[type="checkbox"]')]
      await click(boxes()[0])
      await settle()
      await click(boxes()[1])
      await settle()
      assert.deepEqual(puts, [{ enabled: true }, { skip_identities: ['default'] }])
      assert.match(document.body.textContent ?? '', /已切換 3 顆、等待中 2 顆、不受影響 4 顆/)
    },
  )
})

test('TurboModeSettings：舊 daemon 回 404 就整張不畫', async () => {
  await withDaemon(
    () => json({ error: 'not found' }, 404),
    async () => {
      assert.equal(document.querySelector('.turbo-settings'), null)
    },
  )
})

test('TurboModeSettings：共用預設帳號的身份併進預設帳號那一格，獨立帳號各一格', async () => {
  useStore.setState({
    refreshState: async () => {},
    identities: [
      { name: 'cc0', kind: 'claude', env: {}, args: [] },
      { name: 'cc1', kind: 'claude', env: { CLAUDE_CONFIG_DIR: '~/.claude-cc1' }, args: [] },
      { name: 'co1', kind: 'codex', env: { CODEX_HOME: '~/.codex-1' }, args: [] },
    ],
  } as never)
  let state = { enabled: true, model: 'fable', skip_identities: ['cc0'], counts: { switched: 0, waiting: 0, excluded: 0 } }
  const puts: unknown[] = []
  await withDaemon(
    (method, body) => {
      if (method === 'PUT') {
        puts.push(body)
        state = { ...state, ...(body as object) }
      }
      return json(state)
    },
    async () => {
      const rows = () => [...document.querySelectorAll<HTMLLabelElement>('.turbo-settings-skip label')]
      const box = (n: number) => rows()[n].querySelector<HTMLInputElement>('input')!
      assert.deepEqual(rows().map((r) => r.textContent), ['預設帳號（含 cc0）', 'cc1'])
      assert.equal(box(0).checked, true)
      assert.equal(box(1).checked, false)
      await click(box(0))
      await settle()
      assert.equal(box(0).checked, false)
      await click(box(0))
      await settle()
      await click(box(1))
      await settle()
      assert.deepEqual(puts, [{ skip_identities: [] }, { skip_identities: ['default'] }, { skip_identities: ['default', 'cc1'] }])
    },
  )
})

test('TurboModeSettings：沒有共用預設帳號的身份時只寫預設帳號', async () => {
  useStore.setState({ identities: [{ name: 'cc1', kind: 'claude', env: { CLAUDE_CONFIG_DIR: '~/.claude-cc1' }, args: [] }] } as never)
  await withDaemon(
    () => json({ enabled: false, model: 'fable', skip_identities: [], counts: { switched: 0, waiting: 0, excluded: 0 } }),
    async () => {
      const rows = [...document.querySelectorAll('.turbo-settings-skip label')].map((r) => r.textContent)
      assert.deepEqual(rows, ['預設帳號', 'cc1'])
    },
  )
})
