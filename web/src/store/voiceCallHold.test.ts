import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { setupDom, teardownDom } from '../testing/domHarness'
import type { VoiceCallCallbacks, VoiceCallHoldStatus, VoiceCallResume } from '../api/voiceCall'
import { readCallIntent, writeCallIntent } from '../lib/voiceCallIntent'
import { trackedMicrophone } from '../testing/liveTracks'

function ensureSessionStorage() {
  const store = new Map<string, string>()
  Object.defineProperty(globalThis, 'sessionStorage', {
    configurable: true,
    value: {
      getItem: (k: string) => store.get(k) ?? null,
      setItem: (k: string, v: string) => void store.set(k, v),
      removeItem: (k: string) => void store.delete(k),
      clear: () => store.clear(),
    },
  })
}

before(async () => {
  await setupDom()
  ensureSessionStorage()
})
after(teardownDom)

const flush = () => new Promise((r) => setTimeout(r, 0))
async function settle(done: () => boolean | Promise<boolean>, what: string): Promise<void> {
  const end = Date.now() + 3000
  while (!(await done())) {
    if (Date.now() > end) throw new Error(`timed out waiting for: ${what}`)
    await new Promise((r) => setTimeout(r, 5))
  }
}
const HELD_30: VoiceCallHoldStatus = { held: true, heldSeconds: 30, remainingSeconds: 570, confirmationRequired: false }
const HELD_120: VoiceCallHoldStatus = { held: true, heldSeconds: 120, remainingSeconds: 480, confirmationRequired: true }

interface FakeConn {
  cb: VoiceCallCallbacks
  resume?: VoiceCallResume
  holds: number
  hangups: number
  closes: number
  frames: number
  muted: boolean[]
  started: boolean
  gateRejected: boolean
}

interface FakeAudio {
  stops: number
  ready: boolean
}

function rememberCallResume(botId: string, callId: string, muted: boolean): void {
  writeCallIntent({ bot_id: botId, call_id: callId, muted, ending: false })
}

function readCallResume() {
  return readCallIntent()
}

let current: { mod: typeof import('./voiceCall'); mic: ReturnType<typeof trackedMicrophone>; release: () => void } | null = null

async function setup() {
  const mod = await import('./voiceCall')
  let releaseGate: () => void = () => {}
  const h = {
    mod,
    mic: null as unknown as ReturnType<typeof trackedMicrophone>,
    release: () => releaseGate(),
    conns: [] as FakeConn[],
    audios: [] as FakeAudio[],
    hangups: [] as string[],
    now: 1_000_000,
    foreground: true,
    status: HELD_30 as VoiceCallHoldStatus | 'gone',
    statusQueue: [] as (VoiceCallHoldStatus | 'gone')[],
    statusCalls: 0,
    hangupFail: false,
    open: true,
    audioGate: null as Promise<void> | null,
    gate(): Promise<void> {
      h.audioGate = new Promise<void>((r) => (releaseGate = r))
      return h.audioGate
    },
    audioReady: true,
    audioError: null as Error | null,
    async establish() {
      await mod.startVoiceCall('b1', 'Bot')
      await flush()
      h.conns[0]!.cb.onState({ call_id: 'c1', state: 'listening', muted: false, attention: false })
    },
    visible(v: boolean) {
      h.foreground = v
      mod.handleVoiceCallVisibility(v)
    },
  }
  h.mic = trackedMicrophone(() => h.audioGate ?? undefined)
  mod.resetVoiceCallForTest()
  mod.setVoiceCallDepsForTest({
    support: () => 'ok',
    holdRetryMs: 5,
    endingRetryMs: 5,
    now: () => h.now,
    foreground: () => h.foreground,
    holdStatus: async () => {
      h.statusCalls += 1
      return h.statusQueue.shift() ?? h.status
    },
    hangupById: async (b: string, c: string) => {
      h.hangups.push(`${b}/${c}`)
      if (h.hangupFail) throw new Error('offline')
      return 'ok'
    },
    startAudio: async () => {
      const stream = await h.mic.open()
      if (h.audioError) {
        stream.stop()
        throw h.audioError
      }
      const audio: FakeAudio = { stops: 0, ready: h.audioReady }
      h.audios.push(audio)
      return {
        play() {},
        connected() {},
        ready: async () => audio.ready,
        stop() {
          audio.stops += 1
          stream.stop()
        },
      }
    },
    connect: (_id: string, cb: VoiceCallCallbacks, _deps?: unknown, ready?: Promise<number>, resume?: VoiceCallResume) => {
      const conn: FakeConn = { cb, resume, holds: 0, hangups: 0, closes: 0, frames: 0, muted: [], started: false, gateRejected: false }
      h.conns.push(conn)
      ready?.then(
        () => {
          conn.started = true
        },
        () => {
          conn.gateRejected = true
        },
      )
      return {
        sendAudio() {
          conn.frames += 1
        },
        setMuted(on: boolean) {
          conn.muted.push(on)
        },
        hangup() {
          conn.hangups += 1
        },
        hold() {
          conn.holds += 1
        },
        close() {
          conn.closes += 1
        },
        isOpen() {
          return h.open
        },
      }
    },
  } as never)
  current = h
  return h
}

