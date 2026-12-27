import test, { after, afterEach, before, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { act, click, fakeApi, mount, settle, setupDom, teardownDom, typeInto, unmountAll } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { ApiError } from '../api/types'
import { resetVoiceCallForTest } from '../store/voiceCall'
import { resetPostHoldClickSwallowForTest } from '../hooks/useHoldToConfirm'
import { installManualTimers } from '../testing/manualTimers'
import { setMeetingApiForTest, type MeetingApiClient } from './api'
import { resetMockMeetingSettingsForTest, setMeetingSettingsApiForTest, type MeetingSettingsChange } from './settingsApi'
import { projectLead, setMeetingEntry, syncMeetingEntry, useMeetingEntry } from './entry'
import {
  handleMeetingFrame,
  joinMeetingAction,
  openMeetingSetup,
  resetMeetingStoreForTest,
  syncMeetingFromServer,
  useMeetingStore,
} from './store'
import { meetingCodeMessage } from './copy'
import enMeeting from '../i18n/en/chat-meeting'
import type { Bot, BotVoiceCall } from '../api/types'
import type { JoinMeetingInput, Meeting, MeetingCaption, MeetingSpeakMode } from './types'
import type { TFn } from '../lib/i18n'

let MeetingButton: typeof import('./MeetingAction').MeetingButton
let MeetingSwitcherItem: typeof import('./MeetingAction').MeetingSwitcherItem
let MeetingOverlay: typeof import('./MeetingOverlay').MeetingOverlay
let MeetingSettings: typeof import('./MeetingSettings').MeetingSettings

before(async () => {
  setupDom()
  const actionMod = await import('./MeetingAction')
  const overlayMod = await import('./MeetingOverlay')
  const settingsMod = await import('./MeetingSettings')
  MeetingButton = actionMod.MeetingButton
  MeetingSwitcherItem = actionMod.MeetingSwitcherItem
  MeetingOverlay = overlayMod.MeetingOverlay
  MeetingSettings = settingsMod.MeetingSettings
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
  resetPostHoldClickSwallowForTest()
  setMeetingApiForTest(null)
  setMeetingSettingsApiForTest(null)
  resetMockMeetingSettingsForTest()
  setMeetingEntry('')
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
        managed_by: 'user',
        primary: true,
        primary_position: 1,
        voiceCall,
      } as never,
    ],
    projects: [{ id: 'p1', label: 'One', host: 'local', path: '/tmp/one' } as never],
  })
  setMeetingEntry('p1')
}

function makeFakeApi(overrides: Partial<MeetingApiClient> = {}): MeetingApiClient {
  return {
    requestBriefing: async () => {},
    join: async () => null,
    get: async () => null,
    setGates: async () => null,
    leave: async () => null,
    captions: async () => [],
    markWishesHandled: async () => null,
    ...overrides,
  }
}

test('entry button and switcher menu item only appear where a call to that bot is possible', async () => {
  seedBot('b1', 'Lead', null)
  await mount(
    <>
      <MeetingButton botId="b1" />
      <MeetingSwitcherItem botId="b1" onDone={() => {}} />
    </>,
  )
  assert.equal(document.querySelector('[data-k="meeting-join"]'), null)
  assert.equal(document.querySelector('[data-k="meeting-join-menu"]'), null)

  seedBot('b1', 'Lead', READY_PHONE)
  await settle()
  assert.ok(document.querySelector('[data-k="meeting-join"]'))
  assert.ok(document.querySelector('[data-k="meeting-join-menu"]'))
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
          data: { id: 'm1', bot_id: 'b1', state: 'briefing', participants: null, listen: false, speak: 'off', alone_until: null },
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
          speak: 'off',
          joined_at: null,
          alone_until: null,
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
  const submitBtn = document.querySelector<HTMLButtonElement>('[data-k="meeting-submit"]')!
  assert.equal(pwInput.type, 'password')
  assert.equal(pwInput.autocomplete, 'off')
  assert.equal(pwInput.required, true)
  assert.ok(pwInput.closest('label')?.textContent?.includes('會議密碼（不會儲存）'))
  assert.equal(document.querySelector('input[name="meeting-minutes"]'), null, 'no minutes field in join form')
  assert.ok(document.querySelector('.mtg-notice')?.textContent?.includes('你離開 10 分鐘後，Claude 會自動離開。'))
  assert.equal(submitBtn.disabled, true, 'join button stays disabled without password')

  handleMeetingFrame({
    type: 'meeting',
    data: { id: 'm1', bot_id: 'b1', state: 'ready', participants: null, listen: false, speak: 'off', alone_until: null, briefing: 'Project terms: Alpha' },
  })
  await settle()
  const briefArea = document.querySelector<HTMLTextAreaElement>('textarea[name="meeting-briefing"]')!
  assert.equal(briefArea.value, 'Project terms: Alpha')

  await typeInto(linkInput, 'https://meet.example/room-1')
  assert.equal(submitBtn.disabled, true, 'join button stays disabled when password is empty')
  await typeInto(pwInput, '   ')
  assert.equal(submitBtn.disabled, true, 'join button stays disabled for whitespace-only password')

  await typeInto(linkInput, 'http://insecure.example/room')
  await typeInto(pwInput, 'secret-pass-999')
  assert.equal(submitBtn.disabled, false)
  await click(submitBtn)
  await settle()
  assert.equal(sentJoins.length, 0)
  assert.ok(document.querySelector('.mtg-inline-error')?.textContent?.includes('https://'))

  await typeInto(linkInput, 'https://meet.example/room-1')
  await click(submitBtn)
  await settle()

  assert.equal(sentJoins.length, 1)
  assert.equal(sentJoins[0].input.password, 'secret-pass-999')
  assert.equal(sentJoins[0].input.briefing, 'Project terms: Alpha')

  const storeJson = JSON.stringify(useMeetingStore.getState())
  assert.ok(!storeJson.includes('secret-pass-999'), 'password must never be stored in zustand store')
  assert.equal(localStorage.length, 0)
  assert.equal(sessionStorage.length, 0)
})

