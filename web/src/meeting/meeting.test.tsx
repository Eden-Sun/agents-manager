import test, { after, afterEach, before, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { useState } from 'react'
import { act, click, fakeApi, mount, setDesktopPointerForTest, settle, setupDom, teardownDom, typeInto, unmountAll } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { ApiError } from '../api/types'
import { resetVoiceCallForTest, useVoiceCallStore } from '../store/voiceCall'
import { setMeetingApiForTest, type MeetingApiClient } from './api'
import { mockMeetingClient, pushMockMeetingState, resetMockMeeting } from './mock'
import { resetMockMeetingSettingsForTest, setMeetingSettingsApiForTest, type MeetingSettingsChange } from './settingsApi'
import { isMeetingForToday, resetMockUpcomingForTest, setUpcomingApiForTest, type UpcomingItem } from './useUpcomingMeetings'
import { isMeetingEntryBot, projectCanCallForMeeting, projectLead, setMeetingEntry, syncMeetingEntry, useMeetingEntry } from './entry'
import {
  handleMeetingFrame,
  minimizeMeetingSheet,
  openMeetingSetup,
  prepareMeetingBrowser,
  resetMeetingStoreForTest,
  setMeetingGates,
  syncMeetingFromServer,
  useMeetingStore,
} from './store'
import { meetingCodeMessage } from './copy'
import enMeeting from '../i18n/en/chat-meeting'
import type { Bot, BotVoiceCall } from '../api/types'
import type { Meeting, MeetingCaption, MeetingRole, MeetingSpeakMode } from './types'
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
  restoreNow?.()
  restoreNow = null
  await unmountAll()
  setMeetingApiForTest(null)
  setMeetingSettingsApiForTest(null)
  resetMockMeetingSettingsForTest()
  setUpcomingApiForTest({ get: async () => ({ meetings: null }), update: async () => {} })
  resetMockUpcomingForTest()
  setMeetingEntry('')
  resetMeetingStoreForTest()
})

let restoreNow: (() => void) | null = null

function pinNow(iso: string) {
  const realNow = Date.now
  const fixed = Date.parse(iso)
  Date.now = () => fixed
  restoreNow = () => {
    Date.now = realNow
  }
}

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
  setMeetingEntry('p1', '弱雞', [
    { id: 'a', name: '弱雞', style: '請用台灣的說法' },
    { id: 'b', name: '若姬', style: '請用柔和的女聲，用台灣的說法' },
  ])
}

function makeFakeApi(overrides: Partial<MeetingApiClient> = {}): MeetingApiClient {
  return {
    prepare: async () => {},
    get: async () => null,
    setGates: async () => null,
    leave: async () => null,
    setPresentation: async () => null,
    captions: async () => [],
    slides: async () => null,
    slidesPagesBegin: async () => true,
    slidesPagesPut: async () => true,
    slidesPagesFinish: async () => 0,
    convertSlides: async () => [],
    outboxFiles: async () => [],
    outboxFileBlob: async () => new Blob([], { type: 'image/png' }),
    stagedSlides: async () => null,
    stagedSlidesFile: async () => new Blob([], { type: 'image/png' }),
    deleteStagedSlides: async () => {},
    repeat: async () => null,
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

test('join sheet role picker defaults to a, switches to b, remembers choice on device, and sends role', async () => {
  pinNow('2026-12-25T04:00:00Z')
  localStorage.clear()
  seedBot('b1', 'Lead', READY_PHONE)
  const at = (m: number) => new Date(Date.now() + m * 60000).toISOString()
  const updates: { id: string; auto?: boolean; role?: string }[] = []
  setUpcomingApiForTest({
    get: async () => ({
      meetings: [{ id: 'm1', title: 'Standup', start: at(-5), end: at(40), guest: true, auto: false, role: 'a' }],
    }),
    update: async (_bot, id, body) => {
      updates.push({ id, ...body })
    },
  })
  await mount(<><MeetingButton botId="b1" /><MeetingOverlay /></>)
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-join"]')!)
  await settle()
  assert.ok(document.body.textContent?.includes('用哪個角色'))
  assert.equal(document.querySelector('[data-k="meeting-self-note"]')?.textContent, '弱雞就是這個 Bot 本人，聽到的要求會真的去做。會議中的任何人都能向它提出要求。')
  assert.ok(document.querySelector('.mtg-notice')?.textContent?.includes('獨處 3 分鐘後，弱雞 會自動離開。'))
  const btnB = document.querySelector<HTMLButtonElement>('[data-k="meeting-role-b"]')!
  await click(btnB)
  await settle()
  assert.equal(localStorage.getItem('agm.meeting.role'), 'b')
  assert.ok(document.querySelector('.mtg-notice')?.textContent?.includes('獨處 3 分鐘後，若姬 會自動離開。'))
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-pick-row-m1"] button')!)
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-submit"]')!)
  await settle()
  assert.deepEqual(updates, [{ id: 'm1', auto: true, role: 'b' }])
  localStorage.clear()
})

test('gates start off, flip on only after server confirmation, speak supports 3-way off/called/free with name and unheard captions, and reload/reconnect changes no gate', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  const gateCalls: { listen: boolean; speak: MeetingSpeakMode }[] = []
  let serverMeeting: Meeting = {
    id: 'm2',
    bot_id: 'b1',
    state: 'in_meeting',
    ready: true,
    participants: 2,
    listen: false,
    speak: 'off',
    name: '弱雞',
    joined_at: new Date(Date.now() - 125_000).toISOString(),
    alone_until: null,
  }
  const serverCaps: MeetingCaption[] = [
    { seq: 1, who: 'user', text: 'Hello there', at: new Date().toISOString() },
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
  const actsNote = document.querySelector('[data-k="meeting-acts-note"]')
  assert.ok(actsNote?.textContent?.includes('弱雞 聽到的要求會真的去做'))
  assert.deepEqual([...document.querySelectorAll('.call-who')].map((e) => e.textContent), ['你', '弱雞'])
  assert.ok(document.querySelector('.call-line.unheard')?.textContent?.includes('未播出'))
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
  assert.ok(speakBtn.textContent?.includes('叫到「弱雞」才發言'))
  assert.equal(speakBtn.getAttribute('aria-label'), '發言：叫到「弱雞」才發言')
  assert.equal(document.querySelector('[data-k="meeting-speak-opt-called"]')?.textContent, '叫名字才發言')
  assert.ok(actsNote?.textContent?.includes('叫「弱雞」它才會說話'))

  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-speak-opt-free"]')!)
  await settle()
  assert.deepEqual(gateCalls[2], { listen: true, speak: 'free' }, 'one more tap reaches free')
  serverMeeting = { ...serverMeeting, speak: 'free' }
  await act(async () => {
    handleMeetingFrame({ type: 'meeting', data: serverMeeting })
  })
  await settle()
  assert.ok(speakBtn.textContent?.includes('可主動發言'))
  assert.equal(speakBtn.getAttribute('aria-label'), '發言：可主動發言')

  const callsBeforeReload = gateCalls.length
  await act(async () => {
    await syncMeetingFromServer()
  })
  await settle()
  assert.equal(gateCalls.length, callsBeforeReload, 'reload/reconnect must not send gate changes')
  assert.equal(listenBtn.getAttribute('aria-pressed'), 'true')
  assert.equal(speakBtn.getAttribute('aria-pressed'), 'true')
})

test('minimised bar uses round icon buttons', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  setMeetingApiForTest(makeFakeApi())
  await mount(<MeetingOverlay />)
  await act(async () => {
    handleMeetingFrame({
      type: 'meeting',
      data: {
        id: 'm-live',
        bot_id: 'b1',
        state: 'in_meeting',
        ready: true,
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
  assert.equal(bar.firstElementChild, leaveBtn, 'leave button must be at the left')
  assert.equal(leaveBtn.getAttribute('aria-label'), '離開會議')
  assert.ok(leaveBtn.textContent?.includes('離開'))
  assert.equal(listenBtn.getAttribute('aria-pressed'), 'true')
  assert.equal(listenBtn.getAttribute('aria-label'), '聽取會議：已開啟')
  assert.equal(speakBtn.getAttribute('aria-pressed'), 'false')
  assert.equal(speakBtn.getAttribute('aria-label'), '發言：不發言')
})

test('both meeting controls require confirmation', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  let leaveCalls = 0
  const endedMeeting: Meeting = {
    id: 'm-slide',
    bot_id: 'b1',
    state: 'ended',
    ready: false,
    participants: null,
    listen: false,
    speak: 'off',
    joined_at: null,
    alone_until: null,
    end_reason: 'left_by_user',
  }
  setMeetingApiForTest(
    makeFakeApi({
      leave: async () => {
        leaveCalls += 1
        return endedMeeting
      },
    }),
  )

  await mount(<MeetingOverlay />)
  await act(async () => {
    handleMeetingFrame({
      type: 'meeting',
      data: {
        id: 'm-slide',
        bot_id: 'b1',
        state: 'in_meeting',
        ready: true,
        participants: 2,
        listen: false,
        speak: 'off',
        alone_until: null,
      },
    })
    useMeetingStore.setState({ sheetOpen: false })
  })
  await settle()

  const confirmBtn = () => [...document.querySelectorAll<HTMLButtonElement>('.confirm-dialog button')].find((b) => b.textContent === '離開會議')
  const cancelBtn = () => [...document.querySelectorAll<HTMLButtonElement>('.confirm-dialog button')].find((b) => b.textContent === '取消')
  const bar = document.querySelector<HTMLButtonElement>('[data-k="meeting-bar-leave"]')!
  assert.equal(bar.getAttribute('aria-label'), '離開會議')
  await click(bar)
  await settle()
  assert.ok(document.querySelector('.confirm-dialog')?.textContent?.includes('離開會議？'), 'bar tap asks first')
  assert.equal(leaveCalls, 0)
  await click(cancelBtn()!)
  await settle()
  assert.equal(leaveCalls, 0)
  assert.equal(document.querySelector('.confirm-dialog'), null)
  assert.ok(document.querySelector('[data-k="meeting-bar"]'), 'cancel keeps the meeting on the bar')
  await act(async () => { useMeetingStore.setState({ sheetOpen: true }) })
  const sheet = document.querySelector<HTMLButtonElement>('[data-k="meeting-leave"]')!
  assert.ok(sheet.textContent?.includes('離開會議'), 'big view leave button shows its label')
  await click(sheet)
  await settle()
  assert.equal(leaveCalls, 0, 'tap alone does not leave')
  assert.ok(document.querySelector('.confirm-dialog')?.textContent?.includes('離開會議？'))
  await click(cancelBtn()!)
  await settle()
  assert.equal(leaveCalls, 0)
  assert.ok(document.querySelector('[data-k="meeting-sheet"]'), 'cancel keeps the sheet open')
  await click(sheet)
  await settle()
  await click(confirmBtn()!)
  await settle()
  assert.equal(leaveCalls, 1)
  assert.equal(useMeetingStore.getState().sheetOpen, false, 'user leave closes meeting sheet at once')
  assert.equal(document.querySelector('[data-k="meeting-sheet"]'), null)
  assert.equal(document.querySelector('[data-k="meeting-bar"]'), null)

  await act(async () => {
    handleMeetingFrame({
      type: 'meeting',
      data: { id: 'm-alone', bot_id: 'b1', state: 'in_meeting', ready: true, participants: 1, listen: false, speak: 'off', alone_until: null },
    })
    handleMeetingFrame({
      type: 'meeting',
      data: { id: 'm-alone', bot_id: 'b1', state: 'ended', ready: false, participants: null, listen: false, speak: 'off', alone_until: null, end_reason: 'user_left' },
    })
  })
  await settle()
  const dismiss = document.querySelector<HTMLButtonElement>('[data-k="meeting-dismiss"]')!
  assert.ok(dismiss, 'non-user ending still shows ended card')
  assert.equal(document.querySelector('[data-k="meeting-transcript-note"]')?.textContent, '對話紀錄在這個 Bot 的對話裡')
  await act(async () => { dismiss.dispatchEvent(new MouseEvent('click', { bubbles: true, detail: 1 })) })
  assert.equal(useMeetingStore.getState().sheetOpen, false)
  assert.equal(useMeetingStore.getState().meeting, null)
  assert.equal(document.querySelector('[data-k="meeting-dismiss"]'), null)
})

test('desktop meeting leave leaves at once once, and becoming desktop closes the dialog', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  let leaveCalls = 0
  const endedMeeting: Meeting = {
    id: 'm-desk',
    bot_id: 'b1',
    state: 'ended',
    ready: false,
    participants: null,
    listen: false,
    speak: 'off',
    joined_at: null,
    alone_until: null,
    end_reason: 'left_by_user',
  }
  setMeetingApiForTest(
    makeFakeApi({
      leave: async () => {
        leaveCalls += 1
        return endedMeeting
      },
    }),
  )
  await mount(<MeetingOverlay />)
  await act(async () => {
    handleMeetingFrame({
      type: 'meeting',
      data: {
        id: 'm-desk',
        bot_id: 'b1',
        state: 'in_meeting',
        ready: true,
        participants: 2,
        listen: false,
        speak: 'off',
        alone_until: null,
      },
    })
    useMeetingStore.setState({ sheetOpen: true })
  })
  await settle()
  try {
    const sheet = document.querySelector<HTMLButtonElement>('[data-k="meeting-leave"]')!
    await click(sheet)
    await settle()
    assert.ok(document.querySelector('.confirm-dialog'), 'phone-sized pointer asks first')
    assert.equal(leaveCalls, 0)
    setDesktopPointerForTest(true)
    await settle()
    assert.equal(document.querySelector('.confirm-dialog'), null, 'becoming desktop closes the dialog')
    assert.equal(leaveCalls, 0)
    await act(async () => {
      sheet.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, detail: 1 }))
      sheet.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, detail: 1 }))
    })
    await settle()
    assert.equal(leaveCalls, 1, 'desktop click leaves once even when clicked twice')
    assert.equal(document.querySelector('.confirm-dialog'), null, 'desktop leaves without a dialog')
    await new Promise((resolve) => setTimeout(resolve, 600))
  } finally {
    setDesktopPointerForTest(false)
  }
})

