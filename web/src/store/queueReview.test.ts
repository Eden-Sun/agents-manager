import test from 'node:test'
import assert from 'node:assert/strict'
import { requests, reset, routeDaemon } from './storeEnv.harness.ts'
import type { Bot, Message, Project, Turn } from '../api/types.ts'

const { useStore } = await import('./store.ts')
const { queuedSendFor } = await import('./queuedSend.ts')
const { useReplyQuotes } = await import('../lib/replyQuoteStore.ts')
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status })

const bot = { id: 'b1', name: 'b1', project_id: 'p1', kind: 'claude' } as Bot
const project = { id: 'p1', path: '/p1', label: 'p1', host: 'local' } as Project
const turn = (extra: Partial<Turn> = {}) =>
  ({
    id: 't1',
    conversation_id: 'c1',
    run_id: 'r1',
    bot_id: 'b1',
    origin: 'web',
    status: 'queued',
    delivery: 'pending',
    unverified: false,
    autoResend: true,
    awaitsStart: false,
    awaitsIdle: true,
    startError: null,
    client_request_id: 'cr-old',
    created_at: '2026-09-30T00:00:00Z',
    completed_at: null,
    ...extra,
  }) as Turn

function seed() {
  reset()
  useStore.setState({
    bots: [bot],
    projects: [project],
    runs: { b1: { id: 'r1', state: 'running', agent_status: 'working' } as never },
    turns: {},
    messages: {},
    drafts: {},
    notices: [],
  })
}

const promptCrids = () => requests.filter((r) => r.path.endsWith('/prompt')).map((r) => (r.body as { client_request_id: string }).client_request_id)

test('回應遺失後 daemon 其實收下了：同一句話之後再送，不能沿用舊的 crid（否則被當重送、新訊息默默消失）', async () => {
  seed()
  let calls = 0
  routeDaemon((req) => {
    if (!req.path.endsWith('/prompt')) return json({})
    calls++
    if (calls === 1) throw new TypeError('network down after the daemon committed')
    return json({ turn_id: 't2', message_id: 'm2', delivery: 'queued' })
  })
  assert.equal(await useStore.getState().sendPrompt('b1', '幫我跑測試-stale-1', [], false, false, undefined, true), false)
  const [first] = promptCrids()
  useStore.setState({ turns: { b1: { t1: turn({ status: 'failed', delivery: 'failed', awaitsIdle: true, client_request_id: first }) } } })

  await useStore.getState().sendPrompt('b1', '幫我跑測試-stale-1', [], false, false, undefined, true)
  const [, second] = promptCrids()
  assert.notEqual(second, first, '舊的 crid 對應的回合已經是終態：這是新的一次送出')
})

test('回應遺失、daemon 的回合還在排隊：重試照舊沿用同一個 crid（那才是真的重送）', async () => {
  seed()
  let calls = 0
  routeDaemon((req) => {
    if (!req.path.endsWith('/prompt')) return json({})
    calls++
    if (calls === 1) throw new TypeError('network down')
    return json({ turn_id: 't1', message_id: 'm1', delivery: 'queued' })
  })
  await useStore.getState().sendPrompt('b1', '幫我跑測試-stale-2', [], false, false, undefined, true)
  const [first] = promptCrids()
  useStore.setState({ turns: { b1: { t1: turn({ client_request_id: first }) } } })
  await useStore.getState().sendPrompt('b1', '幫我跑測試-stale-2', [], false, false, undefined, true)
  assert.deepEqual(promptCrids(), [first, first])
})

test('本機不認得那一回合（別的分頁收下的、重整過）：留太久的 crid 一樣不再沿用', async () => {
  seed()
  const realNow = Date.now
  let calls = 0
  routeDaemon((req) => {
    if (!req.path.endsWith('/prompt')) return json({})
    calls++
    if (calls === 1) throw new TypeError('network down')
    return json({ turn_id: 't2', message_id: 'm2', delivery: 'queued' })
  })
  try {
    assert.equal(await useStore.getState().sendPrompt('b1', '幫我跑測試-stale-3', [], false, false, undefined, true), false)
    const [first] = promptCrids()
    Date.now = () => realNow() + 6 * 60 * 1000
    await useStore.getState().sendPrompt('b1', '幫我跑測試-stale-3', [], false, false, undefined, true)
    assert.notEqual(promptCrids()[1], first)
  } finally {
    Date.now = realNow
  }
})

