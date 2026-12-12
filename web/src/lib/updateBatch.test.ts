import test from 'node:test'
import assert from 'node:assert/strict'
import type { Bot, Run } from '../api/types.ts'
import { claudeInstallPlan, codexInstallPlan, isChildBot, mergeUpdateChips, passiveUpdateHint, readyLabel, updateBatchCounts } from './updateBatch.ts'
import { updateRange } from './updateRange.ts'

const NOTICE = 'Update installed · Restart to update'

const bot = (id: string, over: Partial<Bot> = {}): Bot =>
  ({ id, name: id, kind: 'claude', managed_by: 'user', ...over }) as Bot

const run = (id: string, over: Partial<Run> = {}): Run =>
  ({ id: `r-${id}`, bot_id: id, state: 'running', agent_status: 'idle', update_notice: NOTICE, ...over }) as Run

const none = () => false

test('閒置且帶著更新的才算「可以重啟」', () => {
  const bots = [bot('a'), bot('b')]
  const runs = { a: run('a'), b: run('b') }
  const c = updateBatchCounts(bots, runs, none)
  assert.deepEqual(
    c.ready.map((x) => x.name),
    ['a', 'b'],
  )
  assert.deepEqual(c.busy, [])
})

test('working / blocked 進「在忙」而不是「可以重啟」', () => {
  const bots = [bot('idle'), bot('busy'), bot('asking')]
  const runs = {
    idle: run('idle'),
    busy: run('busy', { agent_status: 'working' }),
    asking: run('asking', { agent_status: 'blocked' }),
  }
  const c = updateBatchCounts(bots, runs, none)
  assert.deepEqual(
    c.ready.map((x) => x.name),
    ['idle'],
  )
  assert.deepEqual(
    c.busy.map((x) => [x.name, x.why]),
    [
      ['busy', '正在跑'],
      ['asking', '卡在提問，等人回答'],
    ],
  )
})

test('回合還在飛的即使 idle 也不動；starting / stopping 同理', () => {
  const bots = [bot('mid'), bot('booting')]
  const runs = { mid: run('mid'), booting: run('booting', { state: 'starting' }) }
  const c = updateBatchCounts(bots, runs, (id) => id === 'mid')
  assert.deepEqual(c.ready, [])
  assert.deepEqual(
    c.busy.map((x) => x.why),
    ['還有一回合沒收掉', '還在啟動或關閉中'],
  )
})

test('沒有更新在等、grok、沒在跑的都不進帳', () => {
  const bots = [bot('gk', { kind: 'grok' }), bot('clean'), bot('stopped')]
  const runs = { gk: run('gk'), clean: run('clean', { update_notice: null }) }
  const c = updateBatchCounts(bots, runs, none)
  assert.deepEqual(c.ready, [])
  assert.deepEqual(c.busy, [])
})

test('2026-09-22：codex 磁碟已裝好新版跟 claude 一樣可以重啟；還沒裝的算「在忙」不算消失', () => {
  const bots = [bot('cx-ok', { kind: 'codex' }), bot('cx-wait', { kind: 'codex' })]
  const runs = {
    'cx-ok': run('cx-ok', { update_notice: 'codex 有新版 0.154.0（這個 run 跑的是 0.154.0），已安裝，重啟套用' }),
    'cx-wait': run('cx-wait', { update_notice: 'codex 有新版 0.154.0 → 0.155.1，需安裝後重啟' }),
  }
  const c = updateBatchCounts(bots, runs, none)
  assert.deepEqual(
    c.ready.map((x) => x.name),
    ['cx-ok'],
  )
  assert.deepEqual(
    c.busy.map((x) => [x.name, x.why]),
    [['cx-wait', '新版還沒裝，要先手動安裝才能套用']],
  )
})

test('子 agent 不由一鍵重啟動（daemon Skip::Child，SPEC §6.5a）：進 passive，不算 ready 也不算「在忙」（#1911）', () => {
  const bots = [bot('kid', { managed_by: 'child' }), bot('kid2', { parent_bot_id: 'mine' }), bot('mine')]
  const runs = { kid: run('kid'), kid2: run('kid2'), mine: run('mine') }
  const c = updateBatchCounts(bots, runs, none)
  assert.deepEqual(
    c.ready.map((x) => x.name),
    ['mine'],
  )
  assert.deepEqual(c.busy, [])
  assert.deepEqual(
    c.passive.map((x) => [x.name, x.why]),
    [
      ['kid', '子 agent，由父 Bot 重開'],
      ['kid2', '子 agent，由父 Bot 重開'],
    ],
  )
})