test('retry after failure and joining again after the end open the join sheet, and an old meeting never replaces it', async () => {
  pinNow('2026-12-25T04:00:00Z')
  seedBot('b1', 'Lead', READY_PHONE)
  const at = (m: number) => new Date(Date.now() + m * 60000).toISOString()
  const updatedBots: string[] = []
  setUpcomingApiForTest({
    get: async () => ({
      meetings: [{ id: 'm1', title: 'Standup', start: at(-5), end: at(40), guest: true, auto: false, role: 'a' }],
    }),
    update: async (botId) => {
      updatedBots.push(botId)
    },
  })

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

  assert.ok(document.querySelector('[data-k="meeting-pick-section"]'), 'retry must open join sheet')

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

  assert.ok(document.querySelector('[data-k="meeting-pick-section"]'), 're-joining after the end must open join sheet')
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-pick-row-m1"] button')!)
  await act(async () => {
    handleMeetingFrame({ type: 'meeting', data: { id: 'm-old', bot_id: 'b-other', state: 'ended', participants: null, listen: false, speak: 'off', alone_until: null, end_reason: 'left_by_user' } })
  })
  await settle()
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-submit"]')!)
  await settle()
  assert.deepEqual(updatedBots, ['b1'], 'an old meeting of another bot must not redirect the join')
})

test('elapsed clock, alone countdown with enabled gates and bar text, gate error at status, Escape, and reload sync', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  const gateCalls: { listen: boolean; speak: MeetingSpeakMode }[] = []
  let failNextGate = false
  const serverMeeting: Meeting = {
    id: 'm-live-reload',
    bot_id: 'b1',
    state: 'in_meeting',
    ready: true,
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
    handleMeetingFrame({ type: 'meeting', data: serverMeeting })
    useMeetingStore.setState({ sheetOpen: true })
  })
  await settle()

  assert.ok(document.querySelector('[data-k="meeting-elapsed"]')?.textContent?.startsWith('02:0'))
  assert.equal(document.querySelector('[data-k="meeting-limit-select"]'), null, 'no limit select')

  const aloneUntil = new Date(Date.now() + (2 * 60 + 41) * 1000).toISOString()
  await act(async () => {
    handleMeetingFrame({
      type: 'meeting',
      data: { ...serverMeeting, participants: 1, listen: false, speak: 'off', alone_until: aloneUntil },
    })
  })
  await settle()

  const aloneBanner = document.querySelector('[data-k="meeting-alone-banner"]')
  assert.ok(aloneBanner?.textContent?.includes('只剩 弱雞，會在'))
  assert.equal(document.querySelector<HTMLButtonElement>('[data-k="meeting-listen"]')?.disabled, false)
  assert.equal(document.querySelector<HTMLButtonElement>('[data-k="meeting-speak"]')?.disabled, false)
  assert.equal(document.querySelector<HTMLButtonElement>('[data-k="meeting-leave"]')?.disabled, false)
  assert.ok(document.querySelector('[data-k="meeting-bar-state"]')?.textContent?.includes('只剩 弱雞 ·'))
  assert.equal(document.querySelector<HTMLButtonElement>('[data-k="meeting-bar-listen"]')?.disabled, false)
  assert.equal(document.querySelector<HTMLButtonElement>('[data-k="meeting-bar-speak"]')?.disabled, false)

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

test('after joining, both steps finish on their own and the gates stay locked with a reason until the voice is ready', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  const gateCalls: unknown[] = []
  setMeetingApiForTest(makeFakeApi({ setGates: async (listen, speak) => { gateCalls.push([listen, speak]); return null } }))
  await mount(<MeetingOverlay />)
  const base: Meeting = { id: 'm-prep', bot_id: 'b1', state: 'joining', ready: false, participants: null, listen: false, speak: 'off', name: '小助手', joined_at: null, alone_until: null }
  const show = async (part: Partial<Meeting>) => {
    await act(async () => {
      handleMeetingFrame({ type: 'meeting', data: { ...base, ...part } })
      useMeetingStore.setState({ sheetOpen: true })
    })
    await settle()
  }
  const done = () => ['page', 'voice'].map((k) => document.querySelector(`[data-k="meeting-step-${k}"]`)?.classList.contains('done'))
  const gate = (k: string) => document.querySelector<HTMLButtonElement>(`[data-k="${k}"]`)!
  const gates = ['meeting-listen', 'meeting-speak', 'meeting-bar-listen', 'meeting-bar-speak']
  const reason = () => document.querySelector('[data-k="meeting-gates-reason"]')
  const inside = { state: 'in_meeting', participants: 2, met: true, joined_at: new Date().toISOString() } as const

  await show({})
  assert.deepEqual(done(), [false, false])
  assert.equal(reason(), null)
  await show({ ready: true })
  assert.deepEqual(done(), [false, true])
  assert.deepEqual(gates.map((k) => gate(k).disabled), [true, true, true, true])

  await show(inside)
  assert.deepEqual(done(), [true, false])
  assert.deepEqual(gates.map((k) => gate(k).disabled), [true, true, true, true])
  assert.equal(document.querySelector('.mtg-status-main')?.textContent, '準備中')
  assert.equal(document.querySelector('[data-k="meeting-bar-state"]')?.textContent, '準備中')
  assert.equal(reason()?.textContent, '語音還沒接通，接通後才能打開聽取與發言')
  assert.equal(gate('meeting-listen').getAttribute('aria-describedby'), reason()?.id)
  assert.equal(gate('meeting-speak').getAttribute('aria-describedby'), reason()?.id)
  await act(async () => setMeetingGates(true, 'called'))
  assert.deepEqual(gateCalls, [])

  await show({ ...inside, ready: true })
  assert.deepEqual(done(), [undefined, undefined])
  assert.equal(reason(), null)
  assert.deepEqual(gates.map((k) => gate(k).disabled), [false, false, false, false])
  assert.equal(document.querySelector('.mtg-status-main')?.textContent, '已加入會議 · 2 人')
})

test('a voice failure before ready claims no transcript and retry opens the join sheet', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  const live: Meeting = { id: 'm-voice', bot_id: 'b1', state: 'in_meeting', ready: false, participants: 2, listen: false, speak: 'off', name: '小助手', joined_at: new Date().toISOString(), alone_until: null }
  await mount(<MeetingOverlay />)
  await act(async () => {
    handleMeetingFrame({ type: 'meeting', data: live })
    handleMeetingFrame({ type: 'meeting', data: { ...live, state: 'failed', participants: null, error: { code: 'call_not_connected', message: '' } } })
  })
  await settle()
  assert.ok(document.querySelector('.mtg-reason-box')?.textContent?.includes('無法接通 小助手 的語音'))
  assert.equal(document.querySelector('[data-k="meeting-transcript-note"]'), null)
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-retry"]')!)
  await settle()
  assert.ok(document.querySelector('[data-k="meeting-pick-section"]'))
})

test('a press names the meeting and the gates it saw; a refused old one shows the present state', async () => {
  const seen: unknown[] = []
  const now: Meeting = {
    id: 'm-gate', bot_id: 'b1', state: 'in_meeting', ready: true, participants: 2, listen: true, speak: 'called', gate: 3, joined_at: null, alone_until: null,
  }
  setMeetingApiForTest(
    makeFakeApi({
      setGates: async (_listen, _speak, m) => {
        seen.push([m.id, m.gate])
        throw new ApiError(409, { error: 'meeting_changed', meeting: { ...now, listen: false, speak: 'off', gate: 4 } }, '409')
      },
    }),
  )
  handleMeetingFrame({ type: 'meeting', data: now })
  await setMeetingGates(true, 'free')
  const s = useMeetingStore.getState()
  assert.deepEqual(seen, [['m-gate', 3]])
  assert.deepEqual([s.meeting?.listen, s.meeting?.speak, s.meeting?.gate, s.pendingGate, s.statusError?.code], [false, 'off', 4, null, 'meeting_changed'])
})