const phase = async () => (await import('./voiceCall')).useVoiceCallStore.getState()

afterEach(async () => {
  const mod = await import('./voiceCall')
  if (current) {
    const h = current
    current = null
    h.release()
    h.mod.hangupVoiceCall()
    await flush()
    h.release()
    await flush()
    assert.equal(h.mic.live(), 0, 'no microphone track survives hang-up')
  }
  mod.resetVoiceCallForTest()
  globalThis.sessionStorage?.clear?.()
})

test('背景時保留：不掛斷，停止麥克風與播放，狀態留在保留中，不另外打電話', async () => {
  const h = await setup()
  await h.establish()
  h.visible(false)
  const s = await phase()
  assert.equal(h.conns[0]!.holds, 1)
  assert.equal(h.conns[0]!.hangups, 0)
  assert.equal(h.audios[0]!.stops, 1)
  assert.equal(s.phase, 'held')
  assert.equal(s.holdUntil, h.now + 600_000)
  assert.equal(h.conns.length, 1)
  assert.deepEqual(h.hangups, [])
})

test('還沒接通就離開：不保留，沿用原本的流程', async () => {
  const h = await setup()
  await h.mod.startVoiceCall('b1', 'Bot')
  await flush()
  h.visible(false)
  assert.equal(h.conns[0]!.holds, 0)
  assert.equal((await phase()).phase, 'connecting')
})

test('回來不到 60 秒：自動接回同一通，不問，且帶上靜音狀態', async () => {
  const h = await setup()
  await h.establish()
  h.mod.toggleVoiceCallMute()
  h.visible(false)
  h.status = HELD_30
  h.visible(true)
  await flush()
  assert.equal(h.conns.length, 2)
  assert.deepEqual(h.conns[1]!.resume, { callId: 'c1', confirm: false, muted: true })
  assert.equal((await phase()).holdPrompt, false)
  assert.equal(h.audios.length, 2)
})

test('回來超過 60 秒：先問，不偷開麥克風；選繼續就帶 confirm 接回', async () => {
  const h = await setup()
  await h.establish()
  h.visible(false)
  h.status = HELD_120
  h.visible(true)
  await flush()
  let s = await phase()
  assert.equal(h.conns.length, 1, 'no socket or microphone before the user answers')
  assert.equal(s.phase, 'held')
  assert.equal(s.holdPrompt, true)
  assert.ok(s.holdUntil !== null && s.holdUntil - h.now > 470_000 && s.holdUntil - h.now <= 480_000)

  await h.mod.resumeHeldVoiceCall(true)
  await flush()
  assert.deepEqual(h.conns[1]!.resume, { callId: 'c1', confirm: true, muted: false })
  s = await phase()
  assert.equal(s.holdPrompt, false)
})

test('回來超過 60 秒選結束：用 call id 呼叫 hangup，不開麥克風', async () => {
  const h = await setup()
  await h.establish()
  h.visible(false)
  h.status = HELD_120
  h.visible(true)
  await flush()
  h.mod.hangupVoiceCall()
  await flush()
  assert.deepEqual(h.hangups, ['b1/c1'])
  assert.equal(h.conns.length, 1)
  assert.equal((await phase()).phase, 'idle')
})

test('保留滿 10 分鐘：回來時 call_gone 而且本機期限已過，結束原因是 hold_expired', async () => {
  const h = await setup()
  await h.establish()
  h.visible(false)
  h.now += 601_000
  h.status = 'gone'
  h.visible(true)
  await flush()
  const s = await phase()
  assert.equal(s.phase, 'ended')
  assert.equal(s.endedReason, 'hold_expired')
  assert.deepEqual(h.hangups, [])
})

