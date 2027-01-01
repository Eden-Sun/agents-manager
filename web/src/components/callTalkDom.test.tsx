import test, { after, afterEach, before, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { useState } from 'react'
import { act, click, fakeApi, mount, settle, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { resetMicLockForTest } from '../lib/micLock'
import { noteCallTalk, resetCallTalkLiveForTest } from '../store/callTalkLive'
import { minimizeVoiceCallSheet, resetVoiceCallForTest, setVoiceCallDepsForTest, startVoiceCall } from '../store/voiceCall'
import { markRewound } from '../lib/rewind'
import { parseCallTalk } from '../lib/callTalk'
import type { Message } from '../api/types'
import type { VoiceCallCallbacks } from '../api/voiceCall'

const reset = () => {
  fakeApi(() => undefined)
  resetVoiceCallForTest()
  resetMicLockForTest()
  resetStoreForTest()
  resetCallTalkLiveForTest()
}
before(setupDom)
after(() => {
  reset()
  teardownDom()
})
beforeEach(reset)
afterEach(async () => {
  await unmountAll()
  resetVoiceCallForTest()
})

const { Bubble } = await import('./ChatPanel')
const { VoiceCallOverlay } = await import('./VoiceCallOverlay')

const talk = (count: number, over: Record<string, unknown> = {}): Message => ({
  id: 'call:c1', conversation_id: 'C1', turn_id: null, bot_id: 'b1', role: 'system', source: 'system', incomplete: false,
  group_id: null, attachments: [], relay_from: null, terminal_snapshot: null, created_at: '2026-01-05T09:00:00.000Z',
  content: JSON.stringify({
    type: 'voice_call', notice: 'NOT USER INPUT', call_id: 'c1', run_id: 'r1', started_at: '2026-01-05T09:00:00.000Z',
    ended_at: null, interrupted: false, open: true,
    lines: Array.from({ length: count }, (_, i) => ({ id: `l${i}`, at: '2026-01-05T09:00:01.000Z', who: i % 2 ? 'claude' : 'user', text: `第${i}句` })),
    ...over,
  }),
})

const texts = (root: ParentNode, sel: string) => Array.from(root.querySelectorAll(sel)).map((e) => e.textContent)

test('通話中的區塊攤開，兩邊的話分清楚，並標明是語音辨識', async () => {
  const root = await mount(<Bubble msg={talk(3)} />)
  assert.equal(root.querySelector('.call-head')?.getAttribute('aria-expanded'), 'true')
  assert.deepEqual(texts(root, '.call-who'), ['你', 'Claude', '你'])
  assert.deepEqual(texts(root, '.call-text'), ['第0句', '第1句', '第2句'])
  assert.match(root.textContent ?? '', /進行中/)
  assert.match(root.textContent ?? '', /語音辨識，可能聽錯/)
  assert.equal(root.querySelector('.msg.user'), null)
  assert.doesNotMatch(root.textContent ?? '', /NOT USER INPUT|voice_call/)
})

test('同一人連續說的話只標一次名字，較早的話變淡，長的回話分段', async () => {
  const at = '2026-01-05T09:00:01.000Z'
  const long = '我先看測試紀錄。你記得是在手機版還是電腦版失敗嗎？好，我先看一下原因。等待時間太短，頁面還沒載入完就按了按鈕！我把它改成等按鈕出現再按。'
  const root = await mount(<Bubble msg={talk(0, { lines: [
    { id: 'a', at, who: 'user', text: '嗨' },
    { id: 'b', at, who: 'user', text: '在嗎' },
    { id: 'c', at, who: 'claude', text: long },
    { id: 'd', at, who: 'user', text: '好' },
  ] })} />)
  const rows = Array.from(root.querySelectorAll<HTMLElement>('.call-line'))
  assert.deepEqual(texts(root, '.call-who'), ['你', 'Claude', '你'])
  assert.deepEqual(rows.map((r) => r.classList.contains('old')), [true, true, true, false])
  assert.equal(rows[2]?.querySelectorAll('.call-para').length, 3)
})

test('AG Man 自己念的那一句標成 AG Man，不是使用者', async () => {
  const at = '2026-01-05T09:00:01.000Z'
  const root = await mount(<Bubble msg={talk(0, { lines: [{ id: 'a', at, who: 'agm', text: '你的名字是弱雞。' }, { id: 'b', at, who: 'user', text: '嗨' }] })} />)
  assert.deepEqual(texts(root, '.call-who'), ['AG Man', '你'])
})

test('結束的區塊只剩標題與最後一句，點了才攤開', async () => {
  const root = await mount(<Bubble msg={talk(4, { ended_at: '2026-01-05T09:12:05.000Z', open: false })} />)
  assert.deepEqual(texts(root, '.call-text'), ['第3句'])
  assert.match(root.querySelector('.call-length')?.textContent ?? '', /12:05/)
  await click(root.querySelector('.call-head')!)
  assert.equal(root.querySelectorAll('.call-line').length, 4)
})

test('中斷的通話寫明長度是約略值；沒有說話也有交代', async () => {
  const root = await mount(<Bubble msg={talk(0, { ended_at: '2026-01-05T09:00:21.000Z', interrupted: true, open: false })} />)
  assert.match(root.querySelector('.call-length')?.textContent ?? '', /中斷，約 00:21/)
  assert.match(root.textContent ?? '', /沒有說話內容/)
})

test('很長的通話只畫最後 60 句，要看更早的再往前補', async () => {
  const root = await mount(<Bubble msg={talk(300)} />)
  assert.equal(root.querySelectorAll('.call-line').length, 60)
  assert.equal(texts(root, '.call-text').at(-1), '第299句')
  await click(root.querySelector('.call-earlier')!)
  assert.equal(root.querySelectorAll('.call-line').length, 260)
})

test('往上捲在看舊句子時，新句子不會擠掉最上面的，看的那句位置不動；捲回最下面才繼續跟', async () => {
  let live: Message = talk(76)
  let show: (m: Message) => void = () => undefined
  const Live = () => {
    const [m, set] = useState(live)
    show = set
    return <Bubble msg={m} />
  }
  const root = await mount(<Live />)
  const box = root.querySelector<HTMLElement>('.call-lines')!
  const rows = () => Array.from(box.querySelectorAll<HTMLElement>('.call-line'))
  const rect = (top: number, height: number) => ({ top, bottom: top + height, height }) as DOMRect
  Object.defineProperty(box, 'clientHeight', { configurable: true, value: 100 })
  Object.defineProperty(box, 'scrollHeight', { configurable: true, get: () => rows().length * 20 })
  box.getBoundingClientRect = () => rect(0, 100)
  const proto = HTMLParagraphElement.prototype
  proto.getBoundingClientRect = function (this: HTMLElement) {
    return rect(rows().indexOf(this) * 20 - box.scrollTop, 20)
  }
  const scroll = (top: number) => act(async () => {
    box.scrollTop = top
    box.dispatchEvent(new Event('scroll', { bubbles: true }))
  })
  const next = (m: Message) => act(async () => show((live = m)))
  const top = () => rows().find((r) => r.getBoundingClientRect().bottom > 0)?.querySelector('.call-text')?.textContent
  try {
    await scroll(0)
    assert.equal(top(), '第16句')
    await next(talk(79))
    assert.equal(rows()[0]?.querySelector('.call-text')?.textContent, '第16句')
    assert.equal(rows().length, 63)
    assert.equal(top(), '第16句')
    await scroll(200)
    assert.equal(top(), '第26句')
    const body = JSON.parse(live.content) as { lines: unknown[] }
    body.lines.splice(20, 0, { id: 'late', at: '2026-01-05T09:00:01.000Z', who: 'user', text: '晚到的' })
    await next({ ...live, content: JSON.stringify(body) })
    assert.equal(top(), '第26句')
    await click(root.querySelector('.call-earlier')!)
    assert.equal(rows().length, 80)
    assert.equal(top(), '第26句')
    await scroll(rows().length * 20 - 100)
    await next(talk(90))
    assert.equal(box.scrollTop, rows().length * 20)
  } finally {
    Reflect.deleteProperty(proto, 'getBoundingClientRect')
    assert.equal(Object.hasOwn(proto, 'getBoundingClientRect'), false)
  }
})

test('Bot 正在做事時說明新的話會晚點出現', async () => {
  useStore.setState({ runs: { b1: { id: 'r1', bot_id: 'b1', state: 'running', agent_status: 'working' } } } as never)
  const root = await mount(<Bubble msg={talk(1)} />)
  assert.match(root.textContent ?? '', /會晚一點才出現/)
})

test('格式不對的內容不當成通話', () => {
  assert.equal(parseCallTalk({ ...talk(1), role: 'user' }), null)
  assert.equal(parseCallTalk({ ...talk(1), id: '01J' }), null)
  assert.equal(parseCallTalk({ ...talk(1), content: '{' }), null)
  assert.equal(parseCallTalk({ ...talk(1), content: '{"type":"voice_call"}' }), null)
})

test('倒回時還在收話的通話不標成已倒回，收完的照標', () => {
  const user: Message = { ...talk(0), id: 'u1', role: 'user', content: 'hi' }
  const marked = (over: Record<string, unknown>) => markRewound([user, talk(1, over)], 'u1', 'now')?.map((m) => m.rewound_at ?? null)
  assert.deepEqual(marked({}), ['now', null])
  assert.deepEqual(marked({ open: false, ended_at: '2026-01-05T09:01:00.000Z' }), ['now', 'now'])
})

test('Bot 在做事時全頁先顯示畫面上的話，transcript 到了就換成正式那一句', async () => {
  let cb!: VoiceCallCallbacks
  setVoiceCallDepsForTest({
    support: () => 'ok',
    startAudio: async () => ({ play() {}, stop() {} }),
    connect: (_id, given) => {
      cb = given
      cb.onState({ call_id: 'c1', state: 'listening', muted: false, attention: false })
      return { sendAudio() {}, setMuted() {}, hangup() {}, hold() {}, close() {} }
    },
  })
  const root = await mount(<VoiceCallOverlay />)
  await act(async () => {
    await startVoiceCall('b1', 'demo')
  })
  await settle()
  await act(async () => useStore.setState({ runs: { b1: { id: 'r1', bot_id: 'b1', state: 'running', agent_status: 'working' } } } as never))
  const at = '2026-01-05T09:00:01.000Z'
  await act(async () => {
    cb.onSaid?.({ call_id: 'c1', seq: 1, who: 'user', text: '第0句', after: at, at })
    cb.onSaid?.({ call_id: 'c1', seq: 2, who: 'claude', text: '第1句', after: at, at })
  })
  const sheet = root.querySelector('.vc-sheet')!
  assert.deepEqual(texts(sheet, '.call-text'), ['第0句', '第1句'])
  assert.equal(sheet.querySelectorAll('.call-line.live').length, 2)
  assert.equal(root.querySelector('.vc-late-note'), null)
  const first = sheet.querySelector('.call-line')
  await act(async () => noteCallTalk('b1', talk(1)))
  assert.deepEqual(texts(sheet, '.call-text'), ['第0句', '第1句'])
  assert.deepEqual(Array.from(sheet.querySelectorAll('.call-line')).map((e) => e.classList.contains('live')), [false, true])
  assert.equal(sheet.querySelector('.call-line'), first)
})

test('通話列顯示最新一句，全頁顯示對話；別通電話的話不會混進來', async () => {
  setVoiceCallDepsForTest({
    support: () => 'ok',
    startAudio: async () => ({ play() {}, stop() {} }),
    connect: (_id, cb) => {
      cb.onState({ call_id: 'c1', state: 'listening', muted: false, attention: false })
      return { sendAudio() {}, setMuted() {}, hangup() {}, hold() {}, close() {} }
    },
  })
  const root = await mount(<VoiceCallOverlay />)
  await act(async () => {
    await startVoiceCall('b1', 'demo')
  })
  await settle()
  assert.equal(root.querySelector('.vc-bar-caption'), null)
  await act(async () => noteCallTalk('b1', talk(2)))
  assert.equal(root.querySelector('.vc-bar-caption')?.textContent, 'Claude: 第1句')
  assert.equal(root.querySelector('.vc-bar-caption')?.getAttribute('aria-live'), 'off')
  assert.deepEqual(texts(root, '.vc-sheet .call-text'), ['第0句', '第1句'])
  await act(async () => noteCallTalk('b1', { ...talk(1, { call_id: 'c0', started_at: '2026-01-05T08:00:00.000Z' }), id: 'call:c0' }))
  await act(async () => minimizeVoiceCallSheet())
  assert.equal(root.querySelector('.vc-bar-caption')?.textContent, 'Claude: 第1句')
  await act(async () => noteCallTalk('b1', talk(3)))
  assert.equal(root.querySelector('.vc-bar-caption')?.textContent, '你: 第2句')
})

test('meeting transcript marks guest speaker names and keeps 你/you for unlabelled lines', async () => {
  const { setLangPref, prepareLang, resetLangForTest } = await import('../lib/i18n')
  const msg: Message = talk(0, {
    lines: [
      { id: 'l1', at: '2026-01-05T09:00:01.000Z', who: 'user', speaker: 'Alice', text: '大家好' },
      { id: 'l2', at: '2026-01-05T09:00:02.000Z', who: 'user', speaker: 'Claude', text: '我叫 Claude' },
      { id: 'l3', at: '2026-01-05T09:00:03.000Z', who: 'user', speaker: 'AG Man', text: '我叫 AG Man' },
      { id: 'l4', at: '2026-01-05T09:00:04.000Z', who: 'user', text: '未標記的句子' },
      { id: 'l5', at: '2026-01-05T09:00:05.000Z', who: 'claude', speaker: 'Ignored', text: '收到' },
    ],
  })
  const parsed = parseCallTalk(msg)!
  assert.equal(parsed.lines[0]?.speaker, 'Alice')
  assert.equal(parsed.lines[1]?.speaker, 'Claude')
  assert.equal(parsed.lines[3]?.speaker, undefined)
  assert.equal(parsed.lines[4]?.speaker, undefined)

  const root = await mount(<Bubble msg={msg} />)
  assert.deepEqual(texts(root, '.call-who'), ['Alice（與會者）', 'Claude（與會者）', 'AG Man（與會者）', '你', 'Claude'])

  await act(async () => {
    setLangPref('en')
    await prepareLang()
  })
  try {
    assert.deepEqual(texts(root, '.call-who'), ['Alice (participant)', 'Claude (participant)', 'AG Man (participant)', 'you', 'Claude'])
  } finally {
    await act(async () => { resetLangForTest() })
  }
})
