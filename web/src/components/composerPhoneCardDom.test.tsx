import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { fakeApi, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { toPromptCache, toRun } from '../api/normalize'
import { ChatPanel } from './ChatPanel'

let realMatchMedia: typeof window.matchMedia

function installMatchMedia(width: number) {
  window.matchMedia = ((query: string) => {
    const maxM = query.match(/max-width:\s*(\d+)px/)
    const minM = query.match(/min-width:\s*(\d+)px/)
    const matches = (maxM ? width <= Number(maxM[1]) : true) && (minM ? width >= Number(minM[1]) : true)
    return { matches, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent() { return false } } as MediaQueryList
  }) as typeof window.matchMedia
}

before(async () => {
  await setupDom()
  realMatchMedia = window.matchMedia
})
afterEach(async () => {
  await unmountAll()
  resetStoreForTest()
  window.matchMedia = realMatchMedia
})
after(teardownDom)

const nowS = () => Math.floor(Date.now() / 1000)

function seed({ running, draft, cold, expiring = false, phone = false }: { running: boolean; draft: string; cold: boolean; expiring?: boolean; phone?: boolean }) {
  fakeApi(() => undefined)
  const pc = cold ? { source: 'statusline', warm: false, expires_at: nowS() - 3900, recache_tokens_if_cold: 811_000 } : null
  const lastApiAgoMs = expiring ? 3500_000 : 3900_000
  useStore.setState({
    connected: true,
    defaultConnected: true,
    selectedBotId: 'b1',
    bots: [{
      id: 'b1',
      name: 'b1',
      project_id: 'p1',
      kind: 'claude',
      identity: null,
      model: null,
      effort: null,
      args: [],
      env: {},
      autostart: false,
      voiceCall: phone ? { ready: true, reason: null } : null,
    }],
    projects: [{ id: 'p1', path: '/tmp/phone-card', host: 'local' }],
    runs: {
      b1: {
        ...toRun({ id: 'r1', bot_id: 'b1', state: 'running', agent_status: running ? 'working' : 'idle', pane_id: 'w1:p1' }),
        prompt_cache: pc ? toPromptCache(pc) : null,
        last_api_at: new Date(Date.now() - lastApiAgoMs).toISOString(),
        cache_ttl_secs: 3600,
      },
    },
    turns: running ? { b1: { t1: { id: 't1', run_id: 'r1', status: 'in_flight', delivery: 'ok' } } } : {},
    drafts: { 'bot:b1': draft },
    messages: { b1: [] },
  } as never)
}

const box = () => document.querySelector<HTMLElement>('.bot-composer .composer-box')!

test('手機 idle：冷快取只出一顆 chip 在卡片左下，不出整行警示；右邊是附件、語音、大鈕', async () => {
  installMatchMedia(390)
  seed({ running: false, draft: '', cold: true })
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  assert.equal(document.querySelector('.composer-cost'), null, '手機不再畫整行警示')
  assert.equal(box().dataset.layout, 'two', '一行放不下 chip 就用兩行')
  const chip = box().querySelector<HTMLElement>('.pc-acts > .composer-cost-chip')
  assert.ok(chip, 'chip 在卡片內')
  assert.equal(chip.textContent, '快取冷 · 811K')
  assert.equal(chip.getAttribute('title'), '快取已過期，送出這則會重寫約 811K')
  assert.ok(box().querySelector('.pc-tools > .attach-pick'), '附件鍵在右邊')
  assert.ok(box().querySelector('.pc-tools > .voice-btn-wrap, .pc-tools > .voice-btn'), '語音鍵在右邊')
  const send = box().querySelector<HTMLButtonElement>('.big-slot > .send-btn')!
  assert.equal(send.textContent?.trim(), '送出')
  assert.ok(box().querySelector('.big-slot')!.previousElementSibling?.matches('.pc-tools'), '大鈕接在附件與語音後面')
  assert.equal(box().querySelector('.composer-tool-stop'), null, 'idle 不出 Stop')
  assert.equal(box().querySelector('.composer-tool-steer'), null, 'idle 不出補充')
})

test('手機快取快過期：長句收成短標籤「快取將過期」，整句放 title；附件、chip、送出各只有一顆', async () => {
  installMatchMedia(390)
  seed({ running: false, draft: '', cold: false, expiring: true })
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  const chip = box().querySelector<HTMLElement>('.pc-acts > .composer-cost-chip')
  assert.ok(chip, '快過期也在卡片內 chip')
  assert.equal(chip.querySelector(':scope > span')?.textContent, '快取將過期')
  assert.equal(chip.getAttribute('title'), '快取快過期，繼續工作就送出／可先壓縮')
  for (const sel of ['.attach-pick', '.composer-cost-chip', '.send-btn']) {
    assert.equal(box().querySelectorAll(sel).length, 1, sel)
  }
  assert.equal(document.querySelector('.composer-cost'), null, '手機不畫整行警示')
})

test('手機 執行中：工具列有 Stop 與（有草稿時）補充；鎖列不再重複 ESC 中斷', async () => {
  installMatchMedia(390)
  seed({ running: true, draft: '補一句', cold: false })
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  const stop = box().querySelector<HTMLButtonElement>('.pc-acts > .composer-tool-stop')
  assert.equal(stop?.textContent?.trim(), '中斷', '手機中斷鍵用短字，寬度才夠放進同一列')
  assert.equal(stop?.getAttribute('aria-label'), 'ESC 中斷', '完整名稱留在 aria-label')
  assert.match(stop?.getAttribute('title') ?? '', /Esc/)
  const steer = box().querySelector<HTMLButtonElement>('.pc-acts > .composer-tool-steer')
  assert.equal(steer?.textContent?.trim(), '補充')
  assert.equal(box().querySelector('.composer-cost-chip'), null, '執行中手機不畫費用 chip，免得擠壓工具列')
  assert.equal([...document.querySelectorAll('.composer-lock button')].filter((b) => b.textContent === 'ESC 中斷').length, 0)
})

test('手機 執行中沒草稿：Stop 還在，補充不出現', async () => {
  installMatchMedia(390)
  seed({ running: true, draft: '', cold: false })
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  assert.ok(box().querySelector('.composer-tool-stop'))
  assert.equal(box().querySelector('.composer-tool-steer'), null)
})

test('桌面 1280 不變：冷快取仍是輸入框上方整行警示，工具列沒有 chip', async () => {
  installMatchMedia(1280)
  seed({ running: false, draft: '', cold: true })
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  assert.ok(document.querySelector('.composer-cost.cold'), '桌面仍畫整行警示')
  assert.equal(box().querySelector('.composer-cost-chip'), null)
  assert.equal(box().querySelector('.composer-tool-stop'), null)
})

test('桌面 1280 執行中：ESC 中斷與補充仍在輸入鎖列裡', async () => {
  installMatchMedia(1280)
  seed({ running: true, draft: '補一句', cold: false })
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  assert.equal(box().querySelector('.composer-tool-stop'), null)
  assert.equal(box().querySelector('.composer-tool-steer'), null)
  assert.ok([...document.querySelectorAll('.composer-lock button')].some((b) => b.textContent === 'ESC 中斷'))
  assert.ok([...document.querySelectorAll('.composer-lock button')].some((b) => b.textContent === '補充'))
})

test('通話鈕放在輸入列麥克風旁，不在標題列；手機在大鈕的位置，執行中也在，有字才換成送出', async () => {
  installMatchMedia(1280)
  seed({ running: false, draft: '', cold: false, phone: true })
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  assert.equal(document.querySelector('.main-title-row .voice-call-trigger'), null, '標題列不再放通話鈕')
  const desktopCall = box().querySelector<HTMLButtonElement>(':scope > .voice-call-trigger')
  assert.ok(desktopCall, '桌面輸入列出現通話鈕')
  assert.ok(desktopCall.nextElementSibling?.matches('.voice-btn-wrap, .voice-btn, .send-btn'), '通話鈕緊鄰麥克風／送出鍵')

  await unmountAll()
  installMatchMedia(390)
  seed({ running: false, draft: '', cold: false, phone: true })
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  assert.equal(document.querySelector('.main-title-row .voice-call-trigger'), null)
  assert.ok(box().querySelector('.big-slot > .call-btn.start'), '手機 idle 顯示通話鈕')
  assert.equal(box().querySelector('.voice-call-trigger'), null, '沒有第二顆通話鈕')

  await unmountAll()
  installMatchMedia(390)
  seed({ running: true, draft: '', cold: false, phone: true })
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  assert.ok(box().querySelector('.big-slot > .call-btn.start'), '手機執行中通話鈕還在')

  await unmountAll()
  installMatchMedia(390)
  seed({ running: true, draft: '補一句', cold: false, phone: true })
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  assert.equal(box().querySelector('.call-btn, .voice-call-trigger'), null, '有字就是送出，不是電話')
  assert.equal(box().querySelector('.big-slot > .send-btn')?.textContent, '排隊')
})