const stateBody = (queuedTurn: unknown = null) => ({
  daemon_seq: 5,
  projects: [{ ...project, bots: [{ ...bot, queued_turn: queuedTurn }] }],
})

test('漏掉 turn_updated 之後的 refreshState：daemon 已經沒有的 queued 回合不能留成「排隊中」', async () => {
  seed()
  const msg = { id: 'm1', conversation_id: 'c1', turn_id: 't1', bot_id: 'b1', role: 'user', content: '稍後送出', attachments: [] } as unknown as Message
  useStore.setState({ turns: { b1: { t1: turn() } }, messages: { b1: [msg] }, loadedBots: { b1: true }, lastDurableSeq: 3 })
  assert.ok(queuedSendFor(useStore.getState(), 'b1'), '前提：本機以為有一則排隊中')
  routeDaemon((req) => (req.path.endsWith('/state') ? json(stateBody(null)) : json({ messages: [], turns: [], has_more: false })))
  await useStore.getState().refreshState()
  assert.equal(queuedSendFor(useStore.getState(), 'b1'), null, 'daemon 說沒有排隊中的回合')
})

test('refreshState：daemon 還有的 queued 回合照舊留著', async () => {
  seed()
  const msg = { id: 'm1', conversation_id: 'c1', turn_id: 't1', bot_id: 'b1', role: 'user', content: '稍後送出', attachments: [] } as unknown as Message
  useStore.setState({ turns: { b1: { t1: turn() } }, messages: { b1: [msg] }, loadedBots: { b1: true }, lastDurableSeq: 3 })
  routeDaemon((req) =>
    req.path.endsWith('/state')
      ? json(stateBody({ id: 't1', conversation_id: 'c1', run_id: 'r1', bot_id: 'b1', origin: 'web', status: 'queued', delivery: 'pending', awaits_idle: 1, created_at: '2026-09-30T00:00:00Z' }))
      : json({ messages: [], turns: [], has_more: false }),
  )
  await useStore.getState().refreshState()
  assert.equal(queuedSendFor(useStore.getState(), 'b1')?.turnId, 't1')
})

test('refreshState：快照比本機已看到的幀還舊時，不能把剛由 WS 推進來的 queued 回合清掉', async () => {
  seed()
  const msg = { id: 'm1', conversation_id: 'c1', turn_id: 't1', bot_id: 'b1', role: 'user', content: '稍後送出', attachments: [] } as unknown as Message
  useStore.setState({ turns: { b1: { t1: turn() } }, messages: { b1: [msg] }, loadedBots: { b1: true }, lastDurableSeq: 9 })
  let fetches = 0
  routeDaemon((req) => {
    if (!req.path.endsWith('/state')) return json({ messages: [], turns: [], has_more: false })
    fetches++
    return fetches === 1
      ? json(stateBody(null))
      : json({
          ...stateBody({ id: 't1', conversation_id: 'c1', run_id: 'r1', bot_id: 'b1', origin: 'web', status: 'queued', delivery: 'pending', awaits_idle: 1, created_at: '2026-09-30T00:00:00Z' }),
          daemon_seq: 9,
        })
  })
  await useStore.getState().refreshState()
  assert.equal(queuedSendFor(useStore.getState(), 'b1')?.turnId, 't1', '舊快照不能清掉比它新的回合')
})

const slotRoutes = (
  holder: unknown,
  queuedText: string,
  opts: { limit?: number; includeQueuedTurns?: boolean; echoRequestId?: boolean; queuedClientRequestId?: string } = {},
) => {
  let sentCrid: string | null = null
  const useList = opts.includeQueuedTurns ?? false
  return (req: { path: string; body?: unknown }) => {
    if (req.path.endsWith('/prompt')) {
      const parsed = typeof req.body === 'string'
        ? (JSON.parse(req.body) as { client_request_id?: string })
        : (req.body as { client_request_id?: string } | undefined)
      sentCrid = parsed?.client_request_id ?? null
      return json(
        {
          error: 'conflict',
          reason: 'queue_slot_taken',
          turn_id: 't1',
          ...(typeof opts.limit === 'number' ? { limit: opts.limit, queued: opts.limit } : {}),
          ...(holder ? { holder } : {}),
        },
        409,
      )
    }
    const crid = opts.echoRequestId ? sentCrid : (opts.queuedClientRequestId ?? 'cr-other')
    const qt = {
      id: 't1',
      conversation_id: 'c1',
      run_id: 'r1',
      bot_id: 'b1',
      origin: 'web',
      status: 'queued',
      delivery: 'pending',
      awaits_idle: 1,
      queue_class: 'user',
      client_request_id: crid,
      created_at: '2026-09-30T00:00:00Z',
    }
    if (req.path.endsWith('/state'))
      return json({
        daemon_seq: 7,
        projects: [{ ...project, bots: [{ ...bot, queued_turn: qt, ...(useList ? { queued_turns: [qt] } : {}) }] }],
      })
    if (req.path.includes('/messages'))
      return json({
        messages: [{ id: 'm1', conversation_id: 'c1', turn_id: 't1', bot_id: 'b1', role: 'user', content: queuedText, source: 'web', attachments_json: '[]' }],
        turns: [qt],
        has_more: false,
      })
    return json({})
  }
}