test('只剩子 agent／default session 帶更新時：ready、busy 都空（header 灰色計數整顆隱藏，#1911）', () => {
  const bots = [bot('kid', { managed_by: 'child' }), bot('dflt', { herdr_session: 'default' })]
  const runs = { kid: run('kid'), dflt: run('dflt') }
  const c = updateBatchCounts(bots, runs, none)
  assert.deepEqual(c.ready, [])
  assert.deepEqual(c.busy, [])
  assert.equal(c.passive.length, 2)
})

test('子 agent 在忙時不影響一般 bot 的「在忙」計數，只有符合資格而暫時在忙的才算（#1911）', () => {
  const bots = [bot('kid', { managed_by: 'child' }), bot('working')]
  const runs = { kid: run('kid', { agent_status: 'working' }), working: run('working', { agent_status: 'working' }) }
  const c = updateBatchCounts(bots, runs, none)
  assert.deepEqual(c.busy.map((x) => x.name), ['working'])
  assert.deepEqual(c.passive.map((x) => x.name), ['kid'])
})

test('passiveUpdateHint：子 agent 寫「由父 Bot 安排重啟」，一般 bot 沒有；新版還沒裝時不說已安裝（#1911）', () => {
  assert.equal(passiveUpdateHint(bot('kid', { managed_by: 'child' }), run('kid')), '新版已安裝，由父 Bot 安排重啟')
  assert.match(passiveUpdateHint(bot('d', { herdr_session: 'default' }), run('d')) ?? '', /default session/)
  assert.equal(passiveUpdateHint(bot('mine'), run('mine')), null)
  assert.equal(passiveUpdateHint(bot('kid', { managed_by: 'child' }), run('kid', { update_notice: null })), null)
  assert.equal(
    passiveUpdateHint(bot('kid', { managed_by: 'child' }), run('kid', { update_notice: 'claude 需安裝 2.1.284，需安裝後重啟' })),
    '新版還沒安裝，由父 Bot 安排安裝與重啟',
  )
})

test('isChildBot：managed_by=child 或有 parent_bot_id 都算（跟 daemon refuse_child_restart、neverRestartedReason 同一條線，#1911）', () => {
  assert.equal(isChildBot(bot('a', { managed_by: 'child' })), true)
  assert.equal(isChildBot(bot('b', { parent_bot_id: 'p' })), true)
  assert.equal(isChildBot(bot('c')), false)
  assert.equal(isChildBot(bot('d', { parent_bot_id: '' })), false)
})

test('使用者自己的 herdr default session 裡的 bot 不由一鍵重啟動（daemon Skip::DefaultSession，SPEC §6.5.1）：進 passive', () => {
  const bots = [bot('mine-default', { herdr_session: 'default' }), bot('run-default'), bot('mine')]
  const runs = { 'mine-default': run('mine-default'), 'run-default': run('run-default', { herdr_session: 'default' }), mine: run('mine') }
  const c = updateBatchCounts(bots, runs, none)
  assert.deepEqual(
    c.ready.map((x) => x.name),
    ['mine'],
  )
  assert.deepEqual(c.busy, [])
  assert.deepEqual(
    c.passive.map((x) => x.name),
    ['mine-default', 'run-default'],
  )
  assert.match(c.passive[0].why, /default session/)
})

test('背景工作還在跑的 bot 不由一鍵重啟動（daemon Skip::BackgroundJobs，#767）：進「在忙」名單、寫「背景執行中（N）」', () => {
  const bots = [bot('bg'), bot('clean'), bot('fresh')]
  const runs = {
    bg: run('bg', { background_jobs: 2 }),
    clean: run('clean', { background_jobs: 0 }),
    fresh: run('fresh', { background_jobs: null }),
  }
  const c = updateBatchCounts(bots, runs, none)
  assert.deepEqual(
    c.ready.map((x) => x.name),
    ['clean', 'fresh'],
  )
  assert.deepEqual(
    c.busy.map((x) => [x.name, x.why]),
    [['bg', '背景執行中（2）']],
  )
  const working = updateBatchCounts([bot('w')], { w: run('w', { agent_status: 'working', background_jobs: 1 }) }, none)
  assert.equal(working.busy[0].why, '正在跑')
})