test('return notice, listen-off hint while speaking, direct called->free switch, 3-participant controls, and MeetingSettings', async () => {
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
    ready: true,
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

  assert.ok(document.querySelector('[data-k="meeting-alone-banner"]')?.textContent?.includes('會議裡還沒有人，弱雞 會再等'))
  assert.ok(document.querySelector('[data-k="meeting-bar-state"]')?.textContent?.includes('等你加入 ·'))

  await act(async () => {
    handleMeetingFrame({ type: 'meeting', data: { ...baseMeeting, met: true, participants: 2, alone_until: null } })
  })
  await settle()
  assert.equal(document.querySelector('[data-k="meeting-returned-notice"]'), null, 'first join must not show returned notice')

  await act(async () => {
    handleMeetingFrame({ type: 'meeting', data: { ...baseMeeting, met: true, participants: 1, alone_until: new Date(Date.now() + 2 * 60_000).toISOString() } })
  })
  await settle()
  assert.ok(document.querySelector('[data-k="meeting-alone-banner"]')?.textContent?.includes('只剩 弱雞，會在'))
  assert.ok(document.querySelector('[data-k="meeting-bar-state"]')?.textContent?.includes('只剩 弱雞 ·'))

  await act(async () => {
    handleMeetingFrame({ type: 'meeting', data: { ...baseMeeting, met: true, participants: 2, alone_until: null } })
  })
  await settle()
  assert.equal(document.querySelector('[data-k="meeting-returned-notice"]')?.textContent, '有人加入，聽取與發言是關的')
  assert.equal(meetingCodeMessage('user_left', ((k: string, p?: Record<string, unknown>) => k.replace('{name}', String(p?.name))) as TFn, '小助手'), '小助手 獨處 3 分鐘後已自動離開。')
  assert.equal(meetingCodeMessage('nobody_came', ((k: string, p?: Record<string, unknown>) => k.replace('{name}', String(p?.name))) as TFn, '小助手'), '10 分鐘內沒有人加入，小助手 已離開。')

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
    handleMeetingFrame({ type: 'meeting', data: { ...baseMeeting, participants: 3, alone_until: null, listen: false, speak: 'free' } })
  })
  await settle()
  assert.equal(document.querySelector<HTMLButtonElement>('[data-k="meeting-listen"]')?.disabled, false, '3 participants allow listen')
  assert.equal(document.querySelector<HTMLButtonElement>('[data-k="meeting-speak"]')?.disabled, false, '3 participants allow speak')
  assert.equal(document.querySelector<HTMLButtonElement>('[data-k="meeting-bar-listen"]')?.disabled, false)
  assert.equal(document.querySelector<HTMLButtonElement>('[data-k="meeting-bar-speak"]')?.disabled, false)

  await unmountAll()
  const savedChanges: MeetingSettingsChange[] = []
  setMeetingSettingsApiForTest({
    get: async () => ({
      name: '弱雞',
      project: '',
      roles: [
        { id: 'a', name: '弱雞', style: '請用台灣的說法' },
        { id: 'b', name: '若姬', style: '請用柔和的女聲，用台灣的說法' },
      ],
      lead_minutes: 5,
    }),
    save: async (change) => {
      savedChanges.push(change)
      const roles = change.roles ?? [
        { id: 'a', name: change.name ?? '弱雞', style: '請用台灣的說法' },
        { id: 'b', name: '若姬', style: '請用柔和的女聲，用台灣的說法' },
      ]
      return { ok: true, settings: { name: roles[0].name, project: change.project ?? '', roles, lead_minutes: change.lead_minutes ?? 5 } }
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
  assert.deepEqual(savedChanges, [{
    roles: [
      { id: 'a', name: '小助手', style: '請用台灣的說法' },
      { id: 'b', name: '若姬', style: '請用柔和的女聲，用台灣的說法' },
    ],
  }])
})

test('closing the form does not wait for the preparation, and a form closed at once prepares nothing', async () => {
  const calls: boolean[] = []
  let finish = () => {}
  setMeetingApiForTest(
    makeFakeApi({
      prepare: (_id, open) => {
        calls.push(open)
        return open ? new Promise<void>((done) => (finish = done)) : Promise.resolve()
      },
    }),
  )
  prepareMeetingBrowser('b1', true)
  await settle()
  prepareMeetingBrowser('b1', false)
  await settle()
  assert.deepEqual(calls, [true, false])
  prepareMeetingBrowser('b1', true)
  prepareMeetingBrowser('b1', false)
  finish()
  await settle()
  assert.deepEqual(calls, [true, false, false])
})

test('two quick closings show no error', async () => {
  const now: Meeting = { id: 'm-two', bot_id: 'b1', state: 'in_meeting', ready: true, participants: 2, listen: true, speak: 'free', gate: 1, joined_at: null, alone_until: null }
  setMeetingApiForTest(
    makeFakeApi({
      setGates: async () => {
        throw new ApiError(409, { error: 'meeting_changed', meeting: { ...now, listen: false, speak: 'off', gate: 3 } }, '409')
      },
    }),
  )
  handleMeetingFrame({ type: 'meeting', data: now })
  await setMeetingGates(true, 'off')
  const s = useMeetingStore.getState()
  assert.deepEqual([s.meeting?.listen, s.meeting?.speak, s.statusError], [false, 'off', null])
})

test('the join sheet prepares a browser when a running meeting is selected, gives it back after pressing 加入 or closing, and swallows prepare errors', async () => {
  pinNow('2026-12-25T04:00:00Z')
  seedBot('b1', 'Lead', READY_PHONE)
  const at = (m: number) => new Date(Date.now() + m * 60000).toISOString()
  const calls: string[] = []
  let failOpen = false
  setMeetingApiForTest(
    makeFakeApi({
      prepare: async (id, open) => {
        calls.push(`${id} ${open}`)
        if (open && failOpen) throw new Error('no browser')
      },
    }),
  )
  let ticked = false
  setUpcomingApiForTest({
    get: async () => ({
      meetings: [{ id: 'run', title: 'Running Sync', start: at(-5), end: at(40), guest: true, auto: ticked, role: 'a' }],
    }),
    update: async (_botId, _id, body) => {
      ticked = Boolean(body.auto)
    },
  })
  await mount(<MeetingOverlay />)
  await act(async () => openMeetingSetup('b1', 'Lead'))
  await settle()
  assert.deepEqual(calls, [])
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-pick-row-run"] button')!)
  await settle()
  assert.deepEqual(calls, ['b1 true'])
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-submit"]')!)
  await settle()
  assert.deepEqual(calls, ['b1 true', 'b1 false'])
  await act(async () => minimizeMeetingSheet())
  await settle()

  calls.length = 0
  ticked = false
  failOpen = true
  await act(async () => openMeetingSetup('b1', 'Lead'))
  await settle()
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-pick-row-run"] button')!)
  await settle()
  assert.deepEqual(calls, ['b1 true'])
  assert.equal(useMeetingStore.getState().statusError, null)
  await act(async () => minimizeMeetingSheet())
  await settle()
  assert.deepEqual(calls, ['b1 true', 'b1 false'])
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
    ready: true,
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
  assert.equal(document.querySelector('[data-k="meeting-status-line"] .mtg-status-main')?.textContent, '已加入會議 · 2 人')
  assert.equal(document.querySelector('[data-k="meeting-bar-state"]')?.textContent, '已加入會議 · 2 人')
  assert.equal(document.querySelector('.mtg-bar .vc-bar-name')?.textContent, 'O.Lead')
  assert.equal(document.querySelector('[data-k="meeting-bar-speak"]')?.getAttribute('aria-label'), '發言：叫到「弱雞」才發言')

  await act(async () => {
    handleMeetingFrame({ type: 'meeting', data: { ...base, title: '週會' } })
  })
  await settle()
  assert.equal(document.querySelector('[data-k="meeting-bar-state"]')?.textContent, '已加入「週會」 · 2 人')
  assert.equal(document.querySelector('[data-k="meeting-bar-state"] .mtg-state-title')?.textContent, '週會')
  assert.equal(document.querySelector('[data-k="meeting-status-line"] .mtg-status-main')?.textContent, '已加入「週會」 · 2 人')
  assert.equal(document.querySelector('[data-k="meeting-status-line"] .mtg-state-title')?.textContent, '週會')

  await act(async () => {
    handleMeetingFrame({ type: 'meeting', data: { ...base, state: 'joining', ready: false, participants: null, title: '週會' } })
  })
  await settle()
  assert.equal(document.querySelector('[data-k="meeting-bar-state"]')?.textContent, '正在加入「週會」…')

  await act(async () => {
    handleMeetingFrame({ type: 'meeting', data: { ...base, state: 'leaving', ready: false, participants: null, title: '週會' } })
  })
  await settle()
  assert.equal(document.querySelector('[data-k="meeting-bar-state"]')?.textContent, '正在離開會議…')

  await act(async () => {
    handleMeetingFrame({ type: 'meeting', data: base })
  })
  await settle()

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

  const aloneUntil = new Date(Date.now() + 2 * 60_000).toISOString()
  await act(async () => {
    handleMeetingFrame({ type: 'meeting', data: { ...base, participants: 1, listen: false, speak: 'off', reconnecting: true, alone_until: aloneUntil } })
  })
  await settle()
  assert.ok(document.querySelector('[data-k="meeting-alone-banner"]')?.textContent?.includes('只剩'))
  assert.equal(document.querySelector('[data-k="meeting-status-line"] .mtg-status-main')?.textContent, '已加入會議 · 1 人')
  assert.ok(document.querySelector('[data-k="meeting-bar-state"]')?.textContent?.includes('只剩 弱雞 ·'))
})

test('the lead of a project is the same bot as on the server', () => {
  type Case = { name: string; mode: 'expert' | 'parent_child'; lead: string; entry?: string[]; bots: Record<string, unknown>[] }
  const file = resolve(import.meta.dirname, '../../../godaemon/internal/meeting/testdata/lead.json')
  const cases = JSON.parse(readFileSync(file, 'utf8')) as Case[]
  assert.ok(cases.length > 0)
  for (const c of cases) {
    const bots = c.bots.map((b) => ({ project_id: 'p', managed_by: 'user', parent_bot_id: null, primary: false, primary_position: 0, created_at: '', role: null, ...b }) as never as Bot)
    assert.equal(projectLead({ id: 'p', mode: c.mode }, bots)?.id ?? '', c.lead, c.name)
    assert.equal(projectLead({ id: 'q', mode: c.mode }, bots), null, c.name)
    const entries = c.entry ?? (c.lead ? [c.lead] : [])
    for (const b of bots) {
      assert.equal(isMeetingEntryBot({ id: 'p', mode: c.mode }, bots, b.id), entries.includes(b.id), `${c.name}: ${b.id}`)
    }
    assert.equal(isMeetingEntryBot({ id: 'p', mode: c.mode }, bots, 'nothing'), false, c.name)
    assert.equal(isMeetingEntryBot({ id: 'p', mode: c.mode }, bots, ''), false, c.name)
  }
  assert.equal(projectLead(undefined, []), null)
  assert.equal(isMeetingEntryBot(undefined, [], 'm'), false)
})

test('meeting entry excludes pending bots and a project can call only through a callable entry', () => {
  const base = { project_id: 'p', managed_by: 'user', parent_bot_id: null, primary: false, primary_position: 0, created_at: '', pending: false }
  const bots = [
    { ...base, id: 'm', role: 'manager', voiceCall: null },
    { ...base, id: 's', role: 'specialist', pending: true, voiceCall: READY_PHONE },
    { ...base, id: 's2', role: 'specialist', voiceCall: null },
    { ...base, id: 'x', role: 'executor', voiceCall: READY_PHONE },
  ] as never as Bot[]
  assert.equal(isMeetingEntryBot({ id: 'p', mode: 'expert' }, bots, 's'), false, 'a pending specialist has no entry')
  assert.equal(isMeetingEntryBot({ id: 'p', mode: 'expert' }, bots, 's2'), true)
  assert.equal(projectCanCallForMeeting({ id: 'p', mode: 'expert' }, bots), false, 'no callable entry yet')
  const callable = bots.map((b) => (b.id === 's2' ? { ...b, voiceCall: READY_PHONE } : b))
  assert.equal(projectCanCallForMeeting({ id: 'p', mode: 'expert' }, callable), true, 'a callable specialist makes the project callable')
  const normal = [
    { ...base, id: 'c', role: 'specialist', primary: true, primary_position: 1, voiceCall: null },
    { ...base, id: 's3', role: 'specialist', primary: true, primary_position: 2, voiceCall: READY_PHONE },
  ] as never as Bot[]
  assert.equal(isMeetingEntryBot({ id: 'p', mode: 'parent_child' }, normal, 's3'), false, 'a specialist role is no entry outside expert mode')
  assert.equal(projectCanCallForMeeting({ id: 'p', mode: 'parent_child' }, normal), false)
})

test('only the lead of the chosen project has the entry; a running meeting stays reachable at its own bot', async () => {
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

  const meeting: Meeting = { id: 'm1', bot_id: 'b2', state: 'in_meeting', ready: true, participants: 2, listen: false, speak: 'off', joined_at: null, alone_until: null }
  await act(async () => void handleMeetingFrame({ type: 'meeting', data: meeting }))
  assert.deepEqual([labels('lead'), labels('other')], [[], ['回到會議', '回到會議']])
  await act(async () => setMeetingEntry('p1'))
  assert.deepEqual(labels('lead'), ['加入會議（已有進行中的會議）', '加入會議'])

  await act(async () => void handleMeetingFrame({ type: 'meeting', data: { ...meeting, state: 'ended' } }))
  assert.deepEqual([labels('lead'), labels('other')], [['加入會議', '加入會議'], []])
})

test('settings offer the projects whose lead can take a call, and saving takes effect at once', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  setMeetingEntry('')
  useStore.setState((s) => {
    const b = s.bots[0]!
    const p = s.projects[0]!
    return {
      bots: [
        b,
        { ...b, id: 'b2', project_id: 'p2', voiceCall: null },
        { ...b, id: 'b3', project_id: 'p3', primary: false, role: 'manager' },
        { ...b, id: 'b4', project_id: 'p4', primary: false },
        { ...b, id: 'b5', project_id: 'p5', primary: false, role: 'manager', voiceCall: null },
        { ...b, id: 'b6', project_id: 'p5', primary: false, role: 'specialist' },
      ],
      projects: [p, { ...p, id: 'p2', label: 'Two' }, { ...p, id: 'p3', label: 'One', host: 'mac', mode: 'expert' }, { ...p, id: 'p4', label: 'Four' }, { ...p, id: 'p5', label: 'Five', mode: 'expert' }],
    }
  })
  const saved: MeetingSettingsChange[] = []
  let refuse = false
  setMeetingSettingsApiForTest({
    get: async () => ({
      name: '弱雞',
      project: '',
      roles: [
        { id: 'a', name: '弱雞', style: '請用台灣的說法' },
        { id: 'b', name: '若姬', style: '請用柔和的女聲，用台灣的說法' },
      ],
      lead_minutes: 5,
    }),
    save: async (change) => {
      saved.push(change)
      return refuse
        ? { ok: false, message: '找不到這個專案' }
        : {
            ok: true,
            settings: {
              name: '弱雞',
              project: change.project ?? '',
              lead_minutes: 5,
              roles: change.roles ?? [
                { id: 'a', name: '弱雞', style: '請用台灣的說法' },
                { id: 'b', name: '若姬', style: '請用柔和的女聲，用台灣的說法' },
              ],
            },
          }
    },
  })
  await mount(<><MeetingSettings /><MeetingButton botId="b1" /></>)
  await settle()
  const select = document.querySelector<HTMLSelectElement>('[data-testid="meeting-project"]')!
  const save = document.querySelector<HTMLButtonElement>('[data-testid="meeting-name-save"]')!
  assert.deepEqual([...select.options].map((o) => [o.value, o.textContent]), [['', '都不要'], ['p1', 'One · local'], ['p3', 'One · mac'], ['p5', 'Five']])
  assert.ok(document.body.textContent?.includes('只有這個專案的總管或專家會出現「加入會議」'))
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
  const defRoles: [{ id: 'a'; name: string; style: string }, { id: 'b'; name: string; style: string }] = [
    { id: 'a', name: 'x', style: '' },
    { id: 'b', name: 'y', style: '' },
  ]
  let answer: () => Promise<{ name: string; project: string; roles: typeof defRoles; lead_minutes: number } | null> = async () => ({ name: 'x', project: 'p1', roles: defRoles, lead_minutes: 5 })
  setMeetingSettingsApiForTest({ get: () => answer(), save: async () => ({ ok: false, message: '' }) })
  await syncMeetingEntry()
  assert.equal(useMeetingEntry.getState().project, 'p1')
  answer = async () => { throw new Error('offline') }
  await syncMeetingEntry()
  assert.equal(useMeetingEntry.getState().project, 'p1')
  let late!: (v: { name: string; project: string; roles: typeof defRoles; lead_minutes: number }) => void
  answer = () => new Promise((r) => { late = r })
  const pending = syncMeetingEntry()
  setMeetingEntry('p2')
  late({ name: 'x', project: 'p1', roles: defRoles, lead_minutes: 5 })
  await pending
  assert.equal(useMeetingEntry.getState().project, 'p2')
})

test('meeting settings render two role blocks, reject duplicate names and quotes, and save roles', async () => {
  const saved: MeetingSettingsChange[] = []
  let current: { name: string; project: string; roles: [{ id: 'a' | 'b'; name: string; style: string }, { id: 'a' | 'b'; name: string; style: string }] } = {
    name: '弱雞',
    project: '',
    roles: [
      { id: 'a', name: '弱雞', style: '請用台灣的說法' },
      { id: 'b', name: '若姬', style: '請用柔和的女聲，用台灣的說法' },
    ],
  }
  setMeetingSettingsApiForTest({
    get: async () => ({ name: current.name, project: current.project, roles: [{ ...current.roles[0] }, { ...current.roles[1] }], lead_minutes: 5 }),
    save: async (change) => {
      saved.push(change)
      if (change.roles) current = { ...current, name: change.roles[0].name, roles: [{ ...change.roles[0] }, { ...change.roles[1] }] }
      return { ok: true, settings: { name: current.name, project: current.project, roles: [{ ...current.roles[0] }, { ...current.roles[1] }], lead_minutes: 5 } }
    },
  })
  await mount(<MeetingSettings />)
  await settle()
  assert.ok(document.body.textContent?.includes('角色 1'))
  assert.ok(document.body.textContent?.includes('角色 2'))
  const nameBInput = document.querySelector<HTMLInputElement>('[data-testid="meeting-name-b-input"]')!
  const styleInput = document.querySelector<HTMLInputElement>('[data-testid="meeting-style-input"]')!
  const save = document.querySelector<HTMLButtonElement>('[data-testid="meeting-name-save"]')!
  assert.equal(nameBInput.value, '若姬')
  assert.equal(styleInput.value, '請用台灣的說法')
  const setVal = async (el: HTMLInputElement, v: string) => {
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(el, v)
      el.dispatchEvent(new Event('input', { bubbles: true }))
    })
  }
  await setVal(nameBInput, '弱雞')
  assert.equal(save.disabled, true)
  for (const bad of ['bad@name', 'bad"name', 'bad“name', 'bad\tname']) {
    await setVal(nameBInput, bad)
    assert.equal(save.disabled, true, `must reject invalid name ${JSON.stringify(bad)}`)
    assert.ok(document.querySelector('[data-testid="meeting-role-b"] [role="alert"]')?.textContent?.includes('不能有換行、@ 或雙引號'))
  }
  await setVal(nameBInput, '小美')
  await setVal(styleInput, 'bad "quote"')
  assert.equal(save.disabled, true)
  await setVal(styleInput, '')
  assert.equal(save.disabled, false)
  await click(save)
  await settle()
  assert.deepEqual(saved, [{
    roles: [
      { id: 'a', name: '弱雞', style: '' },
      { id: 'b', name: '小美', style: '請用柔和的女聲，用台灣的說法' },
    ],
  }])
})

