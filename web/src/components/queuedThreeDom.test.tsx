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

const WAITING_TEXTS = ['第一則等啟動的訊息', '第二則等啟動的訊息', '第三則等啟動的訊息']

function waitingTurn(id: string, createdAt: string, startError: string | null) {
  return {
    id,
    conversation_id: 'c1',
    run_id: 'r1',
    bot_id: 'b1',
    origin: 'web' as const,
    status: 'queued' as const,
    delivery: 'pending' as const,
    client_request_id: null,
    created_at: createdAt,
    completed_at: null,
    awaitsStart: true,
    awaitsIdle: false,
    startError,
    queue_class: 'user',
  }
}

function seedWaitingBar(count: number, startError: string | null) {
  const turns: Record<string, ReturnType<typeof waitingTurn>> = {}
  const messages = [] as ReturnType<typeof userMsg>[]
  for (let i = 0; i < count; i++) {
    const tid = `q${i + 1}`
    const ts = `2026-12-25T10:00:0${i + 1}Z`
    turns[tid] = waitingTurn(tid, ts, startError)
    messages.push(userMsg(`mq${i + 1}`, tid, WAITING_TEXTS[i], ts))
  }
  useStore.setState({
    connected: true,
    userQueueLimit: 3,
    projects: [{ id: 'p1', label: '專案', path: '/p', host: 'local', group_id: null, github: null, created_at: '' }] as never,
    bots: [{ id: 'b1', project_id: 'p1', name: 'claude-bot', kind: 'claude', identity: null, model: 'opus', effort: 'medium', role: null, managed_by: 'user', parent_bot_id: null, share_profile: null, herdr_session: null }] as never,
    selectedBotId: 'b1',
    runs: {},
    turns: { b1: turns } as never,
    messages: { b1: messages } as never,
    loadedBots: { b1: true },
  })
}

function waitingWithdrawApi(withdrawn: Set<string>) {
  return fakeApi((req) => {
    const m = /\/turns\/(\w+)\/withdraw$/.exec(req.path)
    if (req.method === 'POST' && m) {
      withdrawn.add(m[1])
      return { text: WAITING_TEXTS[Number(m[1].slice(1)) - 1] ?? '排隊訊息', attachments: [] }
    }
    if (req.method === 'GET' && req.path.includes('/messages')) {
      const turns = Object.values(useStore.getState().turns.b1 ?? {})
        .filter((t) => !withdrawn.has(t.id))
        .map((t) => ({ ...t, awaits_idle: t.awaitsIdle ? 1 : 0, awaits_start: t.awaitsStart ? 1 : 0, start_error: t.startError }))
      const msgs = (useStore.getState().messages.b1 ?? []).filter((mm) => !withdrawn.has(mm.turn_id ?? ''))
      return { bot_id: 'b1', conversation_id: 'c1', messages: msgs, turns, has_more: false }
    }
    return {}
  })
}

const waitingBarLabel = () => document.querySelector('.composer-queued-label')?.textContent ?? ''

test('crash 後 3 則等啟動：列說 Bot 已停止與總數，清單看得到每一則且可逐則撤回', async () => {
  const withdrawn = new Set<string>()
  const requests = waitingWithdrawApi(withdrawn)
  seedWaitingBar(3, 'run 已結束（exit status 1）')
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  await settle()
  assert.match(waitingBarLabel(), /Bot 已停止（exit status 1），3 則還沒送出，下次啟動會再送/, 'crash 標籤')
  assert.ok(!waitingBarLabel().includes('沒能啟動'), '不再說沒能啟動')
  assert.equal(document.querySelectorAll('.composer-queued-item').length, 3, '三則都看得到')
  const secondRow = document.querySelector<HTMLElement>('.composer-queued-item[data-turn-id="q2"]')!
  assert.ok(secondRow.textContent?.includes(WAITING_TEXTS[1]))
  const withdrawBtn = [...secondRow.querySelectorAll<HTMLButtonElement>('button')].find((b) => b.textContent?.includes('撤回'))!
  await click(withdrawBtn)
  await settle()
  assert.ok(requests.some((r) => r.method === 'POST' && r.path.endsWith('/turns/q2/withdraw')), '撤回第二則')
  assert.equal(useStore.getState().drafts['bot:b1'], WAITING_TEXTS[1], '撤回的文字放回輸入框')
  assert.equal(document.querySelectorAll('.composer-queued-item').length, 2, '剩下兩則還在清單')
})

test('沒跑也沒失敗：3 則等啟動顯示總數', async () => {
  waitingWithdrawApi(new Set())
  seedWaitingBar(3, null)
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  await settle()
  assert.equal(waitingBarLabel(), '3 則等它啟動：')
  assert.equal(document.querySelectorAll('.composer-queued-item').length, 3)
})

