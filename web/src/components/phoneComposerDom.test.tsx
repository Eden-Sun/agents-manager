import test, { after, afterEach, before, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { act, fakeApi, mount, setupDom, teardownDom, unmountAll, until, type FakeRequest } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { toPromptCache, toRun } from '../api/normalize'
import { rawTransport } from '../api/index'
import type { Transport } from '../api/transport'
import { resetMicLockForTest } from '../lib/micLock'
import { focusQuietly } from '../lib/quietFocus'
import { setMeetingEntry } from '../meeting/entry'
import { resetVoiceCallForTest, setVoiceCallDepsForTest, useVoiceCallStore } from '../store/voiceCall'
import { cancelTranscription, startTranscription } from './voiceJob'
import { BigButtonSlot, type BigButtonSlotProps } from './BigButtonSlot'
import { ChatPanel } from './ChatPanel'
import { resetMeetingStoreForTest, useMeetingStore } from '../meeting/store'
import { FIELD_MIN_COLD, FIELD_MIN_WITH_MEETING, rowIsTight } from '../hooks/usePhoneComposer'

const transport = rawTransport as Transport
const real = { setTimeout: globalThis.setTimeout, clearTimeout: globalThis.clearTimeout, fetch: globalThis.fetch, upload: transport.upload }
let realMatchMedia: typeof window.matchMedia
let clock = 0
let armTimers: { at: number; run: () => void }[] = []
let calls: string[] = []

const pass = (ms: number) =>
  act(async () => {
    clock += ms
    const due = armTimers.filter((x) => x.at <= clock)
    armTimers = armTimers.filter((x) => x.at > clock)
    for (const x of due) x.run()
  })

function screen(kind: 'phone' | 'landscape' | 'desktop') {
  const [w, h] = kind === 'phone' ? [390, 844] : kind === 'landscape' ? [844, 390] : [1280, 900]
  window.matchMedia = ((query: string) => {
    const n = (name: string) => Number(query.match(new RegExp(`\\(${name}:\\s*(\\d+)px\\)`))?.[1] ?? NaN)
    const matches = !(w > n('max-width')) && !(w < n('min-width')) && !(h > n('max-height')) && !(query.includes('pointer: coarse') && kind === 'desktop')
    return { matches, media: query, addEventListener() {}, removeEventListener() {} }
  }) as unknown as typeof window.matchMedia
}

before(async () => {
  await setupDom()
  realMatchMedia = window.matchMedia
})
beforeEach(() => {
  clock = 0
  armTimers = []
  calls = []
  globalThis.setTimeout = ((run: () => void, ms?: number, ...args: unknown[]) => {
    if (ms !== 1000) return real.setTimeout(run, ms, ...args)
    const timer = { at: clock + ms, run }
    armTimers.push(timer)
    return timer
  }) as unknown as typeof setTimeout
  globalThis.clearTimeout = ((timer: unknown) => {
    if (armTimers.some((x) => x === timer)) armTimers = armTimers.filter((x) => x !== timer)
    else real.clearTimeout(timer as ReturnType<typeof setTimeout>)
  }) as unknown as typeof clearTimeout
  setVoiceCallDepsForTest({
    support: () => 'ok',
    startAudio: async () => ({ play() {}, stop() {} }),
    connect: (id) => {
      calls.push(id)
      return { sendAudio() {}, setMuted() {}, hangup() {}, close() {} }
    },
  })
  screen('phone')
})
afterEach(async () => {
  globalThis.setTimeout = real.setTimeout
  globalThis.clearTimeout = real.clearTimeout
  cancelTranscription()
  await unmountAll()
  resetVoiceCallForTest()
  resetMeetingStoreForTest()
  resetMicLockForTest()
  resetStoreForTest()
  window.matchMedia = realMatchMedia
  globalThis.fetch = real.fetch
  transport.upload = real.upload
})
after(teardownDom)

type Seed = { meetings?: boolean; cold?: boolean; kind?: string; working?: boolean; draft?: string; voiceCall?: { ready: boolean; reason: string | null } | null }
const COLD = () => ({ last_api_at: new Date(Date.now() - 3_900_000).toISOString(), cache_ttl_secs: 3600, prompt_cache: toPromptCache({ source: 'statusline', warm: false, expires_at: Math.floor(Date.now() / 1000) - 3900, recache_tokens_if_cold: 811_000 }) })
const READY = { ready: true, reason: null }
const bot = (id: string, o: Seed) => ({
  id, name: id, project_id: 'p1', managed_by: 'user', primary: id === 'b1', primary_position: 0, kind: o.kind ?? 'claude', identity: null, model: null, effort: null, args: [], env: {}, autostart: false,
  voiceCall: o.voiceCall === undefined ? READY : o.voiceCall,
})
const run = (id: string, working: boolean) => toRun({ id: `r-${id}`, bot_id: id, state: 'running', agent_status: working ? 'working' : 'idle', pane_id: 'w1:p1' })
const turns = (working: boolean) => (working ? { t1: { id: 't1', run_id: 'r-b1', status: 'in_flight', delivery: 'ok' } } : {})

async function open(o: Seed = {}, second: Seed = {}): Promise<FakeRequest[]> {
  const requests = fakeApi((req) =>
    req.method === 'POST' && /prompt$/.test(req.path) ? { turn_id: 't9', message_id: 'm9', delivery: 'ok' } : undefined,
  )
  useStore.setState({
    connected: true, defaultConnected: true, selectedBotId: 'b1',
    bots: [bot('b1', o), bot('b2', second)],
    projects: [{ id: 'p1', path: '/tmp/phone-h', host: 'local' }],
    runs: { b1: { ...run('b1', Boolean(o.working)), ...(o.cold ? COLD() : {}) }, b2: run('b2', false) },
    turns: { b1: turns(Boolean(o.working)) },
    drafts: { 'bot:b1': o.draft ?? '', 'bot:b2': second.draft ?? '' },
    messages: { b1: [], b2: [] },
  } as never)
  setMeetingEntry(o.meetings === false ? '' : 'p1')
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  return requests
}

const q = <T extends Element = HTMLElement>(sel: string) => document.querySelector<T>(sel)
const card = () => q('.phone-card')!
const layout = () => card().dataset.layout
const field = () => q<HTMLTextAreaElement>('.phone-card textarea')!
const slot = () => q('.big-slot')!
const big = () => {
  const all = slot().querySelectorAll('button')
  assert.equal(all.length, 1, '大鈕同時只有一顆')
  return all[0]!
}
const isCall = () => big().matches('.call-btn.start')
const draft = (text: string, id = 'b1') => act(async () => useStore.getState().setDraft(`bot:${id}`, text))
const fire = (el: Element, type: string) =>
  act(async () => {
    el.dispatchEvent(type.startsWith('pointer') ? new PointerEvent(type, { bubbles: true, button: 0 }) : new MouseEvent(type, { bubbles: true, cancelable: true, button: 0, detail: 1 }))
  })
const down = async (el: Element) => {
  await fire(el, 'pointerdown')
  await fire(el, 'mousedown')
}
const up = async (el: Element) => {
  await fire(el, 'pointerup')
  await fire(el, 'mouseup')
  await fire(el, 'click')
  await act(async () => new Promise((r) => real.setTimeout(r, 5)))
}
const tap = async (el: Element) => {
  await down(el)
  await up(el)
}
const tapField = async () => {
  await down(field())
  await act(async () => field().focus())
  await up(field())
}
const blur = () => act(async () => field().blur())
const prompts = (r: FakeRequest[]) => r.filter((x) => x.method === 'POST' && /prompt$/.test(x.path))
const working = (on: boolean) => act(async () => useStore.setState({ runs: { b1: run('b1', on), b2: run('b2', false) }, turns: { b1: turns(on) } } as never))
const snap = { botId: 'b1', key: 'bot:b1' as const, text: '', start: 0, end: 0 }

test('閒置：一行；順序是輸入框、會議、附件、麥克風、大鈕；滿 1 秒的電話才會撥出', async () => {
  await open()
  assert.equal(layout(), 'one')
  const order = [...card().querySelectorAll('textarea, button')].map((e) => e.className.split(' ').find((c) => /attach|voice-btn|call-btn|meeting/.test(c)) ?? e.tagName)
  assert.deepEqual(order, ['TEXTAREA', 'meeting-trigger', 'attach-pick', 'voice-btn', 'call-btn'])
  assert.ok(isCall())
  assert.equal(big().getAttribute('aria-label'), '語音通話')
  assert.equal(big().getAttribute('aria-disabled'), 'true')
  await pass(300)
  await tap(big())
  assert.deepEqual(calls, [])
  await pass(699)
  await tap(big())
  assert.deepEqual(calls, [], '中途按過不會重新計時，也還沒到')
  await pass(1)
  assert.equal(big().getAttribute('aria-disabled'), null)
  await tap(big())
  assert.deepEqual(calls, ['b1'])
})

test('點輸入框就展開，同一個 textarea；離開又沒字才收回', async () => {
  await open()
  const el = field()
  await tapField()
  assert.equal(layout(), 'two')
  assert.equal(field(), el)
  assert.ok(isCall(), '還沒打字仍是電話')
  await draft('嗨')
  assert.equal(big().className, 'send-btn')
  await blur()
  assert.equal(layout(), 'two', '有字不收')
  await draft('')
  assert.equal(layout(), 'one')
  assert.equal(field(), el)
})

test('還原的草稿第一次畫就是展開的', async () => {
  await open({ draft: '上次打到一半' })
  assert.equal(layout(), 'two')
  assert.equal(big().textContent, '送出')
})

test('工作中沒字：一行、最左邊中斷、短的提示字，電話還在；開始或結束工作都不改變版面', async () => {
  await open()
  await working(true)
  assert.equal(layout(), 'one')
  assert.equal(q('.composer-tool-stop')!.textContent, '中斷')
  assert.equal(q('.composer-tool-steer'), null)
  assert.equal(field().placeholder, '訊息…')
  assert.ok(isCall())
  await working(false)
  assert.equal(layout(), 'one')
  assert.equal(field().placeholder, '輸入訊息…')
})

test('工作中有字：展開，中斷與補充在輸入框後面、附件前面，大鈕是排隊', async () => {
  await open({ working: true, draft: '補一句' })
  assert.equal(layout(), 'two')
  const order = [...card().querySelectorAll('textarea, button')].map((e) => e.textContent || e.className.split(' ')[1])
  assert.deepEqual(order, ['補一句', '中斷', '補充', 'attach-pick', 'voice-btn', '排隊'])
  assert.equal(big().getAttribute('aria-label'), '排隊送出')
})

test('程式放的焦點不展開，放進去的字才展開；使用者再點就展開', async () => {
  await open()
  await act(async () => focusQuietly(field()))
  assert.equal(document.activeElement, field())
  assert.equal(layout(), 'one')
  await tap(field())
  assert.equal(layout(), 'two')
})

test('手指還按著時版面不換位置，放開後才換', async () => {
  await open()
  await tapField()
  const mic = q('.pc-tools .voice-btn')!
  await fire(mic, 'pointerdown')
  await blur()
  assert.equal(layout(), 'two')
  await fire(mic, 'pointercancel')
  await act(async () => new Promise((r) => real.setTimeout(r, 5)))
  assert.equal(layout(), 'one')
})

test('送出後：0.3 秒按大鈕不會撥出，1.1 秒才會；期間寫「✓ 已送出」', async () => {
  const requests = await open({ draft: '第一句' })
  await tap(big())
  await until(() => field().value === '', '送出完成')
  assert.equal(prompts(requests).length, 1)
  assert.equal(layout(), 'one')
  assert.equal(big().textContent, '✓ 已送出')
  await pass(300)
  await tap(big())
  assert.deepEqual(calls, [])
  await pass(800)
  assert.equal(big().textContent, '')
  await tap(big())
  assert.deepEqual(calls, ['b1'])
  assert.equal(prompts(requests).length, 1)
})

test('工作中送出寫「✓ 已排隊」；不能打電話的 bot 也有，之後回到不能按的排隊', async () => {
  await open({ working: true, draft: '下一句', voiceCall: null, kind: 'codex' })
  await tap(big())
  await until(() => field().value === '', '送出完成')
  assert.equal(big().textContent, '✓ 已排隊')
  assert.equal(big().disabled, true)
  await pass(1000)
  assert.doesNotMatch(big().textContent!, /✓/)
  assert.equal(big().disabled, true)
})

test('刪掉最後一個字：電話重新等 1 秒', async () => {
  await open()
  await pass(1000)
  await draft('嗨')
  await draft('')
  await tap(big())
  assert.deepEqual(calls, [])
  await pass(1000)
  await tap(big())
  assert.deepEqual(calls, ['b1'])
})

test('只有空白：不是電話，也不能送', async () => {
  await open({ draft: '  ' })
  assert.equal(big().className, 'send-btn')
  assert.equal(big().disabled, true)
})

test('按下電話後轉錄文字才到：放開不撥也不送', async () => {
  const requests = await open()
  await pass(1000)
  const phone = big()
  await down(phone)
  await draft('語音打的字')
  await up(big())
  assert.deepEqual(calls, [])
  assert.equal(prompts(requests).length, 0)
  assert.equal(layout(), 'two')
  await tap(big())
  await until(() => prompts(requests).length === 1, '重新按才送出')
})

test('按下時還沒滿 1 秒、放開時滿了：不撥', async () => {
  await open()
  await pass(990)
  await down(big())
  await pass(20)
  await up(big())
  assert.deepEqual(calls, [])
})

test('按下與放開之間換了 bot：電話與送出都不動作；新 bot 的電話重新等 1 秒', async () => {
  const requests = await open({}, { draft: '別的草稿' })
  await pass(1000)
  await down(big())
  await act(async () => useStore.setState({ selectedBotId: 'b2' }))
  assert.equal(layout(), 'two', '新 bot 有草稿，直接展開')
  await up(big())
  assert.equal(prompts(requests).length, 0)
  assert.deepEqual(calls, [])
  await down(big())
  await act(async () => useStore.setState({ selectedBotId: 'b1' }))
  await up(big())
  await tap(big())
  assert.deepEqual(calls, [])
  assert.equal(prompts(requests).length, 0)
  await pass(1000)
  await tap(big())
  assert.deepEqual(calls, ['b1'])
})

test('只有附件：上傳完成是送出，移除後電話重新等 1 秒', async () => {
  transport.upload = (async () => ({ id: 'att1', name: 'a.txt', mime: 'text/plain', size: 1 })) as typeof transport.upload
  const requests = await open()
  await pass(1000)
  const paste = new Event('paste', { bubbles: true, cancelable: true })
  Object.defineProperty(paste, 'clipboardData', { value: { files: [new File(['x'], 'a.txt', { type: 'text/plain' })], items: [], types: ['Files'] } })
  await act(async () => void field().dispatchEvent(paste))
  assert.equal(layout(), 'two')
  assert.equal(slot().querySelector('.call-btn'), null)
  await until(() => !big().disabled, '附件上傳完')
  assert.equal(big().textContent, '送出')
  await tap(q('.att-x, .attach-tray button[aria-label*="移除"]')!)
  await until(() => layout() === 'one', '移除後收回')
  await tap(big())
  assert.deepEqual(calls, [])
  await pass(1000)
  await tap(big())
  assert.deepEqual(calls, ['b1'])
  assert.equal(prompts(requests).length, 0)
})

test('轉文字中：不是電話、不展開；沒聽到字回到電話也要等 1 秒', async () => {
  await open()
  await pass(1000)
  let finish!: (text: string) => void
  await act(async () => startTranscription(snap, new Blob(['x']), () => new Promise((resolve) => { finish = (text) => resolve({ text }) })))
  assert.equal(layout(), 'one')
  assert.equal(big().className, 'send-btn')
  assert.equal(big().disabled, true)
  await act(async () => finish(''))
  await until(() => slot().querySelector('.call-btn') !== null, '回到電話')
  await tap(big())
  assert.deepEqual(calls, [])
})

test('轉錄插入文字才展開；復原後電話重新等 1 秒', async () => {
  await open()
  await pass(1000)
  await act(async () => startTranscription(snap, new Blob(['x']), async () => ({ text: '語音內容' })))
  await until(() => field().value === '語音內容', '插入')
  assert.equal(layout(), 'two')
  await tap([...document.querySelectorAll('.voice-bar button')].find((b) => b.textContent === '復原')!)
  assert.equal(field().value, '')
  assert.ok(isCall())
  await tap(big())
  assert.deepEqual(calls, [])
})

test('不能打電話的 bot 沒有電話：沒字時送出不能按', async () => {
  for (const kind of ['codex', 'agy', 'claude']) {
    await open({ kind, voiceCall: null })
    assert.equal(big().className, 'send-btn', kind)
    assert.equal(big().disabled, true, kind)
    assert.equal(layout(), 'one')
    await unmountAll()
  }
})

test('主機還不能通話：灰色電話，按了說明原因', async () => {
  await open({ voiceCall: { ready: false, reason: 'audio_missing' } })
  assert.ok(big().matches('.not-ready'))
  await pass(1000)
  await tap(big())
  assert.equal(useVoiceCallStore.getState().notReadyBotId, 'b1')
  assert.deepEqual(calls, [])
})

test('通話中：這顆是「回通話」，有字變送出；別的 bot 在通話時電話不能按', async () => {
  await open()
  await act(async () => useVoiceCallStore.setState({ botId: 'b1', phase: 'listening', sheetOpen: false }))
  assert.equal(big().textContent, '回通話')
  await pass(1000)
  await tap(big())
  assert.equal(useVoiceCallStore.getState().sheetOpen, true)
  await draft('打字也行')
  assert.equal(big().textContent, '送出')
  await draft('')
  await act(async () => useVoiceCallStore.setState({ botId: 'b2' }))
  assert.ok(big().matches('.elsewhere'))
  assert.equal(big().disabled, true)
})

test('claude-api：兩顆送出都在、沒有電話，各送各的快取時間', async () => {
  const requests = await open({ kind: 'claude-api', voiceCall: READY })
  const both = () => [...slot().querySelectorAll('button')]
  assert.equal(slot().className, 'big-slot dual')
  assert.deepEqual(both().map((b) => [b.textContent, b.disabled]), [['5m', true], ['1h', true]])
  await draft('hi')
  assert.deepEqual(both().map((b) => b.getAttribute('aria-label')), ['送出（快取 5 分）', '送出（快取 1 小時）'])
  await tap(both()[1]!)
  await until(() => prompts(requests).length === 1, '送出')
  assert.equal((prompts(requests)[0]!.body as Record<string, unknown>).cache_ttl, '1h')
})

const SIZES: [string, number][] = [
  ['.composer-tool-stop', 65], ['.attach-pick', 44], ['.voice-btn-wrap', 44], ['.big-slot.dual', 96], ['.big-slot', 76], ['.composer-cost-chip', 60],
]
function sizes(screenWidth: number, chipText = 0): () => void {
  const proto = HTMLElement.prototype
  const kept = (['offsetWidth', 'clientWidth', 'scrollWidth'] as const).map((k) => [k, Object.getOwnPropertyDescriptor(proto, k)] as const)
  const define = (k: string, get: (this: HTMLElement) => number) => Object.defineProperty(proto, k, { configurable: true, get })
  define('offsetWidth', function () { return SIZES.find(([sel]) => this.matches(sel))?.[1] ?? 0 })
  define('clientWidth', function () { return this.matches('.phone-card') ? screenWidth - 18 : this.matches('.composer-cost-chip > span') ? 40 : 0 })
  define('scrollWidth', function () { return this.matches('.composer-cost-chip > span') ? 40 + chipText : 0 })
  return () => {
    for (const [k, d] of kept) {
      if (d) Object.defineProperty(proto, k, d)
      else Reflect.deleteProperty(proto, k)
    }
  }
}

test('冷快取 chip：放得下就一行；被截短的字照完整寬度算，放不下就兩行', async () => {
  for (const [chipText, want] of [[0, 'one'], [60, 'two']] as const) {
    const restore = sizes(390, chipText)
    try {
      await open({ cold: true, voiceCall: null })
      assert.ok(q('.composer-cost-chip'))
      assert.equal(layout(), want)
    } finally {
      await unmountAll()
      restore()
    }
  }
})

test('執行中排隊已滿：一行時用短提示字，點開後才寫完整原因', async () => {
  await open({ working: true })
  await act(async () => useStore.setState({
    userQueueLimit: 2,
    turns: { b1: { ...turns(true), ...Object.fromEntries(['q1', 'q2'].map((id) => [id, { id, run_id: 'r-b1', bot_id: 'b1', status: 'queued', awaitsIdle: true, queue_class: 'user', queueClass: 'user', delivery: null, created_at: new Date().toISOString() }])) } },
    messages: { b1: ['q1', 'q2'].map((id) => ({ id: `m-${id}`, turn_id: id, role: 'user', content: id, created_at: new Date().toISOString(), source: 'web', bot_id: 'b1', conversation_id: 'c', attachments: [] })), b2: [] },
  } as never))
  assert.equal(layout(), 'one')
  assert.equal(field().placeholder, '訊息…')
  await tapField()
  assert.match(field().placeholder, /排隊已滿/)
})

test('手機橫向永遠一行，中斷與補充都在', async () => {
  screen('landscape')
  await open({ working: true, draft: '補一句' })
  assert.equal(layout(), 'one')
  assert.ok(q('.composer-tool-stop'))
  assert.ok(q('.composer-tool-steer'))
  assert.equal(big().textContent, '排隊')
})

test('手機的麥克風沒有長按選單也沒有 ▾；桌機兩個都在', async () => {
  await open()
  const mic = () => q('.voice-btn-wrap .voice-btn')!
  assert.equal(q('.voice-btn-caret'), null)
  assert.equal(mic().getAttribute('aria-haspopup'), null)
  await fire(mic(), 'contextmenu')
  await fire(mic(), 'pointerdown')
  await act(async () => new Promise((r) => real.setTimeout(r, 560)))
  assert.equal(q('.voice-provider-menu'), null)
  await unmountAll()
  screen('desktop')
  await open()
  assert.equal(q('.phone-card'), null)
  assert.ok(q('.voice-btn-caret'))
  await fire(mic(), 'contextmenu')
  assert.ok(q('.voice-provider-menu'))
})

const base: BigButtonSlotProps = {
  botId: 'b1', dual: false, state: { disabled: false, reason: '', queued: false }, text: '', files: { ids: [], count: 0, uploading: false, failed: false },
  sending: false, retrying: false, voiceBusy: false, phoneBlocked: false, note: null, onSend: () => {},
}
test('錄音、送出中、上傳中、上傳失敗、轉文字中都不是電話；短字放進大鈕，完整意思在 aria-label', async () => {
  useStore.setState({ bots: [bot('b1', {})] } as never)
  const cases: [Partial<BigButtonSlotProps>, string, string][] = [
    [{ voiceBusy: true }, '送出', '送出'],
    [{ voiceBusy: true, text: '有字' }, '送出', '送出'],
    [{ phoneBlocked: true }, '送出', '送出'],
    [{ sending: true, text: 'x' }, '送出中…', '送出中…'],
    [{ sending: true, retrying: true, text: 'x' }, '重試中…', '重試中…'],
    [{ files: { ids: [], count: 1, uploading: true, failed: false } }, '上傳中…', '上傳中…'],
    [{ files: { ids: [], count: 1, uploading: false, failed: true } }, '上傳失敗', '有附件上傳失敗'],
  ]
  for (const [over, text, label] of cases) {
    await mount(<BigButtonSlot {...base} {...over} />)
    assert.equal(slot().querySelector('.call-btn'), null)
    assert.equal(big().disabled, true, text)
    assert.equal(big().textContent, text)
    assert.equal(big().getAttribute('aria-label'), label)
    await unmountAll()
  }
  for (const [state, text, label] of [
    [{ queued: true, autoStart: true }, '啟動送出', '啟動並送出'],
    [{ queued: true, autoStart: true, startingRun: true }, '排隊', '排隊送出'],
    [{ queued: true, supplement: true }, '補充', '送出補充'],
  ] as const) {
    await mount(<BigButtonSlot {...base} text="x" state={{ ...base.state, ...state }} />)
    assert.equal(big().textContent, text)
    assert.equal(big().getAttribute('aria-label'), label)
    assert.equal(big().disabled, false)
    await unmountAll()
  }
})

const coldCodex = (pct: number | null, used: number) => act(async () => useStore.setState((s) => ({
  bots: s.bots.map((b) => (b.id === 'b1' ? { ...b, kind: 'codex' as const } : b)),
  runs: { ...s.runs, b1: { ...s.runs.b1!, ...COLD(), prompt_cache: toPromptCache({ source: 'rollout_estimate', warm: false, expires_at: Math.floor(Date.now() / 1000) - 7200, recache_tokens_if_cold: 196_000, cold_five_hour_pct: pct }) } },
  quota: { codex: { five_hour: { used_pct: used, resets_at: new Date(Date.now() + 3_600_000).toISOString() } } },
}) as never))
const input = () => q<HTMLTextAreaElement>('.bot-composer textarea')!

test('剛接回的冷 codex：空輸入框的提示字寫 5h 代價，電腦與手機各一種長度', async () => {
  for (const [kind, enough, short] of [
    ['desktop', '快取已冷，送出約耗 5h 9%', '快取已冷，約耗 5h 9%，只剩 2%'],
    ['phone', '快取冷，送出約耗 5h 9%', '快取冷 耗 5h 9% 剩 2%'],
    ['landscape', '快取冷，送出約耗 5h 9%', '快取冷 耗 5h 9% 剩 2%'],
  ] as const) {
    screen(kind)
    await open({ kind: 'codex' })
    const plain = input().placeholder
    await coldCodex(9, 60)
    assert.equal(input().placeholder, enough)
    await coldCodex(9, 98)
    assert.equal(input().placeholder, short)
    await coldCodex(null, 98)
    assert.equal(input().placeholder, plain, '不知道百分比時照舊')
    await unmountAll()
  }
})

test('冷快取的提示字讓位給執行中、不能送、補充與啟動中', async () => {
  for (const kind of ['desktop', 'phone'] as const) {
    screen(kind)
    await open({ kind: 'codex', working: true })
    await coldCodex(9, 98)
    assert.doesNotMatch(input().placeholder, /快取/)
    await act(async () => useStore.setState((s) => ({ turns: { b1: {} }, runs: { ...s.runs, b1: { ...s.runs.b1!, state: 'starting', agent_status: 'unknown' } } }) as never))
    assert.doesNotMatch(input().placeholder, /快取/)
    await act(async () => useStore.setState((s) => ({ runs: { ...s.runs, b1: { ...s.runs.b1!, state: 'running', agent_status: 'blocked' } } }) as never))
    assert.doesNotMatch(input().placeholder, /快取/)
    await unmountAll()
  }
})

test('冷快取的提示字放不進一列時，手機卡片換成兩列', () => {
  const parts = [44, 44, 76]
  assert.equal(rowIsTight(546, parts, [175]), false)
  assert.equal(rowIsTight(546, parts, [175], FIELD_MIN_COLD), true)
  assert.equal(rowIsTight(626, parts, [175], FIELD_MIN_COLD), false)
})

const cam = () => q<HTMLButtonElement>('.pc-tools > .meeting-trigger')
const meetingIs = (state: string, bot_id = 'b1', wishes: string[] = []) => act(async () => useMeetingStore.setState({
  meeting: { id: 'm1', bot_id, state, participants: 2, listen: true, speak: 'off', joined_at: null, alone_until: null, wishes: wishes.map((text, index) => ({ id: `w${index}`, index, text })) } as never,
  sheetOpen: false,
}))

test('會議鍵：空的才在，按了打開加入會議；有字、錄音、轉文字時收起', async () => {
  await open()
  await draft('嗨')
  assert.equal(cam(), null)
  await draft('')
  assert.ok(cam())
  let finish!: (text: string) => void
  await act(async () => startTranscription(snap, new Blob(['x']), () => new Promise((resolve) => { finish = (text) => resolve({ text }) })))
  assert.equal(cam(), null)
  await act(async () => finish(''))
  await until(() => cam() !== null, '轉完又出現')
  await tap(cam()!)
  assert.equal(useMeetingStore.getState().setupBotId, 'b1')
  assert.equal(useMeetingStore.getState().sheetOpen, true)
})

test('會議鍵：只有附件時收起，移除後回來', async () => {
  transport.upload = (async () => ({ id: 'att1', name: 'a.txt', mime: 'text/plain', size: 1 })) as typeof transport.upload
  await open()
  const paste = new Event('paste', { bubbles: true, cancelable: true })
  Object.defineProperty(paste, 'clipboardData', { value: { files: [new File(['x'], 'a.txt', { type: 'text/plain' })], items: [], types: ['Files'] } })
  await act(async () => void field().dispatchEvent(paste))
  assert.equal(cam(), null)
  await tap(q('.att-x, .attach-tray button[aria-label*="移除"]')!)
  await until(() => cam() !== null, '移除後回來')
})

test('不能開會的 bot 沒有會議鍵', async () => {
  for (const seed of [{ voiceCall: null }, { meetings: false }]) {
    for (const kind of ['phone', 'landscape'] as const) {
      screen(kind)
      await open(seed)
      assert.equal(q('.phone-card .meeting-trigger'), null)
      await unmountAll()
    }
  }
})

test('沒選這個專案時，版面和沒有會議鍵以前一樣', async () => {
  const restore = sizes(340)
  try {
    await open({ meetings: false })
    assert.equal(layout(), 'one')
    await unmountAll()
    await open()
    assert.equal(layout(), 'two')
  } finally {
    await unmountAll()
    restore()
  }
})

test('會議不能用時：按會議鍵用通知說原因，不開表單', async () => {
  const said = () => useStore.getState().notices.map((n) => n.text).join('|')
  await open({ voiceCall: { ready: false, reason: 'mac_host_offline' } })
  assert.equal(cam()!.getAttribute('aria-disabled'), 'true')
  assert.equal(cam()!.disabled, false)
  await tap(cam()!)
  assert.match(said(), /Mac 目前沒有連線/)
  await act(async () => useStore.setState((s) => ({ bots: s.bots.map((b) => ({ ...b, voiceCall: READY })) }) as never))
  await meetingIs('in_meeting', 'b2')
  await tap(cam()!)
  assert.match(said(), /已有進行中的會議/)
  assert.equal(useMeetingStore.getState().sheetOpen, false)
})

test('會議進行中或有會後待辦：有字、執行中、兩種方向都在，標亮，按了打開', async () => {
  for (const kind of ['phone', 'landscape'] as const) {
    for (const [state, wishes, label] of [['in_meeting', [], '回到會議'], ['ended', ['補測試'], '會後待辦（1）']] as const) {
      screen(kind)
      await open({ working: true, draft: '補一句' })
      await meetingIs(state, 'b1', [...wishes])
      assert.ok(cam()!.matches('.on-meeting'))
      assert.equal(cam()!.getAttribute('aria-label'), label)
      await tap(cam()!)
      assert.equal(useMeetingStore.getState().sheetOpen, true)
      await unmountAll()
      resetMeetingStoreForTest()
    }
  }
})

test('會議鍵算進一列的寬度：閒置放不下換兩列，執行中放不下就收起、版面不變', async () => {
  for (const [width, idle, workingShown] of [[340, 'two', false], [360, 'one', false], [390, 'one', false], [430, 'one', true]] as const) {
    const restore = sizes(width)
    try {
      await open()
      assert.ok(cam(), `${width}`)
      assert.equal(layout(), idle, `${width}`)
      await working(true)
      assert.equal(cam() !== null, workingShown, `${width} 執行中`)
      if (width > 340) assert.equal(layout(), 'one', `${width} 執行中`)
      await meetingIs('in_meeting')
      assert.ok(cam(), `${width} 會議中`)
      assert.equal(layout(), workingShown ? 'one' : 'two', `${width} 會議中`)
    } finally {
      await unmountAll()
      resetMeetingStoreForTest()
      restore()
    }
  }
})

test('手機橫向執行中：會議鍵還在', async () => {
  screen('landscape')
  await open({ working: true })
  assert.ok(cam())
  assert.equal(layout(), 'one')
})

test('有會議鍵時 360 寬：中文提示字放得下一行，較長的英文換兩列', () => {
  const inner = 360 - 18 - 14
  const parts = [44, 44, 44, 76]
  assert.equal(rowIsTight(inner, parts, [], FIELD_MIN_WITH_MEETING.zh.plain), false)
  assert.equal(rowIsTight(inner, parts, [], FIELD_MIN_WITH_MEETING.en.plain), true)
  assert.equal(rowIsTight(inner + 30, parts, [], FIELD_MIN_WITH_MEETING.en.plain), false)
})
