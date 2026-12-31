import test, { after, afterEach, before, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { act, click, fakeApi, keydown, mount, settle, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { resetMicLockForTest, useMicLock } from '../lib/micLock'
import { resetVoiceCallForTest, setVoiceCallDepsForTest, useVoiceCallStore, type VoiceCallRuntimeDeps } from '../store/voiceCall'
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
      return { sendAudio() {}, setMuted() {}, hangup() {}, hold() {}, close() {} }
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
    useVoiceCallStore.setState({ phase: 'held', holdUntil: Date.now() + 9 * 60_000 + 42_000, sheetOpen: true })
  })
  await settle()
  assert.match(root.querySelector('.vc-state-text')?.textContent ?? '', /通話保留中 · 09:42/)

  await act(async () => useStore.setState({ notices: [] } as never))
  await act(async () => {
    useVoiceCallStore.setState({ phase: 'ended', endedReason: 'call_not_connected', endedDetail: '… Call · connecting…', sheetOpen: true })
  })
  await settle()
  assert.equal(root.querySelector('.vc-sheet'), null, 'ended by server closes the sheet by itself')
  assert.equal(useVoiceCallStore.getState().phase, 'idle')
  const notice = useStore.getState().notices.at(-1)
  assert.match(notice?.text ?? '', /通話沒有接通/)
  assert.match(notice?.text ?? '', /Call · connecting/)
})