test('真正啟動失敗仍說沒能啟動', async () => {
  waitingWithdrawApi(new Set())
  seedWaitingBar(1, '找不到 claude 執行檔')
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  await settle()
  assert.equal(waitingBarLabel(), '沒能啟動（找不到 claude 執行檔），還沒送出：')
  assert.ok(document.querySelector('.composer-queued-idle'), '單則維持單列')
})

test('「這回合結束後會自動送出」只在 bot 真的忙時顯示；起來但閒置時改「馬上送出」', async () => {
  waitingWithdrawApi(new Set())
  seedBot(1, 3)
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  await settle()
  assert.equal(waitingBarLabel(), '已排隊，Bot 這回合結束後會自動送出：')
  await act(async () => {
    useStore.setState({ runs: { b1: { id: 'r1', bot_id: 'b1', state: 'running', agent_status: 'idle', pane_id: 'p1', pid: 1, started_at: '', send_now_supported: true } as never } })
  })
  assert.equal(waitingBarLabel(), '已排隊，馬上送出：', 'bot 閒置時不再說等這回合結束')
})

test('等啟動 3 則未滿：沒有回合在跑就不提這回合結束後，啟動鈕是主要按鈕', async () => {
  waitingWithdrawApi(new Set())
  seedWaitingBar(2, null)
  useStore.getState().setDraft('bot:b1', '正在打的草稿')
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  await settle()
  const st = composerState(useStore.getState(), 'b1')
  assert.equal(st.disabled, false, '未滿 3 則仍可送出排隊')
  const sendBtn = document.querySelector<HTMLButtonElement>('.send-btn')!
  assert.equal(sendBtn.disabled, false)
  assert.ok(!sendBtn.title.includes('這回合結束後'), `送出鈕 title 不提這回合結束後：${sendBtn.title}`)
  const headBtn = [...document.querySelectorAll<HTMLButtonElement>('.composer-queued-head button')].find((b) => b.textContent?.trim() === '啟動')!
  assert.ok(headBtn, '清單頭部有啟動鈕')
  assert.ok(headBtn.classList.contains('primary'), '啟動鈕是 primary')
})

test('等啟動滿 3 則：送出鈕停用並寫排隊已滿，輸入框仍可打字', async () => {
  waitingWithdrawApi(new Set())
  seedWaitingBar(3, null)
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  await settle()
  const st = composerState(useStore.getState(), 'b1')
  assert.equal(st.disabled, true, '等啟動滿 3 則停用送出')
  assert.match(st.reason, /排隊已滿（最多 3 則）/)
  const sendBtn = document.querySelector<HTMLButtonElement>('.send-btn')!
  assert.equal(sendBtn.disabled, true)
  assert.match(sendBtn.title, /排隊已滿/)
  assert.ok(!sendBtn.title.includes('這回合結束後'))
  const ta = document.querySelector<HTMLTextAreaElement>('textarea')!
  assert.equal(ta.disabled, false, '輸入框仍可打字')
  assert.match(ta.placeholder, /排隊已滿/)
  assert.ok(!ta.placeholder.includes('這回合結束後'))
  const headBtn = [...document.querySelectorAll<HTMLButtonElement>('.composer-queued-head button')].find((b) => b.textContent?.trim() === '啟動')!
  assert.ok(headBtn?.classList.contains('primary'), '滿額時頭部仍有主要啟動鈕')
})

test('crash 後等啟動清單頭部的重新啟動鈕是 primary', async () => {
  waitingWithdrawApi(new Set())
  seedWaitingBar(3, 'run 已結束（exit status 1）')
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  await settle()
  const headBtn = [...document.querySelectorAll<HTMLButtonElement>('.composer-queued-head button')].find((b) => b.textContent?.trim() === '重新啟動')!
  assert.ok(headBtn, '有重新啟動鈕')
  assert.ok(headBtn.classList.contains('primary'), '重新啟動是 primary')
})

test('啟動中只有等啟動清單說話：沒有鎖條、解除卡對話與 Run 狀態原文，仍可排隊送出', async () => {
  waitingWithdrawApi(new Set())
  seedWaitingBar(1, null)
  useStore.setState({
    runs: { b1: { id: 'r1', bot_id: 'b1', state: 'starting', agent_status: 'unknown', pane_id: 'p1', pid: 1, started_at: '', send_now_supported: true } as never },
  })
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  await settle()
  const st = composerState(useStore.getState(), 'b1')
  assert.equal(st.disabled, false, '啟動中仍可排隊送出')
  assert.ok(!st.reason.includes('Run 狀態'), `reason 不含原文：${st.reason}`)
  assert.equal(document.querySelector('.composer-lock'), null, '沒有第二條鎖條')
  assert.ok(!document.body.textContent?.includes('解除卡對話'), '沒有解除卡對話')
  assert.ok(!document.body.textContent?.includes('Run 狀態為 starting'))
  const ta = document.querySelector<HTMLTextAreaElement>('textarea')!
  assert.ok(!ta.placeholder.includes('starting'), `placeholder 不含 starting：${ta.placeholder}`)
})