test('gates start off, flip on only after server confirmation, speak supports 3-way off/called/free with name and unheard captions, and reload/reconnect changes no gate', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  const gateCalls: { listen: boolean; speak: MeetingSpeakMode }[] = []
  let serverMeeting: Meeting = {
    id: 'm2',
    bot_id: 'b1',
    state: 'in_meeting',
    participants: 2,
    listen: false,
    speak: 'off',
    name: '弱雞',
    joined_at: new Date(Date.now() - 125_000).toISOString(),
    alone_until: null,
  }
  const serverCaps: MeetingCaption[] = [
    { seq: 1, who: 'user', text: 'Hello Claude', at: new Date().toISOString() },
    { seq: 2, who: 'claude', text: 'Muted reply', at: new Date().toISOString(), unheard: true },
  ]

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

  const leaveBtn = document.querySelector<HTMLButtonElement>('[data-k="meeting-leave"]')!
  const minBtn = document.querySelector<HTMLButtonElement>('[data-k="meeting-minimize"]')!
  const listenBtn = document.querySelector<HTMLButtonElement>('[data-k="meeting-listen"]')!
  const speakBtn = document.querySelector<HTMLButtonElement>('[data-k="meeting-speak"]')!
  assert.ok(leaveBtn && minBtn && listenBtn && speakBtn, 'all 4 bottom buttons must render')
  assert.equal(document.querySelector('.vc-head button'), null, 'in-meeting header has only the bot name')
  const noActionNote = document.querySelector('[data-k="meeting-no-action-note"]')
  assert.ok(noActionNote?.textContent?.includes('會議中 Claude 不會動手做事；交代的事會列在會後清單'))
  assert.ok(document.querySelector('.call-line.unheard')?.textContent?.includes('沒有說出來'))
  assert.equal(listenBtn.getAttribute('aria-pressed'), 'false')
  assert.equal(speakBtn.getAttribute('aria-pressed'), 'false')
  assert.ok(listenBtn.textContent?.includes('已關閉'))
  assert.ok(speakBtn.textContent?.includes('不發言'))

  await click(listenBtn)
  await settle()
  assert.deepEqual(gateCalls, [{ listen: true, speak: 'off' }])
  assert.equal(listenBtn.getAttribute('aria-pressed'), 'false', 'must not show on before server confirms')

  serverMeeting = { ...serverMeeting, listen: true }
  await act(async () => {
    handleMeetingFrame({ type: 'meeting', data: serverMeeting })
  })
  await settle()
  assert.equal(listenBtn.getAttribute('aria-pressed'), 'true')
  assert.ok(listenBtn.textContent?.includes('已開啟'))

  await click(speakBtn)
  await settle()
  assert.deepEqual(gateCalls[1], { listen: true, speak: 'called' }, 'one tap from off goes to called')
  assert.ok(document.querySelector('[data-k="meeting-speak-choices"]'), 'opens 3-way choices')

  serverMeeting = { ...serverMeeting, speak: 'called' }
  await act(async () => {
    handleMeetingFrame({ type: 'meeting', data: serverMeeting })
  })
  await settle()
  assert.ok(speakBtn.textContent?.includes('叫「弱雞」才說'))
  assert.ok(noActionNote?.textContent?.includes('叫「弱雞」它才會說話'))

  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-speak-opt-free"]')!)
  await settle()
  assert.deepEqual(gateCalls[2], { listen: true, speak: 'free' }, 'one more tap reaches free')
  serverMeeting = { ...serverMeeting, speak: 'free' }
  await act(async () => {
    handleMeetingFrame({ type: 'meeting', data: serverMeeting })
  })
  await settle()
  assert.ok(speakBtn.textContent?.includes('自由發言'))

  const callsBeforeReload = gateCalls.length
  await act(async () => {
    await syncMeetingFromServer()
  })
  await settle()
  assert.equal(gateCalls.length, callsBeforeReload, 'reload/reconnect must not send gate changes')
  assert.equal(listenBtn.getAttribute('aria-pressed'), 'true')
  assert.equal(speakBtn.getAttribute('aria-pressed'), 'true')
})

test('wishes card never sends without a tap, hands over with composer options, marks per-wish index, supports 稍後再處理/Escape, 2-tap discard-all, and shows 都處理完了', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  const prompts: { botId: string; text: string; startIfStopped: boolean; queueIfBusy: boolean }[] = []
  const handledCalls: { id: string; index?: number }[] = []
  let failSend = false
  useStore.setState({
    sendPrompt: (async (botId: string, text: string, _att?: unknown, _now?: boolean, startIfStopped?: boolean, _draft?: unknown, queueIfBusy?: boolean) => {
      if (failSend) return false
      prompts.push({ botId, text, startIfStopped: Boolean(startIfStopped), queueIfBusy: Boolean(queueIfBusy) })
      return true
    }) as never,
  })
  setMeetingApiForTest(
    makeFakeApi({
      markWishesHandled: async (id, index) => {
        handledCalls.push({ id, index })
        return null
      },
    }),
  )

  await mount(
    <>
      <MeetingSwitcherItem botId="b1" onDone={() => {}} />
      <MeetingOverlay />
    </>,
  )
  await act(async () => {
    handleMeetingFrame({
      type: 'meeting',
      data: {
        id: 'm3',
        bot_id: 'b1',
        state: 'ended',
        participants: null,
        listen: false,
        speak: 'off',
        alone_until: null,
        end_reason: 'user_left',
        wishes: ['Original wish 1', 'Original wish 2'],
        wishes_handled: [],
      },
    })
    useMeetingStore.setState({ sheetOpen: true })
  })
  await settle()

  assert.equal(prompts.length, 0, 'nothing may be sent without a tap')
  assert.equal(handledCalls.length, 0)
  assert.ok(document.querySelector('[data-k="meeting-join-menu"]')?.textContent?.includes('會後待辦（2）'))

  const firstArea = document.querySelectorAll<HTMLTextAreaElement>('.mtg-wish-item textarea')[0]!
  await typeInto(firstArea, 'Edited wish 1')
  failSend = true
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-wish-send-wish-1"]')!)
  await settle()
  assert.equal(firstArea.value, 'Edited wish 1', 'failed handover must keep edited text')
  assert.ok(document.querySelector('[data-k="meeting-wish-error-wish-1"]'), 'failed handover shows error at that row')

  failSend = false
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-wish-send-wish-1"]')!)
  await settle()

  assert.deepEqual(prompts, [{ botId: 'b1', text: 'Edited wish 1', startIfStopped: true, queueIfBusy: true }])
  assert.deepEqual(handledCalls, [{ id: 'm3', index: 0 }])
  assert.ok(document.querySelector('[data-k="meeting-join-menu"]')?.textContent?.includes('會後待辦（1）'))

  await act(async () => {
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
  })
  await settle()
  assert.equal(useMeetingStore.getState().sheetOpen, false, 'Escape closes sheet and keeps open wishes')
  assert.ok(document.querySelector('[data-k="meeting-wishes-bar"]')?.textContent?.includes('會後待辦 1 項'))

  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-wishes-bar"] button')!)
  await settle()
  assert.equal(useMeetingStore.getState().sheetOpen, true)

  const discardAllBtn = document.querySelector<HTMLButtonElement>('[data-k="meeting-dismiss-all"]')!
  assert.equal(discardAllBtn.textContent, '全部不用了')
  await click(discardAllBtn)
  await settle()
  assert.equal(handledCalls.length, 1, 'first tap only asks for confirmation')
  assert.equal(discardAllBtn.textContent, '確定全部不用了')

  await click(discardAllBtn)
  await settle()
  assert.equal(prompts.length, 1, 'discard all must not send remaining wish')
  assert.deepEqual(handledCalls, [{ id: 'm3', index: 0 }, { id: 'm3', index: undefined }])
  assert.ok(document.querySelector('[data-k="meeting-wishes-done"]')?.textContent?.includes('都處理完了'))

  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-close-done"]')!)
  await settle()
  assert.equal(useMeetingStore.getState().meeting, null)
})