test('保留中通話已不存在且未到期：結束原因是 call_gone', async () => {
  const h = await setup()
  await h.establish()
  h.visible(false)
  h.now += 5_000
  h.status = 'gone'
  h.visible(true)
  await flush()
  assert.equal((await phase()).endedReason, 'call_gone')
})

test('接回時 daemon 回 hold_expired：走一般結束路徑，不再開音訊', async () => {
  const h = await setup()
  await h.establish()
  h.visible(false)
  h.status = HELD_30
  h.visible(true)
  await flush()
  h.conns[1]!.cb.onEnded({ reason: 'hold_expired' })
  const s = await phase()
  assert.equal(s.phase, 'ended')
  assert.equal(s.endedReason, 'hold_expired')
  assert.equal(h.audios[1]!.stops, 1)
})

test('daemon 回 confirmation_required 不當成結束，轉回保留並問使用者', async () => {
  const h = await setup()
  await h.establish()
  h.visible(false)
  h.status = HELD_30
  h.visible(true)
  await flush()
  h.status = HELD_120
  h.conns[1]!.cb.onEnded({ reason: 'confirmation_required' })
  await flush()
  const s = await phase()
  assert.equal(s.phase, 'held')
  assert.equal(s.endedReason, null)
  assert.equal(s.holdPrompt, true)
})

test('回來時麥克風被拒：結束並用 call id 掛斷，不留在通話中', async () => {
  const h = await setup()
  await h.establish()
  h.visible(false)
  h.audioError = Object.assign(new Error('denied'), { name: 'NotAllowedError' })
  h.status = HELD_30
  h.visible(true)
  await flush()
  const s = await phase()
  assert.equal(s.phase, 'ended')
  assert.equal(s.endedReason, 'mic_denied')
  assert.deepEqual(h.hangups, ['b1/c1'])
  assert.equal(h.conns[1]!.closes, 1)
})

test('連續多次回到前景只接回一次', async () => {
  const h = await setup()
  await h.establish()
  h.visible(false)
  h.status = HELD_30
  h.visible(true)
  h.visible(true)
  h.visible(true)
  await flush()
  await flush()
  assert.equal(h.conns.length, 2)
})

test('背景期間靜音狀態保留，回來後仍是靜音', async () => {
  const h = await setup()
  await h.establish()
  h.mod.toggleVoiceCallMute()
  h.visible(false)
  assert.equal((await phase()).muted, true)
  h.status = HELD_30
  h.visible(true)
  await flush()
  assert.equal(h.conns[1]!.resume!.muted, true)
  assert.equal((await phase()).muted, true)
})

test('iOS 需要手勢：恢復後顯示點一下恢復，點了才開始播放並清除', async () => {
  const h = await setup()
  await h.establish()
  h.visible(false)
  h.audioReady = false
  h.status = HELD_30
  h.visible(true)
  await flush()
  assert.equal((await phase()).audioGesture, true)
  h.audios[1]!.ready = true
  h.audioReady = true
  await h.mod.restoreVoiceCallAudio()
  assert.equal((await phase()).audioGesture, false)
})

test('重新整理後還原：只用 sessionStorage 裡的 bot id 與 call id 問 daemon', async () => {
  const h = await setup()
  globalThis.sessionStorage.setItem('am.voiceCall.intent', JSON.stringify({ bot_id: 'b1', call_id: 'c7' }))
  let asked: string[] = []
  h.mod.setVoiceCallDepsForTest({
    holdStatus: async (b: string, c: string) => {
      asked.push(`${b}/${c}`)
      return 'gone'
    },
  })
  h.mod.restoreHeldVoiceCall()
  await flush()
  assert.deepEqual(asked, ['b1/c7'])
  const s = await phase()
  assert.equal(s.endedReason, 'call_gone')
  assert.equal(globalThis.sessionStorage.getItem('am.voiceCall.intent'), null)
  assert.equal(h.conns.length, 0)
})

test('保留中不能另撥：startVoiceCall 只把通話畫面打開', async () => {
  const h = await setup()
  await h.establish()
  h.visible(false)
  await h.mod.startVoiceCall('b2', 'Other')
  assert.equal(h.conns.length, 1)
  assert.equal((await phase()).botId, 'b1')
})

