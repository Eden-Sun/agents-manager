import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, fakeApi, mount, settle, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { composerState, resetStoreForTest, useStore } from '../store/store'
import { toState } from '../api/normalize'
import { ChatPanel } from './ChatPanel'

before(setupDom)
afterEach(async () => {
  await unmountAll()
  resetStoreForTest()
})
after(teardownDom)

function turn(id: string, createdAt: string, status: 'queued' | 'in_flight' = 'queued') {
  return {
    id,
    conversation_id: 'c1',
    run_id: 'r1',
    bot_id: 'b1',
    origin: 'web' as const,
    status,
    delivery: status === 'in_flight' ? ('ok' as const) : ('pending' as const),
    client_request_id: null,
    created_at: createdAt,
    completed_at: null,
    awaitsStart: false,
    awaitsIdle: status === 'queued',
    startError: null,
    queue_class: 'user',
  }
}

function userMsg(id: string, turnId: string, content: string, createdAt: string) {
  return {
    id,
    conversation_id: 'c1',
    turn_id: turnId,
    bot_id: 'b1',
    role: 'user' as const,
    content,
    source: 'web' as const,
    incomplete: false,
    created_at: createdAt,
    attachments: [],
    images: [],
  }
}

function seedBot(queuedCount: number, userQueueLimit = 3) {
  const turns: Record<string, ReturnType<typeof turn>> = {
    t0: turn('t0', '2026-12-25T10:00:00Z', 'in_flight'),
  }
  const messages = [userMsg('m0', 't0', '正在跑的訊息', '2026-12-25T10:00:00Z')]
  const texts = ['第一則排隊訊息', '第二則排隊訊息', '第三則排隊訊息']
  for (let i = 0; i < queuedCount; i++) {
    const tid = `q${i + 1}`
    const ts = `2026-12-25T10:00:0${i + 1}Z`
    turns[tid] = turn(tid, ts, 'queued')
    messages.push(userMsg(`mq${i + 1}`, tid, texts[i], ts))
  }
  useStore.setState({
    connected: true,
    userQueueLimit,
    projects: [{ id: 'p1', label: '專案', path: '/p', host: 'local', group_id: null, github: null, created_at: '' }] as never,
    bots: [{ id: 'b1', project_id: 'p1', name: 'claude-bot', kind: 'claude', identity: null, model: 'opus', effort: 'medium', role: null, managed_by: 'user', parent_bot_id: null, share_profile: null, herdr_session: null }] as never,
    selectedBotId: 'b1',
    runs: { b1: { id: 'r1', bot_id: 'b1', state: 'running', agent_status: 'working', pane_id: 'p1', pid: 1, started_at: '', send_now_supported: true } as never },
    turns: { b1: turns } as never,
    messages: { b1: messages } as never,
    loadedBots: { b1: true },
  })
}

