import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { setupDom, teardownDom } from '../testing/domHarness'
import { connectVoiceCall, type VoiceCallHoldStatus } from '../api/voiceCall'
import { VOICE_CALL_FRAME_BYTES } from '../lib/voiceCallAudio'
import { readCallIntent, writeCallIntent } from '../lib/voiceCallIntent'
import { trackedMicrophone } from '../testing/liveTracks'

const store = new Map<string, string>()
const fail = { set: false, remove: false }
let location: PropertyDescriptor | undefined

before(async () => {
  await setupDom()
  Object.defineProperty(globalThis, 'sessionStorage', {
    configurable: true,
    value: {
      getItem: (k: string) => store.get(k) ?? null,
      setItem: (k: string, v: string) => {
        if (fail.set) throw new Error('quota')
        store.set(k, v)
      },
      removeItem: (k: string) => {
        if (fail.remove) throw new Error('denied')
        store.delete(k)
      },
    },
  })
  location = Object.getOwnPropertyDescriptor(globalThis, 'location')
  Object.defineProperty(globalThis, 'location', { configurable: true, writable: true, value: { protocol: 'https:', host: 'agm.example' } })
})
after(async () => {
  if (location) Object.defineProperty(globalThis, 'location', location)
  await teardownDom()
})

class Socket {
  static OPEN = 1
  readyState = 0
  bufferedAmount = 0
  binaryType = ''
  onopen: (() => void) | null = null
  onmessage: ((ev: { data: unknown }) => void) | null = null
  onerror: (() => void) | null = null
  onclose: (() => void) | null = null
  sent: string[] = []
  frames = 0
  send(data: unknown) {
    if (typeof data === 'string') this.sent.push(data)
    else this.frames += 1
  }
  close() {
    this.readyState = 3
  }
  open() {
    this.readyState = 1
    this.onopen?.()
  }
  state(muted: boolean) {
    this.onmessage?.({ data: JSON.stringify({ type: 'state', call_id: 'c1', state: 'listening', muted, attention: false }) })
  }
  drop() {
    this.readyState = 3
    this.onclose?.()
  }
  mutes() {
    return this.sent.filter((s) => s.includes('"mute"'))
  }
}

const HELD: VoiceCallHoldStatus = { held: true, heldSeconds: 30, remainingSeconds: 570, confirmationRequired: false, muted: false }

const flush = () => new Promise((r) => setTimeout(r, 15))

async function setup() {
  const mod = await import('./voiceCall')
  mod.resetVoiceCallForTest()
  const mic = trackedMicrophone()
  const h = {
    mod,
    mic,
    sockets: [] as Socket[],
    status: HELD as VoiceCallHoldStatus,
    hangupFail: false,
    audioStarts: 0,
    frame: () => {},
    state: () => mod.useVoiceCallStore.getState(),
    socket: () => h.sockets.at(-1)!,
    async establish() {
      await mod.startVoiceCall('b1', 'Bot')
      await flush()
      h.socket().open()
      await flush()
      h.socket().state(false)
    },
    async drop() {
      h.socket().drop()
      await flush()
    },
    async attach(daemonMuted: boolean) {
      h.socket().open()
      h.socket().state(daemonMuted)
      await flush()
    },
    async reload() {
      mod.resetVoiceCallForTest()
      h.sockets.length = 0
      h.audioStarts = 0
      mod.setVoiceCallDepsForTest(deps)
      mod.restoreHeldVoiceCall()
      await flush()
    },
  }
  const deps = {
    support: () => 'ok' as const,
    holdRetryMs: 5,
    endingRetryMs: 60_000,
    foreground: () => true,
    holdStatus: async () => h.status,
    hangupById: async () => {
      if (h.hangupFail) throw new Error('offline')
      return 'ok' as const
    },
    startAudio: (async (cb: { onFrame: (f: ArrayBuffer) => void }) => {
      h.audioStarts += 1
      const stream = await mic.open()
      h.frame = () => cb.onFrame(new ArrayBuffer(VOICE_CALL_FRAME_BYTES))
      return { play() {}, stop: () => stream.stop() }
    }) as never,
    connect: ((id, cb, _deps, ready, resume) =>
      connectVoiceCall(
        id,
        cb,
        {
          mintTicket: async () => 'tk',
          createSocket: () => {
            const s = new Socket()
            h.sockets.push(s)
            return s as unknown as WebSocket
          },
          now: () => Date.now(),
          foreground: () => true,
          heartbeatMs: 60_000,
        },
        ready,
        resume,
      )) as typeof connectVoiceCall,
  }
  mod.setVoiceCallDepsForTest(deps)
  const ws = Object.getOwnPropertyDescriptor(globalThis, 'WebSocket')
  Object.defineProperty(globalThis, 'WebSocket', { configurable: true, writable: true, value: Socket })
  restoreSocket = () => {
    if (ws) Object.defineProperty(globalThis, 'WebSocket', ws)
  }
  return h
}

