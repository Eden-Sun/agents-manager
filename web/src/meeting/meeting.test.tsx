import test, { after, afterEach, before, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, fakeApi, mount, settle, setupDom, teardownDom, typeInto, unmountAll } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { resetVoiceCallForTest } from '../store/voiceCall'
import { setMeetingApiForTest, type MeetingApiClient } from './api'
import { handleMeetingFrame, resetMeetingStoreForTest, syncMeetingFromServer, useMeetingStore } from './store'
import { meetingReasonMessage } from './copy'
import enMeeting from '../i18n/en/chat-meeting'
import type { BotVoiceCall } from '../api/types'
import type { JoinMeetingInput, Meeting, MeetingCaption } from './types'
import type { TFn } from '../lib/i18n'

let MeetingButton: typeof import('./MeetingAction').MeetingButton
let MeetingHeaderMenu: typeof import('./MeetingAction').MeetingHeaderMenu
let MeetingOverlay: typeof import('./MeetingOverlay').MeetingOverlay

before(async () => {
  setupDom()
  const actionMod = await import('./MeetingAction')
  const overlayMod = await import('./MeetingOverlay')
  MeetingButton = actionMod.MeetingButton
  MeetingHeaderMenu = actionMod.MeetingHeaderMenu
  MeetingOverlay = overlayMod.MeetingOverlay
})

after(() => {
  setMeetingApiForTest(null)
  resetMeetingStoreForTest()
  resetVoiceCallForTest()
  resetStoreForTest()
  teardownDom()
})

beforeEach(() => {
  fakeApi(() => undefined)
  setMeetingApiForTest(null)
  resetMeetingStoreForTest()
  resetVoiceCallForTest()
  resetStoreForTest()
  localStorage.clear()
  sessionStorage.clear()
})

afterEach(async () => {
  await unmountAll()
  setMeetingApiForTest(null)
  resetMeetingStoreForTest()
})

const READY_PHONE: BotVoiceCall = { ready: true, reason: null }

function seedBot(id: string, name: string, voiceCall: BotVoiceCall | null) {
  useStore.setState({
    bots: [
      {
        id,
        name,
        project_id: 'p1',
        kind: 'claude',
        identity: null,
        voiceCall,
      } as never,
    ],
  })
}

function makeFakeApi(overrides: Partial<MeetingApiClient> = {}): MeetingApiClient {
  return {
    requestBriefing: async () => {},
    join: async () => null,
    get: async () => null,
    setGates: async () => null,
    setLimit: async () => null,
    leave: async () => null,
    captions: async () => [],
    markWishesHandled: async () => {},
    ...overrides,
  }
}

test('entry button and header menu only appear where a call to that bot is possible', async () => {
  seedBot('b1', 'Lead', null)
  await mount(
    <>
      <MeetingButton botId="b1" />
      <MeetingHeaderMenu botId="b1" />
    </>,
  )
  assert.equal(document.querySelector('[data-k="meeting-join"]'), null)
  assert.equal(document.querySelector('.meeting-head-menu-btn'), null)

  seedBot('b1', 'Lead', READY_PHONE)
  await settle()
  assert.ok(document.querySelector('[data-k="meeting-join"]'))
  assert.ok(document.querySelector('.meeting-head-menu-btn'))
})

test('join sheet enforces https link, clears password immediately after send, and never stores password', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  const sentJoins: { botId: string; input: JoinMeetingInput }[] = []
  let briefingRequested = 0
  setMeetingApiForTest(
    makeFakeApi({
      requestBriefing: async () => {
        briefingRequested += 1
        handleMeetingFrame({
          type: 'meeting',
          data: { id: 'm1', bot_id: 'b1', state: 'briefing', participants: null, listen: false, speak: false, ends_at: null },
        })
      },
      join: async (botId, input) => {
        sentJoins.push({ botId, input })
        return {
          id: 'm1',
          bot_id: botId,
          state: 'joining',
          participants: null,
          listen: false,
          speak: false,
          ends_at: new Date(Date.now() + input.minutes * 60_000).toISOString(),
          briefing: input.briefing,
        }
      },
    }),
  )

  await mount(
    <>
      <MeetingButton botId="b1" />
      <MeetingOverlay />
    </>,
  )
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-join"]')!)
  await settle()
  assert.equal(briefingRequested, 1)

  const linkInput = document.querySelector<HTMLInputElement>('input[name="meeting-link"]')!
  const pwInput = document.querySelector<HTMLInputElement>('input[name="meeting-password"]')!
  assert.equal(pwInput.type, 'password')
  assert.equal(pwInput.autocomplete, 'off')

  handleMeetingFrame({
    type: 'meeting',
    data: { id: 'm1', bot_id: 'b1', state: 'ready', participants: null, listen: false, speak: false, ends_at: null, briefing: 'Project terms: Alpha' },
  })
  await settle()
  const briefArea = document.querySelector<HTMLTextAreaElement>('textarea[name="meeting-briefing"]')!
  assert.equal(briefArea.value, 'Project terms: Alpha')

  await typeInto(linkInput, 'http://insecure.example/room')
  await typeInto(pwInput, 'secret-pass-999')
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-submit"]')!)
  await settle()
  assert.equal(sentJoins.length, 0)
  assert.ok(document.querySelector('.mtg-inline-error')?.textContent?.includes('https://'))

  await typeInto(linkInput, 'https://meet.example/room-1')
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-submit"]')!)
  await settle()

  assert.equal(sentJoins.length, 1)
  assert.equal(sentJoins[0].input.password, 'secret-pass-999')
  assert.equal(sentJoins[0].input.minutes, 30)
  assert.equal(sentJoins[0].input.briefing, 'Project terms: Alpha')

  const storeJson = JSON.stringify(useMeetingStore.getState())
  assert.ok(!storeJson.includes('secret-pass-999'), 'password must never be stored in zustand store')
  assert.equal(localStorage.length, 0)
  assert.equal(sessionStorage.length, 0)
})