test('1 則排隊維持單列，2 則顯示清單且仍可送出，3 則停用送出鈕並保留草稿；撤回任一則不覆蓋草稿並重新開放送出', async () => {
  let withdrawnQ2 = false
  const requests = fakeApi((req) => {
    if (req.method === 'POST' && req.path.endsWith('/turns/q2/withdraw')) {
      withdrawnQ2 = true
      return { text: '第二則排隊訊息', attachments: [] }
    }
    if (req.method === 'POST' && req.path.endsWith('/turns/q3/send-now')) return { turn_id: 't-now', message_id: 'm-now', delivery: 'sent' }
    if (req.method === 'GET' && req.path.includes('/messages')) {
      const remaining = (withdrawnQ2
        ? [turn('t0', '2026-12-25T10:00:00Z', 'in_flight'), turn('q1', '2026-12-25T10:00:01Z', 'queued'), turn('q3', '2026-12-25T10:00:03Z', 'queued')]
        : Object.values(useStore.getState().turns.b1 ?? {})
      ).map((t) => ({ ...t, awaits_idle: t.awaitsIdle ? 1 : 0, awaits_start: t.awaitsStart ? 1 : 0 }))
      const msgs = (useStore.getState().messages.b1 ?? []).filter((m) => !withdrawnQ2 || m.turn_id !== 'q2')
      return { bot_id: 'b1', conversation_id: 'c1', messages: msgs, turns: remaining, has_more: false }
    }
    return {}
  })

  seedBot(1, 3)
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  await settle()
  assert.ok(document.querySelector('.composer-queued-idle'))
  assert.equal(document.querySelector('.composer-queued-multi'), null, '1 則維持原本單列外觀')
  assert.equal(composerState(useStore.getState(), 'b1').disabled, false)

  await act(async () => seedBot(2, 3))
  assert.ok(document.querySelector('.composer-queued-multi'))
  assert.equal(document.querySelectorAll('.composer-queued-item').length, 2)
  assert.equal(composerState(useStore.getState(), 'b1').disabled, false, '2 則仍可繼續排隊')

  await act(async () => {
    seedBot(3, 3)
    useStore.getState().setDraft('bot:b1', '正在打的草稿')
  })
  assert.equal(document.querySelectorAll('.composer-queued-item').length, 3)
  const full = composerState(useStore.getState(), 'b1')
  assert.equal(full.disabled, true, '滿 3 則停用送出')
  assert.match(full.reason, /最多 3 則/)
  const sendBtn = document.querySelector<HTMLButtonElement>('.send-btn')!
  assert.equal(sendBtn.disabled, true)
  assert.equal(useStore.getState().drafts['bot:b1'], '正在打的草稿', '草稿保留')

  const secondRow = document.querySelector<HTMLElement>('.composer-queued-item[data-turn-id="q2"]')!
  const withdrawBtn = [...secondRow.querySelectorAll<HTMLButtonElement>('button')].find((b) => b.textContent?.includes('撤回'))!
  await click(withdrawBtn)
  await settle()
  assert.ok(requests.some((r) => r.method === 'POST' && r.path.endsWith('/turns/q2/withdraw')))
  assert.equal(useStore.getState().drafts['bot:b1'], '第二則排隊訊息\n正在打的草稿', '撤回放回草稿上方，不覆蓋正在打的內容')
  assert.equal(document.querySelectorAll('.composer-queued-item').length, 2)
  assert.equal(composerState(useStore.getState(), 'b1').disabled, false, '撤回一則後重新開放送出')

  const thirdRow = document.querySelector<HTMLElement>('.composer-queued-item[data-turn-id="q3"]')!
  const insertBtn = [...thirdRow.querySelectorAll<HTMLButtonElement>('button')].find((b) => b.textContent?.trim() === '現在插入')!
  await click(insertBtn)
  await settle()
  assert.ok(requests.some((r) => r.method === 'POST' && r.path.endsWith('/turns/q3/send-now')), '可對非最舊的排隊訊息按現在插入')
})

test('舊版 daemon 缺 queued_turns 時退回 queued_turn 與上限 1；新版帶 queued_turns 則上限為 3', () => {
  const legacy = toState({
    daemon_seq: 1,
    projects: [{
      id: 'p1', label: 'p', path: '/p', host: 'local',
      bots: [{ id: 'b1', name: 'b', kind: 'claude', queued_turn: { id: 'q1', bot_id: 'b1', status: 'queued', awaits_idle: 1, created_at: '2026-12-25T10:00:01Z' } }],
    }],
  })
  assert.equal(legacy.user_queue_limit, 1)
  assert.deepEqual(legacy.turns.map((t) => t.id), ['q1'])

  const modern = toState({
    daemon_seq: 2,
    projects: [{
      id: 'p1', label: 'p', path: '/p', host: 'local',
      bots: [{
        id: 'b1', name: 'b', kind: 'claude',
        queued_turn: { id: 'q1', bot_id: 'b1', status: 'queued', awaits_idle: 1, created_at: '2026-12-25T10:00:01Z' },
        queued_turns: [
          { id: 'q1', bot_id: 'b1', status: 'queued', awaits_idle: 1, created_at: '2026-12-25T10:00:01Z' },
          { id: 'q2', bot_id: 'b1', status: 'queued', awaits_idle: 1, created_at: '2026-12-25T10:00:02Z' },
        ],
      }],
    }],
  })
  assert.equal(modern.user_queue_limit, 3)
  assert.deepEqual(modern.turns.map((t) => t.id), ['q1', 'q2'])
})