test('通話按鈕順序：大頁面底部掛斷／靜音兩顆、縮小置中在兩顆上方、單一狀態顯示，縮小列掛斷在靜音左邊', async () => {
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
    assert.equal(barHangup.textContent.trim(), '»', '列上掛斷只有圖示沒有文字')
    assert.equal(barHangup.getAttribute('aria-label'), '滑動掛斷')
    assert.equal(barHangup.title, '滑動掛斷')
    assert.equal(barMute.textContent.trim(), '', '列上靜音只有圖示沒有文字')
    assert.equal(barMute.getAttribute('aria-pressed'), String(muted))
    assert.equal(barMute.title, muted ? '取消靜音' : '靜音')
    const sheet = root.querySelector('.vc-sheet')!
    const sheetRows = [...sheet.children].map((el) => el.className.split(' ')[0])
    assert.deepEqual(sheetRows, ['vc-talk-zone', 'vc-notices', 'vc-minimize-row', 'vc-controls'], '主區、通知、置中縮小、底部兩鈕')
    assert.equal(root.querySelector('.vc-orb-small'), null, '不再重複顯示第二個小 orb')
    assert.equal(root.querySelectorAll('.vc-sheet .vc-orb').length, 1, '全頁只保留一個大狀態圓')
    const hero = root.querySelector('.vc-hero')!
    assert.ok(hero, '名稱、大圓、狀態與計時集中在同一個置中區塊')
    assert.deepEqual([...hero.children].map((el) => el.className.split(' ')[0]), ['vc-bot-name', 'vc-orb', 'vc-status-line'])
    assert.ok(hero.querySelector('.vc-status-line .vc-state-text'), '狀態文字直接在大圓下')
    assert.ok(hero.querySelector('.vc-status-line .vc-clock'), '計時器直接在大圓下')
    assert.equal(controls.children.length, 2, '大頁面底部只留滑動掛斷與靜音兩顆')
    assert.equal(controls.children[0]?.className.includes('hangup'), true)
    assert.equal(controls.children[1]?.className.includes('mute'), true)
    const minRow = sheet.querySelector<HTMLElement>('.vc-minimize-row')!
    assert.ok(minRow, '縮小列存在')
    assert.equal(minRow.children.length, 1, '縮小列只放一顆按鈕')
    assert.equal(minRow.nextElementSibling?.className.split(' ')[0], 'vc-controls', '縮小列緊接在底部兩鈕上方')
    const minBtn = minRow.querySelector<HTMLButtonElement>('.vc-minimize-btn')!
    assert.ok(minBtn, '縮小列內有縮小按鈕')
    assert.equal(minBtn.getAttribute('aria-label'), '縮小')
    assert.equal(minBtn.textContent.trim(), '縮小', '縮小按鈕顯示「縮小」文字')
    assert.equal(controls.querySelectorAll('.vc-minimize-btn').length, 0, '縮小鈕不在底部兩鈕內')
    assert.equal(controls.querySelectorAll('button').length, 2, '底部只有掛斷與靜音兩顆')
    await click(minBtn)
    await settle()
    assert.equal(useVoiceCallStore.getState().sheetOpen, false, '縮小收起大頁面')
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

test('Mac 缺 BlackHole：結束即關閉，通知寫出要裝什麼與兩行指令', async () => {
  useStore.setState({ bots: [bot('b1', 'mac-bot', READY_PHONE)] } as never)
  const root = await mount(<VoiceCallOverlay />)
  await act(async () => {
    useVoiceCallStore.setState({ botId: 'b1', botName: 'mac-bot', phase: 'ended', endedReason: 'mac_blackhole_missing', sheetOpen: true })
  })
  await settle()
  assert.equal(root.querySelector('.vc-sheet'), null, 'sheet closes by itself')
  const notice = useStore.getState().notices.at(-1)
  assert.match(notice?.text ?? '', /聲音元件（BlackHole 2ch）.*需輸入 Mac 密碼/s)
  assert.match(notice?.text ?? '', /brew install --cask blackhole-2ch\nsudo killall coreaudiod/)
})

test('Intel 或 macOS 太舊的 Mac：結束即關閉並跳通知，不留重撥鈕', async () => {
  useStore.setState({ bots: [bot('b1', 'mac-bot', READY_PHONE)] } as never)
  const root = await mount(<VoiceCallOverlay />)
  for (const endedReason of ['mac_not_apple_silicon', 'mac_macos_too_old', 'mac_link_lost'] as const) {
    await act(async () => useStore.setState({ notices: [] } as never))
    await act(async () => {
      useVoiceCallStore.setState({ botId: 'b1', botName: 'mac-bot', phase: 'ended', endedReason, sheetOpen: true })
    })
    await settle()
    assert.equal(root.querySelector('.vc-sheet'), null, endedReason)
    assert.ok(useStore.getState().notices.at(-1)?.text, endedReason)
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
      return { sendAudio() {}, setMuted() {}, hangup() {}, hold() {}, close() {} }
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

test('還沒有音訊設定的 Bot：結束即關閉並跳通知，不自己重啟也不重撥', async () => {
  const { startVoiceCall } = await import('../store/voiceCall')
  let dials = 0
  let ended!: (m: { reason: string; detail?: string }) => void
  setVoiceCallDepsForTest({
    support: () => 'ok',
    startAudio: async () => ({ play() {}, stop() {} }),
    connect: (_id, cb) => {
      dials++
      ended = cb.onEnded
      return { sendAudio() {}, setMuted() {}, hangup() {}, hold() {}, close() {} }
    },
  })
  const reqs = fakeApi(() => undefined)
  const restarts = () => reqs.filter((r) => r.method === 'POST' && /\/bots\/b1\/restart/.test(r.path)).length
  const root = await mount(<VoiceCallOverlay />)
  await act(async () => startVoiceCall('b1', 'voice-bot'))
  await act(async () => ended({ reason: 'bot_needs_restart' }))
  await settle()
  assert.equal(root.querySelector('.vc-sheet'), null, 'sheet closes by itself')
  assert.equal(useVoiceCallStore.getState().phase, 'idle')
  assert.match(useStore.getState().notices.at(-1)?.text ?? '', /重啟一次就能通話/)
  assert.equal(restarts(), 0, 'nothing restarts by itself')
  assert.equal(dials, 1, 'nothing redials by itself')

  await act(async () => startVoiceCall('b1', 'voice-bot'))
  await act(async () => ended({ reason: 'bot_screen_prompt' }))
  await settle()
  assert.equal(root.querySelector('.vc-sheet'), null)
  assert.match(useStore.getState().notices.at(-1)?.text ?? '', /要你先確認/)

  await act(async () => startVoiceCall('b1', 'voice-bot'))
  await act(async () => ended({ reason: 'refused', detail: "Couldn't add voice calls to your login. Run /voice call to retry." }))
  await settle()
  assert.equal(root.querySelector('.vc-sheet'), null, 'refused before connect also closes')
  assert.match(useStore.getState().notices.at(-1)?.text ?? '', /沒有接受語音通話/)
  assert.match(useStore.getState().notices.at(-1)?.text ?? '', /Couldn't add voice calls to your login/)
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
      return { sendAudio() {}, setMuted() {}, hangup() {}, hold() {}, close() {} }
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
      return { sendAudio() {}, setMuted() {}, hangup() {}, hold() {}, close() {} }
    },
  })

  const p1 = startVoiceCall('b1', 'voice-bot')
  await new Promise((r) => setTimeout(r, 0))
  hangupVoiceCall()
  await new Promise((r) => setTimeout(r, 0))
  resolveFirst({
    play() {},
    stop() {
      firstStopped++
    },
  })
  await p1

  assert.equal(firstStopped, 1, 'pending mic tracks must be stopped after hangup')
  assert.equal(connectCount, 0, 'must not start the call after hangup during permission prompt')
  assert.equal(useVoiceCallStore.getState().phase, 'idle')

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
      return { sendAudio() {}, setMuted() {}, hangup() {}, hold() {}, close() {} }
    },
  })

  const pA = startVoiceCall('b1', 'voice-bot')
  await new Promise((r) => setTimeout(r, 0))
  hangupVoiceCall()
  const pB = startVoiceCall('b1', 'voice-bot')
  resolveA({ play() {}, stop() { stoppedA++ } })
  await pA
  assert.equal(stoppedA, 1)
  assert.equal(connectCount, 0)
  await new Promise((r) => setTimeout(r, 0))
  resolveB({ play() {}, stop() { stoppedB++ } })
  await pB
  assert.equal(stoppedB, 0)
  assert.equal(connectCount, 1)
  assert.equal(useVoiceCallStore.getState().phase, 'listening')
})