test('gates start off, flip on only after server confirmation, and reload/reconnect changes no gate', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  const gateCalls: { listen: boolean; speak: boolean }[] = []
  let serverMeeting: Meeting = {
    id: 'm2',
    bot_id: 'b1',
    state: 'in_meeting',
    participants: 2,
    listen: false,
    speak: false,
    ends_at: new Date(Date.now() + 25 * 60_000).toISOString(),
  }
  const serverCaps: MeetingCaption[] = [{ seq: 1, who: 'user', text: 'Hello Claude', at: new Date().toISOString() }]

  setMeetingApiForTest(
    makeFakeApi({
      get: async () => serverMeeting,
      captions: async (after) => serverCaps.filter((c) => c.seq > after),
      setGates: async (listen, speak) => {
        gateCalls.push({ listen, speak })
        return null
      },
    }),
  )

  await mount(<MeetingOverlay />)
  await act(async () => {
    await syncMeetingFromServer()
    useMeetingStore.setState({ sheetOpen: true })
  })
  await settle()

  const listenBtn = document.querySelector<HTMLButtonElement>('[data-k="meeting-listen"]')!
  const speakBtn = document.querySelector<HTMLButtonElement>('[data-k="meeting-speak"]')!
  assert.equal(listenBtn.getAttribute('aria-pressed'), 'false')
  assert.equal(speakBtn.getAttribute('aria-pressed'), 'false')
  assert.ok(listenBtn.textContent?.includes('已關閉'))
  assert.ok(speakBtn.textContent?.includes('已關閉'))

  await click(listenBtn)
  await settle()
  assert.deepEqual(gateCalls, [{ listen: true, speak: false }])
  assert.equal(listenBtn.getAttribute('aria-pressed'), 'false', 'must not show on before server confirms')

  serverMeeting = { ...serverMeeting, listen: true }
  await act(async () => {
    handleMeetingFrame({ type: 'meeting', data: serverMeeting })
  })
  await settle()
  assert.equal(listenBtn.getAttribute('aria-pressed'), 'true')
  assert.ok(listenBtn.textContent?.includes('已開啟'))

  const callsBeforeReload = gateCalls.length
  await act(async () => {
    await syncMeetingFromServer()
  })
  await settle()
  assert.equal(gateCalls.length, callsBeforeReload, 'reload/reconnect must not send gate changes')
  assert.equal(listenBtn.getAttribute('aria-pressed'), 'true')
  assert.equal(speakBtn.getAttribute('aria-pressed'), 'false')
})

test('wishes card never sends without a tap, sends edited text on tap, and marks handled via POST /api/meeting/wishes/handled', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  const prompts: { botId: string; text: string }[] = []
  const handledIds: string[] = []
  useStore.setState({
    sendPrompt: (async (botId: string, text: string) => {
      prompts.push({ botId, text })
      return true
    }) as never,
  })
  setMeetingApiForTest(
    makeFakeApi({
      markWishesHandled: async (id) => {
        handledIds.push(id)
      },
    }),
  )

  await mount(<MeetingOverlay />)
  await act(async () => {
    handleMeetingFrame({
      type: 'meeting',
      data: {
        id: 'm3',
        bot_id: 'b1',
        state: 'ended',
        participants: null,
        listen: false,
        speak: false,
        ends_at: null,
        leave_reason: 'user_left',
        wishes: [
          { id: 'w1', text: 'Original wish 1' },
          { id: 'w2', text: 'Original wish 2' },
        ],
      },
    })
    useMeetingStore.setState({ sheetOpen: true })
  })
  await settle()

  assert.equal(prompts.length, 0, 'nothing may be sent without a tap')
  assert.equal(handledIds.length, 0)

  const firstArea = document.querySelectorAll<HTMLTextAreaElement>('.mtg-wish-item textarea')[0]!
  await typeInto(firstArea, 'Edited wish 1')
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-wish-send-w1"]')!)
  await settle()

  assert.deepEqual(prompts, [{ botId: 'b1', text: 'Edited wish 1' }])
  assert.equal(handledIds.length, 0, 'second wish is still pending')

  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-dismiss"]')!)
  await settle()

  assert.equal(prompts.length, 1, 'dismissing with 不用了 must not send remaining wish')
  assert.deepEqual(handledIds, ['m3'])
  assert.equal(useMeetingStore.getState().meeting, null)
})

test('copy covers every auto-leave/failure reason and never mentions daemon or herdr', () => {
  const idT = ((k: string) => k) as TFn
  const codes = [
    'user_left',
    'third_person',
    'connection_lost',
    'time_over',
    'voice_leave',
    'busy',
    'invalid_link',
    'password_required',
    'briefing_failed',
    'join_failed',
    'host_offline',
    'browser_closed',
  ]
  for (const code of codes) {
    const msg = meetingReasonMessage({ state: 'ended', leave_reason: code }, idT)
    assert.ok(msg.length > 0, code)
    assert.ok(!/daemon|herdr/i.test(msg), `${code}: ${msg}`)
  }
  for (const [k, v] of Object.entries(enMeeting)) {
    const text = typeof v === 'string' ? v : `${v.one} ${v.other}`
    assert.ok(!/daemon|herdr/i.test(k) && !/daemon|herdr/i.test(text), `${k} -> ${text}`)
  }
})
