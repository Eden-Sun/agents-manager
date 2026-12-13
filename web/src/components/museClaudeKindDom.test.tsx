import test, { after, afterEach, before, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { renderToStaticMarkup } from 'react-dom/server'
import { click, fakeApi, mockApi, mount, settle, setupDom, teardownDom, unmountAll, until, type FakeRequest } from '../testing/domHarness'
import { sharedMock, virtualMockTime } from '../testing/sharedMock'
import { resetStoreForTest, useStore } from '../store/store'
import { BOT_KINDS, CREATABLE_KINDS, MODEL_OPTIONS, harnessKind, isClaudeHarness } from '../api/types'
import type { Bot, ModelInfo, Project } from '../api/types'
import { Sidebar } from './Sidebar'
import { IdentityOptions } from './PersonaParts'
import { QuotaStrip } from './QuotaStrip'
import { KindIcon } from './KindTag'
import { KIND_DESC, KIND_LABEL } from './kindMeta'
import { toToolMap } from '../api/normalize'
import { PRELOGIN_KINDS, runPreloginUpdate } from '../lib/preloginUpdate'
import { canLoginInSession } from '../lib/quotaLogin'

virtualMockTime()
before(setupDom)
afterEach(async () => {
  await unmountAll()
})
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const project = (id: string, mode: 'parent_child' | 'expert' = 'parent_child', host = 'local'): Project => ({
  id,
  label: `proj-${id}`,
  path: `/${id}`,
  host,
  mode,
  workspace_id: null,
  github: null,
  created_at: '',
})

const bot = (id: string, projectId: string, kind: Bot['kind'], name = `bot-${id}`): Bot => ({
  id,
  name,
  project_id: projectId,
  kind,
  identity: null,
  model: null,
  effort: null,
  args: [],
  env: {},
  autostart: false,
  inject_hooks: true,
  auto_approve: false,
  managed_by: 'user',
  parent_bot_id: null,
  primary: false,
  primary_position: 0,
  cwd: null,
  role: null,
  manager_use: true,
  track: null,
  runtime_override: null,
} as unknown as Bot)

const emberModel: ModelInfo = {
  id: 'muse-ember-1.1-api',
  display_name: 'Ember 1.1（API）',
  description: '',
  is_default: true,
  default_effort: 'high',
  efforts: ['low', 'medium', 'high', 'xhigh', 'max'],
  service_tiers: [],
}
const sonnetModel: ModelInfo = {
  id: 'sonnet',
  display_name: 'Sonnet',
  description: '',
  is_default: true,
  default_effort: null,
  efforts: ['low', 'medium', 'high', 'xhigh', 'max'],
  service_tiers: [],
}

let requests: FakeRequest[] = []

beforeEach(() => {
  useStore.setState({
    localTools: toToolMap({
      claude: { installed: true, path: '/bin/claude', version: '2.1.0', logged_in: true },
      codex: { installed: true, path: '/bin/codex', version: '0.1.0', logged_in: true },
      grok: { installed: true, path: '/bin/grok', version: '1.0.0', logged_in: true },
      agy: { installed: true, path: '/bin/agy', version: '1.0.0', logged_in: true },
      muse: { installed: true, path: '/bin/muse', version: '1.0.0', logged_in: true },
      'claude-api': { installed: true, path: null, version: null, logged_in: null },
      'openai-api': { installed: true, path: null, version: null, logged_in: null },
    }),
    identities: [{ name: 'cc0', kind: 'claude', env: {}, args: [], host: null }],
    models: {
      'claude@local@': [sonnetModel],
      'muse-claude@local@': [emberModel],
    },
  } as never)
  requests = fakeApi((req) => {
    if (req.method === 'POST' && /\/projects\/[^/]+\/bots$/.test(req.path)) {
      return { bot_id: 'new-b1', name: (req.body as { name?: string })?.name || 'created-bot' }
    }
    if (req.method === 'PATCH' && /\/bots\/new-b1$/.test(req.path)) {
      return { needs_restart: false }
    }
    return undefined
  })
})

const openAddBot = async () => {
  await mount(<Sidebar />)
  await settle()
  const open = [...document.querySelectorAll<HTMLButtonElement>('.sidebar-foot-actions button')].find((b) => b.textContent?.trim() === '新增 Bot')!
  await click(open)
  await settle()
  await until(() => !document.querySelector('.new-bot-dialog-expert-wrapper') || document.querySelector('.expert-role-picker') !== null, '表單載入')
}

const kindTab = (label: string) =>
  [...document.querySelectorAll<HTMLButtonElement>('[aria-label="kind"] .opt')].find((b) => b.textContent?.includes(label))!

test('種類登記：BOT_KINDS 與 CREATABLE_KINDS 含 muse-claude，標籤與圖示齊全，harness 歸 claude', () => {
  assert.ok(BOT_KINDS.includes('muse-claude'))
  assert.ok(CREATABLE_KINDS.includes('muse-claude'))
  assert.equal(KIND_LABEL['muse-claude'], 'Muse (Claude)')
  assert.match(KIND_DESC['muse-claude'], /Meta API/)
  assert.match(renderToStaticMarkup(<KindIcon kind="muse-claude" />), /<svg/)
  assert.equal(harnessKind('muse-claude'), 'claude')
  assert.equal(isClaudeHarness('muse-claude'), true)
  assert.equal(isClaudeHarness('claude'), true)
  assert.equal(isClaudeHarness('muse'), false)
  assert.equal(isClaudeHarness('codex'), false)
})

test('模型後備清單：muse-claude 只有 muse-ember-1.1-api，原生 claude 不含 Meta 模型', () => {
  assert.deepEqual(MODEL_OPTIONS['muse-claude'], ['muse-ember-1.1-api'])
  assert.equal(MODEL_OPTIONS.claude.includes('muse-ember-1.1-api'), false)
})

test('側欄：muse-claude bot 顯示 Muse (Claude) 標籤', async () => {
  useStore.setState({
    projects: [project('p1')],
    bots: [bot('b-mc', 'p1', 'muse-claude', 'am-muse-claude')],
    selectedProjectId: 'p1',
    selectedBotId: 'b-mc',
  } as never)
  await mount(<Sidebar />)
  await settle()
  assert.ok(document.querySelector('[aria-label="Muse (Claude)"]'), '側欄應顯示 Muse (Claude) 標籤')
})

test('專家表單：選 muse-claude 後模型只有 Ember API 一顆、強度預選 High、沒有帳號選擇；claude 則有帳號且無 Meta 模型', async () => {
  useStore.setState({
    projects: [project('p-expert', 'expert')],
    bots: [],
    selectedProjectId: 'p-expert',
    selectedBotId: null,
  } as never)
  await openAddBot()

  const execCard = [...document.querySelectorAll<HTMLLabelElement>('.expert-role-card')].find((c) => c.textContent?.includes('執行者'))!
  await click(execCard)
  await settle()

  await click(kindTab('Muse (Claude)'))
  await settle()

  const modelGroup = document.querySelector('[role="radiogroup"][aria-label="模型"]')!
  const modelBtns = [...modelGroup.querySelectorAll<HTMLButtonElement>('.opt')]
  assert.equal(modelBtns.length, 1, 'muse-claude 模型應只有一顆')
  assert.equal(modelBtns[0].getAttribute('aria-checked'), 'true')
  assert.ok(modelBtns[0].title.includes('muse-ember-1.1-api') || modelBtns[0].textContent?.includes('Ember'), '應選中 Ember API')

  const effortGroup = document.querySelector('[role="radiogroup"][aria-label="強度"]')!
  const checkedEffort = [...effortGroup.querySelectorAll<HTMLButtonElement>('.opt')].find((b) => b.getAttribute('aria-checked') === 'true')
  assert.ok(checkedEffort?.textContent?.includes('High'), 'muse-claude 強度預設應為 High')

  const dialog = document.querySelector('.new-bot-dialog-expert-wrapper, .new-bot-dialog')!
  assert.equal(dialog.textContent?.includes('cc0'), false, 'muse-claude 不應出現帳號選擇')

  await click(kindTab('claude'))
  await settle()
  const claudeModels = [...document.querySelector('[role="radiogroup"][aria-label="模型"]')!.querySelectorAll<HTMLButtonElement>('.opt')]
  assert.equal(claudeModels.some((b) => b.title.includes('muse-ember-1.1-api')), false, '原生 claude 模型清單不應有 Meta 模型')
  assert.ok(document.querySelector('.new-bot-dialog-expert-wrapper, .new-bot-dialog')?.textContent?.includes('cc0'), '原生 claude 應有帳號選擇（對照組）')
})

test('專家表單送出：muse-claude 的 POST 帶 kind、單一模型與 effort high', async () => {
  useStore.setState({
    projects: [project('p-expert', 'expert')],
    bots: [],
    selectedProjectId: 'p-expert',
    selectedBotId: null,
  } as never)
  await openAddBot()

  const execCard = [...document.querySelectorAll<HTMLLabelElement>('.expert-role-card')].find((c) => c.textContent?.includes('執行者'))!
  await click(execCard)
  await settle()
  await click(kindTab('Muse (Claude)'))
  await settle()

  const submit = [...document.querySelectorAll<HTMLButtonElement>('button')].find((b) => b.textContent?.trim() === '新增並啟動')!
  assert.equal(submit.disabled, false, '名稱預設合法時應可送出')
  await click(submit)
  await settle(50)

  const post = requests.find((r) => r.method === 'POST' && /\/projects\/p-expert\/bots$/.test(r.path))
  assert.ok(post, '應有 POST 建立 bot')
  const body = post.body as { kind?: string; model?: string | null; effort?: string | null; identity?: string | null }
  assert.equal(body.kind, 'muse-claude')
  assert.equal(body.model, 'muse-ember-1.1-api')
  assert.equal(body.effort, 'high')
  assert.equal(body.identity ?? null, null)
})

test('一般（parent_child）表單 kind 列含 Muse (Claude)', async () => {
  useStore.setState({
    projects: [project('p-normal', 'parent_child')],
    bots: [bot('b1', 'p-normal', 'claude')],
    selectedProjectId: 'p-normal',
    selectedBotId: 'b1',
  } as never)
  await openAddBot()
  assert.ok(kindTab('Muse (Claude)'), '一般表單應有 muse-claude kind')
})

test('IdentityOptions：muse-claude 不渲染帳號選擇，claude 渲染', async () => {
  const wrap = await mount(<IdentityOptions kind="muse-claude" host="local" value="" onChange={() => {}} />)
  await settle()
  assert.equal(wrap.textContent?.trim(), '', 'muse-claude 不應有帳號選擇')
  await unmountAll()
  const wrap2 = await mount(<IdentityOptions kind="claude" host="local" value="" onChange={() => {}} />)
  await settle()
  assert.ok(wrap2.textContent?.includes('cc0'), 'claude 對照組應列出 cc0')
})

test('QuotaStrip：focusKind 為 muse-claude 時不顯示額度格，對照 claude 顯示', async () => {
  mockApi(sharedMock)
  const now = new Date().toISOString()
  const win = { used_pct: 10, low: false, critical: false, resets_at: null, observed_at: null }
  const entry = {
    five_hour: win,
    seven_day: win,
    fable: null,
    reset_credits: null,
    limit_hit: null,
    plan: null,
    updated_at: now,
    stale: false,
    host: 'local',
  }
  useStore.setState({
    quota: { 'muse-claude': entry },
    identities: [],
  } as never)
  await mount(<QuotaStrip focusKind="muse-claude" />)
  await settle()
  assert.equal(document.querySelectorAll('.quota-hp').length, 0, 'muse-claude 不應有額度格')
  assert.equal(document.body.textContent?.includes('5 小時'), false)
  await unmountAll()

  useStore.setState({ quota: { claude: entry } } as never)
  await mount(<QuotaStrip focusKind="claude" />)
  await settle()
  assert.ok(document.querySelectorAll('.quota-hp').length > 0, 'claude 對照組應有額度格')
})

test('toToolMap：daemon 形狀（無 muse-claude key）派生安裝資訊給 muse-claude，登入永遠 null', () => {
  const raw = {
    claude: { installed: true, path: '/usr/bin/claude', version: '2.1.0', logged_in: true },
    codex: { installed: true, path: '/usr/bin/codex', version: '0.1.0', logged_in: false },
    grok: { installed: false, path: null, version: null, logged_in: null },
    agy: { installed: true, path: '/usr/bin/agy', version: '1.0.0', logged_in: null },
    muse: { installed: true, path: '/usr/bin/muse', version: '1.0.0', logged_in: null },
  }
  const out = toToolMap(raw)
  assert.deepEqual(out['muse-claude'], { installed: true, path: '/usr/bin/claude', version: '2.1.0', logged_in: null })
  const outMissing = toToolMap({ claude: { installed: false, path: null, version: null, logged_in: null } })
  assert.equal(outMissing['muse-claude'].installed, false)
  assert.equal(outMissing['muse-claude'].logged_in, null)
})

test('muse-claude 沒有登入：不在 PRELOGIN_KINDS，canLoginInSession 為 false，prelogin 不發請求', async () => {
  assert.equal(PRELOGIN_KINDS.includes('muse-claude'), false)
  assert.equal(canLoginInSession('muse-claude'), false)
  let calls = 0
  const item = { hosts: [{ host: 'local', behind: true, inUse: false }] } as never
  const r = await runPreloginUpdate('local', 'muse-claude', item, async () => {
    calls += 1
    return { state: 'updated' } as never
  }, () => {}, () => {})
  assert.equal(r, null)
  assert.equal(calls, 0)
})

test('專家表單（遠端主機）：遠端主機已安裝 claude 時 Muse (Claude) 頁籤可選，標籤用 KIND_LABEL', async () => {
  useStore.setState({
    projects: [project('p-remote', 'expert', 'm4p')],
    bots: [],
    selectedProjectId: 'p-remote',
    selectedBotId: null,
    hosts: [{
      name: 'm4p',
      connected: true,
      tools: toToolMap({
        claude: { installed: true, path: '/opt/homebrew/bin/claude', version: '2.1.40', logged_in: true },
        codex: { installed: true, path: '/opt/homebrew/bin/codex', version: '0.68.0', logged_in: true },
        grok: { installed: true, path: '/Users/me/.local/bin/grok', version: '1.0.13', logged_in: null },
        agy: { installed: true, path: '/Users/me/.local/bin/agy', version: '1.2.16', logged_in: null },
        muse: { installed: true, path: '/Users/me/.local/bin/muse', version: '1.0.0', logged_in: null },
      }),
    }],
    models: {
      'claude@m4p@': [sonnetModel],
      'muse-claude@m4p@': [emberModel],
    },
  } as never)
  await openAddBot()
  const execCard = [...document.querySelectorAll<HTMLLabelElement>('.expert-role-card')].find((c) => c.textContent?.includes('執行者'))!
  await click(execCard)
  await settle()
  const tab = kindTab('Muse (Claude)')
  assert.ok(tab, '應有 Muse (Claude) 頁籤')
  assert.equal(tab.disabled, false, '遠端主機已安裝 claude 時應可選')
  assert.equal(document.querySelector('.new-bot-dialog-expert-wrapper, .new-bot-dialog')?.textContent?.includes('僅限本機'), false, '不應顯示僅限本機')
})