test('409 queue_slot_taken：已排佇列帶本次自己的 client_request_id 時才視為已排入並清掉草稿與引用', async () => {
  seed()
  const key = 'bot:b1' as const
  const quote = { message_id: 'm-prev', quote: '前文', who: 'assistant' as const, when: '2026-09-30T00:00:00Z' }
  useReplyQuotes.getState().setQuote('b1', quote)
  routeDaemon(slotRoutes({ kind: 'user' }, '同一句話', { limit: 3, includeQueuedTurns: true, echoRequestId: true }))
  useStore.getState().setDraft(key, '')
  const ok = await useStore.getState().sendPrompt('b1', '同一句話', [], false, false, undefined, true, undefined, quote)
  assert.equal(ok, true)
  assert.equal(useStore.getState().drafts[key] ?? '', '')
  assert.equal(useReplyQuotes.getState().quotes.b1, undefined)
  const last = useStore.getState().notices.at(-1)
  assert.ok(last && last.text.includes('已經在排隊'), JSON.stringify(last))
})

test('409 queue_slot_taken：同文字但帶附件（不同 client_request_id）保留草稿與附件並提示排隊已滿（3）', async () => {
  seed()
  const key = 'bot:b1' as const
  routeDaemon(slotRoutes({ kind: 'user' }, '請看圖', { limit: 3, includeQueuedTurns: true, queuedClientRequestId: 'cr-earlier' }))
  useStore.getState().setDraft(key, '請看圖')
  const ok = await useStore.getState().sendPrompt('b1', '請看圖', ['a1'], false, false, undefined, true)
  assert.equal(ok, false)
  assert.equal(useStore.getState().drafts[key], '請看圖')
  const text = useStore.getState().notices.at(-1)?.text ?? ''
  assert.ok(text.includes('排隊已滿（最多 3 則）') && text.includes('1 個附件'), text)
})

test('409 queue_slot_taken：同文字但帶另一段引用（不同 client_request_id）保留草稿與引用並提示排隊已滿（3）', async () => {
  seed()
  const key = 'bot:b1' as const
  const quote = { message_id: 'm-2', quote: '另一段引用', who: 'assistant' as const, when: '2026-09-30T00:00:00Z' }
  useReplyQuotes.getState().setQuote('b1', quote)
  routeDaemon(slotRoutes({ kind: 'user' }, '請繼續', { limit: 3, includeQueuedTurns: true, queuedClientRequestId: 'cr-earlier' }))
  useStore.getState().setDraft(key, '請繼續')
  const ok = await useStore.getState().sendPrompt('b1', '請繼續', [], false, false, undefined, true, undefined, quote)
  assert.equal(ok, false)
  assert.equal(useStore.getState().drafts[key], '請繼續')
  assert.deepEqual(useReplyQuotes.getState().quotes.b1, quote)
  const text = useStore.getState().notices.at(-1)?.text ?? ''
  assert.ok(text.includes('排隊已滿（最多 3 則）'), text)
  useReplyQuotes.getState().clearQuote('b1')
})

test('409 queue_slot_taken：舊 daemon 沒有 queued_turns 時退回 queued_turn，依 client_request_id 判斷', async () => {
  seed()
  const key = 'bot:b1' as const
  routeDaemon(slotRoutes({ kind: 'user' }, '同一句話', { includeQueuedTurns: false, queuedClientRequestId: 'cr-other' }))
  useStore.getState().setDraft(key, '同一句話')
  const rejected = await useStore.getState().sendPrompt('b1', '同一句話', [], false, false, undefined, true)
  assert.equal(rejected, false)
  assert.equal(useStore.getState().drafts[key], '同一句話')
  assert.ok(useStore.getState().notices.at(-1)?.text.includes('已有一則訊息排隊中'))

  seed()
  routeDaemon(slotRoutes({ kind: 'user' }, '同一句話', { includeQueuedTurns: false, echoRequestId: true }))
  useStore.getState().setDraft(key, '')
  const matched = await useStore.getState().sendPrompt('b1', '同一句話', [], false, false, undefined, true)
  assert.equal(matched, true)
  assert.equal(useStore.getState().drafts[key] ?? '', '')
})

