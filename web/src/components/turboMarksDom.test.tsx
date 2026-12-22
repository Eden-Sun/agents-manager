import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, mount, settle, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { OPEN_ENV_EVENT, getRememberedTab } from '../lib/envTabs'
import { loadTurboMode, publishTurboMode } from '../store/turboMode'
import { TurboEnvMark, TurboGlobal, TurboPill } from './TurboMarks'

afterEach(async () => {
  await unmountAll()
  publishTurboMode(null)
})

const publish = (next: Parameters<typeof publishTurboMode>[0]) => act(async () => publishTurboMode(next))
const reload = () => act(async () => void (await loadTurboMode().catch(() => {})))
before(async () => {
  await setupDom()
})
after(async () => {
  await teardownDom()
})

const settings = (enabled: boolean, waiting = 0) => ({ enabled, skip_identities: [], counts: { switched: 3, waiting, excluded: 1 } })

async function show() {
  await mount(
    <>
      <TurboPill />
      <TurboEnvMark />
    </>,
  )
  await settle()
}

test('TurboPill：開著顯示極速模式與顆數，點一下開到身份分頁', async () => {
  publishTurboMode(settings(true, 2))
  await show()
  const pill = document.querySelector<HTMLButtonElement>('.turbo-pill')
  assert.ok(pill)
  assert.match(pill.textContent ?? '', /極速模式/)
  assert.match(pill.getAttribute('aria-label') ?? '', /已切換 3 顆、等待中 2 顆/)
  assert.ok(document.querySelector('.turbo-chip'))
  let opened = 0
  const onOpen = () => (opened += 1)
  window.addEventListener(OPEN_ENV_EVENT, onOpen)
  await click(pill)
  window.removeEventListener(OPEN_ENV_EVENT, onOpen)
  assert.equal(opened, 1)
  assert.equal(getRememberedTab(), 'identities')
})

test('TurboPill：關了還有等待的顯示換回中，沒有等待的就不畫', async () => {
  publishTurboMode(settings(false, 2))
  await show()
  assert.match(document.querySelector('.turbo-pill.returning')?.textContent ?? '', /換回中 2/)
  assert.equal(document.querySelector('.turbo-chip'), null)
  await publish(settings(false))
  assert.equal(document.querySelector('.turbo-pill'), null)
})

test('TurboGlobal：開著才畫頂端色條', async () => {
  await mount(<TurboGlobal />)
  await settle()
  assert.equal(document.querySelector('.turbo-accent'), null)
  await publish(settings(true))
  assert.ok(document.querySelector('.turbo-accent'))
})

test('loadTurboMode：403 或 404 清掉共用值，其他錯誤保留上一次的值', async () => {
  const originalFetch = globalThis.fetch
  let status = 403
  globalThis.fetch = async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === 'string' ? input : input.toString()
    if (url === '/api/session') return new Response(JSON.stringify({ token: 'tok-ok' }), { status: 200, headers: { 'Content-Type': 'application/json' } })
    if (url === '/api/settings/turbo') return new Response(JSON.stringify({ error: 'x' }), { status, headers: { 'Content-Type': 'application/json' } })
    return originalFetch(input, init)
  }
  try {
    publishTurboMode(settings(true))
    await show()
    status = 500
    await reload()
    assert.ok(document.querySelector('.turbo-pill'))
    status = 403
    await reload()
    assert.equal(document.querySelector('.turbo-pill'), null)
  } finally {
    globalThis.fetch = originalFetch
  }
})
