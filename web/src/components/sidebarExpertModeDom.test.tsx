import test, { after, afterEach, beforeEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, fakeApi, mount, settle, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { dispatchFrameForTest, useStore } from '../store/store'
import { Sidebar } from './Sidebar'
import type { Bot, Project } from '../api/types'

afterEach(unmountAll)
before(setupDom)
after(teardownDom)

const project = (id: string, mode: 'parent_child' | 'expert' = 'parent_child') =>
  ({
    id,
    label: `proj-${id}`,
    path: `/${id}`,
    host: 'local',
    mode,
    workspace_id: null,
    github: null,
    created_at: new Date().toISOString(),
  }) as unknown as Project

const bot = (id: string, projectId: string, role?: Bot['role'], parent: string | null = null, rolePending = false) =>
  ({
    id,
    name: `bot-${id}`,
    project_id: projectId,
    kind: 'claude',
    role: role ?? null,
    role_pending: rolePending,
    identity: null,
    model: null,
    effort: null,
    args: [],
    env: {},
    autostart: false,
    inject_hooks: true,
    auto_approve: false,
    managed_by: parent ? 'child' : 'user',
    parent_bot_id: parent,
    primary: false,
    primary_position: 0,
    cwd: null,
    created_at: new Date().toISOString(),
  }) as unknown as Bot

beforeEach(() => {
  fakeApi()
})

test('專家模式專案出現段落標題、專案「專家」標籤與角色短標；parent_child 專案沒有', async () => {
  useStore.setState({
    projects: [
      project('p-pc', 'parent_child'),
      project('p-exp', 'expert'),
    ],
    bots: [
      bot('pc1', 'p-pc', 'manager'),
      bot('pc2', 'p-pc', 'executor'),
      bot('exp-mgr', 'p-exp', 'manager'),
      bot('exp-adv', 'p-exp', 'advisor'),
      { ...bot('exp-spec', 'p-exp', 'specialist'), track: 'infra' } as Bot,
      bot('exp-exec', 'p-exp', 'executor', null, true),
      bot('exp-none', 'p-exp', null),
      bot('exp-child', 'p-exp', null, 'exp-mgr'),
      bot('exp-child-adv', 'p-exp', 'advisor', 'exp-mgr'),
    ],
    runs: {},
    botOrder: {},
    projectOrder: [],
    botUnread: {},
    connected: true,
    defaultConnected: true,
    socket: 'open',
    selectedBotId: 'exp-mgr',
    selectedProjectId: null,
    sidePanes: {},
    unownedPanes: [],
  } as never)

  await mount(<Sidebar />)
  await settle()

  const pcSection = document.querySelector<HTMLElement>('[data-project-id="p-pc"]')!
  assert.ok(pcSection, 'p-pc 專案區塊存在')
  assert.equal(pcSection.querySelectorAll('.project-expert-tag').length, 0, 'parent_child 專案標題不應有專家標籤')
  assert.equal(pcSection.querySelectorAll('.expert-section-head').length, 0, 'parent_child 專案不應有專家分段標題')
  assert.equal(pcSection.querySelectorAll('.bot-role-tag').length, 0, 'parent_child 專案 bot 列不應有角色短標')

  const expSection = document.querySelector<HTMLElement>('[data-project-id="p-exp"]')!
  assert.ok(expSection, 'p-exp 專案區塊存在')
  assert.equal(expSection.querySelectorAll('.project-expert-tag').length, 1, 'expert 專案標題應有專家標籤')

  const headers = [...expSection.querySelectorAll('.expert-section-title')].map((el) => el.textContent?.trim())
  assert.deepEqual(headers, ['管理者', '專家', '顧問', '執行者'], '專家分段標題順序正確（不帶人數）')
  const abbrs = [...expSection.querySelectorAll('.expert-section-head')].map((el) => el.querySelector('.expert-section-abbr')?.textContent ?? '')
  assert.deepEqual(abbrs, ['Mgr', 'Spc', 'Adv', 'Wkr'])

  for (const id of ['exp-mgr', 'exp-adv', 'exp-spec']) {
    assert.equal(expSection.querySelector(`[data-bot-id="${id}"] .bot-role-tag`), null, `${id} 不應有角色短標`)
  }
  assert.equal(expSection.querySelector('.bot-track-tag'), null, '側欄不顯示 track')

  const execRow = expSection.querySelector<HTMLElement>('[data-bot-id="exp-exec"]')!
  assert.equal(execRow.querySelector('.bot-role-tag'), null, '執行者即使 role_pending 也不掛重複「執」標籤')
  assert.equal(execRow.querySelector('.bot-role-pending-dot'), null, '執行者轉角色不影響分派，列上不掛待套用點')

  const childRow = expSection.querySelector<HTMLElement>('[data-bot-id="exp-child"]')
  assert.ok(childRow, 'child 列存在')
  assert.ok(childRow.closest('.bot-kids'), 'child 列應掛在父列底下')
  assert.equal(childRow.querySelector('.bot-role-tag'), null, '沒角色的 child 不標')
  const advChild = expSection.querySelector<HTMLElement>('[data-bot-id="exp-child-adv"]')
  assert.ok(advChild?.closest('.bot-kids'), '顧問 child 仍掛在父列底下')
  assert.equal(advChild?.querySelector('.bot-role-tag')?.textContent?.trim(), '顧', '顧問 child 列上有「顧」')
})

test('專家／顧問／管理者 role_pending 與執行者 daemon_url_pending 改用不擠壓名字的小黃點；不出現重複字方塊', async () => {
  useStore.setState({
    projects: [project('p-dot', 'expert')],
    bots: [
      bot('dot-mgr', 'p-dot', 'manager', null, true),
      { ...bot('dot-spec', 'p-dot', 'specialist', null, true), track: 'ui' } as Bot,
      bot('dot-adv', 'p-dot', 'advisor', null, true),
      bot('dot-exec-plain', 'p-dot', 'executor', null, true),
      { ...bot('dot-exec-url', 'p-dot', 'executor', null, true), daemon_url_pending: true } as Bot,
    ],
    runs: {},
    botOrder: {},
    projectOrder: [],
    botUnread: {},
    connected: true,
    defaultConnected: true,
    socket: 'open',
    selectedBotId: 'dot-mgr',
    selectedProjectId: null,
    sidePanes: {},
    unownedPanes: [],
  } as never)

  await mount(<Sidebar />)
  await settle()

  const sec = document.querySelector<HTMLElement>('[data-project-id="p-dot"]')!
  assert.equal(sec.querySelectorAll('.bot-role-tag').length, 0, '分段內所有成員不掛重複漢字標籤')
  for (const id of ['dot-mgr', 'dot-spec', 'dot-adv', 'dot-exec-url']) {
    const dot = sec.querySelector<HTMLElement>(`[data-bot-id="${id}"] .bot-role-pending-dot`)
    assert.ok(dot, `${id} 應有小黃點提示`)
    assert.match(dot?.getAttribute('title') ?? '', /待套用（需重啟）/)
  }
  assert.equal(sec.querySelector('[data-bot-id="dot-exec-plain"] .bot-role-pending-dot'), null, '純 role_pending 的執行者不掛點')
})

test('副管理者：只有專案設定的那位成員多一顆「副」小標；沒設副管理者的專案沒有', async () => {
  useStore.setState({
    projects: [
      { ...project('p-dep', 'expert'), deputy: { bot_id: 'dep-adv', after_sec: 120 } } as Project,
      project('p-nodep', 'expert'),
    ],
    bots: [
      bot('dep-mgr', 'p-dep', 'manager'),
      bot('dep-adv', 'p-dep', 'advisor'),
      bot('dep-spc', 'p-dep', 'advisor'),
      bot('nodep-mgr', 'p-nodep', 'manager'),
      bot('nodep-adv', 'p-nodep', 'advisor'),
    ],
    runs: {},
    botOrder: {},
    projectOrder: [],
    botUnread: {},
    connected: true,
    defaultConnected: true,
    socket: 'open',
    selectedBotId: 'dep-mgr',
    selectedProjectId: null,
    sidePanes: {},
    unownedPanes: [],
  } as never)

  await mount(<Sidebar />)
  await settle()

  const tag = document.querySelector<HTMLElement>('[data-bot-id="dep-adv"] .bot-deputy-tag')
  assert.ok(tag, '副管理者有小標')
  assert.equal(tag?.textContent?.trim(), '副')
  assert.match(tag?.getAttribute('title') ?? '', /120 秒/, 'tooltip 寫明門檻')
  assert.equal(document.querySelectorAll('.bot-deputy-tag').length, 1, '其他成員、其他專案都沒有')
  const scope = document.querySelector('[data-project-id="p-dep"]')!
  const manager = scope.querySelector('[data-bot-id="dep-mgr"]')!
  const deputy = scope.querySelector('[data-bot-id="dep-adv"]')!
  const advisorHeading = [...scope.querySelectorAll('.expert-section-head')].find((e) => e.textContent?.includes('顧問'))!
  assert.ok(manager.compareDocumentPosition(deputy) & Node.DOCUMENT_POSITION_FOLLOWING, '副管理者排在管理者後')
  assert.ok(deputy.compareDocumentPosition(advisorHeading) & Node.DOCUMENT_POSITION_FOLLOWING, '副管理者在顧問段之前')
  assert.equal(scope.querySelectorAll('[data-bot-id="dep-adv"]').length, 1, '副管理者不重複')
})

test('compact 子列也保留副管理者標示', async () => {
  useStore.setState({
    projects: [{ ...project('p-compact', 'expert'), deputy: { bot_id: 'compact-dep', after_sec: 120 } } as Project],
    bots: [bot('compact-mgr', 'p-compact', 'manager'), bot('compact-dep', 'p-compact', 'advisor', 'compact-mgr')],
    runs: {}, botOrder: {}, projectOrder: [], botUnread: {}, connected: true, defaultConnected: true,
    socket: 'open', selectedBotId: 'compact-mgr', selectedProjectId: null, sidePanes: {}, unownedPanes: [],
  } as never)
  await mount(<Sidebar />)
  await settle()
  const row = document.querySelector('[data-bot-id="compact-dep"]')!
  assert.ok(row.classList.contains('compact'))
  assert.equal(row.querySelector('.bot-deputy-tag')?.textContent, '副')
})

test('role 為空的 bot：沒有「未分配」；被排程綁的進排程區、其餘進執行者區標「未設角色」，點徽章選角色送 PATCH', async () => {
  const requests = fakeApi((req) => (req.method === 'PATCH' && req.path.endsWith('/bots/u-none') ? { id: 'u-none', role: 'executor' } : undefined))
  useStore.setState({
    projects: [project('p-un', 'expert')],
    bots: [
      bot('u-mgr', 'p-un', 'manager'),
      bot('u-none', 'p-un', null),
      { ...bot('u-sched', 'p-un', null), scheduled: true } as Bot,
    ],
    runs: {},
    botOrder: {},
    projectOrder: [],
    botUnread: {},
    connected: true,
    defaultConnected: true,
    socket: 'open',
    selectedBotId: 'u-mgr',
    selectedProjectId: null,
    sidePanes: {},
    unownedPanes: [],
  } as never)
  await mount(<Sidebar />)
  await settle()
  const sec = document.querySelector<HTMLElement>('[data-project-id="p-un"]')!
  const headers = [...sec.querySelectorAll('.expert-section-title')].map((el) => el.textContent?.trim())
  assert.deepEqual(headers, ['管理者', '執行者', '排程專用'], '沒有未分配')
  assert.equal(sec.querySelector('[data-bot-id="u-none"] .bot-unset-role')?.textContent?.trim(), '未設角色')
  assert.equal(sec.querySelector('[data-bot-id="u-sched"] .bot-unset-role'), null, '被排程綁的不標未設角色')
  assert.equal(sec.querySelector('[data-bot-id="u-mgr"] .bot-unset-role'), null)
  await click(sec.querySelector<HTMLElement>('[data-bot-id="u-none"] .bot-unset-role')!)
  const items = [...sec.querySelectorAll('.bot-unset-role-menu button')].map((b) => b.textContent?.trim())
  assert.deepEqual(items, ['執行者', '顧問', '排程專用'])
  await click(sec.querySelector<HTMLElement>('.bot-unset-role-menu button')!)
  await settle()
  const patch = requests.find((r) => r.method === 'PATCH')
  assert.ok(patch, '送出 PATCH')
  assert.deepEqual((patch!.body as { role?: string }).role, 'executor')
})

test('停派成員：列淡化並標停派；恢復在 ⋯，不切換對話', async () => {
  const requests = fakeApi((req) => (req.method === 'PATCH' && req.path.endsWith('/bots/s1') ? { id: 's1', needs_restart: false } : undefined))
  useStore.setState({
    projects: [project('p-stop', 'expert')],
    bots: [bot('s-mgr', 'p-stop', 'manager'), { ...bot('s1', 'p-stop', 'executor'), manager_use: false } as Bot],
    runs: {},
    botOrder: {},
    projectOrder: [],
    botUnread: {},
    connected: true,
    defaultConnected: true,
    socket: 'open',
    selectedBotId: 's-mgr',
    selectedProjectId: null,
    sidePanes: {},
    unownedPanes: [],
  } as never)
  await mount(<Sidebar />)
  await settle()
  const row = document.querySelector<HTMLElement>('[data-bot-id="s1"]')!
  const mark = row.querySelector('.bot-manager-disabled-tag')!
  assert.equal(mark.tagName, 'SPAN')
  assert.equal(mark.textContent?.trim(), '停派')
  assert.ok(row.classList.contains('manager-disabled'))
  await click(row.querySelector<HTMLButtonElement>('.head-menu-btn')!)
  await settle()
  await click([...document.querySelectorAll<HTMLButtonElement>('.head-menu-item')].find((b) => b.textContent === '恢復派工')!)
  await settle()
  const patch = requests.find((r) => r.method === 'PATCH')
  assert.ok(patch, '送出 PATCH')
  assert.deepEqual(patch!.body, { manager_use: true })
  assert.notEqual(useStore.getState().selectedBotId, 's1', '點選單不選取這一列')
})

test('Sidebar 不重整直接收 bot_changed 切換角色來回：分類、群集卡與執行者不掛「執」標籤即時生效', async () => {
  const requests = fakeApi()
  useStore.setState({
    projects: [project('p-live', 'expert')],
    bots: [
      bot('live-mgr', 'p-live', 'manager'),
      { ...bot('live-a', 'p-live', 'specialist'), track: 'infra', model: 'claude-sonnet-4-6' } as Bot,
      { ...bot('live-b', 'p-live', 'executor'), model: 'claude-sonnet-4-6' } as Bot,
    ],
    runs: {},
    botOrder: {},
    projectOrder: [],
    botUnread: {},
    connected: true,
    defaultConnected: true,
    socket: 'open',
    selectedBotId: 'live-mgr',
    selectedProjectId: null,
    sidePanes: {},
    unownedPanes: [],
  } as never)

  await mount(<Sidebar />)
  await settle()

  const sec = document.querySelector<HTMLElement>('[data-project-id="p-live"]')!
  assert.deepEqual(
    [...sec.querySelectorAll('.expert-section-title')].map((el) => el.textContent?.trim()),
    ['管理者', '專家', '執行者'],
  )
  assert.equal(sec.querySelectorAll('.bot-cluster-card').length, 0, '一開始只有 1 顆執行者，尚未成群集')

  await act(async () => {
    dispatchFrameForTest({
      type: 'bot_changed',
      seq: 100,
      data: {
        bot_id: 'live-a',
        project_id: 'p-live',
        patch: { role: 'executor', track: null, role_pending: true, cluster: 'sonnet' },
        project_clusters: { 'live-a': 'sonnet', 'live-b': 'sonnet' },
      },
    })
  })
  await settle()

  assert.deepEqual(
    [...sec.querySelectorAll('.expert-section-title')].map((el) => el.textContent?.trim()),
    ['管理者', '執行者'],
    '專家轉成執行者後，專家標題立刻消失',
  )
  const cluster = sec.querySelector<HTMLElement>('.bot-cluster-card')!
  assert.ok(cluster, '兩顆同款執行者立刻組成群集卡片')
  assert.equal(cluster.querySelector('.bot-cluster-count-stopped')?.textContent, '0/2', '群集數字立即變成 0/2')
  assert.equal(sec.querySelector('.bot-role-tag'), null, '執行者即使 role_pending 也不掛重複「執」標籤')
  assert.equal(requests.filter((r) => r.path.endsWith('/state')).length, 0, '不打 /api/state')

  await act(async () => {
    dispatchFrameForTest({
      type: 'bot_changed',
      seq: 101,
      data: {
        bot_id: 'live-a',
        project_id: 'p-live',
        patch: { role: 'specialist', track: 'infra', role_pending: false, cluster: null },
        project_clusters: {},
      },
    })
  })
  await settle()

  assert.deepEqual(
    [...sec.querySelectorAll('.expert-section-title')].map((el) => el.textContent?.trim()),
    ['管理者', '專家', '執行者'],
    '執行者轉回專家後，專家標題立刻出現',
  )
  assert.equal(sec.querySelectorAll('.bot-cluster-card').length, 0, '群集卡片立刻解散')
  assert.equal(requests.filter((r) => r.path.endsWith('/state')).length, 0, '來回都不打 /api/state')
})