test('接回後連線一直斷：自動重試有上限，之後等使用者回到前景才再試', async () => {
  const h = await setup()
  await h.establish()
  h.visible(false)
  h.status = HELD_30
  h.visible(true)
  await flush()
  for (let i = 0; i < 8; i++) {
    h.conns.at(-1)!.cb.onDetached()
    await flush()
  }
  const attempts = h.conns.length
  assert.ok(attempts <= 7, `retries are capped, got ${attempts} sockets`)
  assert.equal((await phase()).phase, 'held')
  h.visible(true)
  await flush()
  assert.equal(h.conns.length, attempts + 1, 'coming back to the foreground tries again')
})

test('重新整理後保留麥克風靜音狀態：沒有 daemon 的 muted 時沿用 sessionStorage，不會自動解除靜音', async () => {
  const h = await setup()
  rememberCallResume('b1', 'c1', true)
  const mod = h.mod
  mod.restoreHeldVoiceCall()
  await flush()
  assert.equal(h.conns.at(-1)!.resume?.muted, true)
  h.visible(true)
  await flush()
  assert.equal((await phase()).muted, true)
})

test('重新整理後 daemon 回報沒靜音、本機記的是靜音：仍是靜音（任一方要求靜音就保持靜音）', async () => {
  const h = await setup()
  rememberCallResume('b1', 'c1', true)
  h.status = { ...HELD_30, muted: false }
  h.mod.restoreHeldVoiceCall()
  await flush()
  assert.equal(h.conns.at(-1)!.resume?.muted, true)
  assert.equal((await phase()).muted, true)
})

test('重新整理後 daemon 回報靜音、本機記的是沒靜音：仍是靜音', async () => {
  const h = await setup()
  rememberCallResume('b1', 'c1', false)
  h.status = { ...HELD_30, muted: true }
  h.mod.restoreHeldVoiceCall()
  await flush()
  assert.equal(h.conns.at(-1)!.resume?.muted, true)
})

test('重新整理後舊版資料沒有 muted：視為靜音，絕不隱性解除', async () => {
  const h = await setup()
  globalThis.sessionStorage.setItem('am.voiceCall.intent', JSON.stringify({ bot_id: 'b1', call_id: 'c1' }))
  h.mod.restoreHeldVoiceCall()
  await flush()
  assert.equal(h.conns.at(-1)!.resume?.muted, true)
  assert.equal(readCallResume()?.muted, true)
})

test('連線中被切到背景：接通時直接保留，不接受麥克風音訊', async () => {
  const h = await setup()
  await h.mod.startVoiceCall('b1', 'Bot')
  await flush()
  h.visible(false)
  h.conns[0]!.cb.onState({ call_id: 'c1', state: 'listening', muted: false, attention: false })
  await flush()
  assert.equal(h.conns[0]!.holds, 1)
  assert.equal((await phase()).phase, 'held')
  assert.equal(h.audios[0]!.stops, 1)
})

test('麥克風還在準備時切到背景：不開麥克風，接通後直接保留', async () => {
  const h = await setup()
  h.foreground = false
  await h.mod.startVoiceCall('b1', 'Bot')
  await flush()
  assert.equal(h.audios[0]!.stops, 1, 'audio opened while hidden is stopped at once')
  h.conns[0]!.cb.onState({ call_id: 'c1', state: 'listening', muted: false, attention: false })
  await flush()
  assert.equal(h.conns[0]!.holds, 1)
  assert.equal(h.conns[0]!.frames, 0)
  assert.equal((await phase()).phase, 'held')
})

test('連線中切到背景又回到前景：麥克風重新打開，接通後照常聆聽', async () => {
  const h = await setup()
  await h.mod.startVoiceCall('b1', 'Bot')
  await flush()
  h.visible(false)
  h.visible(true)
  await flush()
  assert.equal(h.audios.length, 2)
  h.conns[0]!.cb.onState({ call_id: 'c1', state: 'listening', muted: false, attention: false })
  await flush()
  assert.equal(h.conns[0]!.holds, 0)
  assert.equal((await phase()).phase, 'listening')
})