test('巡邏還沒看過的 run（background_jobs 是 null）不擋，但在 ready 裡標「背景狀態未知」', () => {
  const bots = [bot('clean'), bot('fresh'), bot('legacy')]
  const runs = {
    clean: run('clean', { background_jobs: 0 }),
    fresh: run('fresh', { background_jobs: null }),
    legacy: run('legacy'),
  }
  const c = updateBatchCounts(bots, runs, none)
  assert.deepEqual(
    c.ready.map((x) => [x.name, x.backgroundUnknown === true]),
    [
      ['clean', false],
      ['fresh', true],
      ['legacy', false],
    ],
  )
})

test('codex 安裝＋重啟的預覽也跳過背景工作還在跑的 codex', () => {
  const bots = [bot('cx-wait', { kind: 'codex', project_id: 'p-local' }), bot('cx-bg', { kind: 'codex', project_id: 'p-local' })]
  const runs = {
    'cx-wait': run('cx-wait', { update_notice: 'codex 有新版 0.155.1 → 0.157.0，需安裝後重啟' }),
    'cx-bg': run('cx-bg', { update_notice: 'codex 有新版 0.157.0（這個 run 跑的是 0.155.1），已安裝，重啟套用', background_jobs: 1 }),
  }
  const p = codexInstallPlan(bots, runs, none, () => 'local')!
  assert.deepEqual(p.busy.map((x) => [x.name, x.why]), [['cx-bg', '背景執行中（1）']])
})

test('確認框的名單：背景狀態未知的在名字後面標出來，看過的不標', () => {
  assert.equal(readyLabel({ botId: 'a', name: 'a' }), 'a')
  assert.equal(readyLabel({ botId: 'b', name: 'b', backgroundUnknown: true }), 'b（背景狀態未知）')
})

const PENDING = 'codex 有新版 0.155.1 → 0.157.0，需安裝後重啟'
const INSTALLED = 'codex 有新版 0.157.0（這個 run 跑的是 0.155.1），已安裝，重啟套用'

test('需安裝的 codex 在一般 chip 的在忙名單裡帶 install 旗標（旁邊那顆負責），一般的在忙不帶', () => {
  const bots = [bot('cx', { kind: 'codex' }), bot('busy')]
  const runs = { cx: run('cx', { update_notice: PENDING }), busy: run('busy', { agent_status: 'working' }) }
  const c = updateBatchCounts(bots, runs, none)
  assert.deepEqual(
    c.busy.map((x) => [x.name, x.install ?? false]),
    [
      ['cx', true],
      ['busy', false],
    ],
  )
})

test('codexInstallPlan：只看第一台有需安裝的主機，列出裝好後會重啟／會跳過的 codex', () => {
  const bots = [
    bot('cx-idle', { kind: 'codex', project_id: 'p-local' }),
    bot('cx-busy', { kind: 'codex', project_id: 'p-local' }),
    bot('cx-done', { kind: 'codex', project_id: 'p-local' }),
    bot('cx-kid', { kind: 'codex', project_id: 'p-local', managed_by: 'child' }),
    bot('cx-far', { kind: 'codex', project_id: 'p-far' }),
    bot('cl', { project_id: 'p-local' }),
  ]
  const runs = {
    'cx-idle': run('cx-idle', { update_notice: PENDING }),
    'cx-busy': run('cx-busy', { update_notice: PENDING, agent_status: 'working' }),
    'cx-done': run('cx-done', { update_notice: INSTALLED }),
    'cx-kid': run('cx-kid', { update_notice: PENDING }),
    'cx-far': run('cx-far', { update_notice: PENDING }),
    cl: run('cl'),
  }
  const hostOf = (b: Bot) => (b.project_id === 'p-far' ? 'far' : 'local')
  const p = codexInstallPlan(bots, runs, none, hostOf)
  assert.ok(p)
  assert.equal(p.host, 'local')
  assert.equal(p.notice, PENDING)
  assert.equal(p.installCount, 3, '那台還寫著需安裝的 codex（含在忙、子 agent）')
  assert.deepEqual(
    p.ready.map((x) => x.name),
    ['cx-idle', 'cx-done'],
    '閒置的都會被 daemon 的 codex 批次重啟，已裝好的也算；別台、claude 不算',
  )
  assert.deepEqual(
    p.busy.map((x) => x.name),
    ['cx-busy', 'cx-kid'],
  )
})

