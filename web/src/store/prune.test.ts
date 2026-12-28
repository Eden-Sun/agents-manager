import test from 'node:test'
import assert from 'node:assert/strict'
import { reset, requests, routeDaemon } from './storeEnv.harness.ts'
import { dispatchFrameForTest, noteMessagePageForTest, reloadLoadedConversations, storeMemoKeysForTest, useStore } from './store.ts'
import { bumpLedgerRev, LEDGER_REV_CAP, pruneDeadKeys } from './prune.ts'
import type { Bot, Message, Project } from '../api/types.ts'

const bot = (id: string, project = 'p1') => ({ id, name: id, project_id: project, kind: 'claude', identity: null, herdr_session: null }) as Bot
const project = (id: string) => ({ id, label: id, path: `/${id}`, host: 'local' }) as Project
const msg = (id: string, botId: string) => ({ id, bot_id: botId, role: 'assistant', content: 'x' }) as unknown as Message

function seed() {
  reset()
  useStore.setState({
    bots: [bot('b-live')],
    projects: [project('p-live')],
    messages: { 'b-live': [msg('m1', 'b-live')], 'b-gone': [msg('m2', 'b-gone')] },
    loadedBots: { 'b-live': true, 'b-gone': true },
    moreMessages: { 'b-live': true, 'b-gone': true, 'p-live': true, 'p-gone': true },
    loadingMore: { 'b-gone': false, 'p-gone': false },
    messageCapFloors: { 'b-live': 900, 'b-gone': 900, 'p-gone': 900 },
    liveReply: { 'b-gone': { turnId: 't', text: 'x', activity: '', alert: '', revision: 1, estCostMicrousd: null } },
    turns: { 'b-live': { t1: { id: 't1', status: 'queued' } }, 'b-gone': { t2: { id: 't2', status: 'queued' } } },
    messageLoadFailed: { 'b-live': true, 'b-gone': true },
    messagesStale: { 'b-live': true, 'b-gone': true },
    shareRev: { 'b-live': 1, 'b-gone': 3 },
    composerDrafts: {},
    previews: {},

    sidePanes: { 'p-live': [], 'p-gone': [] },
    botOrder: { 'p-live': ['b-live'], 'p-gone': ['b-gone'] },
    drafts: { 'bot:b-live': 'a', 'bot:b-gone': 'b', 'group:p-live': 'c', 'group:p-gone': 'd', 'shell:local/w1:p1': 'ls' },
    draftCursors: { 'bot:b-live': { start: 0, end: 0 }, 'bot:b-gone': { start: 1, end: 1 } },
  } as never)
}

test('pruneDead：什麼都沒掉就不 set（不多一次 render）', () => {
  seed()
  useStore.getState().pruneDead()
  let renders = 0
  const off = useStore.subscribe(() => {
    renders += 1
  })
  useStore.getState().pruneDead()
  off()
  assert.equal(renders, 0)
})

test('pruneDead：軟刪除的 bot 復原（回到 bots 名單）後，訊息會重新載，不是帶著舊資料', () => {
  seed()
  useStore.getState().pruneDead()
  useStore.setState({ bots: [bot('b-live'), bot('b-gone')] })
  assert.equal(useStore.getState().loadedBots['b-gone'], undefined, '沒有「已載入」旗標＝選到它時會重載')
  assert.equal(useStore.getState().messages['b-gone'], undefined)
})

test('pruneDead：模組層的帳（頁代次）也只留還在名單上的 bot／專案', () => {
  seed()
  noteMessagePageForTest('bot', 'b-live')
  noteMessagePageForTest('bot', 'b-gone')
  useStore.getState().pruneDead()
  assert.deepEqual(storeMemoKeysForTest().messagePageGenerations.sort(), ['bot:b-live'])
})

test('pruneDeadKeys：三張回合相關的表都只剩活著的 bot 時回 null（同一個參考，不多 set）', () => {
  seed()
  useStore.getState().pruneDead()
  assert.equal(pruneDeadKeys(useStore.getState()), null)
})

test('已刪 bot 留著的 queued 回合被帶走後，重連不再重抓它', async () => {
  seed()
  useStore.setState({ loadedBots: {}, selectedBotId: null, turns: { 'b-gone': { t9: { id: 't9', status: 'queued' } as never } } } as never)
  useStore.getState().pruneDead()
  assert.equal(useStore.getState().turns['b-gone'], undefined, '已刪 bot 的回合表要帶走')
  routeDaemon((r) => (r.path.includes('/messages') ? new Response(JSON.stringify({ messages: [], turns: [], has_more: false }), { status: 200 }) : new Response('{}', { status: 200 })))
  requests.length = 0
  await reloadLoadedConversations(useStore.getState)
  assert.equal(
    requests.some((r) => r.path.includes('/bots/b-gone/messages')),
    false,
    '重連不再整頁重抓已刪的 bot',
  )
})

test('已刪 bot 遲到的 message_added／turn_updated：不重建 messages、turns、botUnread', () => {
  seed()
  useStore.setState({ bots: [bot('b-live'), bot('b-gone')] })
  useStore.getState().pruneDead()
  useStore.setState({ bots: [bot('b-live')] })
  useStore.getState().pruneDead()
  routeDaemon(() => new Response('{}', { status: 200 }))
  const turn = { id: 't9', conversation_id: 'c', run_id: 'r', origin: 'web', status: 'done', delivery: 'ok', created_at: '2026-10-03T00:00:00Z' }
  dispatchFrameForTest({ type: 'turn_updated', data: { bot_id: 'b-gone', turn } })
  dispatchFrameForTest({
    type: 'message_added',
    data: { bot_id: 'b-gone', message: { id: 'm9', conversation_id: 'c', turn_id: 't9', role: 'assistant', content: 'late', source: 'hook', created_at: '2026-10-03T00:00:01Z' } },
  })
  const s = useStore.getState()
  assert.equal(s.messages['b-gone'], undefined, '訊息不能重建')
  assert.equal(s.turns['b-gone'], undefined, '回合表不能重建')
  assert.equal(s.botUnread['b-gone'], undefined, '未讀不能重建')
})

test('軟刪除的 bot 復原（回到名單）後，遲到幀照常套用', () => {
  seed()
  useStore.setState({ bots: [bot('b-live'), bot('b-gone')] })
  useStore.getState().pruneDead()
  useStore.setState({ bots: [bot('b-live')] })
  useStore.getState().pruneDead()
  useStore.setState({ bots: [bot('b-live'), bot('b-gone')] })
  useStore.getState().pruneDead()
  routeDaemon(() => new Response('{}', { status: 200 }))
  dispatchFrameForTest({
    type: 'message_added',
    data: { bot_id: 'b-gone', message: { id: 'm9', conversation_id: 'c', turn_id: null, role: 'assistant', content: 'back', source: 'hook', created_at: '2026-10-03T00:00:01Z' } },
  })
  assert.equal(useStore.getState().messages['b-gone']?.[0]?.content, 'back')
})

test('bumpLedgerRev：新訊息一直進來時舊鍵被淘汰，數量有上限', () => {
  let rev: Record<string, number> = {}
  for (let i = 0; i < LEDGER_REV_CAP + 5; i++) rev = bumpLedgerRev(rev, `m${i}`)
  assert.equal(Object.keys(rev).length, LEDGER_REV_CAP)
  assert.equal(rev.m0, undefined)
  assert.equal(rev[`m${LEDGER_REV_CAP + 4}`], 1)
  assert.equal(bumpLedgerRev(rev, `m${LEDGER_REV_CAP + 4}`)[`m${LEDGER_REV_CAP + 4}`], 2)
})