test('回來時 daemon 還沒處理上一個 socket 的保留（held:false）：不視為過期，稍後重試並自動接回', async () => {
  const h = await setup()
  await h.establish()
  h.visible(false)
  h.statusQueue = [{ held: false, heldSeconds: 0, remainingSeconds: 0, confirmationRequired: false }]
  h.status = HELD_30
  h.visible(true)
  await flush()
  assert.equal((await phase()).phase, 'held')
  assert.equal(readCallResume()?.call_id, 'c1')
  await new Promise((r) => setTimeout(r, 60))
  assert.equal((await phase()).phase, 'connecting')
  assert.equal(h.conns.length, 2)
})

test('自動接回等麥克風時被確認要求打斷：排隊的檢查在放開後仍會顯示確認', async () => {
  const h = await setup()
  await h.establish()
  h.visible(false)
  let release!: () => void
  h.audioGate = new Promise<void>((r) => (release = r))
  h.status = { ...HELD_30, remainingSeconds: 59 }
  h.visible(true)
  await flush()
  assert.equal(h.conns.length, 2)
  h.conns[1]!.cb.onEnded({ reason: 'confirmation_required' })
  await flush()
  h.status = HELD_120
  h.audioGate = null
  release()
  await new Promise((r) => setTimeout(r, 20))
  const s = await phase()
  assert.equal(s.phase, 'held')
  assert.equal(s.holdPrompt, true)
})

test('保留期限到時自動清掉保留狀態並結束，不會一直佔著下一通電話', async () => {
  const h = await setup()
  await h.establish()
  h.visible(false)
  h.status = { held: true, heldSeconds: 600, remainingSeconds: 1, confirmationRequired: true }
  h.visible(true)
  await flush()
  assert.equal((await phase()).holdPrompt, true)
  h.status = { held: true, heldSeconds: 600, remainingSeconds: 0, confirmationRequired: true }
  await new Promise((r) => setTimeout(r, 1150))
  const s = await phase()
  assert.equal(s.phase, 'ended')
  assert.equal(s.endedReason, 'hold_expired')
  assert.equal(s.holdPrompt, false)
})

test('結束保留中的通話失敗：保持結束中並可重試，直到 daemon 確認前不清除回復資料', async () => {
  const h = await setup()
  await h.establish()
  h.visible(false)
  h.hangupFail = true
  h.mod.hangupVoiceCall()
  await flush()
  let s = await phase()
  assert.equal(s.phase, 'ending')
  assert.equal(s.endingFailed, true)
  assert.notEqual(readCallResume(), null)
  h.hangupFail = false
  h.mod.hangupVoiceCall()
  await flush()
  s = await phase()
  assert.equal(s.phase, 'idle')
  assert.equal(readCallResume(), null)
  assert.deepEqual(h.hangups, ['b1/c1', 'b1/c1'])
})

test('通話中socket已斷開時按結束：改用 call id 送出結束，失敗也保留結束中狀態', async () => {
  const h = await setup()
  await h.establish()
  h.open = false
  h.hangupFail = true
  h.mod.hangupVoiceCall()
  await flush()
  assert.deepEqual(h.hangups, ['b1/c1'])
  assert.equal((await phase()).phase, 'ending')
})

test('保留中被縮小時，需要確認的提示會把面板打開', async () => {
  const h = await setup()
  await h.establish()
  h.visible(false)
  h.mod.minimizeVoiceCallSheet()
  assert.equal((await phase()).sheetOpen, false)
  h.status = HELD_120
  h.visible(true)
  await flush()
  const s = await phase()
  assert.equal(s.holdPrompt, true)
  assert.equal(s.sheetOpen, true)
})

test('重新接回被另一個分頁接走（call_attached）：不掉線、不結束、不自動重連，保留資料，可以結束通話', async () => {
  const h = await setup()
  await h.establish()
  h.visible(false)
  h.status = HELD_30
  h.visible(true)
  await flush()
  assert.equal(h.conns.length, 2)
  h.conns[1]!.cb.onEnded({ reason: 'call_attached' })
  await flush()
  let s = await phase()
  assert.equal(s.phase, 'held')
  assert.equal(s.attachedElsewhere, true)
  assert.equal(s.endedReason, null)
  assert.equal(s.holdPrompt, false)
  assert.notEqual(readCallResume(), null)
  const calls = h.statusCalls
  h.status = { held: false, heldSeconds: 0, remainingSeconds: 0, confirmationRequired: false }
  h.visible(false)
  h.visible(true)
  await settle(async () => (await phase()).attachedElsewhere === true, 'attached elsewhere on foreground')
  s = await phase()
  assert.equal(s.phase, 'held')
  assert.equal(s.attachedElsewhere, true)
  assert.equal(h.conns.length, 2, 'no automatic reconnect while attached elsewhere')
  assert.equal(h.statusCalls, calls + 1, 'one status read per foreground event, no polling loop while attached elsewhere')
  assert.equal(h.hangups.length, 0, 'the refusal does not hang up')
  h.mod.resumeHeldVoiceCall(false)
  await flush()
  assert.equal(h.conns.length, 2, 'resume is not offered while attached elsewhere')
  h.mod.hangupVoiceCall()
  await flush()
  s = await phase()
  assert.equal(s.phase, 'idle')
  assert.deepEqual(h.hangups, ['b1/c1'])
  assert.equal(readCallResume(), null)
})