test('join sheet hides role wish in low viewports', () => {
  const css = readFileSync(resolve(import.meta.dirname, './meeting.css'), 'utf8')
  assert.ok(/@media\s*\(height\s*<=\s*500px\)\s*\{[\s\S]*\.mtg-role-style\s*\{\s*display:\s*none;/.test(css), 'low viewport media query must hide .mtg-role-style')
})

test('join sheet lists upcoming meetings, chooses with role including guest=false, cancels ticked, and handles empty/null', async () => {
  pinNow('2026-12-25T04:00:00Z')
  seedBot('b1', 'Lead', READY_PHONE)
  const at = (m: number) => new Date(Date.now() + m * 60000).toISOString()
  let list: UpcomingItem[] | null = [
    { id: 'run', title: 'Running Sync', start: at(-5), end: at(40), guest: true, auto: false, role: 'a' },
    { id: 'runNoGuest', title: 'Running No Guest', start: at(-3), end: at(40), guest: false, auto: false, role: 'a' },
    { id: 'noguest', title: 'Later No Guest', start: at(20), end: at(65), guest: false, auto: false, role: 'a' },
    { id: 'later', title: 'Later Review', start: at(180), end: at(225), guest: true, auto: false, role: 'a' },
    { id: 'ticked', title: 'Ticked Design', start: at(240), end: at(285), guest: true, auto: true, role: 'b' },
  ]
  const updates: { id: string; auto?: boolean; role?: string }[] = []
  const prepares: boolean[] = []
  setMeetingApiForTest(makeFakeApi({ prepare: async (_id, open) => { prepares.push(open) } }))
  setUpcomingApiForTest({
    get: async () => ({ meetings: list ? list.map((x) => ({ ...x })) : null }),
    update: async (_bot, id, body) => {
      updates.push({ id, ...body })
      if (list) list = list.map((x) => (x.id === id ? { ...x, auto: Boolean(body.auto), role: body.role ?? x.role } : x))
    },
  })

  await mount(<><MeetingButton botId="b1" /><MeetingOverlay /></>)
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-join"]')!)
  await settle()

  assert.equal(document.querySelector('[data-k="meeting-link-toggle"]'), null, 'no manual link toggle')
  assert.equal(document.querySelector('input[name="meeting-link"]'), null, 'no manual link form')
  assert.equal(prepares.length, 0, 'opening sheet with upcoming list does not warm browser')

  const noGuestRow = document.querySelector('[data-k="meeting-pick-row-noguest"]')!
  assert.equal(noGuestRow.classList.contains('disabled'), false, 'guest=false row is not greyed out')
  assert.equal(noGuestRow.querySelector('button')?.hasAttribute('disabled'), false, 'guest=false row is selectable')
  assert.ok(noGuestRow.textContent?.includes('訪客連結還沒開'))

  await click(noGuestRow.querySelector<HTMLButtonElement>('button')!)
  await settle()
  assert.equal(prepares.length, 0, 'choosing a later guest=false meeting does not warm browser')
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-submit"]')!)
  await settle()
  assert.deepEqual(updates[0], { id: 'noguest', auto: true, role: 'a' })
  assert.ok(document.querySelector('[data-k="meeting-pick-row-noguest"]')?.textContent?.includes('訪客無法加入，請開放訪客或手動處理'), 'ticked guest=false warns')
  assert.ok(document.querySelector('[data-k="meeting-pick-status-noguest"]')?.textContent?.includes('自動加入'))

  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-role-b"]')!)
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-pick-row-runNoGuest"] button')!)
  await settle()
  assert.equal(prepares.length, 0, 'choosing a running guest=false meeting does not warm browser')
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-submit"]')!)
  await settle()
  assert.deepEqual(updates[1], { id: 'runNoGuest', auto: true, role: 'b' })
  const runNoGuestRow = document.querySelector('[data-k="meeting-pick-row-runNoGuest"]')!
  assert.ok(runNoGuestRow.textContent?.includes('訪客無法加入，請開放訪客或手動處理'))
  assert.ok(runNoGuestRow.textContent?.includes('若姬'))
  assert.ok(runNoGuestRow.querySelector('[data-k="meeting-pick-cancel-runNoGuest"]'))
  assert.equal(runNoGuestRow.textContent?.includes('等它加入'), false, 'running guest=false does not show waiting-to-join text')

  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-pick-row-later"] button')!)
  await settle()
  assert.equal(prepares.length, 0, 'choosing a later meeting does not warm browser')
  assert.ok(document.querySelector('[data-k="meeting-submit"]')?.textContent?.includes('自動加入'))
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-submit"]')!)
  await settle()
  assert.deepEqual(updates[2], { id: 'later', auto: true, role: 'b' })
  assert.ok(document.querySelector('[data-k="meeting-pick-status-later"]')?.textContent?.includes('若姬'))

  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-pick-row-run"] button')!)
  await settle()
  assert.deepEqual(prepares, [true], 'choosing a running guest=true meeting warms browser')
  assert.equal(document.querySelector('[data-k="meeting-submit"]')?.textContent, '加入並聆聽，點名才發言')
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-submit"]')!)
  await settle()
  assert.deepEqual(updates[3], { id: 'run', auto: true, role: 'b' })
  assert.ok(document.querySelector('[data-k="meeting-pick-status-run"]')?.textContent?.includes('等它加入，最多約 1 分鐘'))

  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-pick-cancel-ticked"]')!)
  await settle()
  assert.deepEqual(updates[4], { id: 'ticked', auto: false, role: 'b' })

  await unmountAll()
  list = []
  await mount(<><MeetingButton botId="b1" /><MeetingOverlay /></>)
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-join"]')!)
  await settle()
  assert.ok(document.querySelector('[data-k="meeting-pick-empty"]')?.textContent?.includes('今天沒有其他會議'))
  assert.equal(document.querySelector('[data-k="meeting-link-toggle"]'), null)
  assert.equal(document.querySelector('input[name="meeting-link"]'), null)
  assert.equal(document.querySelector<HTMLButtonElement>('[data-k="meeting-submit"]')?.disabled, true)

  await unmountAll()
  list = null
  await mount(<><MeetingButton botId="b1" /><MeetingOverlay /></>)
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-join"]')!)
  await settle()
  assert.ok(document.querySelector('[data-k="meeting-pick-missing"]')?.textContent?.includes('目前讀不到會議清單'))
  assert.equal(document.querySelector('[data-k="meeting-link-toggle"]'), null)
  assert.equal(document.querySelector('input[name="meeting-link"]'), null)
  assert.equal(document.querySelector<HTMLButtonElement>('[data-k="meeting-submit"]')?.disabled, true)
})

test('notice card hides later-today meetings behind a toggle with auto count, excludes tomorrow, and respects user time zone', async () => {
  pinNow('2026-12-25T04:00:00Z')
  const { UpcomingMeetings } = await import('./UpcomingMeetings')
  seedBot('lead', 'Lead', READY_PHONE)
  useStore.setState({ userTimeZone: 'UTC' })
  const now = Date.now()
  const dayEnd = new Date(now)
  dayEnd.setUTCHours(23, 55, 0, 0)
  const soonStart = new Date(now + 10 * 60000).toISOString()
  const soonEnd = new Date(now + 40 * 60000).toISOString()
  const laterStart = new Date(Math.max(now + 45 * 60000, dayEnd.getTime() - 60 * 60000)).toISOString()
  const laterEnd = new Date(Date.parse(laterStart) + 30 * 60000).toISOString()
  const tomorrowStart = new Date(dayEnd.getTime() + 2 * 3600000).toISOString()
  const tomorrowEnd = new Date(Date.parse(tomorrowStart) + 30 * 60000).toISOString()
  const list: UpcomingItem[] = [
    { id: 'soon', title: 'Soon Standup', start: soonStart, end: soonEnd, guest: true, auto: false, role: 'a' },
    { id: 'l1', title: 'Later One', start: laterStart, end: laterEnd, guest: true, auto: false, role: 'a' },
    { id: 'l2', title: 'Later Two', start: laterStart, end: laterEnd, guest: true, auto: true, role: 'b' },
    { id: 'tmr', title: 'Tomorrow Sync', start: tomorrowStart, end: tomorrowEnd, guest: true, auto: false, role: 'a' },
  ]
  setUpcomingApiForTest({ get: async () => ({ meetings: list }), update: async () => {} })
  await mount(<UpcomingMeetings botId="lead" />)
  await settle()

  const card = document.querySelector('.upcoming-meetings')!
  assert.ok(card.textContent?.includes('Soon Standup'))
  assert.ok(!card.textContent?.includes('Later One'), 'later meetings start collapsed')
  assert.ok(!card.textContent?.includes('Tomorrow Sync'), 'tomorrow is never shown')
  const toggle = card.querySelector<HTMLButtonElement>('[data-k="upcoming-later-toggle"]')!
  assert.equal(toggle.getAttribute('aria-expanded'), 'false')
  assert.equal(toggle.textContent, '今天還有 2 場會議 · 1 場自動加入')

  await click(toggle)
  await settle()
  assert.equal(toggle.getAttribute('aria-expanded'), 'true')
  const laterList = card.querySelector('[data-k="upcoming-later-list"]')!
  assert.ok(laterList.textContent?.includes('Later One'))
  assert.ok(laterList.textContent?.includes('Later Two'))
  assert.ok(!laterList.textContent?.includes('Tomorrow Sync'))
  assert.equal(laterList.querySelectorAll('select.upcoming-role').length, 2)
  assert.equal(card.querySelector('[data-k="meeting-join"]'), null, 'no manual join entry in upcoming card')

  const refNow = Date.parse('2026-12-28T15:30:00Z')
  const cross = { start: '2026-12-28T16:30:00Z', end: '2026-12-28T17:00:00Z' }
  assert.equal(isMeetingForToday(cross, refNow, 'UTC'), true, '16:30 UTC is same day in UTC')
  assert.equal(isMeetingForToday(cross, refNow, 'Asia/Taipei'), false, '00:30+1 Asia/Taipei is tomorrow in Asia/Taipei')
  const runningOverMidnight = { start: '2026-12-28T15:00:00Z', end: '2026-12-28T16:30:00Z' }
  assert.equal(isMeetingForToday(runningOverMidnight, Date.parse('2026-12-28T16:05:00Z'), 'Asia/Taipei'), true, 'already running stays visible')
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

  for (const gone of ['limit_passed', 'briefing_empty', 'briefing_too_long', 'briefing_has_password', 'briefing_failed', 'wishes_failed', 'meeting_wishes_open']) codes.delete(gone)
  assert.ok(codes.size >= 45, `expected >= 45 Go meeting codes, got ${codes.size}`)

  const idT = ((k: string) => k) as TFn
  const defaultFailed = meetingCodeMessage('__unknown_sentinel__', idT, '弱雞', true)
  for (const code of codes) {
    const msg = meetingCodeMessage(code, idT, '弱雞', true)
    assert.ok(msg.length > 0, `empty text for ${code}`)
    assert.notEqual(msg, defaultFailed, `code "${code}" fell back to generic failure text`)
    assert.ok(!/daemon|herdr/i.test(msg), `${code}: ${msg}`)
  }
  for (const [k, v] of Object.entries(enMeeting)) {
    const text = typeof v === 'string' ? v : `${v.one} ${v.other}`
    assert.ok(!/daemon|herdr/i.test(k) && !/daemon|herdr/i.test(text), `${k} -> ${text}`)
  }
})

test('only the lead sees current upcoming meetings and can approve one without guest access', async () => {
  pinNow('2026-12-25T04:00:00Z')
  setUpcomingApiForTest(null)
  const { UpcomingMeetings } = await import('./UpcomingMeetings')
  seedBot('lead', 'Lead', READY_PHONE)
  let auto = false
  const clock = (minutes: number) => new Date(Date.now() + minutes * 60000).toISOString()
  const requests = fakeApi(({ method, body }) => {
    if (method === 'PUT') auto = (body as { auto: boolean }).auto
    return {
      valid_until: clock(15),
      meetings: [-60, 0, 5, 10, 20, 31].map((n, i) => ({
        id: String(i), title: 'Item ' + i, start: clock(n), end: clock(n + 45),
        auto: i === 1 && auto, guest: i !== 1, failure: i === 2 ? 'meeting_turn_timeout' : undefined,
      })),
    }
  })
  await mount(<UpcomingMeetings botId="other" />)
  await settle()
  assert.equal(requests.length, 0)
  await mount(<UpcomingMeetings botId="lead" />)
  await settle()
  const card = document.querySelector('.upcoming-meetings')!
  assert.equal(card.querySelectorAll('label:not(.upcoming-skip)').length, 3)
  assert.ok(card.textContent?.includes('另有 1 場會議'))
  assert.ok(card.textContent?.includes('訪客連結還沒開'))
  assert.ok(card.textContent?.includes('90 秒'))
  await click(card.querySelector('input')!)
  await settle()
  assert.ok(requests.some(r => r.method === 'PUT' && r.path.endsWith('/bots/lead/meeting/upcoming/1')))
  assert.equal(card.querySelector('input')!.checked, true)
})

test('a ticked meeting shows when it joins, and a skipped one is one quiet line that the footer counts and can undo', async () => {
  pinNow('2026-12-25T04:00:00Z')
  const { UpcomingMeetings } = await import('./UpcomingMeetings')
  seedBot('lead', 'Lead', READY_PHONE)
  useStore.setState({ userTimeZone: 'UTC' })
  const at = (minutes: number) => new Date(Date.now() + minutes * 60000).toISOString()
  const item = (id: string, start: number, more: Partial<UpcomingItem> = {}): UpcomingItem => ({
    id, title: `Item ${id}`, start: at(start), end: at(start + 30), guest: true, auto: false, role: 'a', join_at: at(start - 5), ...more,
  })
  let list = [
    item('ticked', 10, { auto: true }),
    item('old', 15, { auto: true, join_at: undefined }),
    item('skip', 20, { skipped: true, guest: false, failure: 'meeting_turn_timeout', auto_bot_id: 'other' }),
    item('live', 25),
    item('later', 180, { auto: true, skipped: false }),
  ]
  const sent: unknown[] = []
  setUpcomingApiForTest({
    get: async () => ({ meetings: list }),
    update: async (_bot, id, body) => {
      sent.push({ id, ...body })
      list = list.map((m) => (m.id === id ? { ...m, ...body } : m))
      return { meetings: list }
    },
  })
  await mount(<UpcomingMeetings botId="lead" />)
  await settle()
  const card = document.querySelector('.upcoming-meetings')!
  const footer = () => card.querySelector('.upcoming-later-toggle')!.textContent
  const skipBox = (id: string) => card.querySelector<HTMLInputElement>(`[data-k="upcoming-skip-${id}"]`)
  assert.ok(card.textContent?.includes('04:05 自動加入'))
  assert.equal([...card.querySelectorAll('.upcoming-choice span')].filter((n) => n.textContent === '自動加入').length, 2)
  assert.deepEqual([...card.querySelectorAll('.upcoming-title')].map((n) => n.textContent), ['Item ticked', 'Item old', 'Item live'])
  assert.equal(footer(), '今天還有 1 場會議 · 1 場自動加入 · 已略過 1')

  await click(card.querySelector<HTMLButtonElement>('[data-k="upcoming-later-toggle"]')!)
  await settle()
  const row = card.querySelector('.upcoming-row.is-skipped')!
  assert.equal(row.textContent, '04:20Item skip不用參加')
  assert.equal(row.querySelector('select'), null)
  assert.equal(skipBox('skip')!.checked, true)
  await click(skipBox('skip')!)
  await settle()
  assert.deepEqual(sent, [{ id: 'skip', skipped: false }])
  assert.equal(card.querySelector('.upcoming-row.is-skipped'), null)
  assert.equal(footer(), '今天還有 1 場會議 · 1 場自動加入')
})

test('meeting join button stays enabled when a voice call is active on another host, and blocks on the same host', async () => {
  useStore.setState({
    projects: [
      { id: 'p-local', label: 'Local', host: 'local', path: '/tmp/a' },
      { id: 'p-remote', label: 'Remote', host: 'host-b', path: '/tmp/b' },
    ],
    bots: [
      { id: 'b-local', name: 'LocalLead', kind: 'claude', project_id: 'p-local', managed_by: 'user', primary: true, primary_position: 1, voiceCall: READY_PHONE },
      { id: 'b-remote', name: 'RemoteLead', kind: 'claude', project_id: 'p-remote', managed_by: 'user', primary: true, primary_position: 1, voiceCall: READY_PHONE },
    ],
  } as never)
  useMeetingEntry.setState({ project: 'p-remote' })
  useVoiceCallStore.setState({ botId: 'b-local', botName: 'LocalLead', phase: 'listening', callId: 'c1', sheetOpen: false })

  await mount(<MeetingButton botId="b-remote" />)
  await settle()
  const remoteBtn = document.querySelector<HTMLButtonElement>('[data-k="meeting-join"]')!
  assert.equal(remoteBtn.disabled, false)

  await unmountAll()
  useMeetingEntry.setState({ project: 'p-local' })
  await mount(<MeetingButton botId="b-local" />)
  await settle()
  const localBtn = document.querySelector<HTMLButtonElement>('[data-k="meeting-join"]')!
  assert.equal(localBtn.disabled, true)
  assert.ok(localBtn.getAttribute('aria-label')?.includes('這台主機已有進行中的通話'))
})

test('upcoming meetings card shows return-to-meeting button only while this bot has a live meeting and reopens overlay', async () => {
  const { UpcomingMeetings } = await import('./UpcomingMeetings')
  pinNow('2026-12-25T04:00:00Z')
  seedBot('lead', 'Lead', READY_PHONE)
  useStore.setState({ userTimeZone: 'UTC' })
  const at = (m: number) => new Date(Date.now() + m * 60000).toISOString()
  setUpcomingApiForTest({
    get: async () => ({
      meetings: [{ id: 'm1', title: 'Standup', start: at(-5), end: at(25), guest: true, auto: true, role: 'a' }],
    }),
    update: async () => {},
  })

  await mount(<><UpcomingMeetings botId="lead" /><MeetingOverlay /></>)
  await settle()
  assert.equal(document.querySelector('[data-k="meeting-return"]'), null)
  assert.equal(document.querySelector('[data-k="meeting-join"]'), null)

  await act(async () => {
    handleMeetingFrame({
      type: 'meeting',
      data: {
        id: 'live-1',
        bot_id: 'lead',
        state: 'in_meeting',
        ready: true,
        participants: 2,
        listen: true,
        speak: 'called',
        joined_at: at(-4),
        alone_until: null,
      },
    })
    useMeetingStore.setState({ sheetOpen: false })
  })
  await settle()
  const btn = document.querySelector<HTMLButtonElement>('[data-k="meeting-return"]')!
  assert.ok(btn)
  assert.equal(btn.textContent, '回到會議')
  assert.equal(document.querySelector('[data-k="meeting-sheet"]'), null)

  await click(btn)
  await settle()
  assert.equal(useMeetingStore.getState().sheetOpen, true)
  assert.ok(document.querySelector('[data-k="meeting-sheet"]'))
})

function seedExpertBots() {
  seedBot('mgr', 'Lead', READY_PHONE)
  const base = useStore.getState().bots[0]!
  useStore.setState({
    bots: [
      { ...base, id: 'mgr', name: 'Lead', role: 'manager', primary: false },
      { ...base, id: 'spec', name: 'Spec', role: 'specialist', primary: false },
      { ...base, id: 'spec0', name: 'SpecNoCall', role: 'specialist', primary: false, voiceCall: null },
      { ...base, id: 'exec', name: 'Exec', role: 'executor', primary: false },
      { ...base, id: 'adv', name: 'Adv', role: 'advisor', primary: false },
      { ...base, id: 'kid', name: 'Kid', role: 'specialist', primary: false, managed_by: 'child', parent_bot_id: 'mgr' },
    ] as never,
    projects: [{ id: 'p1', label: 'One', host: 'local', path: '/tmp/one', mode: 'expert' } as never],
  })
}

test('in an expert project the manager and specialists have the entry, executors advisors children and call-less specialists do not', async () => {
  seedExpertBots()
  await mount(
    <>
      <MeetingButton botId="mgr" />
      <MeetingButton botId="spec" />
      <MeetingButton botId="spec0" />
      <MeetingButton botId="exec" />
      <MeetingButton botId="adv" />
      <MeetingButton botId="kid" />
    </>,
  )
  await settle()
  const joins = [...document.querySelectorAll('[data-k="meeting-join"]')].map((b) => b.getAttribute('aria-label'))
  assert.deepEqual(joins, ['加入會議', '加入會議'])
})

test('the upcoming card shows for a callable specialist, with the conflict hint and the replacement notice', async () => {
  pinNow('2026-12-25T04:00:00Z')
  const { UpcomingMeetings } = await import('./UpcomingMeetings')
  seedExpertBots()
  useStore.setState({ userTimeZone: 'UTC' })
  const at = (m: number) => new Date(Date.now() + m * 60000).toISOString()
  let specAuto = false
  setUpcomingApiForTest({
    get: async (botId) => ({
      meetings: [
        {
          id: 'm1',
          title: 'Standup',
          start: at(10),
          end: at(55),
          guest: true,
          auto: botId === 'spec' ? specAuto : false,
          auto_bot_id: botId === 'spec' ? (specAuto ? undefined : 'mgr') : undefined,
          role: 'a',
        },
      ],
    }),
    update: async (botId, _id, body) => {
      if (botId === 'spec' && body.auto) specAuto = true
      return {
        meetings: [
          { id: 'm1', title: 'Standup', start: at(10), end: at(55), guest: true, auto: botId === 'spec' ? specAuto : false, role: 'a' },
        ],
        replaced_bot_id: botId === 'spec' && body.auto ? 'mgr' : undefined,
      }
    },
  })
  await mount(<UpcomingMeetings botId="spec" />)
  await settle()
  const card = document.querySelector('.upcoming-meetings')!
  assert.ok(card, 'a callable specialist sees the upcoming card')
  assert.ok(document.querySelector('[data-k="upcoming-conflict-m1"]')?.textContent?.includes('目前由 Lead 自動加入，勾選會改由此 Bot'))
  await click(card.querySelector('input[type="checkbox"]')!)
  await settle()
  assert.ok(document.querySelector('[data-k="meeting-replaced-notice"]')?.textContent?.includes('已改由此 Bot 自動加入，並取消 Lead 的設定'))
  assert.equal(specAuto, true)

  await unmountAll()
  useStore.setState((s) => ({ bots: s.bots.map((b) => (b.id === 'spec' ? { ...b, voiceCall: null } : b)) }))
  await mount(<UpcomingMeetings botId="spec" />)
  await settle()
  assert.equal(document.querySelector('.upcoming-meetings'), null, 'a specialist who cannot call sees no card')
})

test('the join sheet shows the conflict hint and the replacement notice', async () => {
  pinNow('2026-12-25T04:00:00Z')
  seedExpertBots()
  const at = (m: number) => new Date(Date.now() + m * 60000).toISOString()
  setUpcomingApiForTest({
    get: async () => ({
      meetings: [{ id: 'm1', title: 'Standup', start: at(-5), end: at(40), guest: true, auto: false, auto_bot_id: 'mgr', role: 'a' }],
    }),
    update: async () => ({
      meetings: [{ id: 'm1', title: 'Standup', start: at(-5), end: at(40), guest: true, auto: true, role: 'a' }],
      replaced_bot_id: 'mgr',
    }),
  })
  await mount(<><MeetingButton botId="spec" /><MeetingOverlay /></>)
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-join"]')!)
  await settle()
  assert.ok(document.querySelector('[data-k="meeting-pick-conflict-m1"]')?.textContent?.includes('目前由 Lead 自動加入，勾選會改由此 Bot'))
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-pick-row-m1"] button')!)
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-submit"]')!)
  await settle()
  assert.ok(document.querySelector('[data-k="meeting-replaced-notice"]')?.textContent?.includes('已改由此 Bot 自動加入，並取消 Lead 的設定'))
})

test('meeting settings speaking volume offers the three choices and saves output_gain_db', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  const saved: MeetingSettingsChange[] = []
  const roles: [MeetingRole, MeetingRole] = [
    { id: 'a', name: '弱雞', style: '請用台灣的說法' },
    { id: 'b', name: '若姬', style: '請用柔和的女聲，用台灣的說法' },
  ]
  setMeetingSettingsApiForTest({
    get: async () => ({ name: '弱雞', project: 'p1', output_gain_db: 3, lead_minutes: 5, roles }),
    save: async (change) => {
      saved.push(change)
      return { ok: true, settings: { name: '弱雞', project: 'p1', output_gain_db: change.output_gain_db ?? 3, lead_minutes: 5, roles } }
    },
  })
  await mount(<MeetingSettings />)
  await settle()
  assert.ok(document.body.textContent?.includes('說話音量'))
  const sel = document.querySelector<HTMLSelectElement>('[data-testid="meeting-gain"]')!
  assert.deepEqual([...sel.options].map((o) => [o.value, o.textContent]), [['0', '原音'], ['3', '+3 dB'], ['6', '+6 dB']])
  assert.equal(sel.value, '3')
  await act(async () => {
    sel.value = '6'
    sel.dispatchEvent(new Event('change', { bubbles: true }))
  })
  await settle()
  await click(document.querySelector<HTMLButtonElement>('[data-testid="meeting-name-save"]')!)
  await settle()
  assert.deepEqual(saved, [{ output_gain_db: 6 }])
})

function liveMeeting(extra: Partial<Meeting> = {}): Meeting {
  return {
    id: 'pm1',
    bot_id: 'b1',
    state: 'in_meeting',
    ready: true,
    participants: 2,
    listen: true,
    speak: 'called',
    joined_at: new Date().toISOString(),
    alone_until: null,
    ...extra,
  }
}

const k = (name: string) => document.querySelector<HTMLButtonElement>(`[data-k="${name}"]`)

test('presentation mode goes from report to questions and back, with a countdown that can be closed', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  const actions: string[] = []
  setMeetingApiForTest(
    makeFakeApi({
      setPresentation: async (action) => {
        actions.push(action)
        return liveMeeting(
          action === 'start'
            ? { presentation: 'presenting' }
            : action === 'qa'
              ? { presentation: 'qa', qa_until: new Date(Date.now() + 180000).toISOString() }
              : {},
        )
      },
    }),
  )
  await mount(<MeetingOverlay />)
  await act(async () => {
    handleMeetingFrame({ type: 'meeting', data: liveMeeting() })
    useMeetingStore.setState({ sheetOpen: true })
  })
  assert.equal(k('meeting-qa-banner'), null)
  await click(k('meeting-presentation-start')!)
  await settle()
  assert.ok(k('meeting-presenting-banner'))
  assert.equal(k('meeting-presentation-start'), null)
  await click(k('meeting-presentation-qa')!)
  await settle()
  assert.match(k('meeting-qa-banner')!.textContent ?? '', /問答中 · 1(79|80) 秒/)
  assert.match(k('meeting-bar-qa')!.textContent ?? '', /問答中/)
  await click(k('meeting-qa-close')!)
  await settle()
  assert.equal(k('meeting-qa-banner'), null)
  assert.ok(k('meeting-presentation-start'))
  assert.deepEqual(actions, ['start', 'qa', 'end'])
})

