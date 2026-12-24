import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest } from '../store/store'

before(setupDom)
after(() => {
  resetStoreForTest()
  teardownDom()
})
afterEach(unmountAll)

const { MemPopover } = await import('./MemPopover')

interface Call {
  method: string
  path: string
}

const row = (pid: number, exe: string, extra: Record<string, unknown> = {}) => ({
  pid,
  ppid: 1,
  rss_bytes: 400 << 20,
  exe,
  argv: `${exe} --flag`,
  pane_id: 'w1:p1',
  socket_path: '/Users/me/herdr.sock',
  bot_id: 'b-remote',
  bot_name: 'mac-bot',
  project_id: 'p1',
  owner: 'bot',
  subtree_bytes: 420 << 20,
  children: 2,
  ...extra,
})

function stubDaemon(reply: () => unknown[]) {
  const realFetch = globalThis.fetch
  const calls: Call[] = []
  globalThis.fetch = (async (input: string, init?: RequestInit) => {
    const path = String(input).replace(/^\/api/, '')
    const method = init?.method ?? 'GET'
    if (path === '/session') return new Response(JSON.stringify({ token: 'test-token' }), { status: 200 })
    calls.push({ method, path })
    if (path.startsWith('/mem/processes')) {
      return new Response(JSON.stringify({ host: 'mac', sampled_at: new Date().toISOString(), processes: reply() }), { status: 200 })
    }
    return new Response('{}', { status: 200 })
  }) as unknown as typeof fetch
  return { calls, restore: () => void (globalThis.fetch = realFetch) }
}

async function flush(rounds = 5) {
  for (let i = 0; i < rounds; i++) await act(async () => new Promise<void>((r) => setImmediate(r)))
}

async function tap(el: Element) {
  await act(async () => {
    for (const type of ['touchstart', 'touchend']) el.dispatchEvent(new Event(type, { bubbles: true, cancelable: true }))
  })
  await click(el)
}

async function openRemote() {
  const root = await mount(
    <MemPopover host="mac" hosts={['local', 'mac']}>
      <span>RAM</span>
    </MemPopover>,
  )
  await click(root.querySelector('.mem-open')!)
  await flush()
}

const stopCalls = (calls: Call[]) => calls.filter((c) => c.method === 'POST' && c.path === '/bots/b-remote/stop')
const stopButtons = () => [...document.querySelectorAll<HTMLButtonElement>('.mem-pop-act button')].filter((b) => /停止 bot|Stop Bot|確定停止|confirm stop/i.test(b.textContent ?? ''))

test('遠端主機的 bot 列：出現停止鈕，兩下 tap 才送 POST /bots/{id}/stop，只一次；子程序（bash／node）沒有鈕', async () => {
  const d = stubDaemon(() => [row(300, 'claude'), row(301, 'bash'), row(302, 'node')])
  try {
    await openRemote()
    assert.ok(d.calls.some((c) => c.path === '/mem/processes?host=mac'), '抓的是遠端主機的清單')
    assert.equal(stopButtons().length, 1, '同一個 bot 只有 claude 那列有停止鈕，bash／node 子程序沒有')
    await tap(stopButtons()[0]!)
    assert.deepEqual(stopCalls(d.calls), [], '第一下只武裝')
    await tap(stopButtons()[0]!)
    await flush()
    assert.equal(stopCalls(d.calls).length, 1, '第二下送出停止')
  } finally {
    d.restore()
  }
})

test('兩下之間清單重抓（手動重新整理、回前景補抓）：武裝狀態不被洗掉，第二下照樣送出', async () => {
  let order = 0
  const d = stubDaemon(() => (order++ % 2 === 0 ? [row(300, 'claude'), row(301, 'bash')] : [row(301, 'bash'), row(300, 'claude')]))
  try {
    await openRemote()
    await tap(stopButtons()[0]!)
    await click(document.querySelector<HTMLButtonElement>('.mem-pop-refresh')!)
    await flush()
    await act(async () => {
      document.dispatchEvent(new Event('visibilitychange'))
    })
    await flush()
    assert.ok(d.calls.filter((c) => c.path.startsWith('/mem/processes')).length >= 3, '兩下之間確實重抓過')
    assert.match(stopButtons()[0]!.textContent ?? '', /確定停止|confirm stop/i, '重抓後仍是武裝狀態')
    await tap(stopButtons()[0]!)
    await flush()
    assert.equal(stopCalls(d.calls).length, 1, '重抓之後的第二下仍送出停止')
  } finally {
    d.restore()
  }
})

test('切到別台主機後關掉再開：回到預設主機時不留著另一台的程序列', async () => {
  const realFetch = globalThis.fetch
  let hang = false
  globalThis.fetch = (async (input: string) => {
    const path = String(input).replace(/^\/api/, '')
    if (path === '/session') return new Response(JSON.stringify({ token: 'test-token' }), { status: 200 })
    if (path.startsWith('/mem/processes')) {
      if (hang) return new Promise<Response>(() => {})
      const local = !path.includes('mac')
      return new Response(JSON.stringify({ host: local ? 'local' : 'mac', sampled_at: new Date().toISOString(), processes: [row(local ? 900 : 300, local ? 'localproc' : 'macproc', { owner: 'other', bot_id: null })] }), { status: 200 })
    }
    return new Response('{}', { status: 200 })
  }) as unknown as typeof fetch
  try {
    const root = await mount(
      <MemPopover host="mac" hosts={['local', 'mac']}>
        <span>RAM</span>
      </MemPopover>,
    )
    const opener = root.querySelector('.mem-open')!
    await click(opener)
    await flush()
    assert.match(document.body.textContent ?? '', /macproc/)
    await click([...document.querySelectorAll<HTMLButtonElement>('.mem-pop-host')].find((b) => b.getAttribute('aria-selected') === 'false')!)
    await flush()
    assert.match(document.body.textContent ?? '', /localproc/)
    await click(opener)
    await flush()
    hang = true
    await click(opener)
    await flush()
    assert.equal(document.querySelector('.mem-pop-host.on')?.textContent, '@mac')
    assert.doesNotMatch(document.body.textContent ?? '', /localproc/)
  } finally {
    globalThis.fetch = realFetch
  }
})