test('codexInstallPlan：沒有需安裝的 codex 就沒有這顆 chip', () => {
  const bots = [bot('cx', { kind: 'codex' }), bot('cl')]
  const runs = { cx: run('cx', { update_notice: INSTALLED }), cl: run('cl') }
  assert.equal(
    codexInstallPlan(bots, runs, none, () => 'local'),
    null,
  )
})

test('手機兩種更新都有時合成一顆；桌機或只有一種時照舊', () => {
  assert.equal(mergeUpdateChips(true, true, true), true)
  assert.equal(mergeUpdateChips(false, true, true), false, '桌機額度列放得下兩顆')
  assert.equal(mergeUpdateChips(true, true, false), false)
  assert.equal(mergeUpdateChips(true, false, true), false)
  assert.equal(mergeUpdateChips(true, false, true, true), true, '兩種安裝提示也要合併')
  assert.equal(mergeUpdateChips(true, false, false, false, true), false, '只有 herdr 一顆不合併')
  assert.equal(mergeUpdateChips(true, true, false, false, true), true, 'herdr 跟重啟並存也合成一顆')
})

test('Claude 尚未安裝的 run 不會被一般重啟納入', () => {
  const bots = [bot('claude-pending')]
  const runs = { 'claude-pending': run('claude-pending', { update_notice: 'claude 需安裝 2.1.284，需安裝後重啟' }) }
  assert.deepEqual(updateBatchCounts(bots, runs, none), {
    ready: [],
    busy: [{ botId: 'claude-pending', name: 'claude-pending', why: '新版還沒裝，要先手動安裝才能套用', install: true }],
    passive: [],
  })
})

test('codexInstallPlan：同一台的「需安裝」目標不一樣時，取最新的那一版（跟 daemon 核對的目標一致，#569）', () => {
  const bots = [bot('old', { kind: 'codex' }), bot('new', { kind: 'codex' }), bot('two', { kind: 'codex' })]
  const runs = {
    old: run('old', { update_notice: 'codex 有新版 0.155.1 → 0.156.1，需安裝後重啟' }),
    new: run('new', { update_notice: 'codex 有新版 0.155.1 → 0.157.0，需安裝後重啟' }),
    two: run('two', { update_notice: 'codex 有新版 0.155.1 → 0.156.9，需安裝後重啟' }),
  }
  const p = codexInstallPlan(bots, runs, none, () => 'local')
  assert.equal(p?.notice, runs.new.update_notice)
  assert.equal(p?.installCount, 3)
})

test('claudeInstallPlan：有一台落後時一次涵蓋所有已安裝主機，並綁定同一目標版', () => {
  const item = {
    kind: 'claude',
    latest: '2.1.284',
    target: '2.1.284',
    hasUpdate: true,
    hosts: [
      { host: 'local', installedVersion: '2.1.284', error: null, behind: false, inUse: true },
      { host: 'mac_builder', installedVersion: '2.1.281', error: null, behind: true, inUse: true },
      { host: 'unreadable', installedVersion: null, error: 'timeout', behind: false, inUse: true },
    ],
    notify: null,
    text: null,
  }
  const p = claudeInstallPlan(item)
  assert.ok(p)
  assert.equal(p.target, '2.1.284')
  assert.deepEqual(p.hosts.map((h) => h.host), ['local', 'mac_builder', 'unreadable'])
  assert.deepEqual(p.installHosts, ['mac_builder', 'unreadable'])
  assert.equal(claudeInstallPlan({ ...item, autoUpdate: true }), null, 'autoUpdate 時 claudeInstallPlan 回 null')
})

test('codexInstallPlan：沒有 codex 在跑也照上游快照出安裝鈕（本機優先，通知照 daemon 格式）', () => {
  const upstream = {
    kind: 'codex',
    latest: '0.159.0',
    target: '0.159.0',
    hasUpdate: true,
    hosts: [
      { host: 'mac_builder', installedVersion: '0.157.1', error: null, behind: true, inUse: true },
      { host: 'local', installedVersion: '0.158.0', error: null, behind: true, inUse: true },
    ],
    notify: null,
    text: null,
  }
  const bots = [bot('cl', { kind: 'claude' })]
  const runs = { cl: run('cl', { update_notice: 'claude 有新版，需安裝' }) }
  const p = codexInstallPlan(bots, runs, none, () => 'local', upstream)
  assert.equal(p?.host, 'local', '本機優先')
  assert.equal(p?.notice, 'codex 有新版 0.158.0 → 0.159.0，需安裝後重啟')
  assert.equal(p?.installCount, 0)
  assert.equal(codexInstallPlan(bots, runs, none, () => 'local', { ...upstream, autoUpdate: true }), null, 'autoUpdate 時 codexInstallPlan 回 null')
  assert.equal(codexInstallPlan(bots, runs, none, () => 'local', { ...upstream, hasUpdate: false }), null)
  assert.equal(codexInstallPlan(bots, runs, none, () => 'local'), null, "claude 的「需安裝」不算 codex 的")
})