test('an open follow-up window is shown with its countdown, and presentation mode needs the called gate', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  await mount(<MeetingOverlay />)
  await act(async () => {
    handleMeetingFrame({ type: 'meeting', data: liveMeeting({ follow_up_until: new Date(Date.now() + 12000).toISOString() }) })
    useMeetingStore.setState({ sheetOpen: true })
  })
  assert.match(k('meeting-qa-banner')!.textContent ?? '', /問答中 · 1[12] 秒/)
  await act(async () => {
    handleMeetingFrame({ type: 'meeting', data: liveMeeting({ speak: 'off' }) })
  })
  assert.equal(k('meeting-qa-banner'), null)
  assert.equal(k('meeting-presentation-start'), null)
})

test('the join sheet offers joining to listen, or muted', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  const at = (minutes: number) => new Date(Date.now() + minutes * 60000).toISOString()
  const bodies: unknown[] = []
  setUpcomingApiForTest({
    get: async () => ({ meetings: [{ id: 'run', title: 'Now', start: at(-5), end: at(60), guest: true, auto: false, role: 'a' }] }),
    update: async (_bot, _id, body) => {
      bodies.push(body)
    },
  })
  await mount(<MeetingOverlay />)
  await act(async () => openMeetingSetup('b1', 'Lead'))
  await settle()
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-pick-row-run"] button')!)
  assert.equal(k('meeting-submit')!.textContent, '加入並聆聽，點名才發言')
  await click(k('meeting-join-silent')!)
  assert.equal(k('meeting-submit')!.textContent, '靜音加入')
  await click(k('meeting-submit')!)
  await settle()
  assert.deepEqual(bodies, [{ auto: true, role: 'a', silent: true }])
})

