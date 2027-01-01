import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { act, click, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { useShelf } from '../store/shelf'
import { ImageShelf } from './ImageShelf'
import { OutboxFiles } from './OutboxFiles'
import { PhoneOutboxTray } from './PhoneOutboxTray'

const realFetch = globalThis.fetch
const realSetInterval = globalThis.setInterval
const realClearInterval = globalThis.clearInterval
let realMatchMedia: typeof window.matchMedia

let width = 1600
let liveFiles: Array<Record<string, unknown>> = []
let expiredFiles: Array<Record<string, unknown>> = []
let kept = false
let liveFetches = 0
let restoredBodies: string[] = []
let restoreName = 'report (2).pdf'
let onLiveFetch = () => {}

const json = (body: unknown) => new Response(JSON.stringify(body), { status: 200, headers: { 'content-type': 'application/json' } })
const nowSec = () => Math.floor(Date.now() / 1000)

function installMatchMedia() {
  window.matchMedia = ((query: string) => {
    const matches = query.split(',').some((part) => {
      if (part.includes('max-height') || part.includes('pointer')) return false
      const maxM = part.match(/max-width:\s*(\d+)px/)
      const minM = part.match(/min-width:\s*(\d+)px/)
      return (!maxM || width <= Number(maxM[1])) && (!minM || width >= Number(minM[1]))
    })
    return {
      matches,
      media: query,
      onchange: null,
      addEventListener() {},
      removeEventListener() {},
      addListener() {},
      removeListener() {},
      dispatchEvent() {
        return false
      },
    } as MediaQueryList
  }) as typeof window.matchMedia
}

before(async () => {
  await setupDom()
  realMatchMedia = window.matchMedia
  globalThis.fetch = (async (input: unknown, init?: { method?: string; body?: unknown }) => {
    const url = String((input as { url?: string })?.url ?? input)
    const method = String(init?.method ?? 'GET').toUpperCase()
    if (method === 'POST' && url.includes('/outbox/expired/restore')) {
      restoredBodies.push(String(init?.body ?? ''))
      return json({ restored_name: restoreName })
    }
    if (url.includes('/outbox/expired')) return json({ files: expiredFiles, keep_days: 7 })
    if (url.includes('/outbox')) {
      liveFetches += 1
      onLiveFetch()
      return json({ dir: '/tmp/outbox-a', reason: null, ttl_secs: 3600, kept, files: liveFiles })
    }
    return json({})
  }) as typeof fetch
  globalThis.setInterval = (() => 1) as unknown as typeof setInterval
  globalThis.clearInterval = (() => {}) as typeof clearInterval
})

afterEach(async () => {
  await unmountAll()
  try {
    localStorage.clear()
  } catch {}
  useShelf.getState().clear()
  resetStoreForTest()
  width = 1600
  installMatchMedia()
  liveFiles = []
  expiredFiles = []
  kept = false
  liveFetches = 0
  restoredBodies = []
  restoreName = 'report (2).pdf'
  onLiveFetch = () => {}
})

after(async () => {
  globalThis.fetch = realFetch
  globalThis.setInterval = realSetInterval
  globalThis.clearInterval = realClearInterval
  window.matchMedia = realMatchMedia
  resetStoreForTest()
  await teardownDom()
})

const bots = [{ id: 'a', name: 'alpha', parent_bot_id: null, managed_by: 'user', project_id: 'p1', kind: 'claude', identity: null }]
const expiredFile = (name: string, size: number, ageSecs: number) => ({
  name,
  size,
  expired_at: nowSec() - ageSecs,
  delete_at: nowSec() - ageSecs + 7 * 86400,
})
const liveFile = (name: string) => ({ name, size: 2048, modified: nowSec() - 60, remaining_secs: 3000 })
const pill = () => document.querySelector<HTMLButtonElement>('.outbox-expired-pill')

function seedBot() {
  useStore.setState({ selectedProjectId: null, selectedBotId: 'a', bots, previews: {} } as never)
}

test('桌面：已過期 pill 在標題列同一行，點開看得到過期清單與時間標籤', async () => {
  width = 1600
  installMatchMedia()
  liveFiles = [liveFile('live-report.pdf')]
  expiredFiles = [
    expiredFile('Q4-專案進度簡報.pdf', 2_457_000, 7_200),
    expiredFile('benchmark-summary.md', 12_300, 90_000),
  ]
  seedBot()
  await mount(<ImageShelf />)
  await until(() => pill() !== null, '已過期 pill 出現')
  assert.ok(pill()!.closest('.shelf-head'), 'pill 應在 .shelf-head 標題列裡')
  assert.ok(document.querySelector('.shelf-body .outbox-head'), 'bot 給你的檔案列仍在標題列下一列')
  assert.equal(pill()!.textContent, '2')
  assert.match(pill()!.getAttribute('aria-label') ?? '', /已過期 2/)
  assert.match(pill()!.title, /已過期 2/)
  await click(pill()!)
  await until(() => document.querySelector('.outbox-expired-hint') !== null, '過期提示列')
  assert.match(document.querySelector('.outbox-expired-hint')!.textContent ?? '', /保留 7 天/)
  const body = document.body.textContent ?? ''
  assert.ok(body.includes('Q4-專案進度簡報'), body)
  assert.ok(body.includes('2 小時前過期'), body)
  assert.ok(body.includes('7 天後刪除'), body)
  assert.ok(body.includes('25 小時前過期'), body)
  assert.ok(body.includes('叫回'), body)
  assert.ok(!document.body.textContent!.includes('live-report'), '過期視角不應顯示 live 檔')
})

test('桌面：live 0 個但過期 >0 時暫存區仍展開、pill 可達', async () => {
  width = 1600
  installMatchMedia()
  liveFiles = []
  expiredFiles = [expiredFile('architecture-diagram-v3.png', 845_000, 90_000)]
  seedBot()
  await mount(<ImageShelf />)
  await until(() => pill() !== null && pill()!.closest('.shelf-head') !== null, '過期 pill 在標題列')
  await click(pill()!)
  await until(() => document.querySelector('.outbox-expired-item') !== null, '過期列出現')
  assert.ok(document.body.textContent?.includes('architecture-diagram-v3'), document.body.textContent ?? '')
})

test('叫回：打 restore API、移除過期列、重讀 live 並跳已叫回 toast（含改名）', async () => {
  liveFiles = [liveFile('report.pdf')]
  expiredFiles = [expiredFile('report.pdf', 4096, 7_200)]
  seedBot()
  await mount(<OutboxFiles />)
  await until(() => pill() !== null, 'pill 出現')
  await click(pill()!)
  await until(() => document.querySelector('button[aria-label="叫回 report.pdf"]') !== null, '叫回列')
  const rowBtn = document.querySelector<HTMLButtonElement>('button[aria-label="叫回 report.pdf"]')!
  const beforeFetches = liveFetches
  await click(rowBtn)
  await until(() => useStore.getState().notices.some((n) => n.kind === 'info' && n.text === '已叫回：report (2).pdf'), '已叫回 toast')
  assert.equal(restoredBodies.length, 1)
  assert.match(restoredBodies[0]!, /"name"\s*:\s*"report\.pdf"/)
  await until(() => liveFetches > beforeFetches, '叫回後重讀 live 清單')
  await until(() => document.querySelector('.outbox-expired-item') === null, '過期列移除')
  assert.ok(document.querySelector('.outbox-item')?.textContent?.includes('report'), '回到 live 視角看得到檔案')
})

test('過期 0 個時不畫 pill', async () => {
  liveFiles = [liveFile('a.txt')]
  expiredFiles = []
  seedBot()
  await mount(<OutboxFiles />)
  await until(() => document.querySelector('.outbox-item') !== null, 'live 列')
  await act(async () => {
    await new Promise((r) => setTimeout(r, 30))
  })
  assert.equal(pill(), null)
})

test('分享 bot（kept）不畫 pill', async () => {
  kept = true
  liveFiles = [liveFile('a.txt')]
  expiredFiles = [expiredFile('old.pdf', 100, 7_200)]
  seedBot()
  await mount(<OutboxFiles />)
  await until(() => document.querySelector('.outbox-item') !== null, 'live 列')
  await act(async () => {
    await new Promise((r) => setTimeout(r, 30))
  })
  assert.equal(pill(), null)
})

test('手機：live 0 個但有過期檔時收合列照樣出現，pill 可切換到過期清單', async () => {
  width = 390
  installMatchMedia()
  liveFiles = []
  expiredFiles = [expiredFile('benchmark-summary.md', 12_300, 90_000)]
  restoreName = 'benchmark-summary.md'
  seedBot()
  await mount(<PhoneOutboxTray />)
  await until(() => document.querySelector('.phone-outbox-bar') !== null, '手機收合列出現')
  await until(() => pill() !== null, '手機已過期 pill')
  assert.ok(pill()!.closest('.phone-outbox-row'), 'pill 應在收合列同一行')
  await click(document.querySelector<HTMLButtonElement>('.phone-outbox-bar')!)
  await click(pill()!)
  await until(() => document.querySelector('.phone-outbox-item.outbox-expired-item') !== null, '手機過期列')
  assert.ok(document.body.textContent?.includes('benchmark-summary'), document.body.textContent ?? '')
  const rowBtn = document.querySelector<HTMLButtonElement>('button[aria-label="叫回 benchmark-summary.md"]')!
  await click(rowBtn)
  await until(() => useStore.getState().notices.some((n) => n.text === '已叫回：benchmark-summary.md'), '手機已叫回 toast')
  assert.equal(restoredBodies.length, 1)
})

test('手機：收合時點已過期 pill 會直接展開並列出過期檔', async () => {
  width = 390
  installMatchMedia()
  liveFiles = [liveFile('a.txt')]
  expiredFiles = [expiredFile('old.pdf', 100, 7_200)]
  seedBot()
  await mount(<PhoneOutboxTray />)
  await until(() => pill() !== null, '手機已過期 pill')
  const bar = document.querySelector<HTMLButtonElement>('.phone-outbox-bar')!
  assert.equal(bar.getAttribute('aria-expanded'), 'false')
  await click(pill()!)
  assert.equal(bar.getAttribute('aria-expanded'), 'true')
  assert.ok(document.querySelector('.phone-outbox-item.outbox-expired-item'), '展開後立即看得到過期列')
  assert.equal(pill()!.getAttribute('aria-pressed'), 'true')
  await click(pill()!)
  assert.equal(bar.getAttribute('aria-expanded'), 'true')
  assert.equal(document.querySelector('.outbox-expired-item'), null)
})

test('按 ↻ 時在 live 清單讀完後重讀過期清單，剛過期的檔案立即出現', async () => {
  liveFiles = [liveFile('a.txt'), liveFile('b.txt')]
  seedBot()
  await mount(<OutboxFiles />)
  await until(() => document.querySelector('.outbox-item') !== null, 'live 列')
  liveFiles = [liveFile('a.txt')]
  onLiveFetch = () => {
    expiredFiles = [expiredFile('b.txt', 100, 1)]
  }
  await click(document.querySelector<HTMLButtonElement>('.outbox-refresh')!)
  await until(() => pill() !== null, '已過期 pill')
  assert.match(pill()!.textContent ?? '', /^(已過期 1|1)$/)
})

test('防溢：outboxFiles.css 的檔名夾限兩行、meta 文字可省略', () => {
  const css = readFileSync(new URL('./outboxFiles.css', import.meta.url), 'utf8')
  assert.match(css, /\.outbox-name\s*\{[^}]*line-clamp:\s*2/)
  assert.match(css, /\.outbox-meta-text\s*\{[^}]*text-overflow:\s*ellipsis/)
  assert.match(css, /\.outbox-expired-pill\s*\{/)
})

const widthRules = (el: Element) => {
  const css = ['../styles.css', './imageShelf.css', './outboxFiles.css']
    .map((f) => readFileSync(new URL(f, import.meta.url), 'utf8'))
    .join('\n')
  return [...css.matchAll(/([^{}]+)\{([^{}]*)\}/g)].flatMap(([, selector, body]) => {
    const width = body.match(/(?:^|[;\s])width:\s*([^;]+);/)?.[1]
    const s = selector.trim()
    if (!width || !/^\.shelf[.\w-]*$/.test(s) || !el.matches(s)) return []
    return [`${s}=${width}`]
  })
}

test('開著的暫存欄寬度固定：有沒有過期檔、幾個檔案都一樣', async () => {
  const seen: string[][] = []
  for (const [live, expired] of [[0, 0], [1, 0], [3, 1], [1, 111]]) {
    width = 1600
    installMatchMedia()
    localStorage.setItem('am.shelf.open', '1')
    liveFiles = Array.from({ length: live }, (_, i) => liveFile(`l${i}.txt`))
    expiredFiles = Array.from({ length: expired }, (_, i) => expiredFile(`e${i}.txt`, 10, 60))
    seedBot()
    await mount(<ImageShelf />)
    await until(() => document.querySelector('.shelf.open') !== null && (expired === 0 || pill() !== null), '暫存欄')
    seen.push(widthRules(document.querySelector('.shelf.open')!))
    await unmountAll()
    resetStoreForTest()
  }
  for (const rules of seen) assert.deepEqual(rules, ['.shelf.open=208px', '.shelf.open=auto'])
})