test('meeting_wishes_open leads user to the open wishes card and minimised bar uses round icon buttons', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  const pendingWishesMeeting: Meeting = {
    id: 'm-prev',
    bot_id: 'b1',
    state: 'ended',
    participants: null,
    listen: false,
    speak: 'off',
    joined_at: null,
    alone_until: null,
    end_reason: 'other_joined',
    wishes: [{ id: 'wish-1', index: 0, text: 'Follow up with docs' }],
  }
  setMeetingApiForTest(
    makeFakeApi({
      requestBriefing: async () => {
        throw new ApiError(409, { code: 'meeting_wishes_open', message: 'raw server text' } as never, '409')
      },
      get: async () => pendingWishesMeeting,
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

  const errBox = document.querySelector('.mtg-inline-error')
  assert.ok(errBox?.textContent?.includes('待辦建議'), 'shows our own text by code, not raw server message')
  assert.ok(!errBox?.textContent?.includes('raw server text'))

  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-open-wishes"]')!)
  await settle()
  assert.ok(document.querySelector('.mtg-wishes'), 'clicking the action leads directly to the open wishes card')

  await act(async () => {
    handleMeetingFrame({
      type: 'meeting',
      data: {
        id: 'm-live',
        bot_id: 'b1',
        state: 'in_meeting',
        participants: 2,
        listen: true,
        speak: 'off',
        alone_until: null,
      },
    })
    useMeetingStore.setState({ sheetOpen: false })
  })
  await settle()

  const bar = document.querySelector<HTMLElement>('[data-k="meeting-bar"]')!
  const leaveBtn = bar.querySelector<HTMLButtonElement>('[data-k="meeting-bar-leave"]')!
  const listenBtn = bar.querySelector<HTMLButtonElement>('[data-k="meeting-bar-listen"]')!
  const speakBtn = bar.querySelector<HTMLButtonElement>('[data-k="meeting-bar-speak"]')!
  assert.equal(bar.firstElementChild, leaveBtn, 'leave round icon must be at the left')
  assert.equal(leaveBtn.getAttribute('aria-label'), '離開會議（按住 1 秒）')
  assert.equal(leaveBtn.title, '離開會議（按住 1 秒）')
  assert.equal(listenBtn.getAttribute('aria-pressed'), 'true')
  assert.equal(listenBtn.getAttribute('aria-label'), '聽取會議：已開啟')
  assert.equal(speakBtn.getAttribute('aria-pressed'), 'false')
  assert.equal(speakBtn.getAttribute('aria-label'), '發言：不發言')
})

test('leave requires 1s hold on both sheet and minimised bar, and swallows the lift click over the ended card', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  let leaveCalls = 0
  let handledCalls = 0
  const endedMeeting: Meeting = {
    id: 'm-hold',
    bot_id: 'b1',
    state: 'ended',
    participants: null,
    listen: false,
    speak: 'off',
    joined_at: null,
    alone_until: null,
    end_reason: 'left_by_user',
    wishes: [{ id: 'wish-1', index: 0, text: 'Keep this wish' }],
  }
  setMeetingApiForTest(
    makeFakeApi({
      leave: async () => {
        leaveCalls += 1
        return endedMeeting
      },
      markWishesHandled: async () => {
        handledCalls += 1
        return null
      },
    }),
  )

  await mount(<MeetingOverlay />)
  await act(async () => {
    handleMeetingFrame({
      type: 'meeting',
      data: {
        id: 'm-hold',
        bot_id: 'b1',
        state: 'in_meeting',
        participants: 2,
        listen: false,
        speak: 'off',
        alone_until: null,
      },
    })
    useMeetingStore.setState({ sheetOpen: false })
  })
  await settle()

  const ptr = (type: string, pointerId = 11) =>
    new PointerEvent(type, { bubbles: true, clientX: 20, clientY: 20, pointerType: 'touch', button: 0, pointerId })

  const timers = installManualTimers()
  try {
    const barLeave = document.querySelector<HTMLButtonElement>('[data-k="meeting-bar-leave"]')!
    await act(async () => {
      barLeave.dispatchEvent(ptr('pointerdown', 11))
      await timers.clock.advance(400)
      barLeave.dispatchEvent(ptr('pointerup', 11))
    })
    assert.equal(leaveCalls, 0, 'short tap on minimised bar must not leave')
    assert.ok(barLeave.textContent?.includes('按住才會離開'))

    await act(async () => {
      useMeetingStore.setState({ sheetOpen: true })
    })
    const sheetLeave = document.querySelector<HTMLButtonElement>('[data-k="meeting-leave"]')!
    assert.equal(sheetLeave.getAttribute('aria-label'), '離開會議（按住 1 秒）')
    await act(async () => {
      sheetLeave.dispatchEvent(ptr('pointerdown', 12))
      await timers.clock.advance(400)
      sheetLeave.dispatchEvent(ptr('pointerup', 12))
    })
    assert.equal(leaveCalls, 0, 'short tap on sheet leave must not leave')
    assert.ok(sheetLeave.textContent?.includes('按住才會離開'))

    await act(async () => {
      sheetLeave.dispatchEvent(ptr('pointerdown', 13))
      await timers.clock.advance(1000)
      await new Promise<void>((r) => setImmediate(r))
    })
    assert.equal(leaveCalls, 1, 'holding 1s leaves the meeting')
    const laterBtn = document.querySelector<HTMLButtonElement>('[data-k="meeting-later"]')!
    assert.ok(laterBtn, 'ended wishes card appeared under the finger')

    await act(async () => {
      laterBtn.dispatchEvent(ptr('pointerup', 13))
      laterBtn.dispatchEvent(new MouseEvent('click', { bubbles: true, detail: 1 }))
      await new Promise<void>((r) => setImmediate(r))
    })
    assert.equal(handledCalls, 0, 'lift click over 稍後再處理 must be swallowed')
    assert.equal(useMeetingStore.getState().sheetOpen, true, 'sheet must remain open after swallowed lift click')
  } finally {
    timers.restore()
  }
})

test('failed meeting with wishes shows 會議中斷 title, keeps card on handled error, and dismisses per-wish', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  const handledCalls: { id: string; index?: number }[] = []
  let failHandled = true
  setMeetingApiForTest(
    makeFakeApi({
      markWishesHandled: async (id, index) => {
        if (failHandled) throw new ApiError(500, { code: 'unknown_err', message: 'server custom message' } as never, '500')
        handledCalls.push({ id, index })
        return null
      },
    }),
  )

  await mount(<MeetingOverlay />)
  await act(async () => {
    handleMeetingFrame({
      type: 'meeting',
      data: {
        id: 'm-fail-wish',
        bot_id: 'b1',
        state: 'failed',
        participants: null,
        listen: false,
        speak: 'off',
        alone_until: null,
        error: { code: 'connection_lost', message: '' },
        wishes: ['Save notes after reconnect'],
        wishes_handled: [],
      },
    })
    useMeetingStore.setState({ sheetOpen: true })
  })
  await settle()

  assert.equal(document.querySelector('[data-k="meeting-ended-title"]')?.textContent, '會議中斷')
  assert.ok(document.querySelector('.mtg-wishes'), 'failed meeting with wishes must render wishes card')
  assert.equal(document.querySelector('[data-k="meeting-retry"]'), null, 'retry hidden while wishes are open')

  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-wish-dismiss-wish-1"]')!)
  await settle()
  assert.ok(document.querySelector('[data-k="meeting-wishes-error"]')?.textContent?.includes('server custom message'))
  assert.ok(document.querySelector('.mtg-wishes'), 'failed handled keeps card open')

  failHandled = false
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-wish-dismiss-wish-1"]')!)
  await settle()
  assert.deepEqual(handledCalls, [{ id: 'm-fail-wish', index: 0 }])
  assert.ok(document.querySelector('[data-k="meeting-wishes-done"]')?.textContent?.includes('都處理完了'))
})

