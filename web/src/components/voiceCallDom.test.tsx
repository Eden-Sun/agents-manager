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
    'bot_not_voice',
    'audio_missing',
    'call_gone',
  ]
  const fallback = voiceCallEndedMessage('__unknown__', t)
  for (const r of reasons) {
    const msg = voiceCallEndedMessage(r, t)
    assert.ok(msg.length > 0 && msg !== fallback, `missing message for ${r}`)
  }
})