test('a caption marked later by the same seq shows what was played, and why not', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  await mount(<MeetingOverlay />)
  const line = { seq: 1, who: 'claude', text: 'answer', at: new Date().toISOString() }
  await act(async () => {
    handleMeetingFrame({ type: 'meeting', data: liveMeeting() })
    handleMeetingFrame({ type: 'meeting_caption', data: line })
    useMeetingStore.setState({ sheetOpen: true })
  })
  const tag = () => document.querySelector('.call-unheard-tag')?.textContent ?? null
  assert.equal(tag(), null)
  for (const [delivery, reason, want] of [
    ['dropped', 'not_called', '未播出 · 沒有點名'],
    ['dropped', 'off', '未播出 · 發言已關閉'],
    ['partly', 'called', '只播出一部分'],
    ['played', 'called', null],
  ] as const) {
    await act(async () => {
      handleMeetingFrame({ type: 'meeting_caption', data: { ...line, delivery, delivery_reason: reason } })
    })
    assert.equal(tag(), want)
    assert.equal(document.querySelectorAll('.call-line').length, 1)
  }
})

test('only the latest unplayed answer offers a repeat, which waits and reports a refusal', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  const asked: number[] = []
  let refuse = false
  setMeetingApiForTest(
    makeFakeApi({
      repeat: async (_seen, seq) => {
        asked.push(seq)
        if (refuse) throw new ApiError(409, { error: 'repeat_speaking' }, '409')
        return liveMeeting({ repeat_seq: seq })
      },
    }),
  )
  await mount(<MeetingOverlay />)
  const at = new Date().toISOString()
  const caption = (seq: number, delivery: string) => ({ type: 'meeting_caption', data: { seq, who: 'claude', text: `answer ${seq}`, at, delivery, delivery_reason: 'not_called' } })
  await act(async () => {
    handleMeetingFrame({ type: 'meeting', data: liveMeeting() })
    handleMeetingFrame(caption(1, 'dropped'))
    handleMeetingFrame(caption(2, 'partly'))
    useMeetingStore.setState({ sheetOpen: true })
  })
  assert.equal(document.querySelectorAll('[data-k="meeting-repeat"]').length, 1)
  await click(k('meeting-repeat')!)
  await settle()
  assert.deepEqual(asked, [2])
  assert.equal(k('meeting-repeat')!.disabled, true)
  refuse = true
  await act(async () => handleMeetingFrame({ type: 'meeting', data: liveMeeting() }))
  await click(k('meeting-repeat')!)
  await settle()
  assert.match(k('meeting-status-error')!.textContent ?? '', /正在說話/)
  await act(async () => handleMeetingFrame(caption(3, 'played')))
  assert.equal(k('meeting-repeat'), null)
})

test('the auto-join-new switch is off by default and is saved alone', async () => {
  const saved: unknown[] = []
  const roles = [{ id: 'a', name: '弱雞', style: '' }, { id: 'b', name: '若姬', style: '' }] as [MeetingRole, MeetingRole]
  setMeetingSettingsApiForTest({
    get: async () => ({ name: '弱雞', project: 'p1', lead_minutes: 5, roles }),
    save: async (change) => {
      saved.push(change)
      return { ok: true, settings: { name: '弱雞', project: 'p1', lead_minutes: 5, roles, auto_join_new: change.auto_join_new } }
    },
  })
  await mount(<MeetingSettings />)
  await settle()
  const box = document.querySelector<HTMLInputElement>('[data-testid="meeting-auto-join-new"]')!
  assert.equal(box.checked, false)
  await click(box)
  await click(document.querySelector<HTMLButtonElement>('[data-testid="meeting-name-save"]')!)
  await settle()
  assert.deepEqual(saved, [{ auto_join_new: true }])
  assert.equal(box.checked, true)
})

test('meeting lead minutes accept 1 to 15 and are saved alone', async () => {
  const saved: MeetingSettingsChange[] = []
  const roles = [
    { id: 'a' as const, name: '弱雞', style: '' },
    { id: 'b' as const, name: '若姬', style: '' },
  ] as const
  setMeetingSettingsApiForTest({
    get: async () => ({ name: '弱雞', project: '', roles: [{ ...roles[0] }, { ...roles[1] }], lead_minutes: 5 }),
    save: async (change) => {
      saved.push(change)
      return { ok: true, settings: { name: '弱雞', project: '', roles: [{ ...roles[0] }, { ...roles[1] }], lead_minutes: change.lead_minutes ?? 5 } }
    },
  })
  await mount(<MeetingSettings />)
  await settle()
  const input = document.querySelector<HTMLInputElement>('[data-testid="meeting-lead-minutes"]')!
  const save = document.querySelector<HTMLButtonElement>('[data-testid="meeting-name-save"]')!
  assert.equal(input.value, '5')
  for (const bad of ['0', '16', '2.5', '']) {
    await typeInto(input, bad)
    assert.equal(save.disabled, true, bad)
    assert.ok(document.body.textContent?.includes('請填 1 到 15 的整數'), bad)
  }
  for (const good of ['1', '15']) {
    await typeInto(input, good)
    assert.equal(save.disabled, false, good)
  }
  await click(save)
  await settle()
  assert.deepEqual(saved, [{ lead_minutes: 15 }])
})

test('a ticked meeting closed to guests warns once, an unticked one only asks to open the link', async () => {
  pinNow('2026-12-25T04:00:00Z')
  seedBot('b1', 'Lead', READY_PHONE)
  const at = (m: number) => new Date(Date.now() + m * 60000).toISOString()
  setUpcomingApiForTest({
    get: async () => ({
      meetings: [
        { id: 'on', title: 'Ticked', start: at(3), end: at(40), guest: false, auto: true, role: 'a', failure: 'guest_disabled' },
        { id: 'off', title: 'Unticked', start: at(10), end: at(45), guest: false, auto: false, role: 'a' },
      ],
    }),
    update: async () => {},
  })
  const { UpcomingMeetings } = await import('./UpcomingMeetings')
  const check = (on: Element, off: Element) => {
    assert.equal(on.textContent?.split('訪客無法加入，請開放訪客或手動處理').length, 2)
    assert.ok(!on.textContent?.includes('訪客連結還沒開'))
    assert.ok(off.textContent?.includes('訪客連結還沒開，請先到會議裡打開'))
    assert.ok(!off.textContent?.includes('訪客無法加入'))
  }
  await mount(<><UpcomingMeetings botId="b1" /><MeetingButton botId="b1" /><MeetingOverlay /></>)
  await settle()
  const rows = document.querySelectorAll('.upcoming-meetings .upcoming-row')
  check(rows[0], rows[1])
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-join"]')!)
  await settle()
  check(document.querySelector('[data-k="meeting-pick-row-on"]')!, document.querySelector('[data-k="meeting-pick-row-off"]')!)
})

test('slides panel appears only in a ready in-meeting meeting and uploads pages before sharing', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  const calls: string[] = []
  const slideState = { sharing: false, page: 1, pages: 0, error: false }
  setMeetingApiForTest(makeFakeApi({
    slides: async (cmd, label) => {
      calls.push(label ? `${cmd}:${label}` : cmd)
      if (cmd === 'state') return { ...slideState }
      if (cmd === 'buttons') return ['分享畫面', '其他分享']
      if (cmd === 'share') {
        slideState.sharing = true
        slideState.page = 1
        return { ok: true }
      }
      if (cmd === 'next') {
        slideState.page = Math.min(slideState.pages, slideState.page + 1)
        return true
      }
      if (cmd === 'previous') {
        slideState.page = Math.max(1, slideState.page - 1)
        return true
      }
      if (cmd === 'stop') {
        slideState.sharing = false
        return true
      }
      return true
    },
    slidesPagesBegin: async () => {
      calls.push('begin')
      return true
    },
    slidesPagesPut: async (n) => {
      calls.push(`put:${n}`)
      return true
    },
    slidesPagesFinish: async () => {
      calls.push('finish')
      slideState.pages = 2
      slideState.page = 1
      return 2
    },
    convertSlides: async () => [new Blob(['a'], { type: 'image/jpeg' }), new Blob(['b'], { type: 'image/jpeg' })],
    outboxFiles: async () => [{ name: '簡報.pdf', size: 2048 }],
    outboxFileBlob: async () => new Blob(['pdf'], { type: 'application/pdf' }),
  }))
  await mount(<MeetingOverlay />)
  const base: Meeting = {
    id: 'm-slides',
    bot_id: 'b1',
    state: 'in_meeting',
    ready: true,
    participants: 2,
    listen: false,
    speak: 'off',
    joined_at: new Date().toISOString(),
    alone_until: null,
    met: true,
  }
  const show = async (m: Meeting) => {
    await act(async () => {
      handleMeetingFrame({ type: 'meeting', data: m })
      useMeetingStore.setState({ sheetOpen: true })
    })
    await settle()
  }
  const panel = () => document.querySelector('[data-k="meeting-slides"]')
  const status = () => document.querySelector('[data-k="meeting-slide-state"]')?.textContent ?? ''

  await show(base)
  assert.equal(panel(), null)
  await show({ ...base, slides: true, state: 'joining' })
  assert.equal(panel(), null)
  await show({ ...base, slides: true, ready: false })
  assert.equal(panel(), null)

  await show({ ...base, slides: true })
  assert.ok(panel())
  assert.ok(status().includes('尚未準備簡報'))
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-slides-open"]')!)
  await settle()
  const outboxBtn = document.querySelector<HTMLButtonElement>('[data-k="meeting-slide-outbox"]')!
  assert.ok(outboxBtn)
  assert.equal(outboxBtn.textContent, '簡報.pdf')
  await click(outboxBtn)
  await settle()
  const joined = calls.join(',')
  assert.ok(joined.includes('begin,put:1,put:2,finish,share'), joined)
  assert.equal(document.querySelector('[data-k="meeting-slide-outbox"]'), null)
  assert.ok(status().includes('分享中 · 1/2'), status())
  assert.ok(document.querySelector('[data-k="meeting-slide-thumb"]'))
  const prev = document.querySelector<HTMLButtonElement>('[data-k="meeting-slide-prev"]')!
  assert.equal(prev.disabled, true)
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-slide-next"]')!)
  await settle()
  assert.ok(status().includes('分享中 · 2/2'), status())
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-slide-stop"]')!)
  await settle()
  const deck = document.querySelector('[data-k="meeting-deck"]')!
  assert.ok(deck.textContent?.includes('簡報.pdf') && deck.textContent.includes('2 頁'), deck.textContent ?? '')
  assert.ok(document.querySelector('[data-k="meeting-slide-share"]'))
})


test('slides row polls state every 2s without overlapping requests', async () => {
  seedBot('b1', 'Lead', READY_PHONE)
  const ticks = new Map<number, () => void>()
  const cleared: unknown[] = []
  let nextId = 1
  const realSetInterval = window.setInterval
  const realClearInterval = window.clearInterval
  window.setInterval = ((fn: () => void, ms?: number) => {
    const id = nextId++
    if (ms === 2000) ticks.set(id, fn)
    return id
  }) as typeof window.setInterval
  window.clearInterval = ((id: number) => {
    cleared.push(id)
    ticks.delete(id)
  }) as typeof window.clearInterval
  try {
    let stateCalls = 0
    const pending: { resolve: ((v: unknown) => void) | null } = { resolve: null }
    setMeetingApiForTest(makeFakeApi({
      slides: async (cmd) => {
        if (cmd === 'state') {
          stateCalls++
          return new Promise((res) => {
            pending.resolve = res
          })
        }
        return true
      },
    }))
    await mount(<MeetingOverlay />)
    const base: Meeting = {
      id: 'm-poll',
      bot_id: 'b1',
      state: 'in_meeting',
      ready: true,
      participants: 2,
      listen: false,
      speak: 'off',
      joined_at: new Date().toISOString(),
      alone_until: null,
      met: true,
      slides: true,
    }
    await act(async () => {
      handleMeetingFrame({ type: 'meeting', data: base })
      useMeetingStore.setState({ sheetOpen: true })
    })
    await settle()
    assert.equal(ticks.size, 1)
    const tick: () => void = [...ticks.values()][0] ?? (() => {})
    const mountCalls = stateCalls
    assert.ok(mountCalls >= 1)
    tick()
    assert.equal(stateCalls, mountCalls, 'a tick during a pending request must not overlap')
    pending.resolve?.({ sharing: true, page: 2, pages: 2, error: false })
    await settle()
    tick()
    assert.equal(stateCalls, mountCalls + 1)
    pending.resolve?.({ sharing: true, page: 2, pages: 2, error: false })
    await settle()
    assert.ok(document.querySelector('[data-k="meeting-slide-state"]')?.textContent?.includes('分享中 · 2/2'))
    await unmountAll()
    assert.ok(cleared.length >= 1, 'interval must be cleared on unmount')
  } finally {
    window.setInterval = realSetInterval
    window.clearInterval = realClearInterval
  }
})


function fakeTicks() {
  const ticks = new Map<number, () => void>()
  let nextId = 1
  const realSet = window.setInterval
  const realClear = window.clearInterval
  window.setInterval = ((fn: () => void, ms?: number) => {
    const id = nextId++
    if (ms === 2000) ticks.set(id, fn)
    return id
  }) as typeof window.setInterval
  window.clearInterval = ((id: number) => {
    ticks.delete(id)
  }) as typeof window.clearInterval
  return {
    async tick(times = 1) {
      for (let i = 0; i < times; i++) {
        ;[...ticks.values()][0]?.()
        await settle()
      }
    },
    restore() {
      window.setInterval = realSet
      window.clearInterval = realClear
    },
  }
}

const DECK = { id: 'd1', bot_id: 'b1', bot_name: 'R.lead', project_id: 'p', filename: '很長的專案進度簡報.pdf', content_type: 'application/pdf', size_bytes: 10, pages: 12, staged_at: '', expires_at: '' }

interface RigState {
  sharing: boolean
  page: number
  pages: number
  error: boolean
  phase?: string
  ended?: string | null
}