test('briefing loading/failed stays on form, keeps typed password/fields, allows retry, and keeps password on refused join', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  let briefingCalls = 0
  setMeetingApiForTest(
    makeFakeApi({
      requestBriefing: async () => {
        briefingCalls += 1
        handleMeetingFrame({
          type: 'meeting',
          data: { id: 'm-br', bot_id: 'b1', state: 'briefing', participants: null, listen: false, speak: 'off', alone_until: null },
        })
      },
      join: async () => {
        throw new ApiError(409, { code: 'meeting_busy', message: '' } as never, '409')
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

  const linkInput = document.querySelector<HTMLInputElement>('input[name="meeting-link"]')!
  const pwInput = document.querySelector<HTMLInputElement>('input[name="meeting-password"]')!
  const submitBtn = document.querySelector<HTMLButtonElement>('[data-k="meeting-submit"]')!
  assert.equal(submitBtn.disabled, true, 'join disabled while briefing is loading')
  assert.ok(document.querySelector('[data-k="meeting-join-hint"]')?.textContent?.includes('簡報'))

  await typeInto(linkInput, 'https://meet.example/room')
  await typeInto(pwInput, 'keep-my-pw')

  await act(async () => {
    handleMeetingFrame({
      type: 'meeting',
      data: {
        id: 'm-br',
        bot_id: 'b1',
        state: 'failed',
        participants: null,
        listen: false,
        speak: 'off',
        alone_until: null,
        error: { code: 'briefing_failed', message: '' },
      },
    })
  })
  await settle()

  assert.ok(document.querySelector('[data-k="meeting-briefing-error"]'), 'briefing failed stays on form and shows error')
  assert.equal(linkInput.value, 'https://meet.example/room', 'typed link preserved')
  assert.equal(pwInput.value, 'keep-my-pw', 'typed password preserved')
  assert.equal(submitBtn.disabled, true, 'empty briefing keeps join disabled')

  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-retry-briefing"]')!)
  await settle()
  assert.equal(briefingCalls, 2)

  await act(async () => {
    handleMeetingFrame({
      type: 'meeting',
      data: { id: 'm-br', bot_id: 'b1', state: 'ready', participants: null, listen: false, speak: 'off', alone_until: null, briefing: 'Manual brief' },
    })
  })
  await settle()
  assert.equal(submitBtn.disabled, false)

  await click(submitBtn)
  await settle()
  assert.equal(pwInput.value, 'keep-my-pw', 'password must stay in form after non-password refusal')
})

test('retry after failure and joining again after ended without wishes open the join form', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  let briefingCalls = 0
  setMeetingApiForTest(
    makeFakeApi({
      requestBriefing: async () => {
        briefingCalls += 1
      },
    }),
  )

  await mount(<MeetingOverlay />)
  await act(async () => {
    handleMeetingFrame({
      type: 'meeting',
      data: {
        id: 'm-failed',
        bot_id: 'b1',
        state: 'failed',
        participants: null,
        listen: false,
        speak: 'off',
        alone_until: null,
        error: { code: 'refused', message: '' },
      },
    })
    useMeetingStore.setState({ sheetOpen: true })
  })
  await settle()

  const retryBtn = document.querySelector<HTMLButtonElement>('[data-k="meeting-retry"]')!
  assert.ok(retryBtn)
  await click(retryBtn)
  await settle()

  assert.equal(briefingCalls, 1)
  assert.ok(document.querySelector('input[name="meeting-link"]'), 'retry must open join form')

  await act(async () => {
    handleMeetingFrame({
      type: 'meeting',
      data: {
        id: 'm-ended-clean',
        bot_id: 'b1',
        state: 'ended',
        participants: null,
        listen: false,
        speak: 'off',
        alone_until: null,
        end_reason: 'left_by_user',
      },
    })
    useMeetingStore.setState({ sheetOpen: false })
  })
  await settle()

  await act(async () => {
    openMeetingSetup('b1', 'Lead')
  })
  await settle()

  assert.equal(briefingCalls, 2)
  assert.ok(document.querySelector('input[name="meeting-link"]'), 're-joining after ended without wishes must open join form')
})

test('elapsed clock, alone countdown with disabled gates and bar text, gate error at status, Escape, and reload sync', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  const gateCalls: { listen: boolean; speak: MeetingSpeakMode }[] = []
  let failNextGate = false
  const serverMeeting: Meeting = {
    id: 'm-live-reload',
    bot_id: 'b1',
    state: 'in_meeting',
    participants: 2,
    listen: true,
    speak: 'off',
    joined_at: new Date(Date.now() - 125_000).toISOString(),
    alone_until: null,
  }
  const serverCaps: MeetingCaption[] = [
    { seq: 1, who: 'user', text: 'First caption before reload', at: new Date().toISOString() },
    { seq: 2, who: 'claude', text: 'Second caption before reload', at: new Date().toISOString() },
  ]
  setMeetingApiForTest(
    makeFakeApi({
      join: async () => serverMeeting,
      get: async () => serverMeeting,
      captions: async (after) => serverCaps.filter((c) => c.seq > after),
      setGates: async (listen, speak) => {
        gateCalls.push({ listen, speak })
        if (failNextGate) throw new ApiError(409, { error: 'meeting_state' } as never, '409')
        return serverMeeting
      },
    }),
  )

  await mount(<MeetingOverlay />)
  await act(async () => {
    await joinMeetingAction('b1', { link: 'https://meet.example/r', password: 'pw', briefing: 'Brief' })
  })
  await settle()

  assert.ok(document.querySelector('[data-k="meeting-elapsed"]')?.textContent?.startsWith('02:0'))
  assert.equal(document.querySelector('[data-k="meeting-limit-select"]'), null, 'no limit select')

  const aloneUntil = new Date(Date.now() + (9 * 60 + 41) * 1000).toISOString()
  await act(async () => {
    handleMeetingFrame({
      type: 'meeting',
      data: { ...serverMeeting, participants: 1, listen: false, speak: 'off', alone_until: aloneUntil },
    })
  })
  await settle()

  const aloneBanner = document.querySelector('[data-k="meeting-alone-banner"]')
  assert.ok(aloneBanner?.textContent?.includes('你已離開，Claude 會在'))
  assert.ok(aloneBanner?.textContent?.includes('你回來後要重新打開聽取與發言'))
  assert.equal(document.querySelector<HTMLButtonElement>('[data-k="meeting-listen"]')?.disabled, true)
  assert.equal(document.querySelector<HTMLButtonElement>('[data-k="meeting-speak"]')?.disabled, true)
  assert.equal(document.querySelector<HTMLButtonElement>('[data-k="meeting-leave"]')?.disabled, false)
  assert.ok(document.querySelector('[data-k="meeting-bar-state"]')?.textContent?.includes('只剩 Claude ·'))
  assert.equal(document.querySelector<HTMLButtonElement>('[data-k="meeting-bar-listen"]')?.disabled, true)
  assert.equal(document.querySelector<HTMLButtonElement>('[data-k="meeting-bar-speak"]')?.disabled, true)

  await act(async () => {
    handleMeetingFrame({
      type: 'meeting',
      data: { ...serverMeeting, participants: 2, listen: false, speak: 'off', alone_until: null },
    })
  })
  await settle()
  assert.equal(document.querySelector('[data-k="meeting-alone-banner"]'), null)
  assert.equal(document.querySelector<HTMLButtonElement>('[data-k="meeting-listen"]')?.disabled, false)
  assert.equal(document.querySelector<HTMLButtonElement>('[data-k="meeting-listen"]')?.getAttribute('aria-pressed'), 'false')
  assert.equal(document.querySelector<HTMLButtonElement>('[data-k="meeting-speak"]')?.getAttribute('aria-pressed'), 'false')

  await act(async () => {
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
  })
  await settle()
  assert.equal(useMeetingStore.getState().sheetOpen, false, 'Escape minimises live meeting sheet')
  await act(async () => {
    useMeetingStore.setState({ sheetOpen: true })
  })
  await settle()

  failNextGate = true
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-listen"]')!)
  await settle()
  assert.ok(document.querySelector('[data-k="meeting-status-error"]')?.textContent?.includes('會議狀態已變更'))

  const gateCountBeforeReload = gateCalls.length
  await act(async () => {
    resetMeetingStoreForTest()
    await syncMeetingFromServer()
    useMeetingStore.setState({ sheetOpen: true })
  })
  await settle()

  assert.equal(gateCalls.length, gateCountBeforeReload, 'reload must not send gate updates')
  assert.equal(document.querySelector<HTMLButtonElement>('[data-k="meeting-listen"]')?.getAttribute('aria-pressed'), 'true')
  assert.equal(document.querySelector<HTMLButtonElement>('[data-k="meeting-speak"]')?.getAttribute('aria-pressed'), 'false')
  assert.ok(document.body.textContent?.includes('First caption before reload'))
  assert.ok(document.body.textContent?.includes('Second caption before reload'))
  assert.ok(document.querySelector('[data-k="meeting-elapsed"]')?.textContent?.startsWith('02:0'), 'elapsed time after reload comes from server joined_at')
})

test('retry after refused join preserves link and edited briefing without new briefing request, and clears password', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  let briefingCalls = 0
  setMeetingApiForTest(
    makeFakeApi({
      requestBriefing: async () => {
        briefingCalls += 1
      },
      join: async (botId, input) => ({
        id: 'm-refused',
        bot_id: botId,
        state: 'joining',
        participants: null,
        listen: false,
        speak: 'off',
        joined_at: null,
        alone_until: null,
        briefing: input.briefing,
      }),
    }),
  )

  await mount(<MeetingOverlay />)
  await act(async () => {
    await joinMeetingAction('b1', { link: 'https://meet.example/keep', password: 'wrong', briefing: 'My edited briefing' })
    handleMeetingFrame({
      type: 'meeting',
      data: {
        id: 'm-refused',
        bot_id: 'b1',
        state: 'failed',
        participants: null,
        listen: false,
        speak: 'off',
        alone_until: null,
        error: { code: 'refused', message: '' },
      },
    })
  })
  await settle()

  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-retry"]')!)
  await settle()

  assert.equal(briefingCalls, 0, 'must not request a new briefing when edited briefing is already kept')
  assert.equal(document.querySelector<HTMLInputElement>('input[name="meeting-link"]')?.value, 'https://meet.example/keep')
  assert.equal(document.querySelector<HTMLTextAreaElement>('textarea[name="meeting-briefing"]')?.value, 'My edited briefing')
  const pwAfterRetry = document.querySelector<HTMLInputElement>('input[name="meeting-password"]')!
  assert.equal(pwAfterRetry.value, '')
  assert.equal(document.activeElement, pwAfterRetry, 'focus moves to the empty password field after retry')
})