test('onInterrupt 在接通前發生：先送 hangup 再以 audio_failed 結束，不讓 daemon 留等 10 秒', async () => {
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
      cb.onState({ call_id: 'c1', state: 'connecting', muted: false, attention: false })
      return {
        sendAudio() {},
        setMuted() {},
        hold() {},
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

test('onInterrupt 在接通後發生：不掛斷，保留通話並停止麥克風', async () => {
  const { startVoiceCall } = await import('../store/voiceCall')
  let triggerInterrupt!: () => void
  let hangupCalls = 0
  let holdCalls = 0
  let audioStopped = 0
  setVoiceCallDepsForTest({
    support: () => 'ok',
    startAudio: async ({ onInterrupt }) => {
      triggerInterrupt = onInterrupt
      return { play() {}, stop() { audioStopped++ } }
    },
    connect: (_id, cb) => {
      cb.onState({ call_id: 'c1', state: 'listening', muted: false, attention: false })
      return {
        sendAudio() {},
        setMuted() {},
        hold() { holdCalls++ },
        hangup() { hangupCalls++ },
        close() {},
      }
    },
    holdStatus: async () => ({ held: true, heldSeconds: 0, remainingSeconds: 600, confirmationRequired: false }),
    hangupById: async () => 'ok',
    foreground: () => false,
    now: () => Date.now(),
  })
  await startVoiceCall('b1', 'voice-bot')
  await new Promise((r) => setTimeout(r, 0))
  triggerInterrupt()
  assert.equal(holdCalls, 1)
  assert.equal(hangupCalls, 0)
  assert.equal(audioStopped, 1)
  assert.equal(useVoiceCallStore.getState().phase, 'held')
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
      return { sendAudio() {}, setMuted() {}, hangup() {}, hold() {}, close() {} }
    },
  })

  const root = await mount(<VoiceCallOverlay />)

  await act(async () => {
    await startVoiceCall('b1', 'voice-bot')
  })
  await new Promise((r) => requestAnimationFrame(r))
  await settle()
  assert.equal(document.activeElement?.getAttribute('aria-label'), '縮小')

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
  const closeIcon = root.querySelector<HTMLButtonElement>('.vc-minimize-btn')!
  assert.ok(closeIcon)
  closeIcon.focus()
  assert.equal(document.activeElement, closeIcon)

  await act(async () => {
    onEnded({ reason: 'hangup' })
  })
  await settle()
  const endedBtns = Array.from(root.querySelectorAll<HTMLButtonElement>('.vc-controls .vc-ended-btn'))
  assert.equal(document.activeElement === endedBtns[1], true, 'when minimize unmounts on ended, focus moves to 關閉')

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
        hold() {},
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
        setTimeout(() => end(cb), 5)
        return {
          sendAudio() {},
          setMuted() {},
          hold() {},
          hangup() {},
          close() {
            closed++
          },
        }
      },
    })
    const p = startVoiceCall('b1', 'voice-bot')
    await new Promise((r) => setTimeout(r, 20))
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
  assert.equal(useVoiceCallStore.getState().phase, 'idle')
  let late = 0
  c.resolveMic({ play() {}, stop: () => void late++ })
  await c.p
  await new Promise((r) => setTimeout(r, 0))
  assert.equal(late, 1)
  assert.equal(c.started(), 0, 'start must not be sent after a hang-up during the permission dialog')
  assert.equal(useVoiceCallStore.getState().phase, 'idle')
})