async function slidesRig(opts: { state?: Partial<RigState>; api?: Partial<MeetingApiClient>; share?: () => unknown } = {}) {
  seedBot('b1', 'Lead', READY_PHONE)
  const calls: string[] = []
  const state: RigState = { sharing: false, page: 1, pages: 0, error: false, ...opts.state }
  let uploaded = 0
  setMeetingApiForTest(makeFakeApi({
    slides: async (cmd, label) => {
      if (cmd === 'state') return { ...state }
      calls.push(label ? `${cmd}:${label}` : cmd)
      if (cmd === 'share') return opts.share ? opts.share() : { ok: true }
      if (cmd === 'buttons') return ['分享畫面', '其他分享']
      return true
    },
    slidesPagesPut: async (n) => {
      uploaded = n
      calls.push(`put:${n}`)
      return true
    },
    slidesPagesFinish: async () => (state.pages = uploaded),
    convertSlides: async (files) => {
      calls.push(`convert:${files[0]!.name}:${files[0]!.type}`)
      return [new Blob(['a'], { type: 'image/jpeg' })]
    },
    stagedSlides: async () => DECK,
    ...opts.api,
  }))
  await mount(<MeetingOverlay />)
  await act(async () => {
    handleMeetingFrame({ type: 'meeting', data: { id: 'm-rig', bot_id: 'b1', state: 'in_meeting', ready: true, participants: 2, listen: false, speak: 'off', joined_at: new Date().toISOString(), alone_until: null, met: true, slides: true } })
    useMeetingStore.setState({ sheetOpen: true })
  })
  await settle()
  const q = (k: string) => document.querySelector<HTMLButtonElement>(`[data-k="${k}"]`)
  const press = async (k: string) => {
    await click(q(k)!)
    await settle()
  }
  const status = () => q('meeting-slide-state')?.textContent ?? ''
  const panelButtons = () => [...document.querySelectorAll<HTMLButtonElement>('[data-k="meeting-slides"] button')]
  const starts = () => panelButtons().filter((b) => b.textContent === '開始分享')
  const primaries = () => panelButtons().filter((b) => b.classList.contains('primary')).map((b) => b.textContent)
  return { calls, state, q, press, status, starts, primaries }
}

test('no deck: one primary button opens the picker', async () => {
  const { q, press, status, starts, primaries } = await slidesRig({ api: { stagedSlides: async () => null } })
  assert.equal(status(), '尚未準備簡報')
  assert.deepEqual(primaries(), ['選擇簡報'])
  assert.equal(starts().length, 0)
  assert.equal(q('meeting-slide-file'), null)
  await press('meeting-slides-open')
  assert.ok(q('meeting-slide-file'))
})

test('a prepared deck has one start button and one tap uploads it and shares', async () => {
  const { calls, q, press, starts, primaries } = await slidesRig()
  const card = q('meeting-staged')!
  for (const text of ['R.lead', '很長的專案進度簡報.pdf', '12 頁', '更換', '移除']) assert.ok(card.textContent?.includes(text), text)
  assert.equal(card.querySelector('[title]')?.getAttribute('title'), '很長的專案進度簡報.pdf')
  assert.equal(starts().length, 1)
  assert.deepEqual(primaries(), ['開始分享'])
  assert.equal(q('meeting-slides-open'), null)
  assert.equal(q('meeting-slide-file'), null)
  await press('meeting-staged-share')
  assert.deepEqual(calls, ['convert:很長的專案進度簡報.pdf:application/pdf', 'put:1', 'share'])
})

test('choosing a device file closes the picker and shares in one tap', async () => {
  const { calls, q, press } = await slidesRig({ api: { stagedSlides: async () => null } })
  await press('meeting-slides-open')
  const input = document.querySelector<HTMLInputElement>('[data-k="meeting-slide-file"]')!
  Object.defineProperty(input, 'files', { configurable: true, value: [new File(['x'], 'a.png', { type: 'image/png' })] })
  await act(async () => {
    input.dispatchEvent(new window.Event('change', { bubbles: true }))
  })
  await settle()
  assert.equal(q('meeting-slide-file'), null)
  assert.deepEqual(calls, ['convert:a.png:image/png', 'put:1', 'share'])
})

test('start stays disabled until sharing is confirmed and buttons are not fetched meanwhile', async () => {
  const clock = fakeTicks()
  try {
    const { calls, state, press, status, starts } = await slidesRig()
    await press('meeting-staged-share')
    state.phase = 'starting'
    await clock.tick(8)
    assert.equal(status(), '正在分享簡報…')
    assert.equal(starts().length, 1)
    assert.equal(starts()[0]!.disabled, true)
    assert.ok(!calls.includes('buttons'))
    Object.assign(state, { sharing: true, phase: 'sharing' })
    await clock.tick()
    assert.equal(status(), '分享中 · 1/1')
    assert.equal(starts().length, 0)
  } finally {
    clock.restore()
  }
})

test('a press that never starts ends with the no-start text and no choices', async () => {
  const clock = fakeTicks()
  try {
    const { state, press, status, starts } = await slidesRig({ state: { pages: 2 }, api: { stagedSlides: async () => null } })
    await press('meeting-slide-share')
    assert.equal(document.querySelectorAll('[data-k="meeting-slide-label"]').length, 0)
    assert.ok(status().includes('正在分享簡報…'), status())
    state.phase = 'starting'
    const realNow = Date.now
    const pressedAt = realNow()
    Date.now = () => pressedAt + 11000
    try {
      await clock.tick(2)
    } finally {
      Date.now = realNow
    }
    assert.ok(status().includes('會議頁面沒有開始分享，請再試一次'), status())
    assert.equal(document.querySelectorAll('[data-k="meeting-slide-label"]').length, 0)
    assert.equal(starts().length, 1)
    assert.equal(starts()[0]!.disabled, false)
    Object.assign(state, { sharing: true, phase: 'sharing' })
    await clock.tick()
    assert.equal(status(), '分享中 · 1/2')
  } finally {
    clock.restore()
  }
})

for (const [phase, ended, message] of [['lost', 'replaced', '分享已中斷（畫面被其他分享取代）· 第 2 頁'], ['idle', 'ended_other', '分享已中斷 · 第 2 頁']] as const) {
  test(`phase ${phase} with ${ended} shows lost with resume and a way to change the deck`, async () => {
    const { q, press, status, primaries } = await slidesRig({ state: { pages: 3, page: 2, phase, ended } })
    assert.equal(status(), message)
    assert.deepEqual(primaries(), ['恢復分享'])
    assert.equal(q('meeting-slide-file'), null)
    await press('meeting-slides-change')
    assert.ok(q('meeting-slide-file'))
  })
}

test('wait keeps the panel in starting with no choices', async () => {
  const { press, status, starts } = await slidesRig({ state: { pages: 2 }, api: { stagedSlides: async () => null }, share: () => ({ ok: false, reason: 'wait' }) })
  await press('meeting-slide-share')
  assert.ok(status().includes('正在分享簡報…'), status())
  assert.equal(document.querySelectorAll('[data-k="meeting-slide-label"]').length, 0)
  assert.equal(starts()[0]!.disabled, true)
})

test('page_reset ends starting with the reset text and an enabled start button', async () => {
  const clock = fakeTicks()
  try {
    const { state, press, status, starts } = await slidesRig({ state: { pages: 2 }, api: { stagedSlides: async () => null }, share: () => ({ ok: false, reason: 'page_reset' }) })
    await press('meeting-slide-share')
    assert.ok(status().includes('會議頁面已重設，請再按一次開始分享'), status())
    state.phase = 'starting'
    await clock.tick()
    assert.ok(status().includes('會議頁面已重設，請再按一次開始分享'), status())
    assert.equal(starts()[0]!.disabled, false)
  } finally {
    clock.restore()
  }
})

test('uncertain keeps the controls with a disabled retry and no start', async () => {
  const { q, status, starts, primaries } = await slidesRig({ state: { sharing: true, pages: 3, page: 2, phase: 'unknown' } })
  assert.equal(status(), '正在確認分享狀態…')
  assert.equal(starts().length, 0)
  assert.deepEqual(primaries(), ['重試'])
  assert.equal(q('meeting-slide-retry')!.disabled, true)
  for (const k of ['meeting-slide-prev', 'meeting-slide-next', 'meeting-slide-stop']) assert.equal(q(k)!.disabled, false, k)
})

test('sharing has next as the only primary button', async () => {
  const { starts, primaries, status } = await slidesRig({ state: { sharing: true, pages: 12, phase: 'sharing' } })
  assert.equal(status(), '分享中 · 1/12')
  assert.equal(starts().length, 0)
  assert.deepEqual(primaries(), ['下一頁'])
})

for (const ended of ['stopped_by_page', 'detached']) {
  test(`a share lost as ${ended} resumes with one button`, async () => {
    const { calls, press, status, starts, primaries } = await slidesRig({ state: { pages: 3, page: 2, phase: 'lost', ended } })
    assert.equal(status(), '分享已中斷（會議頁面停止了分享）· 第 2 頁')
    assert.equal(starts().length, 0)
    assert.deepEqual(primaries(), ['恢復分享'])
    await press('meeting-slide-resume')
    assert.deepEqual(calls, ['share'])
  })
}

test('removing the prepared deck clears it', async () => {
  let removed = 0
  const { q, press, status } = await slidesRig({ api: { deleteStagedSlides: async () => void removed++ } })
  await press('meeting-staged-remove')
  assert.equal(removed, 1)
  assert.equal(q('meeting-staged'), null)
  assert.equal(status(), '尚未準備簡報')
})

test('an HTTP 400 is not reported as a missing deck', async () => {
  const { press, status } = await slidesRig({
    state: { pages: 2 },
    api: { stagedSlides: async () => null },
    share: () => {
      throw new ApiError(400, { error: 'invalid_meeting' }, '400')
    },
  })
  await press('meeting-slide-share')
  assert.equal(status(), '操作失敗')
})

for (const [code, message] of [[404, '檔案已過期或不存在'], [409, '這份投影片屬於另一個專案']] as const) {
  test(`a prepared deck refused with ${code} is not shared and says why`, async () => {
    let asked = 0
    const { calls, q, press, status } = await slidesRig({
      api: {
        stagedSlidesFile: async () => {
          throw Object.assign(new Error('refused'), { status: code })
        },
        stagedSlides: async () => (asked++ ? null : DECK),
      },
    })
    await press('meeting-staged-share')
    assert.deepEqual(calls, [])
    assert.ok(status().startsWith(message), status())
    assert.equal(q('meeting-staged'), null)
    assert.ok(q('meeting-slide-file'))
  })
}

test('the download names the shown deck', async () => {
  const asked: string[] = []
  const { calls, press } = await slidesRig({
    api: {
      stagedSlidesFile: async (id) => {
        asked.push(id)
        return new Blob(['x'])
      },
    },
  })
  await press('meeting-staged-share')
  assert.deepEqual(asked, ['d1'])
  assert.ok(calls.includes('share'))
})

test('a replaced deck refreshes the card and is not shared', async () => {
  let current = DECK
  const { calls, q, press, status } = await slidesRig({
    api: {
      stagedSlides: async () => current,
      stagedSlidesFile: async () => {
        current = { ...DECK, id: 'd2', filename: '新版簡報.pdf' }
        throw new ApiError(409, { error: 'staged_slides_changed' }, '409')
      },
    },
  })
  await press('meeting-staged-share')
  assert.deepEqual(calls, [])
  assert.equal(status(), '簡報已更新，請確認檔名後再按「開始分享」')
  assert.ok(q('meeting-staged')!.textContent!.includes('新版簡報.pdf'))
  assert.equal(q('meeting-slide-file'), null)
  assert.equal(q('meeting-staged-share')!.disabled, false)
})

test('the prepared card says the deck goes with the meeting and its picker says choosing shares', async () => {
  const { q, press } = await slidesRig()
  assert.ok(q('meeting-staged')!.textContent!.includes('會議結束後自動移除，彩排後需請 Bot 重新準備'))
  await press('meeting-slides-change')
  assert.equal(q('meeting-slides-replace-note')!.textContent, '選好檔案後會直接開始分享')
})

test('a lost share picker says choosing shares', async () => {
  const { q, press } = await slidesRig({ state: { pages: 3, page: 2, phase: 'lost', ended: 'detached' } })
  await press('meeting-slides-change')
  assert.equal(q('meeting-slides-replace-note')!.textContent, '選好檔案後會直接開始分享')
})

test('the first picker has no replacement note', async () => {
  const { q, press } = await slidesRig({ api: { stagedSlides: async () => null } })
  await press('meeting-slides-open')
  assert.equal(q('meeting-slides-replace-note'), null)
})

test('the mock prepared deck is a real three page PDF shown as 1/3 then 2/3', async () => {
  const pdfjs = await import('pdfjs-dist/legacy/build/pdf.mjs')
  resetMockMeeting()
  pushMockMeetingState({ id: 'm-pdf', bot_id: 'b1', state: 'in_meeting', ready: true, participants: 2, listen: false, speak: 'off', joined_at: new Date().toISOString(), alone_until: null, met: true, slides: true })
  seedBot('b1', 'Lead', READY_PHONE)
  setMeetingApiForTest({
    ...mockMeetingClient,
    convertSlides: async (files) => {
      const task = pdfjs.getDocument({ data: new Uint8Array(await files[0]!.arrayBuffer()) })
      const doc = await task.promise
      const pages = Array.from({ length: doc.numPages }, () => new Blob(['x'], { type: 'image/jpeg' }))
      await task.destroy()
      return pages
    },
  })
  await mount(<MeetingOverlay />)
  await act(async () => {
    handleMeetingFrame({ type: 'meeting', data: (await mockMeetingClient.get())! })
    useMeetingStore.setState({ sheetOpen: true })
  })
  await settle()
  const status = () => document.querySelector('[data-k="meeting-slide-state"]')?.textContent ?? ''
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-staged-share"]')!)
  for (let i = 0; i < 200 && !status().includes('1/3'); i++) await act(async () => void (await new Promise((r) => setTimeout(r, 25))))
  assert.equal(status(), '分享中 · 1/3')
  await click(document.querySelector<HTMLButtonElement>('[data-k="meeting-slide-next"]')!)
  await settle()
  assert.equal(status(), '分享中 · 2/3')
  resetMockMeeting()
})

test('a refused page turn says so and keeps the controls', async () => {
  const { q, press, status } = await slidesRig({
    state: { sharing: true, phase: 'sharing', pages: 3, page: 2 },
    api: { slides: async (cmd) => (cmd === 'state' ? { sharing: true, phase: 'sharing', pages: 3, page: 2, error: false } : { ok: false, reason: 'write_failed' }) },
  })
  await press('meeting-slide-next')
  assert.ok(status().includes('畫面更新失敗，仍顯示上一頁'), status())
  assert.ok(status().includes('分享中 · 2/3'), status())
  assert.equal(q('meeting-slide-next')!.disabled, false)
})

