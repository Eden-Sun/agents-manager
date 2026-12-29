import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { setupDom, teardownDom } from '../testing/domHarness'
import type { VoiceCallCallbacks, VoiceCallHoldStatus, VoiceCallResume } from '../api/voiceCall'

before(setupDom)
after(teardownDom)

const flush = () => new Promise((r) => setTimeout(r, 0))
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
}

interface FakeAudio {
  stops: number
  ready: boolean
}

async function setup() {
  const mod = await import('./voiceCall')
  const h = {
    mod,
    conns: [] as FakeConn[],
    audios: [] as FakeAudio[],
    hangups: [] as string[],
    now: 1_000_000,
    foreground: true,
    status: HELD_30 as VoiceCallHoldStatus | 'gone',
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
  mod.resetVoiceCallForTest()
  mod.setVoiceCallDepsForTest({
    support: () => 'ok',
    now: () => h.now,
    foreground: () => h.foreground,
    holdStatus: async () => h.status,
    hangupById: async (b: string, c: string) => {
      h.hangups.push(`${b}/${c}`)
    },
    startAudio: async () => {
      if (h.audioError) throw h.audioError
      const audio: FakeAudio = { stops: 0, ready: h.audioReady }
      h.audios.push(audio)
      return {
        play() {},
        connected() {},
        ready: async () => audio.ready,
        stop() {
          audio.stops += 1
        },
      }
    },
    connect: (_id: string, cb: VoiceCallCallbacks, _deps?: unknown, _ready?: unknown, resume?: VoiceCallResume) => {
      const conn: FakeConn = { cb, resume, holds: 0, hangups: 0, closes: 0, frames: 0, muted: [] }
      h.conns.push(conn)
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
      }
    },
  } as never)
  return h
}

const phase = async () => (await import('./voiceCall')).useVoiceCallStore.getState()

afterEach(async () => {
  const mod = await import('./voiceCall')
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
  const store = new Map<string, string>()
  Object.defineProperty(globalThis, 'sessionStorage', {
    configurable: true,
    value: { getItem: (k: string) => store.get(k) ?? null, setItem: (k: string, v: string) => void store.set(k, v), removeItem: (k: string) => void store.delete(k), clear: () => store.clear() },
  })
  store.set('am.voiceCall.resume', JSON.stringify({ bot_id: 'b1', call_id: 'c7' }))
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
  assert.equal(store.has('am.voiceCall.resume'), false)
  assert.equal(h.conns.length, 0)
  Reflect.deleteProperty(globalThis, 'sessionStorage')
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