test('return notice, listen-off hint while speaking, direct called->free switch, 3-participant lock, and MeetingSettings', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  const gateCalls: { listen: boolean; speak: MeetingSpeakMode }[] = []
  setMeetingApiForTest(
    makeFakeApi({
      setGates: async (listen, speak) => {
        gateCalls.push({ listen, speak })
        return null
      },
    }),
  )

  await mount(<MeetingOverlay />)
  const aloneUntil = new Date(Date.now() + 9 * 60_000).toISOString()
  const baseMeeting: Meeting = {
    id: 'm-polish',
    bot_id: 'b1',
    state: 'in_meeting',
    participants: 1,
    listen: false,
    speak: 'off',
    name: '弱雞',
    met: false,
    joined_at: new Date(Date.now() - 60_000).toISOString(),
    alone_until: aloneUntil,
  }
  await act(async () => {
    handleMeetingFrame({ type: 'meeting', data: baseMeeting })
    useMeetingStore.setState({ sheetOpen: true })
  })
  await settle()

  assert.ok(document.querySelector('[data-k="meeting-alone-banner"]')?.textContent?.includes('會議裡還沒有人，Claude 會再等'))
  assert.ok(document.querySelector('[data-k="meeting-alone-banner"]')?.textContent?.includes('你進來後要打開聽取與發言'))
  assert.ok(document.querySelector('[data-k="meeting-bar-state"]')?.textContent?.includes('等你加入 ·'))

  await act(async () => {
    handleMeetingFrame({ type: 'meeting', data: { ...baseMeeting, met: true, participants: 2, alone_until: null } })
  })
  await settle()
  assert.equal(document.querySelector('[data-k="meeting-returned-notice"]'), null, 'first join must not show returned notice')

  await act(async () => {
    handleMeetingFrame({ type: 'meeting', data: { ...baseMeeting, met: true, participants: 1, alone_until: aloneUntil } })
  })
  await settle()
  assert.ok(document.querySelector('[data-k="meeting-alone-banner"]')?.textContent?.includes('你已離開，Claude 會在'))
  assert.ok(document.querySelector('[data-k="meeting-bar-state"]')?.textContent?.includes('只剩 Claude ·'))

  await act(async () => {
    handleMeetingFrame({ type: 'meeting', data: { ...baseMeeting, met: true, participants: 2, alone_until: null } })
  })
  await settle()
  assert.equal(document.querySelector('[data-k="meeting-returned-notice"]')?.textContent, '你回來了，聽取與發言是關的')
  assert.equal(meetingCodeMessage('nobody_came', ((k: string) => k) as TFn, false), '10 分鐘內沒有人加入，Claude 已離開。')

  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-speak"]')!)
  await settle()
  assert.deepEqual(gateCalls[0], { listen: false, speak: 'called' })
  await act(async () => {
    handleMeetingFrame({ type: 'meeting', data: { ...baseMeeting, participants: 2, alone_until: null, speak: 'called' } })
  })
  await settle()
  assert.equal(document.querySelector('[data-k="meeting-returned-notice"]'), null, 'return notice clears once a gate opens')
  assert.equal(document.querySelector('[data-k="meeting-listen-hint"]')?.textContent, '先打開聽取，它才聽得到')
  assert.ok(document.querySelector('[data-k="meeting-speak-choices"]'), '3-choice row stays visible while speaking is on')

  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-speak-opt-free"]')!)
  await settle()
  assert.deepEqual(gateCalls[1], { listen: false, speak: 'free' }, 'can switch called -> free directly without going through off')

  await act(async () => {
    handleMeetingFrame({ type: 'meeting', data: { ...baseMeeting, participants: 3, alone_until: null, listen: false, speak: 'off' } })
  })
  await settle()
  assert.equal(document.querySelector<HTMLButtonElement>('[data-k="meeting-listen"]')?.disabled, true, '3 participants locks listen')
  assert.equal(document.querySelector<HTMLButtonElement>('[data-k="meeting-speak"]')?.disabled, true, '3 participants locks speak')
  assert.equal(document.querySelector<HTMLButtonElement>('[data-k="meeting-bar-listen"]')?.disabled, true)
  assert.equal(document.querySelector<HTMLButtonElement>('[data-k="meeting-bar-speak"]')?.disabled, true)

  await unmountAll()
  const savedChanges: MeetingSettingsChange[] = []
  setMeetingSettingsApiForTest({
    get: async () => ({ name: '弱雞', project: '' }),
    save: async (change) => {
      savedChanges.push(change)
      return { ok: true, settings: { name: '弱雞', project: '', ...change } }
    },
  })
  await mount(<MeetingSettings />)
  await settle()
  const input = document.querySelector<HTMLInputElement>('[data-testid="meeting-name-input"]')!
  const saveBtn = document.querySelector<HTMLButtonElement>('[data-testid="meeting-name-save"]')!
  assert.equal(input.value, '弱雞')
  assert.equal(saveBtn.disabled, true)
  assert.ok(document.body.textContent?.includes('改了從下一場會議開始生效'))

  await typeInto(input, '   ')
  assert.equal(saveBtn.disabled, true, 'blank name cannot be saved')
  await typeInto(input, '  小助手  ')
  assert.equal(saveBtn.disabled, false)
  await click(saveBtn)
  await settle()
  assert.deepEqual(savedChanges, [{ name: '小助手' }])
})