let restoreSocket = () => {}

afterEach(async () => {
  ;(await import('./voiceCall')).resetVoiceCallForTest()
  restoreSocket()
  store.clear()
  fail.set = false
  fail.remove = false
})

test('an ordinary reconnect keeps the daemon mute: no mute:false and no audio', async () => {
  const h = await setup()
  await h.establish()
  h.status = { ...HELD, muted: true }
  await h.drop()
  h.socket().open()
  await flush()
  h.frame()
  assert.deepEqual(h.socket().mutes(), ['{"type":"mute","on":true}'])
  assert.equal(h.socket().frames, 0)
  assert.equal(h.state().muted, true)
})

test('the daemon muting between the status query and the resume is not undone', async () => {
  const h = await setup()
  await h.establish()
  await h.drop()
  h.socket().open()
  h.frame()
  assert.equal(h.socket().frames, 0, 'nothing is sent before the first state')
  h.socket().state(true)
  h.frame()
  assert.deepEqual(h.socket().mutes(), [])
  assert.equal(h.socket().frames, 0)
  assert.equal(h.state().muted, true)
})

test('an unmuted call resumes without a mute message and audio flows after the first state', async () => {
  const h = await setup()
  await h.establish()
  await h.drop()
  await h.attach(false)
  h.frame()
  assert.deepEqual(h.socket().mutes(), [])
  assert.equal(h.socket().frames, 1)
})

test('an unmute by the user that the daemon has not confirmed wins on re-attach', async () => {
  const h = await setup()
  await h.establish()
  h.mod.toggleVoiceCallMute()
  h.socket().state(true)
  h.status = { ...HELD, muted: true }
  h.mod.holdVoiceCallForBackground()
  h.status = { ...HELD, muted: true, confirmationRequired: true }
  h.mod.recheckVoiceCall()
  await flush()
  h.mod.toggleVoiceCallMute()
  await h.mod.resumeHeldVoiceCall(true)
  await flush()
  h.socket().open()
  assert.deepEqual(h.socket().mutes(), ['{"type":"mute","on":false}'])
  h.frame()
  assert.equal(h.socket().frames, 0, 'nothing is sent before the first state')
  h.socket().state(false)
  h.frame()
  assert.equal(h.socket().frames, 1)
})

test('an unmute still waiting for the daemon survives a dropped socket', async () => {
  const h = await setup()
  await h.establish()
  h.mod.toggleVoiceCallMute()
  h.socket().state(true)
  h.mod.toggleVoiceCallMute()
  h.socket().state(true)
  h.status = { ...HELD, muted: true }
  await h.drop()
  h.socket().open()
  assert.deepEqual(h.socket().mutes(), ['{"type":"mute","on":false}'])
})

test('after a confirmed unmute, a mute from the bot screen stays through a reconnect', async () => {
  const h = await setup()
  await h.establish()
  h.mod.toggleVoiceCallMute()
  h.socket().state(true)
  h.mod.toggleVoiceCallMute()
  h.socket().state(false)
  h.socket().state(true)
  assert.equal(h.state().muted, true)
  h.status = { ...HELD, muted: true }
  await h.drop()
  h.socket().open()
  h.frame()
  assert.deepEqual(h.socket().mutes(), ['{"type":"mute","on":true}'])
  assert.equal(h.socket().frames, 0)
})

test('after a confirmed unmute, a mute from the bot screen while disconnected stays', async () => {
  const h = await setup()
  await h.establish()
  h.mod.toggleVoiceCallMute()
  h.socket().state(true)
  h.mod.toggleVoiceCallMute()
  h.socket().state(false)
  h.status = { ...HELD, muted: true }
  await h.drop()
  h.socket().open()
  h.frame()
  assert.deepEqual(h.socket().mutes(), ['{"type":"mute","on":true}'])
  assert.equal(h.socket().frames, 0)
})

