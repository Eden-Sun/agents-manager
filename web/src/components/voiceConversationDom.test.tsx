import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest, useStore, type StoreState } from '../store/store'
import type { VoiceTranscript } from '../api/voice'
import type { VadHandlers } from '../lib/vadRecorder'
import type { SpeechEnd } from './speechPlayer'
import { setVoiceOutput } from './speechPlayer'
import { useVoiceConversation, type ConversationDeps } from './useVoiceConversation'
import type { VoiceOutputSettings } from '../api/speech'

const SETTINGS: VoiceOutputSettings = {
  enabled: true, available: true, unavailable_reason: null, voice: 'coral', model: 'gpt-4o-mini-tts', speed: 1,
  voices: ['coral'], models: ['gpt-4o-mini-tts'], min_speed: 0.25, max_speed: 4, max_chars: 2000,
}

before(setupDom)
after(async () => {
  resetStoreForTest()
  await teardownDom()
})
afterEach(async () => {
  await unmountAll()
  resetStoreForTest()
  setVoiceOutput(null)
})

function rig() {
  const handlers: VadHandlers[] = []
  const spoken: { id: string; resolve: (e: SpeechEnd) => void }[] = []
  const sent: string[] = []
  let stops = 0
  const deps: ConversationDeps = {
    support: () => 'ok',
    startRecorder: async (h) => {
      handlers.push(h)
      return { stop: async () => new Blob([new Uint8Array(32)], { type: 'audio/webm' }), cancel: () => undefined }
    },
    transcribe: async (): Promise<VoiceTranscript> => ({ text: '幫我跑測試' }),
    speak: (id) => new Promise<SpeechEnd>((resolve) => spoken.push({ id, resolve })),
    stopSpeaking: () => {
      stops += 1
      spoken.at(-1)?.resolve('stopped')
    },
    waitMs: 60_000,
  }
  useStore.setState({
    bots: [{ id: 'b1', project_id: 'p1', name: 'b1', kind: 'claude-api' }] as unknown as StoreState['bots'],
    messages: { b1: [{ id: 'old', role: 'assistant', content: '舊的回覆', bot_id: 'b1' }] } as unknown as StoreState['messages'],
    sendPrompt: async (_botId: string, text: string) => {
      sent.push(text)
      return true
    },
  } as Partial<StoreState>)
  setVoiceOutput(SETTINGS)
  return { deps, handlers, spoken, sent, stops: () => stops }
}

function Harness({ deps }: { deps: ConversationDeps }) {
  const talk = useVoiceConversation({ botId: 'b1', deps })
  return (
    <div>
      {talk.bar}
      {talk.button}
    </div>
  )
}

const talkBtn = () => document.querySelector<HTMLButtonElement>('[data-k="voice-talk"]')

function reply(id: string) {
  const s = useStore.getState()
  useStore.setState({ messages: { ...s.messages, b1: [...(s.messages.b1 ?? []), { id, role: 'assistant', content: '測試都過了。', bot_id: 'b1' }] } } as unknown as Partial<StoreState>)
}

test('語音對話：說完自動送出 → 回覆念完 → 自動開始下一輪', async () => {
  const r = rig()
  await mount(<Harness deps={r.deps} />)
  await click(talkBtn()!)
  await until(() => r.handlers.length === 1, '開始錄音')
  await act(() => r.handlers[0].onVerdict('speech-end'))
  await until(() => r.sent.length === 1, '送出轉錄文字')
  assert.deepEqual(r.sent, ['幫我跑測試'])
  assert.equal(r.spoken.length, 0, '舊回覆不念')
  await act(() => reply('new'))
  await until(() => r.spoken.length === 1, '念新回覆')
  assert.equal(r.spoken[0].id, 'new')
  await act(() => r.spoken[0].resolve('ended'))
  await until(() => r.handlers.length === 2, '念完開始下一輪錄音')
})

test('朗讀中按一下就打斷並回到錄音', async () => {
  const r = rig()
  await mount(<Harness deps={r.deps} />)
  await click(talkBtn()!)
  await until(() => r.handlers.length === 1, '開始錄音')
  await act(() => r.handlers[0].onVerdict('speech-end'))
  await until(() => r.sent.length === 1, '送出')
  await act(() => reply('new'))
  await until(() => r.spoken.length === 1, '念回覆')
  await click(talkBtn()!)
  assert.equal(r.stops(), 1)
  await until(() => r.handlers.length === 2, '打斷後回到錄音')
})

test('很久沒聲音就暫停，不送任何東西', async () => {
  const r = rig()
  await mount(<Harness deps={r.deps} />)
  await click(talkBtn()!)
  await until(() => r.handlers.length === 1, '開始錄音')
  await act(() => r.handlers[0].onVerdict('no-speech'))
  await until(() => document.querySelector('.voice-talk-bar')?.textContent?.includes('暫停') ?? false, '顯示暫停')
  assert.equal(r.sent.length, 0)
  assert.equal(talkBtn()!.getAttribute('aria-pressed'), 'false')
})

test('朗讀沒開（或 OpenAI 不可用）時不顯示語音對話入口', async () => {
  const r = rig()
  setVoiceOutput({ ...SETTINGS, available: false })
  await mount(<Harness deps={r.deps} />)
  assert.equal(talkBtn(), null)
})

test('螢幕喚醒鎖在對話結束後才拿到：立刻放掉，不留著', async () => {
  const r = rig()
  let released = 0
  let grant: (lock: { release: () => Promise<void> }) => void = () => {}
  const nav = navigator as unknown as { wakeLock?: unknown }
  const had = Object.getOwnPropertyDescriptor(nav, 'wakeLock')
  Object.defineProperty(nav, 'wakeLock', {
    configurable: true,
    value: { request: () => new Promise((resolve) => (grant = resolve)) },
  })
  try {
    await mount(<Harness deps={r.deps} />)
    await click(talkBtn()!)
    await until(() => r.handlers.length === 1, '開始錄音')
    await unmountAll()
    await act(async () => {
      grant({ release: async () => void (released += 1) })
    })
    assert.equal(released, 1)
  } finally {
    if (had) Object.defineProperty(nav, 'wakeLock', had)
    else delete nav.wakeLock
  }
})
