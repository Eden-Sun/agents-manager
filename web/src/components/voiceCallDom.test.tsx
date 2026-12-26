import test, { after, afterEach, before, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, fakeApi, keydown, mount, settle, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { resetMicLockForTest } from '../lib/micLock'
import { resetVoiceCallForTest, setVoiceCallDepsForTest, useVoiceCallStore } from '../store/voiceCall'
import { voiceCallEndedMessage } from './voiceCallCopy'
import type { BotPhone } from '../api/types'
import type { TFn } from '../lib/i18n'
import { setLangOverride } from '../lib/i18n'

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
const { PhoneModeBanner, PhoneComposerNotice } = await import('./PhoneModeBanner')

const READY_PHONE: BotPhone = { ready: true, reason: null, mode: 'off', waiting: null, detail: null }

const bot = (id: string, name: string, phone: BotPhone | null = null) => ({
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
  phone,
})

test('VoiceCallButton 只出現在 phone 非 null 的 bot，按下才撥打且不會自動開始', async () => {
  let started = 0
  setVoiceCallDepsForTest({
    support: () => 'ok',
    startAudio: async () => ({ play() {}, stop() {} }),
    connect: (_id, cb) => {
      started++
      cb.onState({ call_id: 'c1', state: 'switching', muted: false, attention: false })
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
  assert.equal(useVoiceCallStore.getState().phase, 'switching')
  assert.match(root.querySelector('.vc-state-text')?.textContent ?? '', /切換語音模式中/)
  assert.ok(root.querySelector('.vc-bar'))
  assert.ok(root.querySelector('.vc-sheet'))
})

test('phone.ready === false（login_missing）時按鈕仍可見，按下去說明原因並可開啟 voice-call 登入終端', async () => {
  const reqs = fakeApi((req) => {
    if (req.method === 'POST' && req.path === '/api/hosts/local/identities/voice-call/login') {
      return { pane_id: 'w1:p9', cwd: '/home/ubuntu' }
    }
    return undefined
  })
  useStore.setState({
    bots: [bot('b1', 'voice-bot', { ready: false, reason: 'login_missing', mode: 'off', waiting: null, detail: null })],
  } as never)

  const root = await mount(
    <div>
      <VoiceCallButton botId="b1" />
      <VoiceCallOverlay />
    </div>,
  )

  const btn = root.querySelector<HTMLButtonElement>('.voice-call-trigger')!
  assert.ok(btn)
  assert.equal(btn.disabled, false)
  await click(btn)
  await settle()

  const dlg = root.querySelector('[data-k="phone-not-ready-dialog"]')
  assert.ok(dlg)
  assert.match(dlg.textContent ?? '', /尚未登入語音帳號/)

  const loginBtn = Array.from(dlg.querySelectorAll<HTMLButtonElement>('button')).find((b) => /登入語音帳號/.test(b.textContent ?? ''))!
  assert.ok(loginBtn)
  await click(loginBtn)
  await settle()

  assert.ok(reqs.some((r) => r.method === 'POST' && r.path === '/api/hosts/local/identities/voice-call/login'))
  assert.deepEqual(useStore.getState().shellView, { host: 'local', paneId: 'w1:p9', cwd: '/home/ubuntu' })
})

test('PhoneModeBanner 涵蓋 switching / on / waiting(work, permission) 二次確認 / returning / stuck 與 composer 排隊提示', async () => {
  let leaveCalls = 0
  setVoiceCallDepsForTest({
    leavePhone: async () => {
      leaveCalls++
      return { mode: 'returning' }
    },
  })
  useStore.setState({
    bots: [bot('b1', 'voice-bot', { ready: true, reason: null, mode: 'switching', waiting: null, detail: null })],
  } as never)

  const root = await mount(
    <div>
      <PhoneModeBanner botId="b1" />
      <PhoneComposerNotice botId="b1" />
    </div>,
  )

  assert.match(root.querySelector('[data-k="phone-mode-banner"]')?.textContent ?? '', /正在切換成語音模式/)
  assert.match(root.querySelector('[data-k="phone-composer-note"]')?.textContent ?? '', /先排隊/)

  await act(async () => {
    useStore.setState({
      bots: [bot('b1', 'voice-bot', { ready: true, reason: null, mode: 'on', waiting: 'work', detail: null })],
    } as never)
  })
  await settle()
  assert.match(root.textContent ?? '', /等待 Bot 完成工作/)
  const forceBtn = Array.from(root.querySelectorAll<HTMLButtonElement>('button')).find((b) => b.textContent === '強制離開')!
  await click(forceBtn)
  await settle()
  assert.equal(leaveCalls, 0, 'waiting !== null must confirm before calling leave')
  assert.match(root.querySelector('.phone-mode-confirm')?.textContent ?? '', /尚未完成的工作會被中斷/)
  const confirmBtn = Array.from(root.querySelectorAll<HTMLButtonElement>('button')).find((b) => b.textContent === '確定強制離開')!
  await click(confirmBtn)
  await settle()
  assert.equal(leaveCalls, 1)
  assert.equal(useStore.getState().bots[0]!.phone?.mode, 'returning')

  await act(async () => {
    useStore.setState({
      bots: [bot('b1', 'voice-bot', { ready: true, reason: null, mode: 'on', waiting: 'permission', detail: null })],
    } as never)
  })
  await settle()
  assert.match(root.textContent ?? '', /等待畫面確認/)
  assert.equal(Array.from(root.querySelectorAll<HTMLButtonElement>('button')).some((b) => b.textContent === '再撥一通'), false)
  const openTermPermBtn = Array.from(root.querySelectorAll<HTMLButtonElement>('button')).find((b) => b.textContent === '打開終端')!
  assert.ok(openTermPermBtn)
  await click(openTermPermBtn)
  await settle()
  assert.equal(useStore.getState().rightTab, 'terminal')
  const forcePermBtn = Array.from(root.querySelectorAll<HTMLButtonElement>('button')).find((b) => b.textContent === '強制離開')!
  await click(forcePermBtn)
  await settle()
  assert.match(root.querySelector('.phone-mode-confirm')?.textContent ?? '', /等待確認的操作與尚未完成的工作會被中斷/)

  await act(async () => {
    useStore.setState({
      bots: [bot('b1', 'voice-bot', { ready: true, reason: null, mode: 'on', waiting: 'draft', detail: null })],
      rightTab: 'chat',
    } as never)
  })
  await settle()
  assert.match(root.textContent ?? '', /等待處理終端草稿/)
  assert.equal(Array.from(root.querySelectorAll<HTMLButtonElement>('button')).some((b) => b.textContent === '再撥一通'), false)
  const openTermDraftBtn = Array.from(root.querySelectorAll<HTMLButtonElement>('button')).find((b) => b.textContent === '打開終端')!
  assert.ok(openTermDraftBtn)
  await click(openTermDraftBtn)
  await settle()
  assert.equal(useStore.getState().rightTab, 'terminal')
  const forceDraftBtn = Array.from(root.querySelectorAll<HTMLButtonElement>('button')).find((b) => b.textContent === '強制離開')!
  await click(forceDraftBtn)
  await settle()
  assert.match(root.querySelector('.phone-mode-confirm')?.textContent ?? '', /未送出的草稿會遺失/)
  assert.match(root.querySelector('.phone-mode-confirm')?.textContent ?? '', /尚未完成的工作也會被中斷/)

  await act(async () => {
    useStore.setState({
      bots: [bot('b1', 'voice-bot', { ready: true, reason: null, mode: 'stuck', waiting: null, detail: 'pane exited 1' })],
    } as never)
  })
  await settle()
  assert.match(root.textContent ?? '', /切回一般模式失敗/)
  assert.match(root.textContent ?? '', /安全保留在磁碟上/)
  assert.match(root.querySelector('.phone-mode-detail')?.textContent ?? '', /pane exited 1/)
  const retryBtn = Array.from(root.querySelectorAll<HTMLButtonElement>('button')).find((b) => b.textContent === '重試切回')!
  await click(retryBtn)
  await settle()
  assert.equal(leaveCalls, 2)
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
    useVoiceCallStore.setState({ phase: 'ended', endedReason: 'switch_failed', endedDetail: 'claude exited 1', sheetOpen: true })
  })
  await settle()
  assert.match(root.querySelector('.vc-ended-reason')?.textContent ?? '', /無法切換成語音模式/)
  assert.match(root.querySelector('.vc-ended-detail')?.textContent ?? '', /claude exited 1/)
  await act(async () => {
    useStore.setState({
      bots: [bot('b1', 'voice-bot', { ready: false, reason: 'state_unreadable', mode: 'off', waiting: null, detail: 'corrupt phone.json' })],
    } as never)
    useVoiceCallStore.setState({ phase: 'idle', sheetOpen: false, notReadyBotId: 'b1' })
  })
  await settle()
  assert.match(root.querySelector('[data-k="phone-not-ready-dialog"]')?.textContent ?? '', /無法讀取語音模式狀態/)
  assert.match(root.querySelector('[data-k="phone-not-ready-dialog"] .vc-ended-detail')?.textContent ?? '', /corrupt phone\.json/)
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
    'bot_working',
    'bot_background_jobs',
    'bot_jobs_unreadable',
    'bot_mode_unreadable',
    'bot_no_conversation',
    'bot_switching',
    'login_missing',
    'login_unusable',
    'switch_failed',
    'state_unreadable',
    'bot_dialog',
    'bot_draft',
    'bot_auto_mode',
    'bot_not_supported',
    'audio_missing',
    'call_gone',
  ]
  const fallback = voiceCallEndedMessage('__unknown__', t)
  for (const r of reasons) {
    const msg = voiceCallEndedMessage(r, t, r === 'bot_background_jobs' ? '3' : null)
    assert.ok(msg.length > 0 && msg !== fallback, `missing message for ${r}`)
  }
  assert.equal(voiceCallEndedMessage('bot_background_jobs', t, '3'), 'Bot 還有 3 個背景工作在執行。撥號會先停掉它們，沒做完的部分不會保留。')
  assert.match(voiceCallEndedMessage('call_busy', t), /其他 Bot 仍在語音模式/)
  assert.equal(
    voiceCallEndedMessage('bot_auto_mode', t),
    '不是斷線：通話中只能用手動、自動或自動接受修改模式。Bot 換成了別的模式，或一直讀不到模式，所以通話自動結束。重撥會從手動模式開始。',
  )
  assert.equal(voiceCallEndedMessage('audio_missing', t), '這台主機不支援語音通話的音訊。')
  assert.equal(voiceCallEndedMessage('bad_audio', t), '手機送來的聲音資料不正常，通話已結束。可以直接重撥。')
})

test('背景工作：確認後才帶使用者看到的數量重撥，數量變多會再問一次，取消不撥號', async () => {
  const { startVoiceCall, minimizeVoiceCallSheet } = await import('../store/voiceCall')
  const dials: number[] = []
  let ended!: (m: { reason: string; detail?: string }) => void
  setVoiceCallDepsForTest({
    support: () => 'ok',
    startAudio: async () => ({ play() {}, stop() {} }),
    connect: (_id, cb, _deps, stopJobs) => {
      dials.push(stopJobs ?? 0)
      ended = cb.onEnded
      return { sendAudio() {}, setMuted() {}, hangup() {}, close() {} }
    },
  })
  const root = await mount(<VoiceCallOverlay />)
  const press = async (label: string) => {
    const btn = [...root.querySelectorAll('.vc-ended-btn')].find((b) => b.textContent === label) as HTMLButtonElement
    assert.ok(btn, `missing ${label}`)
    await act(async () => btn.click())
    await settle()
  }
  await act(async () => startVoiceCall('b1', 'voice-bot'))
  await act(async () => ended({ reason: 'bot_background_jobs', detail: '2' }))
  assert.match(root.querySelector('.vc-ended-reason')?.textContent ?? '', /2 個背景工作/)
  await press('停掉並撥號')
  await act(async () => ended({ reason: 'bot_background_jobs', detail: '3' }))
  assert.match(root.querySelector('.vc-ended-reason')?.textContent ?? '', /3 個背景工作/)
  await press('停掉並撥號')
  await act(async () => ended({ reason: 'bot_background_jobs', detail: '4' }))
  await press('取消')
  assert.equal(useVoiceCallStore.getState().phase, 'idle')
  assert.deepEqual(dials, [0, 2, 3])

  await act(async () => startVoiceCall('b1', 'voice-bot'))
  assert.equal(dials[3], 0, 'the answer covers one dial only')
  await act(async () => minimizeVoiceCallSheet())
  assert.equal(root.querySelector('.vc-sheet'), null)
  await act(async () => ended({ reason: 'bot_auto_mode' }))
  assert.match(root.querySelector('.vc-ended-reason')?.textContent ?? '', /不是斷線/, 'a minimized call shows why it ended')
})

test('自動模式與自動接受修改：狀態一到就在通話頁與縮小列標示，回到手動才消失', async () => {
  const { startVoiceCall } = await import('../store/voiceCall')
  let mode!: (m: string) => void
  setVoiceCallDepsForTest({
    support: () => 'ok',
    startAudio: async () => ({ play() {}, stop() {} }),
    connect: (_id, cb) => {
      mode = (m) => cb.onState({ call_id: 'c1', state: 'listening', muted: false, attention: false, mode: m })
      mode('manual')
      return { sendAudio() {}, setMuted() {}, hangup() {}, close() {} }
    },
  })
  const root = await mount(<VoiceCallOverlay />)
  await act(async () => startVoiceCall('b1', 'voice-bot'))
  const banner = () => root.querySelector('[data-k="voice-call-mode"]')
  assert.equal(banner(), null)
  assert.doesNotMatch(root.querySelector('.vc-bar')?.textContent ?? '', /自動模式/)
  await act(async () => mode('auto'))
  assert.match(banner()?.textContent ?? '', /如果不是你切換的，請立刻掛斷/)
  assert.equal(banner()?.className, 'vc-banner warn', '是使用者選的模式，不用錯誤的紅色')
  assert.ok(root.querySelector('.vc-bar .vc-pill.warn'))
  assert.match(root.querySelector('.vc-bar')?.textContent ?? '', /自動模式/)
  await act(async () => mode('acceptEdits'))
  assert.match(banner()?.textContent ?? '', /^Bot 現在會自動接受檔案修改Bot 改檔案時不會先問你。如果不是你切換的，請立刻掛斷。$/)
  assert.equal(banner()?.className, 'vc-banner warn')
  assert.equal(root.querySelector('.vc-bar .vc-pill.warn')?.textContent, '自動接受修改')
  await act(async () => mode('plan'))
  assert.equal(banner(), null)
  await act(async () => mode('manual'))
  assert.equal(banner(), null)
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

test('ended state button classes, order, and initial focus in stopJobs vs normal ended state', async () => {
  const root = await mount(<VoiceCallOverlay />)

  await act(async () => {
    useVoiceCallStore.setState({
      botId: 'b1',
      botName: 'voice-bot',
      phase: 'ended',
      endedReason: 'bot_background_jobs',
      endedDetail: '2',
      sheetOpen: true,
    })
  })
  await new Promise((r) => requestAnimationFrame(r))
  await settle()

  const stopBtns = Array.from(root.querySelectorAll<HTMLButtonElement>('.vc-controls .vc-ended-btn'))
  assert.equal(stopBtns.length, 2)
  assert.equal(stopBtns[0]!.textContent, '停掉並撥號')
  assert.equal(stopBtns[0]!.classList.contains('btn'), true)
  assert.equal(stopBtns[0]!.classList.contains('danger'), true)
  assert.equal(stopBtns[0]!.classList.contains('primary'), false)
  assert.equal(stopBtns[1]!.textContent, '取消')
  assert.equal(stopBtns[1]!.classList.contains('btn'), true)
  assert.equal(stopBtns[1]!.classList.contains('primary'), true)
  assert.equal(stopBtns[1]!.classList.contains('danger'), false)
  assert.notEqual(document.activeElement, stopBtns[0])
  assert.equal(document.activeElement?.classList.contains('danger') ?? false, false)

  await act(async () => {
    useVoiceCallStore.setState({
      endedReason: 'hangup',
      endedDetail: null,
    })
  })
  await settle()

  const normalBtns = Array.from(root.querySelectorAll<HTMLButtonElement>('.vc-controls .vc-ended-btn'))
  assert.equal(normalBtns.length, 2)
  assert.equal(normalBtns[0]!.textContent, '重撥')
  assert.equal(normalBtns[0]!.classList.contains('btn'), true)
  assert.equal(normalBtns[0]!.classList.contains('primary'), true)
  assert.equal(normalBtns[0]!.classList.contains('danger'), false)
  assert.equal(normalBtns[1]!.textContent, '關閉')
  assert.equal(normalBtns[1]!.classList.contains('btn'), true)
  assert.equal(normalBtns[1]!.classList.contains('primary'), false)
  assert.equal(normalBtns[1]!.classList.contains('danger'), false)
})

test('background jobs prompt in English uses singular for 1 job and plural for 3 jobs', async () => {
  setLangOverride('en')
  try {
    const root = await mount(<VoiceCallOverlay />)

    await act(async () => {
      useVoiceCallStore.setState({
        botId: 'b1',
        botName: 'voice-bot',
        phase: 'ended',
        endedReason: 'bot_background_jobs',
        endedDetail: '1',
        sheetOpen: true,
      })
    })
    await settle()

    assert.equal(root.querySelector('.vc-state-text')?.textContent, 'Stop the background job?')
    assert.equal(
      root.querySelector('.vc-ended-reason')?.textContent,
      'The bot still has 1 background job running. Calling stops it first, and unfinished work is lost.',
    )
    const oneBtns = Array.from(root.querySelectorAll<HTMLButtonElement>('.vc-controls .vc-ended-btn'))
    assert.equal(oneBtns[0]!.textContent, 'Stop it and call')
    assert.equal(oneBtns[0]!.classList.contains('danger'), true)
    assert.equal(oneBtns[1]!.textContent, 'Cancel')
    assert.equal(oneBtns[1]!.classList.contains('primary'), true)

    await act(async () => {
      useVoiceCallStore.setState({ endedDetail: '3' })
    })
    await settle()

    assert.equal(root.querySelector('.vc-state-text')?.textContent, 'Stop background jobs?')
    assert.equal(
      root.querySelector('.vc-ended-reason')?.textContent,
      'The bot still has 3 background jobs running. Calling stops them first, and unfinished work is lost.',
    )
    const threeBtns = Array.from(root.querySelectorAll<HTMLButtonElement>('.vc-controls .vc-ended-btn'))
    assert.equal(threeBtns[0]!.textContent, 'Stop them and call')
    assert.equal(threeBtns[0]!.classList.contains('danger'), true)
    assert.equal(threeBtns[1]!.textContent, 'Cancel')
    assert.equal(threeBtns[1]!.classList.contains('primary'), true)
  } finally {
    setLangOverride(null)
  }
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

test('real call path: connecting -> bot_background_jobs focuses 取消, Enter and Escape close without dialling', async () => {
  const { startVoiceCall } = await import('../store/voiceCall')
  const dials: number[] = []
  let onEnded!: (m: { reason: string; detail?: string }) => void
  setVoiceCallDepsForTest({
    support: () => 'ok',
    startAudio: async () => ({ play() {}, stop() {} }),
    connect: (_id, cb, _deps, stopJobs) => {
      dials.push(stopJobs ?? 0)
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
  assert.equal(useVoiceCallStore.getState().phase, 'connecting')
  assert.equal(document.activeElement?.textContent, '縮到頂部')

  await act(async () => {
    onEnded({ reason: 'bot_background_jobs', detail: '2' })
  })
  await settle()

  const btns = Array.from(root.querySelectorAll<HTMLButtonElement>('.vc-controls .vc-ended-btn'))
  assert.equal(btns[0]!.textContent, '停掉並撥號')
  assert.equal(btns[1]!.textContent, '取消')
  assert.equal(document.activeElement === btns[1], true, 'focus must move to 取消 when minimise button unmounts')
  assert.equal(document.activeElement === btns[0], false)

  await pressEnterOnActive()
  assert.equal(useVoiceCallStore.getState().phase, 'idle')
  assert.equal(useVoiceCallStore.getState().sheetOpen, false)
  assert.equal(root.querySelector('.vc-sheet'), null)
  assert.deepEqual(dials, [0])

  await act(async () => {
    await startVoiceCall('b1', 'voice-bot')
  })
  await new Promise((r) => requestAnimationFrame(r))
  await settle()
  await act(async () => {
    onEnded({ reason: 'bot_background_jobs', detail: '2' })
  })
  await settle()

  const cancelBtn = Array.from(root.querySelectorAll<HTMLButtonElement>('.vc-controls .vc-ended-btn')).find((b) => b.textContent === '取消')!
  assert.equal(document.activeElement === cancelBtn, true)
  await keydown(document.activeElement!, 'Escape')
  await settle()
  assert.equal(useVoiceCallStore.getState().phase, 'idle')
  assert.equal(useVoiceCallStore.getState().sheetOpen, false)
  assert.equal(root.querySelector('.vc-sheet'), null)
  assert.deepEqual(dials, [0, 0])
})

test('real call path: connecting -> normal ended focuses 關閉, Enter and Escape close without dialling, and keeps focus if already inside sheet', async () => {
  const { startVoiceCall } = await import('../store/voiceCall')
  const dials: number[] = []
  let onEnded!: (m: { reason: string; detail?: string }) => void
  setVoiceCallDepsForTest({
    support: () => 'ok',
    startAudio: async () => ({ play() {}, stop() {} }),
    connect: (_id, cb, _deps, stopJobs) => {
      dials.push(stopJobs ?? 0)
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
  assert.equal(document.activeElement?.textContent, '縮到頂部')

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
  const closeIcon = root.querySelector<HTMLButtonElement>('.vc-head button[aria-label="縮到頂部"]')!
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