test('an ending that cannot be stored or delivered leaves nothing to resume after a reload', async () => {
  const h = await setup()
  await h.establish()
  h.hangupFail = true
  fail.set = true
  h.mod.hangupVoiceCall()
  await flush()
  assert.equal(readCallIntent(), null)
  fail.set = false
  await h.reload()
  assert.equal(h.state().phase, 'idle')
  assert.equal(h.sockets.length, 0)
  assert.equal(h.audioStarts, 0)
})

test('a record that can be neither rewritten nor removed asks before it resumes', async () => {
  const h = await setup()
  await h.establish()
  h.hangupFail = true
  fail.set = true
  fail.remove = true
  h.mod.hangupVoiceCall()
  await flush()
  assert.equal(readCallIntent()?.ending, false)
  await h.reload()
  h.mod.recheckVoiceCall()
  await flush()
  assert.equal(h.state().phase, 'held')
  assert.equal(h.state().holdPrompt, true)
  assert.equal(h.sockets.length, 0)
  assert.equal(h.audioStarts, 0)
  await h.mod.resumeHeldVoiceCall(true)
  await flush()
  assert.equal(h.sockets.length, 1)
  assert.equal(h.audioStarts, 1)
})

test('an untrusted store that did drop the record still keeps the restored call in memory', async () => {
  writeCallIntent({ bot_id: 'b1', call_id: 'c1', muted: false, ending: false })
  const h = await setup()
  fail.set = true
  await h.reload()
  assert.equal(readCallIntent(), null)
  assert.equal(h.state().callId, 'c1')
  assert.equal(h.state().holdPrompt, true)
  assert.equal(h.audioStarts, 0)
  h.mod.hangupVoiceCall()
  await flush()
  assert.equal(h.state().phase, 'idle')
})

test('a mute that cannot be stored does not reload with an open microphone', async () => {
  const h = await setup()
  await h.establish()
  fail.set = true
  h.mod.toggleVoiceCallMute()
  assert.equal(readCallIntent(), null)
  fail.set = false
  await h.reload()
  assert.equal(h.sockets.length, 0)
  assert.equal(h.audioStarts, 0)
})

test('a status answer of muted:false confirms the unmute, so a later daemon mute is not undone', async () => {
  const h = await setup()
  await h.establish()
  h.mod.toggleVoiceCallMute()
  h.socket().state(true)
  h.mod.toggleVoiceCallMute()
  h.status = { ...HELD, muted: false }
  await h.drop()
  h.socket().open()
  h.socket().state(true)
  h.frame()
  assert.deepEqual(h.socket().mutes(), [])
  assert.equal(h.socket().frames, 0)
  assert.equal(h.state().muted, true)
})

test('a failed hang-up stores the ending record again once storage works', async () => {
  const h = await setup()
  await h.establish()
  h.hangupFail = true
  fail.set = true
  fail.remove = true
  h.mod.hangupVoiceCall()
  await flush()
  assert.equal(readCallIntent()?.ending, false)
  fail.set = false
  fail.remove = false
  h.mod.hangupVoiceCall()
  await flush()
  assert.equal(readCallIntent()?.ending, true)
})

test('the prompt records whether the daemon or only the storage asked for it', async () => {
  writeCallIntent({ bot_id: 'b1', call_id: 'c1', muted: false, ending: false })
  const h = await setup()
  fail.set = true
  await h.reload()
  assert.equal(h.state().holdPrompt, true)
  assert.equal(h.state().holdAway, false)
  h.status = { ...HELD, heldSeconds: 61, confirmationRequired: true }
  h.mod.recheckVoiceCall()
  await flush()
  assert.equal(h.state().holdAway, true)
  h.mod.hangupVoiceCall()
  await flush()
  assert.equal(h.state().holdAway, false)
})

test('a mute adopted from the daemon is released when the daemon unmutes', async () => {
  const h = await setup()
  await h.establish()
  await h.drop()
  await h.attach(true)
  h.frame()
  assert.equal(h.socket().frames, 0)
  h.socket().state(false)
  h.frame()
  assert.equal(h.socket().frames, 1)
  h.socket().state(true)
  h.frame()
  assert.equal(h.socket().frames, 1, 'and follows it back')
  assert.deepEqual(h.socket().mutes(), [])
})

test('a mute the user set after adopting is not released by a daemon state', async () => {
  const h = await setup()
  await h.establish()
  await h.drop()
  await h.attach(false)
  h.mod.toggleVoiceCallMute()
  h.socket().state(false)
  h.frame()
  h.socket().state(true)
  h.socket().state(false)
  h.frame()
  assert.equal(h.socket().frames, 0)
})