test('send succeeds but mark fails with meeting_cleanup shows 無法儲存 and retry save without resending; reloaded handled wish reads 已處理', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  let promptCalls = 0
  let markCalls = 0
  let failMark = true
  useStore.setState({
    sendPrompt: (async () => {
      promptCalls += 1
      return true
    }) as never,
  })
  setMeetingApiForTest(
    makeFakeApi({
      markWishesHandled: async () => {
        markCalls += 1
        if (failMark) throw new ApiError(409, { error: 'meeting_cleanup' } as never, '409')
        return null
      },
    }),
  )

  await mount(<MeetingOverlay />)
  await act(async () => {
    handleMeetingFrame({
      type: 'meeting',
      data: {
        id: 'm-mark-fail',
        bot_id: 'b1',
        state: 'ended',
        participants: null,
        listen: false,
        speak: 'off',
        alone_until: null,
        end_reason: 'left_by_user',
        wishes: ['Already handled before reload', 'Send now'],
        wishes_handled: [0],
      },
    })
    useMeetingStore.setState({ sheetOpen: true })
  })
  await settle()

  assert.ok(document.querySelector('[data-k="meeting-wish-row-wish-1"]')?.textContent?.includes('已處理'))

  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-wish-send-wish-2"]')!)
  await settle()
  assert.equal(promptCalls, 1)
  assert.equal(markCalls, 1)
  assert.equal(document.querySelector('[data-k="meeting-wishes-error"]')?.textContent, '無法儲存，請再試一次')

  const retrySaveBtn = document.querySelector<HTMLButtonElement>('[data-k="meeting-wish-retry-mark-wish-2"]')!
  assert.ok(retrySaveBtn, 'retry save button appears when mark failed after send')
  failMark = false
  await click(retrySaveBtn)
  await settle()
  assert.equal(promptCalls, 1, 'retrying save must not resend prompt')
  assert.equal(markCalls, 2)
  assert.ok(document.querySelector('[data-k="meeting-wishes-done"]')?.textContent?.includes('都處理完了'))
})

