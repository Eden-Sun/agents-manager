import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { useRef } from 'react'
import { act, click, mount, settle, setupDom, teardownDom, typeInto, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { ApiError } from '../api/types'
import type { VoiceTranscript } from '../api/voice'
import type { VoiceSupport } from '../lib/voiceInput'
import { useVoiceInput, type VoiceDeps } from './useVoiceInput'
import { cancelTranscription } from './voiceJob'

before(setupDom)
after(async () => {
  resetStoreForTest()
  await teardownDom()
})
afterEach(async () => {
  cancelTranscription()
  await unmountAll()
  resetStoreForTest()
})

interface Call {
  botId: string
  audio: Blob
  requestId: string
  resolve: (v: VoiceTranscript) => void
  reject: (e: unknown) => void
}

function fakeDeps(over: { support?: VoiceSupport; startError?: Error } = {}) {
  const calls: Call[] = []
  const recorders = { started: 0, cancelled: 0, stopped: 0 }
  let clock = 1_000
  const deps: VoiceDeps = {
    support: () => over.support ?? 'ok',
    now: () => clock,
    startRecorder: async () => {
      if (over.startError) throw over.startError
      recorders.started += 1
      return {
        stop: async () => {
          recorders.stopped += 1
          return new Blob([new Uint8Array(32)], { type: 'audio/webm;codecs=opus' })
        },
        cancel: () => {
          recorders.cancelled += 1
        },
      }
    },
    transcribe: (botId, audio, requestId) =>
      new Promise<VoiceTranscript>((resolve, reject) => {
        calls.push({ botId, audio, requestId, resolve, reject })
      }),
  }
  return { deps, calls, recorders, advance: (ms: number) => (clock += ms) }
}

function Harness({ botId, deps }: { botId: string; deps: VoiceDeps }) {
  const ref = useRef<HTMLTextAreaElement>(null)
  const key = `bot:${botId}` as const
  const text = useStore((s) => s.drafts[key] ?? '')
  const voice = useVoiceInput({ botId, draftKey: key, inputRef: ref, deps })
  return (
    <div className="composer">
      {voice.bar}
      <textarea ref={ref} value={text} onChange={(e) => useStore.getState().setDraft(key, e.target.value)} />
      {voice.button}
    </div>
  )
}

const mic = () => document.querySelector<HTMLButtonElement>('.voice-btn')!
const bar = () => document.querySelector('.voice-bar')!
const area = () => document.querySelector('textarea')!
const button = (label: string) => [...document.querySelectorAll<HTMLButtonElement>('.voice-bar button')].find((b) => b.textContent === label)
const draft = (botId = 'b1') => useStore.getState().drafts[`bot:${botId}`] ?? ''

async function recordAndStop(f: ReturnType<typeof fakeDeps>) {
  await click(mic())
  await until(() => mic().classList.contains('recording'), '進入錄音中')
  await click(button('停止並轉文字')!)
  await until(() => f.calls.length === 1, '送出轉錄')
}

test('HTTP（非安全環境）不要求麥克風，直接說要 HTTPS', async () => {
  const f = fakeDeps({ support: 'insecure' })
  localStorage.removeItem('am.voiceHttpsHintDismissed')
  await mount(<Harness botId="b1" deps={f.deps} />)
  assert.match(bar().textContent ?? '', /語音輸入需要 HTTPS；也可用鍵盤聽寫/, '不用點就顯示')
  await click(document.querySelector('.voice-dismiss')!)
  assert.equal(localStorage.getItem('am.voiceHttpsHintDismissed'), '1')
  assert.equal(mic().getAttribute('aria-disabled'), 'true')
  assert.equal(mic().getAttribute('aria-label'), '語音輸入需要 HTTPS；也可用鍵盤聽寫')
  await click(mic())
  assert.match(bar().textContent ?? '', /語音輸入需要 HTTPS；也可用鍵盤聽寫/)
  assert.equal(f.recorders.started, 0)
})

test('錄音→停止→轉錄結果插入錄音開始時的游標位置，可復原', async () => {
  const f = fakeDeps()
  useStore.getState().setDraft('bot:b1', '前面後面')
  await mount(<Harness botId="b1" deps={f.deps} />)
  area().setSelectionRange(2, 2)
  await click(mic())
  await until(() => mic().classList.contains('recording'), '錄音中')
  assert.match(bar().textContent ?? '', /錄音中 0:00 \/ 1:00/)
  f.advance(12_000)
  await settle(300)
  assert.match(bar().textContent ?? '', /錄音中 0:12 \/ 1:00/)
  await click(button('停止並轉文字')!)
  await until(() => f.calls.length === 1, '送出轉錄')
  assert.equal(f.calls[0].botId, 'b1')
  assert.ok(f.calls[0].requestId)
  assert.equal(f.recorders.stopped, 1)
  assert.match(bar().textContent ?? '', /正在轉文字/)
  await act(async () => f.calls[0].resolve({ text: '中間' }))
  await until(() => draft() === '前面中間後面', '插入到游標處')
  assert.match(bar().textContent ?? '', /已插入轉錄文字/)
  await click(button('復原')!)
  assert.equal(draft(), '前面後面')
})

test('取消錄音：停掉 recorder，不上傳', async () => {
  const f = fakeDeps()
  await mount(<Harness botId="b1" deps={f.deps} />)
  await click(mic())
  await until(() => mic().classList.contains('recording'), '錄音中')
  await click(button('取消')!)
  assert.equal(f.recorders.cancelled, 1)
  assert.equal(f.calls.length, 0)
  assert.equal(bar().classList.contains('empty'), true)
})

test('60 秒自動停止並轉文字', async () => {
  const f = fakeDeps()
  await mount(<Harness botId="b1" deps={f.deps} />)
  await click(mic())
  await until(() => mic().classList.contains('recording'), '錄音中')
  f.advance(60_000)
  await until(() => f.calls.length === 1, '自動停止送出')
  assert.match(bar().textContent ?? '', /已到 60 秒上限/)
})

test('麥克風權限被拒：在輸入列旁說明怎麼開', async () => {
  const f = fakeDeps({ startError: Object.assign(new Error('denied'), { name: 'NotAllowedError' }) })
  await mount(<Harness botId="b1" deps={f.deps} />)
  await click(mic())
  await until(() => /麥克風權限被拒絕/.test(bar().textContent ?? ''), '權限提示')
  assert.equal(bar().classList.contains('error'), true)
})

test('轉錄中草稿被改：不自動插入，改給「插入轉錄文字」', async () => {
  const f = fakeDeps()
  await mount(<Harness botId="b1" deps={f.deps} />)
  await recordAndStop(f)
  await typeInto(area(), '我自己打的')
  await act(async () => f.calls[0].resolve({ text: '語音' }))
  await until(() => Boolean(button('插入轉錄文字')), '出現插入鍵')
  assert.equal(draft(), '我自己打的')
  area().setSelectionRange(5, 5)
  await click(button('插入轉錄文字')!)
  assert.equal(draft(), '我自己打的語音')
})

test('轉錄中切到別的 Bot：不往新對話自動插字', async () => {
  const f = fakeDeps()
  await mount(<Harness botId="b1" deps={f.deps} />)
  await recordAndStop(f)
  await unmountAll()
  await mount(<Harness botId="b2" deps={f.deps} />)
  await act(async () => f.calls[0].resolve({ text: '給 b1 的' }))
  await until(() => Boolean(button('插入轉錄文字')), '出現插入鍵')
  assert.equal(draft('b2'), '')
  assert.equal(draft('b1'), '')
})

test('沒辨識到語音：提示，不動草稿', async () => {
  const f = fakeDeps()
  useStore.getState().setDraft('bot:b1', 'x')
  await mount(<Harness botId="b1" deps={f.deps} />)
  await recordAndStop(f)
  await act(async () => f.calls[0].resolve({ text: '  ' }))
  await until(() => /沒有辨識到語音/.test(bar().textContent ?? ''), '空結果提示')
  assert.equal(draft(), 'x')
})

test('上游失敗換新 request_id 並標可能再計費；連線中斷沿用同一個 ID', async () => {
  const f = fakeDeps()
  await mount(<Harness botId="b1" deps={f.deps} />)
  await recordAndStop(f)
  await act(async () => f.calls[0].reject(new ApiError(502, { error: 'transcription_upstream_error', reason: 'transcription_upstream_error' }, 'x')))
  await until(() => Boolean(button('再轉一次（可能再計費）')), '上游失敗')
  assert.match(bar().textContent ?? '', /沒能轉成文字：轉錄失敗，請再試一次/)
  await click(button('再轉一次（可能再計費）')!)
  await until(() => f.calls.length === 2, '第二次')
  assert.notEqual(f.calls[1].requestId, f.calls[0].requestId)
  await act(async () => f.calls[1].reject(new TypeError('Failed to fetch')))
  await until(() => Boolean(button('重試')), '連線中斷')
  await click(button('重試')!)
  await until(() => f.calls.length === 3, '第三次')
  assert.equal(f.calls[2].requestId, f.calls[1].requestId)
  assert.equal(f.calls[2].audio, f.calls[0].audio)
})

test('錄音不合格（4xx）不給重試', async () => {
  const f = fakeDeps()
  await mount(<Harness botId="b1" deps={f.deps} />)
  await recordAndStop(f)
  await act(async () => f.calls[0].reject(new ApiError(413, { error: 'audio_too_large', reason: 'audio_too_large' }, 'x')))
  await until(() => /沒能轉成文字：錄音超過 4 MiB/.test(bar().textContent ?? ''), '錯誤')
  assert.equal(button('重試'), undefined)
  assert.equal(button('再轉一次（可能再計費）'), undefined)
})

test('daemon 還沒有語音路由（404 what=route）：說要更新 daemon，不給重試', async () => {
  const f = fakeDeps()
  await mount(<Harness botId="b1" deps={f.deps} />)
  await recordAndStop(f)
  await act(async () => f.calls[0].reject(new ApiError(404, { error: 'not_found', what: 'route' }, 'x')))
  await until(() => /這個 daemon 版本還不支援語音輸入（等更新後再試）/.test(bar().textContent ?? ''), '舊 daemon 提示')
  assert.doesNotMatch(bar().textContent ?? '', /route/)
  assert.equal(button('重試'), undefined)
  assert.equal(button('再轉一次（可能再計費）'), undefined)
})

test('不認得的 reason：通用訊息加原始 reason', async () => {
  const f = fakeDeps()
  await mount(<Harness botId="b1" deps={f.deps} />)
  await recordAndStop(f)
  await act(async () => f.calls[0].reject(new ApiError(400, { error: 'x', reason: 'brand_new_code' }, 'x')))
  await until(() => /轉錄失敗（HTTP 400）：brand_new_code/.test(bar().textContent ?? ''), '通用訊息')
})

test('麥克風還沒開好元件就卸載：晚到的錄音器立刻取消，不留著麥克風', async () => {
  const f = fakeDeps()
  let cancelled = 0
  let open: (r: { stop: () => Promise<Blob>; cancel: () => void }) => void = () => {}
  f.deps.startRecorder = () =>
    new Promise((resolve) => {
      open = resolve
    })
  await mount(<Harness botId="b1" deps={f.deps} />)
  await click(mic())
  await unmountAll()
  await act(async () => {
    open({ stop: async () => new Blob([]), cancel: () => void (cancelled += 1) })
  })
  await settle()
  assert.equal(cancelled, 1)
})
