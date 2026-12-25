import test, { after, afterEach, before, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, fakeApi, mount, settle, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { resetMicLockForTest } from '../lib/micLock'
import { resetVoiceCallForTest, setVoiceCallDepsForTest, useVoiceCallStore } from '../store/voiceCall'
import { voiceCallEndedMessage } from './voiceCallCopy'
import type { TFn } from '../lib/i18n'

before(setupDom)
after(() => {
  resetVoiceCallForTest()
  resetMicLockForTest()
  resetStoreForTest()
  teardownDom()
})
beforeEach(() => {
  fakeApi(() => undefined)
  resetVoiceCallForTest()
  resetMicLockForTest()
  resetStoreForTest()
})
afterEach(async () => {
  await unmountAll()
  resetVoiceCallForTest()
})

const { VoiceCallButton } = await import('./VoiceCallButton')
const { VoiceCallOverlay } = await import('./VoiceCallOverlay')

const bot = (id: string, name: string, voiceCall?: boolean) => ({
  id,
  name,
  project_id: 'p1',
  kind: 'claude',
  identity: null,
  model: 'opus',
  effort: 'medium',
  fast: false,
  persona: null,
  args: [],
  autostart: false,
  inject_hooks: true,
  auto_approve: false,
  env: {},
  herdr_session: null,
  managed_by: 'user',
  parent_bot_id: null,
  primary: false,
  primary_position: 0,
  needs_restart: false,
  cwd: null,
  share_profile: null,
  share_enabled: false,
  voice_call: voiceCall,
})

test('VoiceCallButton 只出現在 voice_call === true 的 bot，working 狀態仍可按且不會自動撥打', async () => {
  let started = 0
  setVoiceCallDepsForTest({
    support: () => 'ok',
    startAudio: async () => ({ play() {}, stop() {} }),
    connect: (_id, cb) => {
      started++
      cb.onState({ call_id: 'c1', state: 'listening', muted: false, attention: false })
      return { sendAudio() {}, setMuted() {}, hangup() {}, close() {} }
    },
  })
  useStore.setState({
    bots: [bot('b1', 'voice-bot', true), bot('b2', 'plain-bot', false)],
    runs: { b1: { id: 'r1', bot_id: 'b1', state: 'running', agent_status: 'working' } },
  } as never)

  const root = await mount(
    <div>
      <VoiceCallButton botId="b1" />
      <VoiceCallButton botId="b2" />
      <VoiceCallOverlay />
    </div>,
  )

  const btns = root.querySelectorAll<HTMLButtonElement>('.voice-call-trigger')
  assert.equal(btns.length, 1)
  assert.equal(btns[0]!.disabled, false)
  assert.equal(started, 0)

  await click(btns[0]!)
  await settle()
  assert.equal(started, 1)
  assert.equal(useVoiceCallStore.getState().phase, 'listening')
  assert.ok(root.querySelector('.vc-bar'))
  assert.ok(root.querySelector('.vc-sheet'))
})

test('VoiceCallOverlay：speaking + muted 同時顯示、ending_soon 警告、attention 不自動核准並可切回畫面、reconnecting 與 ended', async () => {
  useStore.setState({
    bots: [bot('b1', 'voice-bot', true), bot('b2', 'other-bot', false)],
    selectedBotId: 'b2',
  } as never)

  const root = await mount(<VoiceCallOverlay />)

  await act(async () => {
    useVoiceCallStore.setState({
      botId: 'b1',
      botName: 'voice-bot',
      callId: 'c1',
      phase: 'speaking',
      muted: true,
      attention: false,
      endingSoonSecs: 60,
      startedAt: Date.now() - 12_000,
      sheetOpen: true,
    })
  })
  await settle()
  assert.match(root.querySelector('.vc-status-line')?.textContent ?? '', /回覆中/)
  assert.match(root.querySelector('.vc-status-line')?.textContent ?? '', /已靜音/)
  assert.match(root.querySelector('.vc-banner.warn')?.textContent ?? '', /60 秒/)
  assert.ok(root.querySelector('.vc-bar'))

  await act(async () => {
    useVoiceCallStore.setState({ attention: true, phase: 'listening', muted: false })
  })
  await settle()
  const attn = root.querySelector('.vc-banner.attention')
  assert.ok(attn)
  assert.match(attn.textContent ?? '', /語音無法核准/)
  const jumpBtn = attn.querySelector<HTMLButtonElement>('button')!
  await click(jumpBtn)
  await settle()
  assert.equal(useStore.getState().selectedBotId, 'b1')
  assert.equal(useVoiceCallStore.getState().sheetOpen, false)
  assert.ok(root.querySelector('.vc-bar'))

  await act(async () => {
    useVoiceCallStore.setState({ phase: 'reconnecting', reconnectUntil: Date.now() + 8_000, sheetOpen: true })
  })
  await settle()
  assert.match(root.querySelector('.vc-state-text')?.textContent ?? '', /重新連線中（剩 \d+ 秒）/)

  await act(async () => {
    useVoiceCallStore.setState({ phase: 'ended', endedReason: 'refused', endedDetail: 'SSH session not supported', sheetOpen: true })
  })
  await settle()
  assert.match(root.querySelector('.vc-ended-reason')?.textContent ?? '', /拒絕啟動語音通話/)
  assert.match(root.querySelector('.vc-ended-detail')?.textContent ?? '', /SSH session not supported/)
})

test('每個合約 ended reason 都有對應的白話中文訊息', () => {
  const t = ((k: string) => k) as TFn
  const reasons = [
    'hangup',
    'phone_lost',
    'timeout',
    'bot_stopped',
    'daemon_stopping',
    'audio_failed',
    'call_lost',
    'bad_audio',
    'bad_message',
    'replaced',
    'refused',
    'call_busy',
    'bot_not_running',
    'bot_dialog',
    'bot_draft',
    'bot_auto_mode',
    'bot_not_voice',
    'audio_missing',
    'call_gone',
  ]
  const fallback = voiceCallEndedMessage('__unknown__', t)
  for (const r of reasons) {
    const msg = voiceCallEndedMessage(r, t)
    assert.ok(msg.length > 0 && msg !== fallback, `missing message for ${r}`)
  }
  assert.equal(
    voiceCallEndedMessage('bot_auto_mode', t),
    '這個 bot 目前不會先詢問就執行動作，所以不能通話。請在 bot 畫面切回手動模式，或重新啟動 bot。',
  )
  assert.equal(voiceCallEndedMessage('audio_missing', t), '這台主機不支援語音通話的音訊。')
})

test('tools_blocked notice 只顯示一行提示，不觸發也不覆蓋 ending_soon 橫幅', async () => {
  const { startVoiceCall } = await import('../store/voiceCall')
  let emitNotice!: (m: { code: string; seconds?: number }) => void
  setVoiceCallDepsForTest({
    support: () => 'ok',
    startAudio: async () => ({ play() {}, stop() {} }),
    connect: (_id, cb) => {
      emitNotice = cb.onNotice
      cb.onState({ call_id: 'c1', state: 'listening', muted: false, attention: false })
      return { sendAudio() {}, setMuted() {}, hangup() {}, close() {} }
    },
  })

  const root = await mount(<VoiceCallOverlay />)
  await act(async () => {
    await startVoiceCall('b1', 'voice-bot')
  })
  await settle()

  await act(async () => {
    emitNotice({ code: 'tools_blocked' })
  })
  await settle()
  assert.equal(root.querySelector('.vc-tools-note')?.textContent, '目前用語音無法使用工具，只能對話。')
  assert.equal(root.querySelector('.vc-banner.warn'), null)

  await act(async () => {
    emitNotice({ code: 'ending_soon', seconds: 60 })
  })
  await settle()
  assert.equal(root.querySelector('.vc-tools-note')?.textContent, '目前用語音無法使用工具，只能對話。')
  assert.match(root.querySelector('.vc-banner.warn')?.textContent ?? '', /60 秒/)

  await act(async () => {
    emitNotice({ code: 'tools_blocked' })
  })
  await settle()
  assert.equal(root.querySelector('.vc-tools-note')?.textContent, '目前用語音無法使用工具，只能對話。')
  assert.match(root.querySelector('.vc-banner.warn')?.textContent ?? '', /60 秒/)
})

test('review #1：麥克風權限等待中掛斷（或掛斷後重撥）不得繼續連線，且舊 track 必停掉', async () => {
  const { startVoiceCall, hangupVoiceCall } = await import('../store/voiceCall')
  let resolveFirst!: (a: { play: () => void; stop: () => void }) => void
  let firstStopped = 0
  let connectCount = 0

  setVoiceCallDepsForTest({
    support: () => 'ok',
    startAudio: () =>
      new Promise((resolve) => {
        resolveFirst = resolve
      }),
    connect: () => {
      connectCount++
      return { sendAudio() {}, setMuted() {}, hangup() {}, close() {} }
    },
  })

  const p1 = startVoiceCall('b1', 'voice-bot')
  hangupVoiceCall()
  resolveFirst({
    play() {},
    stop() {
      firstStopped++
    },
  })
  await p1

  assert.equal(firstStopped, 1, 'pending mic tracks must be stopped after hangup')
  assert.equal(connectCount, 0, 'must not connect after hangup during permission prompt')
  assert.equal(useVoiceCallStore.getState().phase, 'ended')

  let resolveA!: (a: { play: () => void; stop: () => void }) => void
  let resolveB!: (a: { play: () => void; stop: () => void }) => void
  let stoppedA = 0
  let stoppedB = 0
  let callNum = 0
  setVoiceCallDepsForTest({
    support: () => 'ok',
    startAudio: () =>
      new Promise((resolve) => {
        callNum++
        if (callNum === 1) resolveA = resolve
        else resolveB = resolve
      }),
    connect: (_id, cb) => {
      connectCount++
      cb.onState({ call_id: `c-${connectCount}`, state: 'listening', muted: false, attention: false })
      return { sendAudio() {}, setMuted() {}, hangup() {}, close() {} }
    },
  })

  const pA = startVoiceCall('b1', 'voice-bot')
  hangupVoiceCall()
  const pB = startVoiceCall('b1', 'voice-bot')
  resolveA({ play() {}, stop() { stoppedA++ } })
  await pA
  assert.equal(stoppedA, 1)
  assert.equal(connectCount, 0)
  resolveB({ play() {}, stop() { stoppedB++ } })
  await pB
  assert.equal(stoppedB, 0)
  assert.equal(connectCount, 1)
  assert.equal(useVoiceCallStore.getState().phase, 'listening')
})

test('review #5：onInterrupt 發生時先送 hangup 再結束通話，不讓 daemon 留等 10 秒', async () => {
  const { startVoiceCall } = await import('../store/voiceCall')
  let triggerInterrupt!: () => void
  let hangupCalls = 0
  let audioStopped = 0

  setVoiceCallDepsForTest({
    support: () => 'ok',
    startAudio: async ({ onInterrupt }) => {
      triggerInterrupt = onInterrupt
      return {
        play() {},
        stop() {
          audioStopped++
        },
      }
    },
    connect: (_id, cb) => {
      cb.onState({ call_id: 'c1', state: 'listening', muted: false, attention: false })
      return {
        sendAudio() {},
        setMuted() {},
        hangup() {
          hangupCalls++
          cb.onEnded({ reason: 'hangup' })
        },
        close() {},
      }
    },
  })

  await startVoiceCall('b1', 'voice-bot')
  triggerInterrupt()
  assert.equal(hangupCalls, 1, 'onInterrupt must send hangup before closing')
  assert.equal(audioStopped, 1)
  assert.equal(useVoiceCallStore.getState().phase, 'ended')
  assert.equal(useVoiceCallStore.getState().endedReason, 'audio_failed')
})