test('user hang-up closes call sheet and bar at once without a toast (open and minimised); server endings close and toast the reason', async () => {
  const { startVoiceCall, hangupVoiceCall, minimizeVoiceCallSheet } = await import('../store/voiceCall')
  let onEndedCb!: (m: { reason: string; detail?: string }) => void
  const deps: VoiceCallRuntimeDeps = {
    support: () => 'ok',
    foreground: () => true,
    holdStatus: async () => 'gone',
    hangupById: async () => 'ok',
    holdRetryMs: 5,
    endingRetryMs: 5,
    startAudio: async () => ({ play() {}, stop() {} }),
    connect: (_id, cb) => {
      onEndedCb = cb.onEnded
      cb.onState({ call_id: 'c-close', state: 'listening', muted: false, attention: false })
      return { sendAudio() {}, setMuted() {}, hangup() {}, hold() {}, close() {} }
    },
    now: () => Date.now(),
    monotonic: () => performance.now(),
  }
  setVoiceCallDepsForTest(deps)
  useStore.setState({ bots: [bot('b1', 'voice-bot', READY_PHONE)] } as never)
  const root = await mount(<VoiceCallOverlay />)

  await act(async () => { await startVoiceCall('b1', 'voice-bot') })
  await settle()
  assert.ok(root.querySelector('.vc-sheet'))
  assert.ok(root.querySelector('.vc-bar'))

  await act(async () => useStore.setState({ notices: [] } as never))
  await act(async () => { hangupVoiceCall() })
  await settle()
  assert.equal(useVoiceCallStore.getState().phase, 'idle')
  assert.equal(useVoiceCallStore.getState().sheetOpen, false)
  assert.equal(root.querySelector('.vc-sheet'), null, 'sheet closes at once on user hang-up')
  assert.equal(root.querySelector('.vc-bar'), null, 'bar closes at once on user hang-up')
  assert.deepEqual(useStore.getState().notices, [], 'user hang-up shows no toast')

  await act(async () => {
    await startVoiceCall('b1', 'voice-bot')
    minimizeVoiceCallSheet()
  })
  await settle()
  assert.equal(root.querySelector('.vc-sheet'), null)
  assert.ok(root.querySelector('.vc-bar'))

  await act(async () => { hangupVoiceCall() })
  await settle()
  assert.equal(useVoiceCallStore.getState().phase, 'idle')
  assert.equal(root.querySelector('.vc-sheet'), null, 'minimised user hang-up does not open ended sheet')
  assert.equal(root.querySelector('.vc-bar'), null, 'minimised bar closes at once')

  for (const [reason, want] of [
    ['max_duration', /通話已結束/],
    ['call_not_connected', /通話沒有接通/],
    ['phone_lost', /連線中斷，通話已結束/],
  ] as const) {
    await act(async () => useStore.setState({ notices: [] } as never))
    await act(async () => { await startVoiceCall('b1', 'voice-bot') })
    await act(async () => { onEndedCb({ reason }) })
    await settle()
    assert.equal(useVoiceCallStore.getState().phase, 'idle', `${reason} closes by itself`)
    assert.equal(root.querySelector('.vc-sheet'), null, `${reason} sheet gone`)
    assert.equal(root.querySelector('.vc-bar'), null, `${reason} bar gone`)
    assert.match(useStore.getState().notices.at(-1)?.text ?? '', want, `${reason} toasts its reason`)
    resetVoiceCallForTest()
    setVoiceCallDepsForTest(deps)
  }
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
        return { sendAudio() {}, setMuted() {}, hangup() {}, hold() {}, close() {} }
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

test('縮小鈕：手機（≤640px）置中膠囊在底部，桌機與寬螢幕維持右上角圓鈕（CSS）', () => {
  const css = readFileSync(new URL('./voiceCall.css', import.meta.url), 'utf8')
  const ruleAt = (selector: string, from = 0) => {
    const i = css.indexOf(selector, from)
    assert.ok(i >= 0, `${selector} 規則在`)
    return css.slice(i, css.indexOf('}', i))
  }
  const rowRule = ruleAt('.vc-minimize-row {')
  assert.match(rowRule, /display:\s*contents/, '桌機縮小列不佔排版高度')
  const btnRule = ruleAt('.vc-minimize-btn {')
  assert.match(btnRule, /position:\s*absolute/, '桌機縮小鈕絕對定位在右上角')
  assert.match(btnRule, /top:\s*10px/)
  assert.match(btnRule, /right:\s*10px/)
  assert.match(btnRule, /width:\s*44px/)
  assert.match(btnRule, /height:\s*44px/)
  assert.match(css, /\.vc-minimize-btn > span \{\s*display:\s*none/, '桌機只顯示圖示')
  assert.match(css, /\.vc-sheet:has\(\.vc-minimize-btn\) > \.vc-head \{\s*padding-inline:\s*48px/, '桌機標題列為右上角鈕留空')
  const phoneIdx = css.indexOf('@media (width <= 640px) {\n  .vc-minimize-row {')
  assert.ok(phoneIdx >= 0, '手機斷點內有縮小列規則')
  const phone = css.slice(phoneIdx, css.indexOf('\n}\n', phoneIdx))
  assert.match(phone, /\.vc-minimize-row \{\s*flex:\s*none;\s*display:\s*flex;\s*justify-content:\s*center/, '手機縮小列置中')
  assert.match(phone, /\.vc-minimize-btn \{[^}]*position:\s*relative/, '手機縮小鈕回到流程內')
  assert.match(phone, /\.vc-minimize-btn \{[^}]*height:\s*36px/, '手機膠囊高 36px')
  assert.match(phone, /\.vc-minimize-btn::after \{/, '手機膠囊擴大觸控範圍')
  assert.match(phone, /\.vc-minimize-btn > span \{\s*display:\s*inline/, '手機顯示「縮小」文字')
  assert.match(phone, /\.vc-sheet:has\(\.vc-minimize-btn\) > \.vc-head \{\s*padding-inline:\s*0/, '手機標題列不留右上角空間')
})

test('slide hang-up closes at once and the release click cannot press a button underneath, while the next press can', async () => {
  let clicks = 0
  useStore.setState({
    bots: [bot('b1', 'voice-bot', READY_PHONE)],
    selectedBotId: 'b1',
  } as never)
  const root = await mount(
    <>
      <button type="button" className="under-btn" onClick={() => { clicks++ }}>Under</button>
      <VoiceCallOverlay />
    </>,
  )
  await act(async () => {
    useVoiceCallStore.setState({ botId: 'b1', botName: 'voice-bot', callId: 'c1', phase: 'listening', startedAt: Date.now(), sheetOpen: true })
  })
  await settle()
  const hangup = root.querySelector<HTMLButtonElement>('.vc-ctrl-btn.hangup')!
  assert.ok(hangup, '大頁面有掛斷鈕')
  const ptr = (type: string, clientX: number) => new PointerEvent(type, { bubbles: true, clientX, pointerType: 'touch', isPrimary: true, button: 0, pointerId: 7 })
  await act(async () => { hangup.dispatchEvent(ptr('pointerdown', 10)) })
  await act(async () => { hangup.dispatchEvent(ptr('pointerup', 310)) })
  assert.equal(useVoiceCallStore.getState().phase, 'idle')
  assert.equal(root.querySelector('.vc-sheet'), null)
  const under = root.querySelector<HTMLButtonElement>('.under-btn')!
  await act(async () => { under.dispatchEvent(new MouseEvent('click', { bubbles: true, detail: 1 })) })
  assert.equal(clicks, 0)
  under.dispatchEvent(ptr('pointerdown', 310))
  await click(under)
  assert.equal(clicks, 1)
})

test('保留中：狀態列顯示倒數，超過 60 秒問繼續或結束，繼續帶 confirm 接回，結束用 call id 掛斷', async () => {
  const calls: Array<{ resume?: unknown }> = []
  let hangupsById = 0
  setVoiceCallDepsForTest({
    support: () => 'ok',
    startAudio: async () => ({ play() {}, stop() {} }),
    connect: (_id, _cb, _deps, _ready, resume) => {
      calls.push({ resume })
      return { sendAudio() {}, setMuted() {}, hangup() {}, hold() {}, close() {} }
    },
    holdStatus: async () => ({ held: true, heldSeconds: 120, remainingSeconds: 9 * 60 + 42, confirmationRequired: true }),
    hangupById: async () => {
      hangupsById += 1
      return 'ok'
    },
    foreground: () => true,
    now: () => Date.now(),
  })
  useStore.setState({ bots: [bot('b1', 'voice-bot', READY_PHONE)] } as never)
  const root = await mount(<VoiceCallOverlay />)
  await act(async () => {
    useVoiceCallStore.setState({ botId: 'b1', botName: 'voice-bot', callId: 'c1', phase: 'held', holdUntil: Date.now() + 9 * 60_000 + 42_000, holdPrompt: true, sheetOpen: true })
  })
  await settle()
  assert.match(root.querySelector('.vc-state-text')?.textContent ?? '', /通話保留中 · 09:4\d/)
  const box = root.querySelector('.vc-held-box')
  assert.ok(box)
  assert.match(box.textContent ?? '', /你有一通保留中的通話/)
  const [keep, end] = Array.from(box.querySelectorAll<HTMLButtonElement>('button'))
  assert.equal(keep?.textContent, '繼續通話')
  assert.equal(end?.textContent, '結束通話')

  await click(keep!)
  await settle()
  assert.deepEqual(calls.at(-1)?.resume, { callId: 'c1', confirm: true, muted: false })
  assert.equal(root.querySelector('.vc-held-box'), null)

  await act(async () => {
    useVoiceCallStore.setState({ phase: 'held', holdPrompt: true, holdUntil: Date.now() + 60_000, callId: 'c1' })
  })
  await settle()
  const endBtn = root.querySelector<HTMLButtonElement>('.vc-held-box .btn:not(.primary)')
  assert.ok(endBtn)
  await click(endBtn)
  await settle()
  assert.equal(hangupsById, 1)
  assert.equal(useVoiceCallStore.getState().phase, 'idle')
})

test('iOS 需要點一下恢復通話：顯示提示，點了才恢復播放', async () => {
  let resumed = 0
  setVoiceCallDepsForTest({
    support: () => 'ok',
    startAudio: async () => ({ play() {}, stop() {}, ready: async () => { resumed += 1; return true } }),
    connect: () => ({ sendAudio() {}, setMuted() {}, hangup() {}, hold() {}, close() {} }),
    holdStatus: async () => ({ held: true, heldSeconds: 5, remainingSeconds: 500, confirmationRequired: false }),
    hangupById: async () => 'ok',
    foreground: () => true,
    now: () => Date.now(),
  })
  useStore.setState({ bots: [bot('b1', 'voice-bot', READY_PHONE)] } as never)
  const root = await mount(<VoiceCallOverlay />)
  await act(async () => {
    await (await import('../store/voiceCall')).startVoiceCall('b1', 'voice-bot')
  })
  await act(async () => {
    useVoiceCallStore.setState({ phase: 'listening', audioGesture: true })
  })
  await settle()
  const btn = Array.from(root.querySelectorAll<HTMLButtonElement>('.vc-held-box button')).find((b) => b.textContent === '點一下恢復通話')
  assert.ok(btn)
  await click(btn)
  await settle()
  assert.equal(resumed, 1)
  assert.equal(useVoiceCallStore.getState().audioGesture, false)
})

test('保留期限到的結束畫面：關閉並跳出一行通知，不留在通話畫面', async () => {
  useStore.setState({ bots: [bot('b1', 'voice-bot', READY_PHONE)], notices: [] } as never)
  const root = await mount(<VoiceCallOverlay />)
  await act(async () => {
    useVoiceCallStore.setState({ botId: 'b1', botName: 'voice-bot', callId: 'c1', phase: 'ended', endedReason: 'hold_expired', sheetOpen: true })
  })
  await settle()
  assert.equal(root.querySelector('.vc-sheet'), null)
  assert.equal(useVoiceCallStore.getState().phase, 'idle')
  assert.match(useStore.getState().notices.at(-1)?.text ?? '', /通話已因離開超過 10 分鐘而結束/)
})

test('結束保留中的通話失敗：顯示結束中並可重試，成功後關閉畫面', async () => {
  const { setVoiceCallDepsForTest: setDeps, hangupVoiceCall } = await import('../store/voiceCall')
  let attempts = 0
  setDeps({
    support: () => 'ok',
    hangupById: async () => {
      attempts += 1
      if (attempts === 1) throw new Error('offline')
      return 'ok'
    },
    holdStatus: async () => 'gone',
    foreground: () => true,
    now: () => Date.now(),
  })
  useStore.setState({ bots: [bot('b1', 'voice-bot', READY_PHONE)] } as never)
  const root = await mount(<VoiceCallOverlay />)
  await act(async () => {
    useVoiceCallStore.setState({ botId: 'b1', botName: 'voice-bot', callId: 'c1', phase: 'held', holdUntil: Date.now() + 500_000, sheetOpen: true })
  })
  await act(async () => {
    hangupVoiceCall()
  })
  await settle()
  assert.match(root.textContent ?? '', /無法結束通話，請再試一次/)
  const retry = Array.from(root.querySelectorAll<HTMLButtonElement>('button')).find((b) => b.textContent === '重試結束')
  assert.ok(retry)
  await click(retry)
  await settle()
  assert.equal(attempts, 2)
  assert.equal(useVoiceCallStore.getState().phase, 'idle')
})

test('保留中的通話已在另一個分頁開啟：顯示提示，只提供結束通話', async () => {
  const { setVoiceCallDepsForTest: setDeps } = await import('../store/voiceCall')
  let hangups = 0
  setDeps({
    support: () => 'ok',
    hangupById: async () => {
      hangups += 1
      return 'ok'
    },
    holdStatus: async () => 'gone',
    foreground: () => true,
    now: () => Date.now(),
  })
  useStore.setState({ bots: [bot('b1', 'voice-bot', READY_PHONE)] } as never)
  const root = await mount(<VoiceCallOverlay />)
  await act(async () => {
    useVoiceCallStore.setState({ botId: 'b1', botName: 'voice-bot', callId: 'c1', phase: 'held', holdUntil: Date.now() + 500_000, attachedElsewhere: true, sheetOpen: true })
  })
  await settle()
  assert.match(root.textContent ?? '', /這通通話已在另一個分頁開啟/)
  assert.equal(Array.from(root.querySelectorAll<HTMLButtonElement>('.vc-held-box button')).some((b) => b.textContent === '繼續通話'), false)
  const end = Array.from(root.querySelectorAll<HTMLButtonElement>('.vc-held-box button')).find((b) => b.textContent === '結束通話')
  assert.ok(end)
  await click(end)
  await settle()
  assert.equal(hangups, 1)
  assert.equal(useVoiceCallStore.getState().phase, 'idle')
})

test('已在另一個分頁開啟：可以再試一次檢查，會再問 daemon 一次', async () => {
  const { setVoiceCallDepsForTest: setDeps } = await import('../store/voiceCall')
  let checks = 0
  setDeps({
    support: () => 'ok',
    hangupById: async () => 'ok',
    holdStatus: async () => {
      checks += 1
      return { held: false, heldSeconds: 0, remainingSeconds: 0, confirmationRequired: false }
    },
    foreground: () => true,
    now: () => Date.now(),
    holdRetryMs: 5,
    endingRetryMs: 5,
  })
  useStore.setState({ bots: [bot('b1', 'voice-bot', READY_PHONE)] } as never)
  const root = await mount(<VoiceCallOverlay />)
  await act(async () => {
    useVoiceCallStore.setState({ botId: 'b1', botName: 'voice-bot', callId: 'c1', phase: 'held', holdUntil: Date.now() + 500_000, attachedElsewhere: true, sheetOpen: true })
  })
  await settle()
  const retry = Array.from(root.querySelectorAll<HTMLButtonElement>('.vc-held-box button')).find((b) => b.textContent === '再試一次')
  assert.ok(retry)
  const before = checks
  await click(retry)
  await settle()
  assert.equal(checks, before + 1)
  assert.equal(useVoiceCallStore.getState().attachedElsewhere, true)
})

test('保留中重試用盡：顯示重試，按下會重新問 daemon，確認提示可以出現', async () => {
  const { setVoiceCallDepsForTest: setDeps } = await import('../store/voiceCall')
  let checks = 0
  setDeps({
    support: () => 'ok',
    hangupById: async () => 'ok',
    holdStatus: async () => {
      checks += 1
      return { held: true, heldSeconds: 120, remainingSeconds: 480, confirmationRequired: true, muted: false }
    },
    foreground: () => true,
    now: () => Date.now(),
    holdRetryMs: 5,
    endingRetryMs: 5,
  })
  useStore.setState({ bots: [bot('b1', 'voice-bot', READY_PHONE)] } as never)
  const root = await mount(<VoiceCallOverlay />)
  await act(async () => {
    useVoiceCallStore.setState({ botId: 'b1', botName: 'voice-bot', callId: 'c1', phase: 'held', holdUntil: Date.now() + 500_000, holdRetry: 'network', sheetOpen: true })
  })
  await settle()
  const retry = Array.from(root.querySelectorAll<HTMLButtonElement>('.vc-held-box button')).find((b) => b.textContent === '重試')
  assert.ok(retry)
  const before = checks
  await click(retry)
  await settle()
  assert.equal(checks, before + 1)
  assert.equal(useVoiceCallStore.getState().holdPrompt, true)
  assert.equal(useVoiceCallStore.getState().holdRetry, null)
})

test('保留確認的問句：daemon 要求確認才講離開超過 1 分鐘，只因儲存不可信時只問要不要繼續', async () => {
  const { VoiceCallHeldPrompt } = await import('./VoiceCallHeldPrompt')
  const question = async (holdAway: boolean) => {
    useVoiceCallStore.setState({ phase: 'held', holdPrompt: true, holdAway })
    const root = await mount(<VoiceCallHeldPrompt />)
    const text = root.querySelector('.vc-subtext')?.textContent
    await unmountAll()
    return text
  }
  assert.equal(await question(true), '離開超過 1 分鐘了，要繼續這通通話嗎？')
  assert.equal(await question(false), '要繼續這通通話嗎？')
  assert.equal(en['要繼續這通通話嗎？'], 'Continue this call?')
})