test('重新整理後 status 仍是 200 但一直不是保留中（另一個分頁接著）：進入已在另一個分頁，不視為過期或結束', { timeout: 20_000 }, async () => {
  const h = await setup()
  rememberCallResume('b1', 'c1', false)
  h.statusQueue = Array.from({ length: 12 }, () => ({ held: false, heldSeconds: 0, remainingSeconds: 0, confirmationRequired: false }) as VoiceCallHoldStatus)
  h.mod.restoreHeldVoiceCall()
  await flush()
  await settle(async () => (await phase()).attachedElsewhere === true, 'attached elsewhere after the budget')
  const s = await phase()
  assert.equal(s.phase, 'held')
  assert.equal(s.attachedElsewhere, true)
  assert.equal(s.endedReason, null)
  assert.notEqual(readCallResume(), null)
})

test('回來時麥克風 15 秒內沒開：保持保留並顯示重試，不結束通話，也不自動再搶麥克風', async () => {
  const h = await setup()
  await h.establish()
  h.visible(false)
  h.audioError = new Error('mic_timeout')
  h.visible(true)
  await settle(async () => (await phase()).holdRetry === 'mic', 'held with mic retry')
  const s = await phase()
  assert.equal(s.phase, 'held')
  assert.equal(s.endedReason, null)
  assert.equal(h.conns.at(-1)!.holds, 1)
  const calls = h.conns.length
  await new Promise((r) => setTimeout(r, 30))
  assert.equal(h.conns.length, calls, 'no automatic retry while waiting for the user')
  h.audioError = null
  h.mod.recheckVoiceCall()
  await settle(async () => h.conns.length === calls + 1, 'user retry reconnects')
  assert.equal((await phase()).holdRetry, null)
})

test('狀態路由的 muted 為真時，即使本機記的是沒靜音，接回仍是靜音', async () => {
  const h = await setup()
  rememberCallResume('b1', 'c1', false)
  h.status = { ...HELD_30, muted: true }
  h.mod.restoreHeldVoiceCall()
  await flush()
  assert.equal(h.conns.at(-1)!.resume?.muted, true)
})

test('確認接回時送出的靜音狀態取自狀態路由（先 refresh 才顯示確認）', async () => {
  const h = await setup()
  rememberCallResume('b1', 'c1', false)
  h.status = { ...HELD_120, muted: true }
  h.mod.restoreHeldVoiceCall()
  await flush()
  assert.equal((await phase()).holdPrompt, true)
  assert.equal(h.conns.length, 0)
  await h.mod.resumeHeldVoiceCall(true)
  await flush()
  assert.equal(h.conns.at(-1)!.resume?.muted, true)
  assert.equal(h.conns.at(-1)!.resume?.confirm, true)
})

test('取得麥克風還沒完成就回到背景又回來：先前那路麥克風會立即停止，最後只留一路', async () => {
  const h = await setup()
  h.gate()
  void h.mod.startVoiceCall('b1', 'Bot')
  await flush()
  h.visible(false)
  h.visible(true)
  await flush()
  h.audioGate = null
  h.release()
  await flush()
  assert.equal(h.mic.streams(), 2)
  assert.equal(h.mic.live(), 1)
  h.mod.hangupVoiceCall()
  await flush()
  assert.equal(h.mic.live(), 0)
})

test('取得麥克風還沒完成就切到背景：完成時立即停止，不會留下麥克風', async () => {
  const h = await setup()
  h.gate()
  void h.mod.startVoiceCall('b1', 'Bot')
  await flush()
  h.visible(false)
  h.audioGate = null
  h.release()
  await flush()
  assert.equal(h.mic.live(), 0)
})