test('手機單則等啟動撤回鈕只寫撤回', async () => {
  const { QueuedSendList } = await import('./QueuedSendList')
  const base = {
    botId: 'b1',
    limit: 3,
    agyIdle: false,
    queuedEscOffered: false,
    showSendNow: false,
    busy: false,
    isWithdrawing: () => false,
    onInterrupt: () => {},
    onWithdraw: () => {},
    onRestoredAttachments: () => {},
  }
  await mount(<QueuedSendList {...base} items={[{ turnId: 'q1', text: '等啟動後送出的訊息', attachmentCount: 0 }]} phone={true} labelOverride="啟動中，起來後自動送出：" />)
  await settle()
  const phoneBtn = [...document.querySelectorAll<HTMLButtonElement>('.composer-queued button')].find((b) => b.textContent?.includes('撤回'))!
  assert.equal(phoneBtn.textContent?.trim(), '撤回')
  await unmountAll()
  await mount(<QueuedSendList {...base} items={[{ turnId: 'q1', text: '等啟動後送出的訊息', attachmentCount: 0 }]} phone={false} labelOverride="啟動中，起來後自動送出：" />)
  await settle()
  const deskBtn = [...document.querySelectorAll<HTMLButtonElement>('.composer-queued button')].find((b) => b.textContent?.includes('撤回'))!
  assert.equal(deskBtn.textContent?.trim(), '撤回並放回')
})

test('活著滿 3 則：鎖條不再重複排隊已滿，只留執行中 · 送出排隊與解除卡對話', async () => {
  waitingWithdrawApi(new Set())
  seedBot(3, 3)
  useStore.getState().setDraft('bot:b1', '正在打的草稿')
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  await settle()
  const lock = document.querySelector('.composer-lock')!
  assert.ok(lock, '鎖條還在')
  assert.equal(lock.querySelector('span')?.textContent, '執行中 · 送出排隊', '鎖條不重複排隊已滿')
  assert.ok([...lock.querySelectorAll('button')].some((b) => b.textContent?.includes('解除卡對話')), '解除卡對話還在')
  assert.match(waitingBarLabel(), /已滿/, '清單頭部仍寫已滿')
  assert.match(document.querySelector<HTMLTextAreaElement>('textarea')!.placeholder, /排隊已滿/, '佔位字仍寫排隊已滿')
})

test('bot 已在啟動中時送出鍵寫排隊送出；沒有 run 時仍寫啟動並送出', async () => {
  waitingWithdrawApi(new Set())
  seedWaitingBar(1, null)
  useStore.setState({
    runs: { b1: { id: 'r1', bot_id: 'b1', state: 'starting', agent_status: 'unknown', pane_id: 'p1', pid: 1, started_at: '', send_now_supported: true } as never },
  })
  useStore.getState().setDraft('bot:b1', '正在打的草稿')
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  await settle()
  const startingBtn = document.querySelector<HTMLButtonElement>('.send-btn')!
  assert.equal(startingBtn.textContent?.trim(), '排隊送出', '啟動中送出鍵寫排隊送出')
  assert.equal(startingBtn.title, '等 bot 起來後自動送出')
  assert.equal(composerState(useStore.getState(), 'b1').autoStart, true, '送出仍帶 start_if_stopped 排隊')
  await act(async () => {
    useStore.setState({ runs: {} })
  })
  const waitingBtn = document.querySelector<HTMLButtonElement>('.send-btn')!
  assert.equal(waitingBtn.textContent?.trim(), '啟動並送出', '沒有 run 時維持啟動並送出')
})

test('活著滿 3 則：鎖條與未滿一樣是 running 安靜樣式（class 與單列）', async () => {
  waitingWithdrawApi(new Set())
  seedBot(3, 3)
  useStore.getState().setDraft('bot:b1', '正在打的草稿')
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  await settle()
  const lock = document.querySelector('.composer-lock')!
  assert.ok(lock.classList.contains('running'), '滿額鎖條帶 running class，和未滿時同一套樣式')
  assert.equal(lock.querySelector('span')?.textContent, '執行中 · 送出排隊')
  await act(async () => seedBot(2, 3))
  const lock2 = document.querySelector('.composer-lock')!
  assert.ok(lock2.classList.contains('running'), '未滿時一樣是 running')
})