test('reconnecting audio shows status in sheet and bar, keeps gates usable, and yields to alone countdown', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  const gateCalls: Array<{ listen: boolean; speak: MeetingSpeakMode }> = []
  setMeetingApiForTest(
    makeFakeApi({
      setGates: async (listen, speak) => {
        gateCalls.push({ listen, speak })
        const cur = useMeetingStore.getState().meeting!
        const next: Meeting = { ...cur, listen, speak }
        handleMeetingFrame({ type: 'meeting', data: next })
        return next
      },
    }),
  )
  await mount(<MeetingOverlay />)

  const joinedAt = new Date(Date.now() - 125_000).toISOString()
  const base: Meeting = {
    id: 'm-reconn',
    bot_id: 'b1',
    state: 'in_meeting',
    participants: 2,
    listen: true,
    speak: 'called',
    name: '弱雞',
    met: true,
    joined_at: joinedAt,
    alone_until: null,
  }
  await act(async () => {
    handleMeetingFrame({ type: 'meeting', data: base })
    useMeetingStore.setState({ sheetOpen: true })
  })
  await settle()
  assert.equal(document.querySelector('[data-k="meeting-status-line"] .mtg-status-main')?.textContent, '已加入 · 2 人')
  assert.equal(document.querySelector('[data-k="meeting-bar-state"]')?.textContent, '已加入 · 2 人')

  await act(async () => {
    handleMeetingFrame({ type: 'meeting', data: { ...base, reconnecting: true } })
  })
  await settle()
  assert.equal(document.querySelector('[data-k="meeting-status-line"] .mtg-status-main')?.textContent, '重新接上聲音…')
  assert.equal(document.querySelector('[data-k="meeting-bar-state"]')?.textContent, '重新接上聲音…')
  assert.equal(document.querySelectorAll('.mtg-bottom .vc-banner').length, 0, 'no banner while reconnecting')

  const listenBtn = document.querySelector<HTMLButtonElement>('[data-k="meeting-listen"]')!
  const speakBtn = document.querySelector<HTMLButtonElement>('[data-k="meeting-speak"]')!
  const barListen = document.querySelector<HTMLButtonElement>('[data-k="meeting-bar-listen"]')!
  const barSpeak = document.querySelector<HTMLButtonElement>('[data-k="meeting-bar-speak"]')!
  assert.equal(listenBtn.disabled, false)
  assert.equal(speakBtn.disabled, false)
  assert.equal(barListen.disabled, false)
  assert.equal(barSpeak.disabled, false)
  assert.equal(listenBtn.getAttribute('aria-pressed'), 'true')
  assert.equal(speakBtn.getAttribute('aria-pressed'), 'true')

  await click(listenBtn)
  await settle()
  assert.deepEqual(gateCalls, [{ listen: false, speak: 'called' }])
  assert.equal(document.querySelector('[data-k="meeting-status-line"] .mtg-status-main')?.textContent, '重新接上聲音…')

  const aloneUntil = new Date(Date.now() + 9 * 60_000).toISOString()
  await act(async () => {
    handleMeetingFrame({ type: 'meeting', data: { ...base, participants: 1, listen: false, speak: 'off', reconnecting: true, alone_until: aloneUntil } })
  })
  await settle()
  assert.ok(document.querySelector('[data-k="meeting-alone-banner"]')?.textContent?.includes('你已離開'))
  assert.equal(document.querySelector('[data-k="meeting-status-line"] .mtg-status-main')?.textContent, '已加入 · 1 人')
  assert.ok(document.querySelector('[data-k="meeting-bar-state"]')?.textContent?.includes('只剩 Claude ·'))
})

test('the lead of a project is the same bot as on the server', () => {
  type Case = { name: string; mode: 'expert' | 'parent_child'; lead: string; bots: Record<string, unknown>[] }
  const file = resolve(import.meta.dirname, '../../../godaemon/internal/meeting/testdata/lead.json')
  const cases = JSON.parse(readFileSync(file, 'utf8')) as Case[]
  assert.ok(cases.length > 0)
  for (const c of cases) {
    const bots = c.bots.map((b) => ({ project_id: 'p', managed_by: 'user', parent_bot_id: null, primary: false, primary_position: 0, created_at: '', role: null, ...b }) as never as Bot)
    assert.equal(projectLead({ id: 'p', mode: c.mode }, bots)?.id ?? '', c.lead, c.name)
    assert.equal(projectLead({ id: 'q', mode: c.mode }, bots), null, c.name)
  }
  assert.equal(projectLead(undefined, []), null)
})

test('only the lead of the chosen project has the entry; a running meeting and open wishes stay reachable at their own bot', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  useStore.setState((s) => ({ bots: [...s.bots, { ...s.bots[0]!, id: 'b2', name: 'Other', primary: false }] }))
  await mount(
    <>
      <div id="lead"><MeetingButton botId="b1" /><MeetingSwitcherItem botId="b1" onDone={() => {}} /></div>
      <div id="other"><MeetingButton botId="b2" /><MeetingSwitcherItem botId="b2" onDone={() => {}} /></div>
    </>,
  )
  const labels = (id: string) => [...document.querySelectorAll(`#${id} button`)].map((b) => b.getAttribute('aria-label') ?? b.querySelector('.bot-switcher-name')?.textContent)
  assert.deepEqual(labels('lead'), ['加入會議', '加入會議'])
  assert.deepEqual(labels('other'), [])

  await act(async () => setMeetingEntry(''))
  assert.deepEqual([labels('lead'), labels('other')], [[], []])

  const meeting: Meeting = { id: 'm1', bot_id: 'b2', state: 'in_meeting', participants: 2, listen: false, speak: 'off', joined_at: null, alone_until: null }
  await act(async () => void handleMeetingFrame({ type: 'meeting', data: meeting }))
  assert.deepEqual([labels('lead'), labels('other')], [[], ['回到會議', '回到會議']])
  await act(async () => setMeetingEntry('p1'))
  assert.deepEqual(labels('lead'), ['加入會議（已有進行中的會議）', '加入會議'])

  await act(async () => void handleMeetingFrame({ type: 'meeting', data: { ...meeting, state: 'ended', wishes: ['x'] } }))
  assert.deepEqual(labels('other'), ['會後待辦（1）', '會後待辦（1）'])
  await act(async () => setMeetingEntry(''))
  assert.deepEqual([labels('lead'), labels('other')], [[], ['會後待辦（1）', '會後待辦（1）']])
  await act(async () => void handleMeetingFrame({ type: 'meeting', data: { ...meeting, state: 'ended', wishes: ['x'], wishes_handled: [0] } }))
  assert.deepEqual(labels('other'), [])
})