test('取得麥克風前切到背景又回來：不卡在連線中，麥克風就緒後送出 start，只留一路麥克風', async () => {
  const h = await setup()
  h.gate()
  void h.mod.startVoiceCall('b1', 'Bot')
  await flush()
  h.visible(false)
  h.visible(true)
  h.audioGate = null
  h.release()
  await settle(() => h.conns[0]!.started, 'start sent after the superseded gate')
  const s = await phase()
  assert.equal(s.phase, 'connecting')
  assert.equal(s.endedReason, null)
  assert.equal(h.conns[0]!.gateRejected, false)
  assert.equal(h.mic.live(), 1)
  h.mod.hangupVoiceCall()
  await flush()
  assert.equal(h.mic.live(), 0)
})

test('取得麥克風前切到背景，麥克風在背景時完成，回來後才送出 start，不留麥克風', async () => {
  const h = await setup()
  h.gate()
  void h.mod.startVoiceCall('b1', 'Bot')
  await flush()
  h.visible(false)
  h.audioGate = null
  h.release()
  await flush()
  assert.equal(h.mic.live(), 0)
  assert.equal(h.conns[0]!.started, false)
  h.visible(true)
  await settle(() => h.conns[0]!.started, 'start sent after returning')
  assert.equal((await phase()).phase, 'connecting')
  assert.equal(h.mic.live(), 1)
  h.mod.hangupVoiceCall()
  await flush()
  assert.equal(h.mic.live(), 0)
})

test('取得麥克風還沒完成就掛斷：完成時立即停止，不會留下麥克風', async () => {
  const h = await setup()
  h.gate()
  void h.mod.startVoiceCall('b1', 'Bot')
  await flush()
  h.mod.hangupVoiceCall()
  h.audioGate = null
  h.release()
  await flush()
  assert.equal(h.mic.live(), 0)
})

test('結束失敗後重新整理：只重試結束，不接回、不開麥克風；daemon 確認後才清除', async () => {
  const h = await setup()
  await h.establish()
  h.visible(false)
  h.hangupFail = true
  h.mod.hangupVoiceCall()
  await flush()
  assert.equal(readCallIntent()?.ending, true)
  assert.equal((await phase()).endingFailed, true)
  const h2 = await setup()
  h2.hangupFail = true
  h2.mod.restoreHeldVoiceCall()
  await flush()
  assert.equal((await phase()).phase, 'ending')
  assert.equal(h2.conns.length, 0)
  assert.equal(h2.mic.streams(), 0)
  assert.equal(readCallIntent()?.ending, true)
  h2.hangupFail = false
  h2.mod.hangupVoiceCall()
  await flush()
  assert.equal((await phase()).phase, 'idle')
  assert.equal(readCallIntent(), null)
  assert.equal(h2.conns.length, 0)
})

test('結束失敗：自動重試有上限，網路恢復（online）或回到前景時再試一次', async () => {
  const h = await setup()
  await h.establish()
  h.visible(false)
  h.hangupFail = true
  h.mod.hangupVoiceCall()
  await settle(() => h.hangups.length >= 6, 'six hang-up attempts')
  assert.equal(h.hangups.length, 6, 'one attempt plus five bounded automatic retries')
  await new Promise((r) => setTimeout(r, 60))
  assert.equal(h.hangups.length, 6)
  const stop = h.mod.startVoiceCallLifecycle()
  h.hangupFail = false
  window.dispatchEvent(new Event('online'))
  await settle(async () => (await phase()).phase === 'idle', 'idle after online')
  assert.equal((await phase()).phase, 'idle')
  stop()
})

test('重新接回時麥克風被拒，且結束也失敗：保持結束中，daemon 確認後才顯示麥克風原因', async () => {
  const h = await setup()
  await h.establish()
  h.visible(false)
  h.status = HELD_30
  h.audioError = Object.assign(new Error('denied'), { name: 'NotAllowedError' })
  h.hangupFail = true
  h.visible(true)
  await settle(async () => (await phase()).endingFailed === true, 'ending failure shown')
  let s = await phase()
  assert.equal(s.phase, 'ending')
  assert.equal(s.endingFailed, true)
  assert.equal(readCallIntent()?.ending, true)
  h.hangupFail = false
  h.mod.hangupVoiceCall()
  await flush()
  s = await phase()
  assert.equal(s.phase, 'ended')
  assert.equal(s.endedReason, 'mic_denied')
  assert.equal(readCallIntent(), null)
})