test('codexInstallPlan 上游快照那條也跳過 default session 的 codex（#994，跟有需安裝通知時同一條線）', () => {
  const upstream = {
    kind: 'codex',
    latest: '0.159.0',
    target: '0.159.0',
    hasUpdate: true,
    hosts: [{ host: 'local', installedVersion: '0.158.0', error: null, behind: true, inUse: true }],
    notify: null,
    text: null,
  }
  const bots = [
    bot('mine', { kind: 'codex', herdr_session: 'default' }),
    bot('dflt', { kind: 'codex' }),
    bot('ok', { kind: 'codex' }),
    bot('kid', { kind: 'codex', managed_by: 'child' }),
  ]
  const runs = {
    mine: run('mine', { update_notice: null }),
    dflt: run('dflt', { update_notice: null, herdr_session: 'default' }),
    ok: run('ok', { update_notice: null }),
    kid: run('kid', { update_notice: null }),
  }
  const p = codexInstallPlan(bots, runs, none, () => 'local', upstream)
  assert.ok(p)
  assert.deepEqual(p.ready.map((b) => b.name), ['ok'])
  const why = Object.fromEntries(p.busy.map((b) => [b.name, b.why]))
  assert.equal(why.mine, '在你自己的 herdr default session 裡，daemon 不動它')
  assert.equal(why.dflt, '在你自己的 herdr default session 裡，daemon 不動它')
  assert.equal(why.kid, '子 agent，由父 Bot 重開', '子 agent 不回歸')
})

test('grok 徽章也算一種更新 chip：手機單獨出現照舊一顆，跟別種並存就合成一顆（#761 補手機合併選單）', () => {
  assert.equal(mergeUpdateChips(true, false, false, false, false, true), false, '只有 grok 一顆不合併（跟 herdr 一樣）')
  assert.equal(mergeUpdateChips(true, true, false, false, false, true), true, 'grok 跟重啟並存要合成一顆')
  assert.equal(mergeUpdateChips(true, false, false, false, true, true), true, 'grok 跟 herdr 並存要合成一顆')
  assert.equal(mergeUpdateChips(false, true, true, true, true, true), false, '桌機照舊並排')
})

test('agy 徽章也算一種更新 chip：手機單獨出現照舊一顆，跟別種並存就合成一顆（#1921）', () => {
  assert.equal(mergeUpdateChips(true, false, false, false, false, false, true), false, '只有 agy 一顆不合併')
  assert.equal(mergeUpdateChips(true, true, false, false, false, false, true), true, 'agy 跟重啟並存要合成一顆')
  assert.equal(mergeUpdateChips(true, false, false, false, false, true, true), true, 'agy 跟 grok 並存要合成一顆')
  assert.equal(mergeUpdateChips(false, true, true, true, true, true, true), false, '桌機照舊並排')
})

const MUSE_INSTALLED = 'muse 有新版 1.5.0（這個 run 跑的是 1.4.28），已安裝，重啟套用'

test('muse 磁碟已是新版：閒置的可以重啟，在忙的照樣進「在忙」，沒有通知的不列', () => {
  const bots = [bot('m-idle', { kind: 'muse' }), bot('m-busy', { kind: 'muse' }), bot('m-same', { kind: 'muse' })]
  const runs = {
    'm-idle': run('m-idle', { update_notice: MUSE_INSTALLED }),
    'm-busy': run('m-busy', { update_notice: MUSE_INSTALLED, agent_status: 'working' }),
    'm-same': run('m-same', { update_notice: null }),
  }
  const c = updateBatchCounts(bots, runs, none)
  assert.deepEqual(c.ready.map((x) => x.name), ['m-idle'])
  assert.deepEqual(c.busy.map((x) => [x.name, x.why, x.install]), [['m-busy', '正在跑', undefined]])
})

test('muse 的通知讀得出兩個版本', () => {
  assert.deepEqual(updateRange('muse', MUSE_INSTALLED, null), { from: '1.4.28', to: '1.5.0' })
})