test('settings offer the projects whose lead can take a call, and saving takes effect at once', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  setMeetingEntry('')
  useStore.setState((s) => {
    const b = s.bots[0]!
    const p = s.projects[0]!
    return {
      bots: [b, { ...b, id: 'b2', project_id: 'p2', voiceCall: null }, { ...b, id: 'b3', project_id: 'p3', primary: false, role: 'manager' }, { ...b, id: 'b4', project_id: 'p4', primary: false }],
      projects: [p, { ...p, id: 'p2', label: 'Two' }, { ...p, id: 'p3', label: 'One', host: 'mac', mode: 'expert' }, { ...p, id: 'p4', label: 'Four' }],
    }
  })
  const saved: MeetingSettingsChange[] = []
  let refuse = false
  setMeetingSettingsApiForTest({
    get: async () => ({ name: '弱雞', project: '' }),
    save: async (change) => {
      saved.push(change)
      return refuse ? { ok: false, message: '找不到這個專案' } : { ok: true, settings: { name: '弱雞', project: '', ...change } }
    },
  })
  await mount(<><MeetingSettings /><MeetingButton botId="b1" /></>)
  await settle()
  const select = document.querySelector<HTMLSelectElement>('[data-testid="meeting-project"]')!
  const save = document.querySelector<HTMLButtonElement>('[data-testid="meeting-name-save"]')!
  assert.deepEqual([...select.options].map((o) => [o.value, o.textContent]), [['', '都不要'], ['p1', 'One · local'], ['p3', 'One · mac']])
  assert.ok(document.body.textContent?.includes('只有這個專案的總管會出現「加入會議」'))
  const choose = async (id: string) => {
    await act(async () => {
      select.value = id
      select.dispatchEvent(new Event('change', { bubbles: true }))
    })
    await click(save)
    await settle()
  }
  assert.equal(document.querySelector('[data-k="meeting-join"]'), null)
  await choose('p1')
  assert.deepEqual(saved, [{ project: 'p1' }])
  assert.ok(document.querySelector('[data-k="meeting-join"]'))
  refuse = true
  await choose('p3')
  assert.ok(document.body.textContent?.includes('找不到這個專案'))
  assert.equal(useMeetingEntry.getState().project, 'p1')
  refuse = false
  await choose('')
  assert.equal(document.querySelector('[data-k="meeting-join"]'), null)
})

test('the entry follows the server, keeps the last answer when it cannot be read, and an older answer never wins', async () => {
  let answer: () => Promise<{ name: string; project: string } | null> = async () => ({ name: 'x', project: 'p1' })
  setMeetingSettingsApiForTest({ get: () => answer(), save: async () => ({ ok: false, message: '' }) })
  await syncMeetingEntry()
  assert.equal(useMeetingEntry.getState().project, 'p1')
  answer = async () => { throw new Error('offline') }
  await syncMeetingEntry()
  assert.equal(useMeetingEntry.getState().project, 'p1')
  let late!: (v: { name: string; project: string }) => void
  answer = () => new Promise((r) => { late = r })
  const pending = syncMeetingEntry()
  setMeetingEntry('p2')
  late({ name: 'x', project: 'p1' })
  await pending
  assert.equal(useMeetingEntry.getState().project, 'p2')
})

test('every error code and end reason in Go meeting sources has its own message and never mentions daemon or herdr', () => {
  const repoRoot = resolve(import.meta.dirname, '../../..')
  const readGo = (rel: string) => readFileSync(resolve(repoRoot, rel), 'utf8')
  const codes = new Set<string>()

  const reasonGo = readGo('godaemon/internal/meeting/reason.go')
  const mapMatch = reasonGo.match(/var messages = map\[string\]string\{([\s\S]*?)\n\}/)
  assert.ok(mapMatch, 'messages map must exist in reason.go')
  for (const m of mapMatch[1].matchAll(/^\s*"([a-z0-9_]+)":/gm)) codes.add(m[1])
  for (const m of reasonGo.matchAll(/reason,\s*p\s*=\s*"([a-z0-9_]+)"/g)) codes.add(m[1])

  const serviceGo = readGo('godaemon/internal/meeting/service.go')
  for (const m of serviceGo.matchAll(/errors\.New\("([a-z0-9_]+)"\)/g)) codes.add(m[1])
  for (const m of serviceGo.matchAll(/s\.leave\([^,]+,\s*"([a-z0-9_]+)"/g)) codes.add(m[1])
  for (const m of serviceGo.matchAll(/EndReason\s*=\s*"([a-z0-9_]+)"/g)) codes.add(m[1])

  const runGo = readGo('godaemon/internal/meeting/run.go')
  for (const m of runGo.matchAll(/&Problem\{"([a-z0-9_]+)"/g)) codes.add(m[1])
  for (const m of runGo.matchAll(/s\.leave\([^,]+,\s*"([a-z0-9_]+)"/g)) codes.add(m[1])

  const httpGo = readGo('godaemon/internal/meeting/http.go')
  for (const m of httpGo.matchAll(/\{"error":\s*"([a-z0-9_]+)"\}/g)) codes.add(m[1])

  const joinerGo = readGo('godaemon/internal/meeting/joiner/joiner.go')
  for (const m of joinerGo.matchAll(/Code[A-Za-z0-9]+\s*=\s*"([a-z0-9_]+)"/g)) codes.add(m[1])

  const guestGo = readGo('godaemon/internal/meetingguest/service.go')
  for (const m of guestGo.matchAll(/Code[A-Za-z0-9]+\s*=\s*"([a-z0-9_]+)"/g)) codes.add(m[1])

  codes.delete('limit_passed')
  assert.ok(codes.size >= 45, `expected >= 45 Go meeting codes, got ${codes.size}`)

  const idT = ((k: string) => k) as TFn
  const defaultFailed = meetingCodeMessage('__unknown_sentinel__', idT, true)
  for (const code of codes) {
    const msg = meetingCodeMessage(code, idT, true)
    assert.ok(msg.length > 0, `empty text for ${code}`)
    assert.notEqual(msg, defaultFailed, `code "${code}" fell back to generic failure text`)
    assert.ok(!/daemon|herdr/i.test(msg), `${code}: ${msg}`)
  }
  for (const [k, v] of Object.entries(enMeeting)) {
    const text = typeof v === 'string' ? v : `${v.one} ${v.other}`
    assert.ok(!/daemon|herdr/i.test(k) && !/daemon|herdr/i.test(text), `${k} -> ${text}`)
  }
})