test('崩潰分頁留下的連線仍占用：預算用完後標為另一個分頁，回到前景會重新查詢並接回', async () => {
  const h = await setup()
  await h.establish()
  h.visible(false)
  h.statusQueue = Array.from({ length: 11 }, () => ({ held: false, heldSeconds: 0, remainingSeconds: 0, confirmationRequired: false }))
  h.visible(true)
  await settle(async () => (await phase()).attachedElsewhere === true, 'attached elsewhere after budget')
  let s = await phase()
  assert.equal(s.phase, 'held')
  assert.equal(s.attachedElsewhere, true)
  const calls = h.statusCalls
  h.status = HELD_30
  h.visible(false)
  h.visible(true)
  await flush()
  s = await phase()
  assert.equal(h.statusCalls, calls + 1)
  assert.equal(s.attachedElsewhere, false)
  assert.equal(h.conns.length, 2)
})

test('連線重試預算涵蓋 daemon 15 秒的失效連線判定時間', async () => {
  const { VOICE_CALL_ATTACH_WINDOW_MS } = await import('./voiceCall')
  assert.ok(VOICE_CALL_ATTACH_WINDOW_MS > 15_000)
})

test('held 中按靜音後重新整理：daemon 還回報沒靜音，接回仍是靜音', async () => {
  const h = await setup()
  await h.establish()
  h.visible(false)
  h.mod.toggleVoiceCallMute()
  assert.equal(readCallIntent()?.muted, true)
  const h2 = await setup()
  h2.status = { ...HELD_30, muted: false }
  h2.mod.restoreHeldVoiceCall()
  await flush()
  assert.equal(h2.conns.at(-1)!.resume?.muted, true)
})

test('被新通話取代的舊頁面醒來：結束為 call_gone，不再開麥克風、不重試、清掉保存的意圖', async () => {
  const h = await setup()
  await h.establish()
  h.visible(false)
  h.now += 5_000
  const opened = h.mic.streams()
  h.status = 'gone'
  h.visible(true)
  await flush()
  const calls = h.statusCalls
  await new Promise((r) => setTimeout(r, 60))
  const s = await phase()
  assert.equal(s.phase, 'ended')
  assert.equal(s.endedReason, 'call_gone')
  assert.equal(h.mic.streams(), opened)
  assert.equal(h.statusCalls, calls)
  assert.equal(readCallResume(), null)
})

test('被新通話取代的舊頁面以 resume 接回：本機麥克風開一次，收到 call_gone 後全部停掉、不送出音訊，結束為 call_gone 並清掉意圖', async () => {
  const h = await setup()
  await h.establish()
  h.visible(false)
  assert.equal(h.mic.live(), 0)
  const beforeResume = h.mic.streams()
  h.status = HELD_30
  h.visible(true)
  await flush()
  assert.equal(h.conns.length, 2)
  assert.equal(h.mic.streams(), beforeResume + 1, 'the resume opened the microphone once')
  assert.equal(h.mic.live(), 1, 'the resumed microphone is live while the call is connecting')
  h.conns[1]!.cb.onEnded({ reason: 'call_gone' })
  await flush()
  const s = await phase()
  assert.equal(s.phase, 'ended')
  assert.equal(s.endedReason, 'call_gone')
  assert.equal(h.mic.live(), 0, 'no live microphone track is left after call_gone')
  assert.equal(h.mic.streams(), beforeResume + 1, 'call_gone did not open the microphone again')
  assert.equal(h.conns[1]!.frames, 0, 'no audio frame was sent on the resumed connection')
  assert.equal(readCallResume(), null)
})

test('新通話開始時覆蓋保存的舊通話意圖：重新整理不會再接回舊的 call_id', async () => {
  const h = await setup()
  rememberCallResume('b1', 'c-old', false)
  await h.mod.startVoiceCall('b1', 'Bot')
  await flush()
  assert.equal(readCallResume(), null)
  h.conns[0]!.cb.onState({ call_id: 'c1', state: 'listening', muted: false, attention: false })
  await flush()
  assert.equal(readCallResume()?.call_id, 'c1')
})
