import test, { after, afterEach, before, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { act, click, fakeApi, keydown, mount, settle, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { installManualTimers } from '../testing/manualTimers'
import { resetMicLockForTest, useMicLock } from '../lib/micLock'
import { resetVoiceCallForTest, setVoiceCallDepsForTest, useVoiceCallStore } from '../store/voiceCall'
import { voiceCallEndedMessage } from './voiceCallCopy'
import en from '../i18n/en/chat-voice'
import type { BotVoiceCall } from '../api/types'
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

const READY_PHONE: BotVoiceCall = { ready: true, reason: null }

const bot = (id: string, name: string, voiceCall: BotVoiceCall | null = null) => ({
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
  voiceCall,
})

test('VoiceCallButton 只出現在可通話的 bot，按下才撥打且不會自動開始', async () => {
  let started = 0
  setVoiceCallDepsForTest({
    support: () => 'ok',
    startAudio: async () => ({ play() {}, stop() {} }),
    connect: (_id, cb) => {
      started++
      cb.onState({ call_id: 'c1', state: 'connecting', muted: false, attention: false })
      return { sendAudio() {}, setMuted() {}, hangup() {}, close() {} }
    },
  })
  useStore.setState({
    bots: [bot('b1', 'voice-bot', READY_PHONE), bot('b2', 'plain-bot', null)],
    runs: { b1: { id: 'r1', bot_id: 'b1', state: 'running', agent_status: 'idle' } },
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
  assert.equal(useVoiceCallStore.getState().phase, 'connecting')
  assert.match(root.querySelector('.vc-state-text')?.textContent ?? '', /連線中/)
  assert.ok(root.querySelector('.vc-bar'))
  assert.ok(root.querySelector('.vc-sheet'))
})

test('主機沒有音訊時按鈕仍可見，按下去只說明原因，沒有登入按鈕也不撥號', async () => {
  const reqs = fakeApi(() => undefined)
  useStore.setState({ bots: [bot('b1', 'voice-bot', { ready: false, reason: 'audio_missing' })] } as never)
  const root = await mount(
    <div>
      <VoiceCallButton botId="b1" />
      <VoiceCallOverlay />
    </div>,
  )
  const btn = root.querySelector<HTMLButtonElement>('.voice-call-trigger')!
  assert.equal(btn.disabled, false)
  await click(btn)
  await settle()
  const dlg = root.querySelector('[data-k="phone-not-ready-dialog"]')!
  assert.match(dlg.textContent ?? '', /主機不支援語音通話音訊/)
  assert.deepEqual(Array.from(dlg.querySelectorAll('.vc-controls button')).map((b) => b.textContent), ['關閉'])
  assert.equal(useVoiceCallStore.getState().phase, 'idle')
  assert.equal(reqs.length, 0)
})

test('Mac 沒連線時通話鈕說明原因；bot_status 說連回來了就能撥，說明自己關掉', async () => {
  fakeApi(() => undefined)
  useStore.setState({ bots: [bot('b1', 'mac-bot', { ready: false, reason: 'mac_host_offline' })] } as never)
  const root = await mount(
    <div>
      <VoiceCallButton botId="b1" />
      <VoiceCallOverlay />
    </div>,
  )
  await click(root.querySelector<HTMLButtonElement>('.voice-call-trigger')!)
  await settle()
  assert.match(root.querySelector('[data-k="phone-not-ready-dialog"]')?.textContent ?? '', /Mac 目前沒有連線.*連上之後再撥/)
  await act(async () => {
    useStore.setState({ bots: [bot('b1', 'mac-bot', READY_PHONE)] } as never)
  })
  assert.equal(root.querySelector('[data-k="phone-not-ready-dialog"]'), null)
  assert.equal(root.querySelector('.voice-call-trigger.not-ready'), null)
})

test('VoiceCallOverlay：speaking + muted 同時顯示、ending_soon 警告、attention 不自動核准並可切回畫面、reconnecting 與 ended', async () => {
  useStore.setState({
    bots: [bot('b1', 'voice-bot', READY_PHONE), bot('b2', 'other-bot', null)],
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
    useVoiceCallStore.setState({ phase: 'ended', endedReason: 'call_not_connected', endedDetail: '… Call · connecting…', sheetOpen: true })
  })
  await settle()
  assert.match(root.querySelector('.vc-ended-reason')?.textContent ?? '', /通話沒有接通/)
  assert.match(root.querySelector('.vc-ended-detail')?.textContent ?? '', /Call · connecting/)
})

test('通話按鈕順序：大頁面掛斷／縮小／靜音三顆，縮小列掛斷在靜音左邊，標題列沒有按鈕', async () => {
  useStore.setState({
    bots: [bot('b1', 'voice-bot', READY_PHONE)],
    selectedBotId: 'b1',
  } as never)

  const root = await mount(<VoiceCallOverlay />)

  const orderOf = (container: Element, hangupCls: string) => {
    const kids = [...container.children]
    const hangupAt = kids.findIndex((el) => el.className.includes(hangupCls))
    const muteAt = kids.findIndex((el) => el.hasAttribute('aria-pressed'))
    return hangupAt >= 0 && muteAt >= 0 && hangupAt < muteAt
  }

  for (const muted of [false, true]) {
    await act(async () => {
      useVoiceCallStore.setState({
        botId: 'b1',
        botName: 'voice-bot',
        callId: 'c1',
        phase: 'listening',
        muted,
        attention: false,
        endingSoonSecs: null,
        startedAt: Date.now() - 5_000,
        sheetOpen: true,
      })
    })
    await settle()
    const controls = root.querySelector('.vc-controls')!
    assert.equal(orderOf(controls, 'hangup'), true, `大頁面 muted=${muted} 時掛斷在靜音左邊`)
    assert.equal(controls.children[0]?.className.includes('hangup'), true)
    const barActions = root.querySelector('.vc-bar-actions')!
    assert.equal(orderOf(barActions, 'hangup'), true, `縮小列 muted=${muted} 時掛斷在靜音左邊`)
    assert.equal(barActions.children[0]?.className.includes('hangup'), true)
    const barHangup = barActions.querySelector<HTMLButtonElement>('.vc-bar-icon-btn.hangup')!
    const barMute = barActions.querySelector<HTMLButtonElement>('.vc-bar-icon-btn.mute')!
    assert.equal(barHangup.textContent.trim(), '', '列上掛斷只有圖示沒有文字')
    assert.equal(barHangup.getAttribute('aria-label'), '掛斷通話（按住 1 秒）')
    assert.equal(barHangup.title, '掛斷通話（按住 1 秒）')
    assert.equal(barMute.textContent.trim(), '', '列上靜音只有圖示沒有文字')
    assert.equal(barMute.getAttribute('aria-pressed'), String(muted))
    assert.equal(barMute.title, muted ? '取消靜音' : '靜音')
    const sheetRows = [...root.querySelector('.vc-sheet')!.children].map((el) => el.className.split(' ')[0])
    assert.deepEqual(sheetRows, ['vc-head', 'vc-talk-zone', 'vc-notices', 'vc-status-line', 'vc-controls'], '對話在上、通知、狀態列、按鈕在下')
    assert.ok(root.querySelector('.vc-status-line .vc-orb-small'), '狀態列有小 orb')
    assert.ok(root.querySelector('.vc-status-line .vc-clock'), '時鐘在狀態列')
    assert.equal(root.querySelector('.vc-head .vc-clock') === null, true, '標題列不再放時鐘')
    assert.equal(controls.children.length, 3, '大頁面底部三顆按鈕')
    assert.equal(controls.children[1]?.textContent.trim(), '縮小', '中間是縮小')
    assert.equal(root.querySelectorAll('.vc-head button').length, 0, '標題列沒有縮小與關閉按鈕')
    const minBtn = [...controls.querySelectorAll<HTMLButtonElement>('button')].find((b) => b.textContent.trim() === '縮小')!
    await click(minBtn)
    await settle()
    assert.equal(useVoiceCallStore.getState().sheetOpen, false, '底部縮小收起大頁面')
    assert.ok(root.querySelector('.vc-bar'), '收起後通話列還在')
  }
})

test('每個合約 ended reason 都有對應的白話中文訊息', () => {
  const t = ((k: string, vars?: Record<string, string | number>) => {
    let out = k
    if (vars) {
      for (const [vk, vv] of Object.entries(vars)) out = out.replace(`{${vk}}`, String(vv))
    }
    return out
  }) as TFn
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
    'bot_needs_restart',
    'call_not_connected',
    'bot_screen_prompt',
    'call_ending',
    'bot_not_supported',
    'audio_missing',
    'call_gone',
    'mac_not_apple_silicon',
    'mac_helper_failed',
    'mac_host_offline',
    'mac_blackhole_missing',
    'mac_microphone_denied',
    'mac_system_audio_denied',
    'mac_macos_too_old',
    'mac_input_busy',
    'mac_input_refused',
    'mac_input_changed',
    'mac_device_lost',
    'mac_link_lost',
  ]
  const fallback = voiceCallEndedMessage('__unknown__', t)
  for (const r of reasons) {
    const msg = voiceCallEndedMessage(r, t)
    assert.ok(msg.length > 0 && msg !== fallback, `missing message for ${r}`)
  }
  for (const r of reasons.filter((r) => r.startsWith('mac_'))) {
    const zh = voiceCallEndedMessage(r, t)
    assert.ok(en[zh as keyof typeof en], `no English for ${r}`)
    assert.doesNotMatch(zh + en[zh as keyof typeof en], /daemon|herdr/i, r)
  }
  for (const gone of ['bot_working', 'bot_background_jobs', 'bot_jobs_unreadable', 'bot_no_conversation', 'bot_auto_mode', 'login_missing', 'switch_failed']) {
    assert.equal(voiceCallEndedMessage(gone, t), fallback, `${gone} is no longer a reason`)
  }
  assert.match(voiceCallEndedMessage('bot_needs_restart', t), /重啟一次就能通話（只需要這一次）/)
  assert.match(voiceCallEndedMessage('bot_screen_prompt', t), /到 Bot 畫面處理後再撥/)
  assert.equal(voiceCallEndedMessage('audio_missing', t), '這台主機不支援語音通話的音訊。')
  assert.equal(voiceCallEndedMessage('audio_missing', t, 'linux'), '這台主機不支援語音通話的音訊。')
  assert.match(voiceCallEndedMessage('audio_missing', t, 'macos'), /Apple 晶片 Mac/)
  assert.doesNotMatch(voiceCallEndedMessage('audio_missing', t, 'windows'), /ALSA|Apple/)
  assert.equal(voiceCallEndedMessage('bad_audio', t), '手機送來的聲音資料不正常，通話已結束。可以直接重撥。')
  const restartingZh = voiceCallEndedMessage('daemon_stopping', t)
  assert.equal(restartingZh, '系統正在重新啟動，通話已結束。')
  assert.equal(en[restartingZh as keyof typeof en], 'The system is restarting; call ended.')
  assert.doesNotMatch(restartingZh + en[restartingZh as keyof typeof en], /daemon/i)
})

test('Mac 缺 BlackHole：寫出要裝什麼與兩行指令，可以重撥', async () => {
  useStore.setState({ bots: [bot('b1', 'mac-bot', READY_PHONE)] } as never)
  const root = await mount(<VoiceCallOverlay />)
  await act(async () => {
    useVoiceCallStore.setState({ botId: 'b1', botName: 'mac-bot', phase: 'ended', endedReason: 'mac_blackhole_missing', sheetOpen: true })
  })
  await settle()
  assert.match(root.querySelector('.vc-ended-reason')?.textContent ?? '', /聲音元件（BlackHole 2ch）.*需輸入 Mac 密碼/)
  assert.equal(root.querySelector('.vc-fix-commands')?.textContent, 'brew install --cask blackhole-2ch\nsudo killall coreaudiod')
  assert.match(root.querySelector('.vc-ended-btn')?.textContent ?? '', /重撥/)
})

test('Intel 或 macOS 太舊的 Mac 重撥也不會通：只留關閉；其他 Mac 原因可以重撥', async () => {
  useStore.setState({ bots: [bot('b1', 'mac-bot', READY_PHONE)] } as never)
  const root = await mount(<VoiceCallOverlay />)
  for (const [endedReason, want] of [
    ['mac_not_apple_silicon', ['關閉']],
    ['mac_macos_too_old', ['關閉']],
    ['mac_link_lost', ['重撥', '關閉']],
  ] as const) {
    await act(async () => {
      useVoiceCallStore.setState({ botId: 'b1', botName: 'mac-bot', phase: 'ended', endedReason, sheetOpen: true })
    })
    assert.deepEqual(Array.from(root.querySelectorAll('.vc-controls button')).map((b) => b.textContent), want, endedReason)
  }
})

test('掛斷後 Mac 上的 Claude 還在用麥克風：跳出說明並帶去 Bot 畫面；已在另一通時不打擾', async () => {
  const { hangupVoiceCall, startVoiceCall } = await import('../store/voiceCall')
  let late: (() => void) | undefined
  setVoiceCallDepsForTest({
    support: () => 'ok',
    startAudio: async () => ({ play() {}, stop() {} }),
    connect: (_id, cb) => {
      late = cb.onStillRecording
      cb.onState({ call_id: 'c1', state: 'listening', muted: false, attention: false })
      return { sendAudio() {}, setMuted() {}, hangup() {}, close() {} }
    },
  })
  useStore.setState({ bots: [bot('b1', 'mac-bot', READY_PHONE)] } as never)
  const root = await mount(<VoiceCallOverlay />)
  await act(async () => { await startVoiceCall('b1', 'mac-bot') })
  const first = late!
  await act(async () => { hangupVoiceCall() })
  await act(async () => { first() })
  await settle()
  assert.match(root.querySelector('.vc-ended-box')?.textContent ?? '', /還佔著麥克風/)
  assert.match(root.querySelector('.vc-ended-btn')?.textContent ?? '', /前往 Bot 畫面/)
  await act(async () => { await startVoiceCall('b1', 'mac-bot') })
  await act(async () => { first() })
  assert.equal(useVoiceCallStore.getState().phase, 'listening')
  assert.equal(useVoiceCallStore.getState().stillRecording, false)
})

test('還沒有音訊設定的 Bot：說明要重啟一次並提供重啟，不自己重啟也不重撥', async () => {
  const { startVoiceCall } = await import('../store/voiceCall')
  let dials = 0
  let ended!: (m: { reason: string; detail?: string }) => void
  setVoiceCallDepsForTest({
    support: () => 'ok',
    startAudio: async () => ({ play() {}, stop() {} }),
    connect: (_id, cb) => {
      dials++
      ended = cb.onEnded
      return { sendAudio() {}, setMuted() {}, hangup() {}, close() {} }
    },
  })
  const reqs = fakeApi(() => undefined)
  const restarts = () => reqs.filter((r) => r.method === 'POST' && /\/bots\/b1\/restart/.test(r.path)).length
  const root = await mount(<VoiceCallOverlay />)
  const labels = () => Array.from(root.querySelectorAll('.vc-controls .vc-ended-btn')).map((b) => b.textContent)
  await act(async () => startVoiceCall('b1', 'voice-bot'))
  await act(async () => ended({ reason: 'bot_needs_restart' }))
  await settle()
  assert.match(root.querySelector('.vc-ended-reason')?.textContent ?? '', /重啟一次就能通話/)
  assert.deepEqual(labels(), ['重啟 Bot', '關閉'])
  assert.equal(restarts(), 0, 'nothing restarts until the user asks')
  await click(root.querySelector<HTMLButtonElement>('[data-k="voice-call-restart"]')!)
  await settle()
  assert.equal(restarts(), 1)
  assert.equal(dials, 1, 'the restart does not dial by itself')
  assert.equal(useVoiceCallStore.getState().phase, 'idle')

  await act(async () => startVoiceCall('b1', 'voice-bot'))
  await act(async () => ended({ reason: 'bot_screen_prompt' }))
  await settle()
  assert.deepEqual(labels(), ['前往 Bot 畫面', '關閉'])
  await act(async () => useVoiceCallStore.setState({ endedReason: 'refused', endedDetail: "Couldn't add voice calls to your login. Run /voice call to retry." }))
  await settle()
  assert.deepEqual(labels(), ['重撥', '關閉'])
  assert.match(root.querySelector('.vc-ended-detail')?.textContent ?? '', /Couldn't add voice calls to your login/)
  assert.equal(root.textContent?.includes('停掉並撥號'), false)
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
  assert.equal(root.querySelector('.vc-tools-note')?.textContent, '可以正常對話，但需要操作工具的要求目前會被拒絕。')
  assert.equal(root.querySelector('.vc-banner.warn'), null)

  await act(async () => {
    emitNotice({ code: 'ending_soon', seconds: 60 })
  })
  await settle()
  assert.equal(root.querySelector('.vc-tools-note')?.textContent, '可以正常對話，但需要操作工具的要求目前會被拒絕。')
  assert.match(root.querySelector('.vc-banner.warn')?.textContent ?? '', /60 秒/)

  await act(async () => {
    emitNotice({ code: 'tools_blocked' })
  })
  await settle()
  assert.equal(root.querySelector('.vc-tools-note')?.textContent, '可以正常對話，但需要操作工具的要求目前會被拒絕。')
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
    connect: (_id, _cb, _deps, ready) => {
      void ready?.then(
        () => {
          connectCount++
        },
        () => undefined,
      )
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
  assert.equal(connectCount, 0, 'must not start the call after hangup during permission prompt')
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
    connect: (_id, cb, _deps, ready) => {
      void ready?.then(
        () => {
          connectCount++
          cb.onState({ call_id: `c-${connectCount}`, state: 'listening', muted: false, attention: false })
        },
        () => undefined,
      )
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

async function pressEnterOnActive(): Promise<void> {
  const active = document.activeElement
  assert.ok(active instanceof HTMLElement)
  const ev = await keydown(active, 'Enter')
  if (!ev.defaultPrevented && active instanceof HTMLButtonElement) {
    await click(active)
  }
  await settle()
}

test('real call path: connecting -> normal ended focuses 關閉, Enter and Escape close without dialling, and keeps focus if already inside sheet', async () => {
  const { startVoiceCall } = await import('../store/voiceCall')
  const dials: number[] = []
  let onEnded!: (m: { reason: string; detail?: string }) => void
  setVoiceCallDepsForTest({
    support: () => 'ok',
    startAudio: async () => ({ play() {}, stop() {} }),
    connect: (_id, cb) => {
      dials.push(0)
      onEnded = cb.onEnded
      return { sendAudio() {}, setMuted() {}, hangup() {}, close() {} }
    },
  })

  const root = await mount(<VoiceCallOverlay />)

  await act(async () => {
    await startVoiceCall('b1', 'voice-bot')
  })
  await new Promise((r) => requestAnimationFrame(r))
  await settle()
  assert.equal(document.activeElement?.textContent, '縮小')

  await act(async () => {
    onEnded({ reason: 'hangup' })
  })
  await settle()

  const btns = Array.from(root.querySelectorAll<HTMLButtonElement>('.vc-controls .vc-ended-btn'))
  assert.equal(btns[0]!.textContent, '重撥')
  assert.equal(btns[1]!.textContent, '關閉')
  assert.equal(document.activeElement === btns[1], true, 'focus must move to 關閉 on normal ended page')
  assert.equal(document.activeElement === btns[0], false)

  await pressEnterOnActive()
  assert.equal(useVoiceCallStore.getState().phase, 'idle')
  assert.equal(useVoiceCallStore.getState().sheetOpen, false)
  assert.deepEqual(dials, [0])

  await act(async () => {
    await startVoiceCall('b1', 'voice-bot')
  })
  await new Promise((r) => requestAnimationFrame(r))
  await settle()
  const closeIcon = [...root.querySelectorAll<HTMLButtonElement>('.vc-controls .vc-ctrl-btn')].find((b) => b.textContent.trim() === '縮小')!
  assert.ok(closeIcon)
  closeIcon.focus()
  assert.equal(document.activeElement, closeIcon)

  await act(async () => {
    onEnded({ reason: 'hangup' })
  })
  await settle()
  assert.equal(document.activeElement === closeIcon, true, 'must not move focus when already on an element inside the sheet')

  await keydown(document.activeElement!, 'Escape')
  await settle()
  assert.equal(useVoiceCallStore.getState().phase, 'idle')
  assert.equal(useVoiceCallStore.getState().sheetOpen, false)
  assert.deepEqual(dials, [0, 0])
})

test('Escape during connecting or live call does nothing, and ended Escape respects top dialog, IME, and defaultPrevented', async () => {
  const { startVoiceCall } = await import('../store/voiceCall')
  let onState!: (m: { call_id: string; state: 'listening'; muted: boolean; attention: boolean }) => void
  let onEnded!: (m: { reason: string; detail?: string }) => void
  let hangupCalls = 0
  setVoiceCallDepsForTest({
    support: () => 'ok',
    startAudio: async () => ({ play() {}, stop() {} }),
    connect: (_id, cb) => {
      onState = cb.onState
      onEnded = cb.onEnded
      return {
        sendAudio() {},
        setMuted() {},
        hangup() {
          hangupCalls++
        },
        close() {},
      }
    },
  })

  await mount(<VoiceCallOverlay />)

  await act(async () => {
    await startVoiceCall('b1', 'voice-bot')
  })
  await new Promise((r) => requestAnimationFrame(r))
  await settle()
  assert.equal(useVoiceCallStore.getState().phase, 'connecting')

  await keydown(document.activeElement!, 'Escape')
  await settle()
  assert.equal(useVoiceCallStore.getState().phase, 'connecting')
  assert.equal(useVoiceCallStore.getState().sheetOpen, true)
  assert.equal(hangupCalls, 0)

  await act(async () => {
    onState({ call_id: 'c1', state: 'listening', muted: false, attention: false })
  })
  await settle()
  assert.equal(useVoiceCallStore.getState().phase, 'listening')

  await keydown(document.activeElement!, 'Escape')
  await settle()
  assert.equal(useVoiceCallStore.getState().phase, 'listening')
  assert.equal(useVoiceCallStore.getState().sheetOpen, true)
  assert.equal(hangupCalls, 0)

  await act(async () => {
    onEnded({ reason: 'hangup' })
  })
  await settle()
  assert.equal(useVoiceCallStore.getState().phase, 'ended')

  await keydown(document.activeElement!, 'Escape', { isComposing: true })
  await settle()
  assert.equal(useVoiceCallStore.getState().phase, 'ended')
  assert.equal(useVoiceCallStore.getState().sheetOpen, true)

  const ime229 = new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true })
  Object.defineProperty(ime229, 'keyCode', { value: 229 })
  await act(async () => {
    document.activeElement!.dispatchEvent(ime229)
  })
  await settle()
  assert.equal(useVoiceCallStore.getState().phase, 'ended')
  assert.equal(useVoiceCallStore.getState().sheetOpen, true)

  const handled = new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true })
  handled.preventDefault()
  await act(async () => {
    document.activeElement!.dispatchEvent(handled)
  })
  await settle()
  assert.equal(useVoiceCallStore.getState().phase, 'ended')
  assert.equal(useVoiceCallStore.getState().sheetOpen, true)

  const upperModal = document.createElement('div')
  upperModal.setAttribute('role', 'dialog')
  upperModal.setAttribute('aria-modal', 'true')
  const upperBtn = document.createElement('button')
  upperBtn.textContent = 'top'
  upperModal.appendChild(upperBtn)
  document.body.appendChild(upperModal)
  try {
    upperBtn.focus()
    await keydown(upperBtn, 'Escape')
    await settle()
    assert.equal(useVoiceCallStore.getState().phase, 'ended')
    assert.equal(useVoiceCallStore.getState().sheetOpen, true)

    await keydown(document.body, 'Escape')
    await settle()
    assert.equal(useVoiceCallStore.getState().phase, 'ended')
    assert.equal(useVoiceCallStore.getState().sheetOpen, true)
  } finally {
    upperModal.remove()
  }

  await keydown(document.body, 'Escape')
  await settle()
  assert.equal(useVoiceCallStore.getState().phase, 'idle')
  assert.equal(useVoiceCallStore.getState().sheetOpen, false)
})

test('通話列放進目前畫面的位置：輸入框上方優先，沒有輸入框時在頁面底部，結束後位置收掉', async () => {
  const { VoiceCallBarSlot } = await import('./VoiceCallBarSlot')
  const view = (composer: boolean) => (
    <div>
      <div id="page"><VoiceCallBarSlot place="page" /></div>
      <div id="chat">{composer ? <VoiceCallBarSlot place="composer" /> : null}</div>
      <VoiceCallOverlay />
    </div>
  )
  useVoiceCallStore.setState({ botId: 'b1', botName: 'voice-bot', callId: 'c1', phase: 'listening', startedAt: Date.now(), sheetOpen: false })
  await mount(view(true))
  await settle()
  assert.ok(document.querySelector('#chat .vc-bar'))
  assert.equal(document.querySelectorAll('.vc-bar').length, 1)
  await click([...document.querySelectorAll<HTMLButtonElement>('.vc-bar button')].find((b) => b.hasAttribute('aria-pressed'))!)
  assert.equal(useVoiceCallStore.getState().muted, true)
  await click(document.querySelector('.vc-bar-main')!)
  assert.ok(document.querySelector('.vc-sheet'))
  await unmountAll()
  await mount(view(false))
  await settle()
  assert.ok(document.querySelector('#page .vc-bar'))
  useVoiceCallStore.setState({ phase: 'idle', sheetOpen: false })
  await settle()
  assert.equal(document.querySelector('.vc-slot'), null)
})

test('連線先結束後麥克風才回來：晚到的音訊立刻停掉、晚到的麥克風錯誤不蓋掉原因；權限視窗開著時掛斷不送 start', async () => {
  const { startVoiceCall, hangupVoiceCall } = await import('../store/voiceCall')
  type Audio = { play: () => void; stop: () => void }
  const run = async (end: (cb: { onEnded: (m: { reason: string }) => void }) => void) => {
    let resolveMic!: (a: Audio) => void
    let rejectMic!: (e: Error) => void
    let started = 0
    let closed = 0
    setVoiceCallDepsForTest({
      support: () => 'ok',
      startAudio: () =>
        new Promise<Audio>((resolve, reject) => {
          resolveMic = resolve
          rejectMic = reject
        }),
      connect: (_id, cb, _deps, ready) => {
        void ready?.then(
          () => {
            started++
          },
          () => undefined,
        )
        queueMicrotask(() => end(cb))
        return {
          sendAudio() {},
          setMuted() {},
          hangup() {},
          close() {
            closed++
          },
        }
      },
    })
    const p = startVoiceCall('b1', 'voice-bot')
    await new Promise((r) => setTimeout(r, 0))
    return { p, resolveMic: (a: Audio) => resolveMic(a), rejectMic: (e: Error) => rejectMic(e), started: () => started, closed: () => closed }
  }

  let stopped = 0
  const a = await run((cb) => cb.onEnded({ reason: 'ticket_failed' }))
  assert.equal(useVoiceCallStore.getState().phase, 'ended')
  a.resolveMic({ play() {}, stop: () => void stopped++ })
  await a.p
  await new Promise((r) => setTimeout(r, 0))
  assert.equal(stopped, 1, 'a microphone that opens after the call ended must be stopped')
  assert.equal(a.started(), 0)
  assert.equal(useVoiceCallStore.getState().phase, 'ended')
  assert.equal(useVoiceCallStore.getState().endedReason, 'ticket_failed')
  assert.equal(useMicLock.getState().owner, null)
  resetVoiceCallForTest()

  const b = await run((cb) => cb.onEnded({ reason: 'ticket_failed' }))
  b.rejectMic(Object.assign(new Error('denied'), { name: 'NotAllowedError' }))
  await b.p
  assert.equal(useVoiceCallStore.getState().endedReason, 'ticket_failed', 'the first reason stays')
  assert.equal(b.started(), 0)
  resetVoiceCallForTest()

  const c = await run(() => undefined)
  assert.equal(useVoiceCallStore.getState().phase, 'connecting')
  hangupVoiceCall()
  assert.equal(useVoiceCallStore.getState().endedReason, 'hangup')
  let late = 0
  c.resolveMic({ play() {}, stop: () => void late++ })
  await c.p
  await new Promise((r) => setTimeout(r, 0))
  assert.equal(late, 1)
  assert.equal(c.started(), 0, 'start must not be sent after a hang-up during the permission dialog')
  assert.equal(useVoiceCallStore.getState().endedReason, 'hangup')
})

test('Mac 原本的麥克風換不回去時，結束畫面用一句話告訴使用者；其他情況不顯示', async () => {
  const { startVoiceCall } = await import('../store/voiceCall')
  for (const [input, want] of [
    ['other', /改成另一個麥克風/],
    ['none', /停在通話用音訊（BlackHole）/],
    [undefined, null],
  ] as const) {
    setVoiceCallDepsForTest({
      support: () => 'ok',
      startAudio: async () => ({ play() {}, stop() {} }),
      connect: (_id, cb, _deps, ready) => {
        void ready?.then(() => cb.onEnded(input ? { reason: 'hangup', input } : { reason: 'hangup' }), () => undefined)
        return { sendAudio() {}, setMuted() {}, hangup() {}, close() {} }
      },
    })
    await startVoiceCall('b1', 'voice-bot')
    await new Promise((r) => setTimeout(r, 0))
    assert.equal(useVoiceCallStore.getState().macInput, input ?? null)
    const root = await mount(<VoiceCallOverlay />)
    await settle()
    const text = root.textContent ?? ''
    if (want) assert.match(text, want)
    else assert.doesNotMatch(text, /原本的麥克風/)
    await unmountAll()
    resetVoiceCallForTest()
  }
})

test('大頁面對話框吃滿 talk zone（CSS）：call-lines 在通話頁不被 420px 上限截斷，30 分鐘通知文字貼著圖示', () => {
  const css = readFileSync(new URL('./voiceCall.css', import.meta.url), 'utf8')
  const talkIdx = css.indexOf('.vc-talk-zone > .call-lines {')
  assert.ok(talkIdx >= 0, 'talk zone 的 call-lines 規則在')
  const talkRule = css.slice(talkIdx, css.indexOf('}', talkIdx))
  assert.match(talkRule, /max-height:\s*none/, '對話框不被 max-height 截斷，填滿剩餘高度')
  const warnIdx = css.indexOf('.vc-banner.warn {')
  assert.ok(warnIdx >= 0, 'warn 通知規則在')
  const warnRule = css.slice(warnIdx, css.indexOf('}', warnIdx))
  assert.match(warnRule, /justify-content:\s*flex-start/, '30 分鐘通知文字在圖示旁，不靠右')
})

test('長按掛斷後放開手指不會誤觸重撥；1 秒後真的點重撥才重撥', async () => {
  let connects = 0
  setVoiceCallDepsForTest({
    support: () => 'ok',
    startAudio: async () => ({ play() {}, stop() {} }),
    connect: (_id, cb) => {
      connects++
      cb.onState({ call_id: 'c1', state: 'listening', muted: false, attention: false })
      return { sendAudio() {}, setMuted() {}, hangup() {}, close() {} }
    },
  })
  useStore.setState({
    bots: [bot('b1', 'voice-bot', READY_PHONE)],
    selectedBotId: 'b1',
  } as never)
  const root = await mount(<VoiceCallOverlay />)
  await act(async () => {
    useVoiceCallStore.setState({ botId: 'b1', botName: 'voice-bot', callId: 'c1', phase: 'listening', startedAt: Date.now(), sheetOpen: true })
  })
  await settle()
  const hangup = root.querySelector<HTMLButtonElement>('.vc-ctrl-btn.hangup')!
  assert.ok(hangup, '大頁面有掛斷鈕')
  const timers = installManualTimers()
  const ptr = (type: string) => new PointerEvent(type, { bubbles: true, clientX: 10, clientY: 10, pointerType: 'touch', button: 0, pointerId: 7 })
  try {
    await act(async () => {
      hangup.dispatchEvent(ptr('pointerdown'))
      await timers.clock.advance(3000)
    })
    assert.equal(useVoiceCallStore.getState().phase, 'ended', '按住滿 1 秒掛斷，手指還按著')
    const redial = [...document.querySelectorAll<HTMLButtonElement>('.vc-ended-btn')].find((b) => b.textContent.includes('重撥'))!
    assert.ok(redial, '結束頁有重撥鈕')
    await act(async () => {
      redial.dispatchEvent(ptr('pointerup'))
      redial.dispatchEvent(new MouseEvent('click', { bubbles: true, detail: 1 }))
      await new Promise<void>((r) => setImmediate(r))
    })
    assert.equal(connects, 0, '放開手指的 click 被吞掉，不重撥')
    assert.equal(useVoiceCallStore.getState().phase, 'ended')
    timers.restore()
    const t0 = Date.now()
    while (Date.now() - t0 < 1100) await new Promise<void>((r) => setImmediate(r))
    await click(redial)
    assert.equal(connects, 1, '1 秒後真的點重撥才重撥')
  } finally {
    timers.restore()
    resetVoiceCallForTest()
  }
})

test('長按掛斷後 pointerup 永遠沒來：下一次按壓第一次點就有效，頁面隱藏也解除吞 click', async () => {
  let connects = 0
  setVoiceCallDepsForTest({
    support: () => 'ok',
    startAudio: async () => ({ play() {}, stop() {} }),
    connect: (_id, cb) => {
      connects++
      cb.onState({ call_id: 'c1', state: 'listening', muted: false, attention: false })
      return { sendAudio() {}, setMuted() {}, hangup() {}, close() {} }
    },
  })
  useStore.setState({
    bots: [bot('b1', 'voice-bot', READY_PHONE)],
    selectedBotId: 'b1',
  } as never)
  const root = await mount(<VoiceCallOverlay />)
  await act(async () => {
    useVoiceCallStore.setState({ botId: 'b1', botName: 'voice-bot', callId: 'c1', phase: 'listening', startedAt: Date.now(), sheetOpen: true })
  })
  await settle()
  const timers = installManualTimers()
  const ptr = (id: number) => (type: string) =>
    new PointerEvent(type, { bubbles: true, clientX: 10, clientY: 10, pointerType: 'touch', button: 0, pointerId: id })
  const redialBtn = () => [...document.querySelectorAll<HTMLButtonElement>('.vc-ended-btn')].find((b) => b.textContent.includes('重撥'))!
  try {
    const hangup1 = root.querySelector<HTMLButtonElement>('.vc-ctrl-btn.hangup')!
    await act(async () => {
      hangup1.dispatchEvent(ptr(7)('pointerdown'))
      await timers.clock.advance(3000)
    })
    assert.equal(useVoiceCallStore.getState().phase, 'ended', '長按掛斷，手指的 pointerup 永遠沒來')
    await act(async () => {
      const redial = redialBtn()
      redial.dispatchEvent(ptr(9)('pointerdown'))
      redial.dispatchEvent(new MouseEvent('click', { bubbles: true, detail: 1 }))
      await new Promise<void>((r) => setImmediate(r))
      await new Promise<void>((r) => setImmediate(r))
    })
    assert.equal(connects, 1, '沒有 pointerup 時，下一次按壓第一次點就有效（重撥真的打了）')
    assert.equal(useVoiceCallStore.getState().phase, 'listening')

    const hangup2 = root.querySelector<HTMLButtonElement>('.vc-ctrl-btn.hangup')!
    await act(async () => {
      hangup2.dispatchEvent(ptr(7)('pointerdown'))
      await timers.clock.advance(3000)
    })
    assert.equal(useVoiceCallStore.getState().phase, 'ended', '再次長按掛斷，吞 click 再次武裝')
    const hiddenDesc = Object.getOwnPropertyDescriptor(document, 'hidden')
    Object.defineProperty(document, 'hidden', { value: true, configurable: true })
    try {
      await act(async () => {
        document.dispatchEvent(new Event('visibilitychange'))
      })
    } finally {
      if (hiddenDesc) Object.defineProperty(document, 'hidden', hiddenDesc)
      else delete (document as { hidden?: boolean }).hidden
    }
    const closeBtn = [...document.querySelectorAll<HTMLButtonElement>('.vc-ended-btn')].find((b) => b.textContent.includes('關閉'))!
    await act(async () => {
      closeBtn.dispatchEvent(ptr(9)('pointerdown'))
      closeBtn.dispatchEvent(new MouseEvent('click', { bubbles: true, detail: 1 }))
      await new Promise<void>((r) => setImmediate(r))
    })
    assert.equal(useVoiceCallStore.getState().phase, 'idle', '頁面隱藏解除吞 click 後，點關閉真的關了')
  } finally {
    timers.restore()
    resetVoiceCallForTest()
  }
})