test('every slides request carries the meeting and its deck, and a stale tab drops the deck quietly', async () => {
  const seen: string[] = []
  let stale = false
  let pages = 0
  const { press, status, q } = await slidesRig({
    api: {
      slides: async (cmd, _label, at) => {
        seen.push(`${cmd}:${at?.meetingId}:${at?.deck}`)
        if (stale && cmd !== 'state') throw Object.assign(new Error('409'), { status: 409, body: { error: 'deck_changed' } })
        return cmd === 'state' ? { sharing: pages > 0, phase: pages > 0 ? 'sharing' : 'idle', pages, page: 1, error: false } : { ok: true }
      },
      slidesPagesBegin: async (meetingId) => {
        seen.push(`begin:${meetingId}`)
        return { deck: 4 }
      },
      slidesPagesPut: async (n, _jpeg, at) => {
        seen.push(`put${n}:${at.meetingId}:${at.deck}`)
        return true
      },
      slidesPagesFinish: async (at) => {
        seen.push(`finish:${at.meetingId}:${at.deck}`)
        return (pages = 2)
      },
    },
  })
  await press('meeting-staged-share')
  for (const want of ['state:m-rig:0', 'begin:m-rig', 'put1:m-rig:4', 'finish:m-rig:4', 'share:m-rig:4']) assert.ok(seen.includes(want), `${want} in ${seen.join(' ')}`)
  stale = true
  await press('meeting-slide-next')
  assert.ok(!status().includes('失敗'), status())
  assert.equal(seen.at(-1), 'next:m-rig:4')
  assert.ok(status().includes('此簡報已由其他頁面更換'), status())
  for (const k of ['meeting-slide-next', 'meeting-slide-prev', 'meeting-slide-share', 'meeting-slide-resume']) assert.equal(q(k), null, k)
  assert.ok(q('meeting-slide-stop'))
  stale = false
  await press('meeting-slides-change')
  const input = document.querySelector<HTMLInputElement>('[data-k="meeting-slide-file"]')!
  Object.defineProperty(input, 'files', { configurable: true, value: [new File(['x'], 'a.png', { type: 'image/png' })] })
  seen.length = 0
  await act(async () => {
    input.dispatchEvent(new window.Event('change', { bubbles: true }))
  })
  await settle()
  assert.ok(seen.includes('share:m-rig:4'), seen.join(' '))
  assert.ok(!status().includes('此簡報已由其他頁面更換'), status())
  assert.ok(q('meeting-slide-next'))
})

const chooseFile = async () => {
  const input = document.querySelector<HTMLInputElement>('[data-k="meeting-slide-file"]')!
  Object.defineProperty(input, 'files', { configurable: true, value: [new File(['x'], 'a.png', { type: 'image/png' })] })
  await act(async () => {
    input.dispatchEvent(new window.Event('change', { bubbles: true }))
  })
  await settle()
}

const deckChanged = () => Object.assign(new Error('409'), { status: 409, body: { error: 'deck_changed' } })

for (const [name, shown, kept] of [
  ['an upload another tab superseded keeps the own deck that is still the current one', 1, true],
  ['an upload another tab superseded drops the own deck once the other one replaced it', 3, false],
] as const) {
  test(name, async () => {
    const seen: string[] = []
    let begun = 0
    let current = 0
    let phase = 'idle'
    const { press, status, q } = await slidesRig({
      api: {
        stagedSlides: async () => null,
        slides: async (cmd, _label, at) => {
          if (cmd !== 'state') seen.push(`${cmd}:${at?.deck}`)
          if (cmd !== 'stop' && at?.deck && at.deck !== current) throw deckChanged()
          if (cmd === 'share') phase = 'sharing'
          if (cmd === 'stop') phase = 'idle'
          return cmd === 'state' ? { sharing: phase === 'sharing', phase, pages: current ? 3 : 0, page: 1, error: false } : { ok: true }
        },
        slidesPagesBegin: async () => ({ deck: ++begun }),
        slidesPagesPut: async () => {
          if (begun === 1) return true
          current = shown
          throw deckChanged()
        },
        slidesPagesFinish: async () => {
          current = 1
          return 3
        },
      },
    })
    await press('meeting-slides-open')
    await chooseFile()
    assert.equal(status(), '分享中 · 1/3')
    await press('meeting-slide-stop')
    await press('meeting-slides-change')
    await chooseFile()
    assert.equal(status().includes('此簡報已由其他頁面更換'), !kept, status())
    assert.equal(status().includes('操作失敗'), kept, status())
    assert.equal(q('meeting-slide-share') !== null, kept)
    if (!kept) return
    await press('meeting-slide-share')
    assert.equal(seen.at(-1), 'share:1')
    assert.equal(status(), '分享中 · 1/3')
  })
}

test('an unconfirmed send is a quiet note until frames rise, and a failed restore disables turning', async () => {
  const clock = fakeTicks()
  try {
    const state: Record<string, unknown> = { sharing: true, phase: 'sharing', pages: 3, page: 2, error: false }
    let answer: unknown = { ok: true, sent: false }
    const { q, press, status } = await slidesRig({ api: { slides: async (cmd) => (cmd === 'state' ? { ...state } : answer) } })
    await press('meeting-slide-next')
    assert.ok(status().includes('已換頁，尚未確認送出'), status())
    state.turn_sent = true
    await clock.tick()
    assert.ok(!status().includes('已換頁'), status())
    state.turn_sent = false
    state.screen_unknown = true
    answer = { ok: false, reason: 'restore_failed' }
    await press('meeting-slide-next')
    assert.equal(status(), '換頁失敗，請停止分享後重新開始')
    assert.equal(q('meeting-slide-next')!.disabled, true)
    assert.equal(q('meeting-slide-prev')!.disabled, true)
    assert.equal(q('meeting-slide-stop')!.disabled, false)
  } finally {
    clock.restore()
  }
})

test('minimising and reopening the sheet keeps the deck number and the mark, per meeting', async () => {
  const seen: string[] = []
  let stale = false
  let pages = 0
  const { press, q } = await slidesRig({
    api: {
      slides: async (cmd, _label, at) => {
        seen.push(`${cmd}:${at?.meetingId}:${at?.deck}`)
        if (stale && cmd === 'next') throw Object.assign(new Error('409'), { status: 409, body: { error: 'deck_changed' } })
        return cmd === 'state' ? { sharing: pages > 0, phase: pages > 0 ? 'sharing' : 'idle', pages, page: 2, error: false } : { ok: true }
      },
      slidesPagesBegin: async () => ({ deck: 4 }),
      slidesPagesPut: async () => true,
      slidesPagesFinish: async () => (pages = 3),
    },
  })
  const reopen = async () => {
    await act(async () => useMeetingStore.setState({ sheetOpen: false }))
    await settle()
    assert.equal(q('meeting-slides'), null)
    await act(async () => useMeetingStore.setState({ sheetOpen: true }))
    await settle()
  }
  await press('meeting-staged-share')
  await reopen()
  await press('meeting-slide-next')
  assert.ok(seen.includes('next:m-rig:4'), seen.join(' '))
  stale = true
  await press('meeting-slide-next')
  await reopen()
  seen.length = 0
  for (const k of ['meeting-slide-next', 'meeting-slide-prev', 'meeting-slide-share', 'meeting-slide-resume']) assert.equal(q(k), null, k)
  assert.ok(q('meeting-slide-stop'))
  assert.ok(seen.every((s) => s.startsWith('state:')), seen.join(' '))
  stale = false
  await act(async () => {
    handleMeetingFrame({ type: 'meeting', data: { id: 'm-next', bot_id: 'b1', state: 'in_meeting', ready: true, participants: 2, listen: false, speak: 'off', joined_at: new Date().toISOString(), alone_until: null, met: true, slides: true } })
  })
  await settle()
  await reopen()
  await press('meeting-slide-next')
  assert.ok(seen.includes('next:m-next:0'), seen.join(' '))
})

test('far-off meetings collapse to a floating icon; its states, list, dismissal and the near-meeting card', async () => {
  pinNow('2026-12-25T04:00:00Z')
  const { UpcomingMeetings } = await import('./UpcomingMeetings')
  const { MeetingFloatSlot } = await import('./floatSlot')
  seedBot('lead', 'Lead', READY_PHONE)
  useStore.setState({ userTimeZone: 'UTC' })
  const at = (minutes: number) => new Date(Date.now() + minutes * 60000).toISOString()
  const item = (id: string, start: number, more: Partial<UpcomingItem> = {}): UpcomingItem => ({
    id, title: `Item ${id}`, start: at(start), end: at(start + 30), guest: true, auto: false, role: 'a', ...more,
  })
  let list: UpcomingItem[] = []
  setUpcomingApiForTest({ get: async () => ({ meetings: list }), update: async () => {} })
  const fab = () => document.querySelector<HTMLButtonElement>('.meeting-fab')
  const pop = () => document.querySelector('.upcoming-meetings.is-pop')
  const badge = () => fab()!.querySelector('.meeting-fab-badge')?.textContent
  const show = async (next: UpcomingItem[]) => {
    await unmountAll()
    list = next
    await mount(<><MeetingFloatSlot botId="lead" /><UpcomingMeetings botId="lead" /></>)
    await settle()
  }

  await show([])
  assert.equal(fab(), null)

  await show([item('a', 180), item('b', 240, { guest: false })])
  assert.equal(document.querySelector('.upcoming-meetings'), null)
  assert.equal(fab()!.className, 'meeting-fab is-idle')
  assert.equal(badge(), '2')
  assert.equal(fab()!.getAttribute('aria-label'), '今天還有 2 場會議')

  await show([item('a', 180, { auto: true }), item('s', 200, { skipped: true })])
  assert.equal(fab()!.className, 'meeting-fab is-auto')
  assert.equal(badge(), '1')
  assert.equal(fab()!.getAttribute('aria-label'), '今天還有 1 場會議 · 1 場自動加入 · 已略過 1')
  assert.equal(fab()!.querySelector('.meeting-fab-text')?.textContent, '1 場會議 · 1 自動')

  await show([item('a', 180, { auto: true, guest: false })])
  assert.equal(fab()!.className, 'meeting-fab is-warn')
  assert.equal(badge(), '!')
  assert.equal(fab()!.getAttribute('aria-label'), '今天還有 1 場會議 · 1 場自動加入 · 有會議無法自動加入')

  await show([item('s', 200, { skipped: true, auto: true, guest: false })])
  assert.equal(fab()!.className, 'meeting-fab is-idle')
  assert.equal(badge(), undefined)
  assert.equal(fab()!.getAttribute('aria-label'), '已略過 1')

  await click(fab()!)
  assert.equal(fab()!.getAttribute('aria-expanded'), 'true')
  assert.ok(pop()!.querySelector('[data-k="upcoming-skip-s"]'))
  await act(async () => { document.body.dispatchEvent(new window.KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true })) })
  assert.equal(pop(), null)
  assert.equal(document.activeElement, fab())

  await click(fab()!)
  await act(async () => { pop()!.dispatchEvent(new window.Event('pointerdown', { bubbles: true })) })
  assert.ok(pop())
  await act(async () => { document.body.dispatchEvent(new window.Event('pointerdown', { bubbles: true })) })
  assert.equal(pop(), null)

  await click(fab()!)
  await click(document.querySelector<HTMLButtonElement>('[data-k="upcoming-pop-close"]')!)
  assert.equal(pop(), null)

  await show([item('n', 10), item('a', 180)])
  assert.equal(fab(), null)
  assert.ok(document.querySelector('.upcoming-meetings')!.textContent?.includes('Item n'))
})

test('a save result shows outside the closed list, and Esc and taps belong to a dialog opened above it', async () => {
  pinNow('2026-12-25T04:00:00Z')
  const { UpcomingMeetings } = await import('./UpcomingMeetings')
  const { MeetingFloatSlot } = await import('./floatSlot')
  const { ConfirmDialog } = await import('../components/ConfirmDialog')
  seedBot('lead', 'Lead', READY_PHONE)
  const at = (minutes: number) => new Date(Date.now() + minutes * 60000).toISOString()
  const list: UpcomingItem[] = [{ id: 'a', title: 'Item a', start: at(180), end: at(210), guest: true, auto: false, role: 'a' }]
  let finish: (ok: boolean) => void = () => {}
  setUpcomingApiForTest({
    get: async () => ({ meetings: list }),
    update: () => new Promise((done, fail) => {
      finish = ok => (ok ? done({ meetings: list, replaced_bot_id: 'other' }) : fail(new Error('no')))
    }),
  })
  let openDialog: (open: boolean) => void = () => {}
  function Outside() {
    const [open, setOpen] = useState(false)
    openDialog = setOpen
    return <ConfirmDialog open={open} title="Sure?" body="Really" confirmLabel="Yes" onConfirm={() => setOpen(false)} onCancel={() => setOpen(false)} />
  }
  await mount(<><MeetingFloatSlot botId="lead" /><UpcomingMeetings botId="lead" /><Outside /></>)
  await settle()
  const fab = () => document.querySelector<HTMLButtonElement>('.meeting-fab')!
  const pop = () => document.querySelector('.upcoming-meetings.is-pop')
  const tickAndClose = async () => {
    await click(fab())
    await click(pop()!.querySelector<HTMLInputElement>('.upcoming-choice:not(.upcoming-skip) input')!)
    await click(fab())
    assert.equal(pop(), null)
  }

  await tickAndClose()
  await act(async () => { finish(false) })
  await settle()
  assert.equal(document.querySelectorAll('[role="alert"]').length, 1)
  assert.ok(document.querySelector('.upcoming-meetings [role="alert"]')?.textContent?.includes('無法更新自動加入設定'))

  await tickAndClose()
  await act(async () => { finish(true) })
  await settle()
  assert.equal(document.querySelectorAll('[data-k="meeting-replaced-notice"]').length, 1)

  await click(fab())
  assert.equal(document.querySelectorAll('[data-k="meeting-replaced-notice"]').length, 1)
  await act(async () => { openDialog(true) })
  await settle()
  const inDialog = document.querySelector<HTMLButtonElement>('.confirm-backdrop button')!
  await act(async () => { inDialog.dispatchEvent(new window.Event('pointerdown', { bubbles: true })) })
  assert.ok(pop())
  assert.notEqual(document.activeElement, fab())
  const escape = (target: Element) => act(async () => {
    target.dispatchEvent(new window.KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }))
  })
  await escape(inDialog)
  assert.equal(document.querySelector('.confirm-backdrop'), null)
  assert.ok(pop())
  await escape(document.body)
  assert.equal(pop(), null)
  assert.equal(document.activeElement, fab())
})