test('被退回的是不同的一句：只還原那一句（自己這邊），並說清楚', async () => {
  seed()
  const key = 'bot:b1' as const
  routeDaemon(slotRoutes({ kind: 'user' }, '先排著的那一句'))
  useStore.getState().setDraft(key, '')
  const ok = await useStore.getState().sendPrompt('b1', '另一句', [], false, false, undefined, true)
  assert.equal(ok, false)
  assert.equal(useStore.getState().drafts[key], '另一句')
  assert.ok(useStore.getState().notices.at(-1)?.text.includes('已有一則訊息排隊中'))
})

test('AGM 的交辦佔著槽：中文說清楚，輸入框的字保留', async () => {
  seed()
  const key = 'bot:b1' as const
  routeDaemon(slotRoutes({ kind: 'agm', bot_name: 'AGM' }, 'AGM 派的工'))
  useStore.getState().setDraft(key, '我的一句')
  const ok = await useStore.getState().sendPrompt('b1', '我的一句', [], false, false, undefined, true)
  assert.equal(ok, false)
  assert.equal(useStore.getState().drafts[key], '我的一句')
  const text = useStore.getState().notices.at(-1)?.text ?? ''
  assert.ok(text.includes('AGM 的交辦正在排隊'), text)
})

const draftKey = 'bot:b1' as const
const sendRejected = async (holder: unknown, queuedText: string, mine: string, attachments: string[] = []) => {
  seed()
  routeDaemon(slotRoutes(holder, queuedText))
  useStore.getState().setDraft(draftKey, mine)
  const ok = await useStore.getState().sendPrompt('b1', mine, attachments, false, false, undefined, true)
  return { ok, draft: useStore.getState().drafts[draftKey] ?? '' }
}

test('同文字但 client_request_id 不同時不吞草稿：不靠比對文字猜測', async () => {
  for (const [queued, mine] of [
    ['Continue', 'continue'],
    ['請 繼續', '請繼續'],
    ['請繼續', '請繼續。'],
    ['  請繼續  ', '請繼續\n'],
  ] as const) {
    const r = await sendRejected({ kind: 'user' }, queued, mine)
    assert.equal(r.ok, false, `${queued} vs ${mine}`)
    assert.equal(r.draft, mine, `${queued} vs ${mine}：字不能被吞掉`)
  }
})

test('佔槽的不是使用者自己（unknown／start／daemon／bot）時，就算文字一樣也不吞：那一句不是這個使用者排的', async () => {
  for (const holder of [{ kind: 'unknown' }, { kind: 'start' }, { kind: 'daemon' }, { kind: 'bot', bot_name: 'x' }, { kind: 'agm', bot_name: 'AGM' }]) {
    const r = await sendRejected(holder, '繼續', '繼續')
    assert.equal(r.ok, false, JSON.stringify(holder))
    assert.equal(r.draft, '繼續', JSON.stringify(holder))
  }
})

test('舊 daemon 沒回 holder 時，同一句也必須退回輸入框，不能猜佔槽的是使用者', async () => {
  seed()
  routeDaemon(slotRoutes(null, '繼續'))
  useStore.getState().setDraft(draftKey, '')
  const ok = await useStore.getState().sendPrompt('b1', '繼續', [], false, false, undefined, true)
  assert.equal(ok, false, '舊 daemon 沒有 holder，來源不明時不能當成這句已送出')
  assert.equal(useStore.getState().drafts[draftKey], '繼續', '使用者輸入要留在草稿')
})

test('同一顆 bot 同時按兩次重啟：只送一個 /restart 請求（第二下被 store 合併，不是再重啟一次）', async () => {
  seed()
  let hits = 0
  routeDaemon((req) => {
    if (req.path.includes('/restart')) {
      hits++
      return json({ run_id: 'r2', resumed: true })
    }
    return json({})
  })
  const [a, b] = await Promise.all([useStore.getState().restartBot('b1'), useStore.getState().restartBot('b1')])
  assert.equal(hits, 1)
  assert.deepEqual([a, b].sort(), [false, true], '第一下做完是 true；被合併的第二下是 false（呼叫端據此不再跳「已重新啟動」）')
})
