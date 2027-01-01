import test, { after, afterEach, before, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, fakeApi, mount, settle, setupDom, teardownDom, unmountAll, until, type FakeRequest } from '../testing/domHarness'
import { useStore } from '../store/store'
import type { Bot, Project } from '../api/types'
import { Sidebar } from './Sidebar'

afterEach(unmountAll)
before(setupDom)
after(teardownDom)

const project = (id: string, mode: 'parent_child' | 'expert' = 'parent_child'): Project => ({
  id,
  label: `proj-${id}`,
  path: `/${id}`,
  host: 'local',
  mode,
  workspace_id: null,
  github: null,
  created_at: '',
})

const bot = (id: string, projectId: string, role: Bot['role'] = null, name = `bot-${id}`): Bot => ({
  id,
  name,
  project_id: projectId,
  kind: 'claude',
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
  role,
  manager_use: true,
  track: null,
  runtime_override: null,
} as unknown as Bot)

let requests: FakeRequest[] = []

beforeEach(() => {
  useStore.setState({
    localTools: {
      claude: { installed: true, path: '/bin/claude', version: '2.1.0', logged_in: true },
      codex: { installed: true, path: '/bin/codex', version: '0.1.0', logged_in: true },
      grok: { installed: true, path: '/bin/grok', version: '1.0.0', logged_in: true },
      agy: { installed: true, path: '/bin/agy', version: '1.0.0', logged_in: true },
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

function setValue(el: HTMLInputElement | HTMLSelectElement, value: string, type: 'input' | 'change' = 'change') {
  const proto = el instanceof HTMLSelectElement ? HTMLSelectElement.prototype : HTMLInputElement.prototype
  const setter = Object.getOwnPropertyDescriptor(proto, 'value')!.set!
  setter.call(el, value)
  el.dispatchEvent(new Event(type, { bubbles: true }))
}

async function change(el: HTMLInputElement | HTMLSelectElement, value: string, type: 'input' | 'change' = 'change') {
  await act(async () => setValue(el, value, type))
  await settle()
}

const openAddBot = async () => {
  await mount(<Sidebar />)
  await settle()
  const open = [...document.querySelectorAll<HTMLButtonElement>('.sidebar-foot-actions button')].find((b) => b.textContent?.trim() === '新增 Bot')!
  await click(open)
  await settle()
  await until(() => !document.querySelector('.new-bot-dialog-expert-wrapper') || document.querySelector('.expert-role-picker') !== null, '專家表單載入')
}

test('一般模式（parent_child）：對話框結構不變，含分享區，不出現專家角色卡片', async () => {
  useStore.setState({
    projects: [project('p-normal', 'parent_child')],
    bots: [bot('b1', 'p-normal')],
    selectedProjectId: 'p-normal',
    selectedBotId: 'b1',
  } as never)

  await openAddBot()

  assert.equal(document.querySelectorAll('.expert-role-picker').length, 0, '一般模式不應有角色選擇')
  const share = [...document.querySelectorAll<HTMLElement>('.field')].find((f) => f.textContent?.includes('用途（分享）') || f.textContent?.includes('分享'))
  assert.ok(share, '一般模式應有分享區塊')
})

test('專家模式：最上面選角色，分享區隱藏', async () => {
  useStore.setState({
    projects: [project('p-expert', 'expert')],
    bots: [],
    selectedProjectId: 'p-expert',
    selectedBotId: null,
  } as never)

  await openAddBot()

  const picker = document.querySelector('.expert-role-picker')
  assert.ok(picker, '專家模式應有角色選擇卡')
  assert.equal(picker?.querySelectorAll('.expert-role-card').length, 4, '應有四種角色：管理者、顧問、執行者、專家')

  const share = [...document.querySelectorAll<HTMLElement>('.field')].find((f) => f.textContent?.includes('用途（分享）') || f.textContent?.includes('建立為分享用 Bot'))
  assert.equal(share, undefined, '專家模式應隱藏分享區塊')
})

test('專家模式：專案已有管理者時管理者灰掉並註明「已有管理者 <名稱>」', async () => {
  useStore.setState({
    projects: [project('p-expert', 'expert')],
    bots: [bot('b-mgr', 'p-expert', 'manager', 'big-boss')],
    selectedProjectId: 'p-expert',
    selectedBotId: 'b-mgr',
  } as never)

  await openAddBot()

  const mgrCard = [...document.querySelectorAll<HTMLLabelElement>('.expert-role-card')].find((c) => c.textContent?.includes('管理者'))!
  assert.ok(mgrCard.classList.contains('disabled'), '已有管理者時卡片應加上 disabled')
  assert.match(mgrCard.textContent ?? '', /已有管理者 big-boss/)
  const input = mgrCard.querySelector<HTMLInputElement>('input[type="radio"]')!
  assert.equal(input.disabled, true, '已有管理者時 radio 應 disabled')
})

test('專家模式：選專家時出現必填 track 欄位，沒填不能送出；填了之後送出 PATCH 帶 role 與 track', async () => {
  useStore.setState({
    projects: [project('p-expert', 'expert')],
    bots: [],
    selectedProjectId: 'p-expert',
    selectedBotId: null,
  } as never)

  await openAddBot()

  const specCard = [...document.querySelectorAll<HTMLLabelElement>('.expert-role-card')].find((c) => c.textContent?.includes('專家'))!
  await click(specCard)
  await settle()

  const trackInput = [...document.querySelectorAll<HTMLInputElement>('input')].find((i) => i.placeholder?.includes('billing'))
  assert.ok(trackInput, '選專家應出現 track 輸入框')

  const submit = [...document.querySelectorAll<HTMLButtonElement>('button')].find((b) => b.textContent?.trim() === '新增並啟動')!
  assert.equal(submit.disabled, true, '沒填 track 不能送出')

  await change(trackInput, 'billing', 'input')
  await change(trackInput, 'billing', 'change')

  const nameInput = [...document.querySelectorAll<HTMLInputElement>('input')].find((i) => i.value === 'billing')
  assert.ok(nameInput, '專家預設名稱應為 track')

  assert.equal(submit.disabled, false, '填好 track 且名稱合法後可送出')

  await click(submit)
  await settle(50)

  const post = requests.find((r) => r.method === 'POST' && /\/projects\/p-expert\/bots$/.test(r.path))
  assert.ok(post, '應有 POST 建立 bot')

  const patch = requests.find((r) => r.method === 'PATCH' && /\/bots\/new-b1$/.test(r.path))
  assert.ok(patch, '應有 PATCH /api/bots/{id}')
  const patchBody = patch.body as { role?: string; track?: string; manager_use?: boolean }
  assert.equal(patchBody.role, 'specialist')
  assert.equal(patchBody.track, 'billing')
  assert.equal(patchBody.manager_use, true)
})

test('專家模式：執行者依模型清單建議最新 Haiku，kind、model、effort 仍可自訂', async () => {
  useStore.setState({
    projects: [project('p-expert', 'expert')],
    bots: [],
    selectedProjectId: 'p-expert',
    selectedBotId: null,
    models: {
      'claude@local@': [
        {
          id: 'claude-haiku-5-4', display_name: 'Claude Haiku 5.4', description: '', is_default: false,
          default_effort: 'medium', account_default_effort: 'high', efforts: ['low', 'medium'], service_tiers: [],
        },
        {
          id: 'claude-haiku-5-5', display_name: 'Claude Haiku 5.5', description: '', is_default: false,
          default_effort: 'medium', account_default_effort: 'high', efforts: ['low', 'medium'], service_tiers: [],
        },
      ],
    },
  } as never)

  await openAddBot()

  const execCard = [...document.querySelectorAll<HTMLLabelElement>('.expert-role-card')].find((c) => c.textContent?.includes('執行者'))!
  await click(execCard)
  await settle()

  assert.match(document.querySelector('.field-note')?.textContent ?? '', /Claude Haiku \(low\)/)
  const modelGroup = document.querySelector('[role="radiogroup"][aria-label="模型"]')!
  const modelBtns = [...modelGroup.querySelectorAll<HTMLButtonElement>('.opt')]
  const latest = modelBtns.find((b) => b.title?.includes('claude-haiku-5-5'))!
  assert.equal(latest.getAttribute('aria-checked'), 'true', '要預選模型清單中版本最新的 Haiku')
  assert.equal(latest.disabled, false, '模型仍可由使用者調整')

  const codexBtn = [...document.querySelectorAll<HTMLButtonElement>('[aria-label="kind"] .opt')].find((b) => b.textContent?.trim() === 'codex')!
  assert.equal(codexBtn.disabled, false, 'kind 仍可由使用者調整')

  const effortGroup = document.querySelector('[role="radiogroup"][aria-label="強度"]')!
  const lowBtn = [...effortGroup.querySelectorAll<HTMLButtonElement>('.opt')].find((b) => b.textContent?.includes('L'))!
  const mediumBtn = [...effortGroup.querySelectorAll<HTMLButtonElement>('.opt')].find((b) => b.textContent?.includes('M'))!
  assert.equal(lowBtn.getAttribute('aria-checked'), 'true', '預設強度應依執行者建議選 low')
  await click(mediumBtn)
  await settle()
  assert.equal(mediumBtn.getAttribute('aria-checked'), 'true', '強度仍可由使用者調整')
})

test('專家模式：管理者角色不顯示「可被管理者使用」勾選', async () => {
  useStore.setState({
    projects: [project('p-expert', 'expert')],
    bots: [],
    selectedProjectId: 'p-expert',
    selectedBotId: null,
  } as never)

  await openAddBot()

  const mgrCard = [...document.querySelectorAll<HTMLLabelElement>('.expert-role-card')].find((c) => c.textContent?.includes('管理者'))!
  await click(mgrCard)
  await settle()

  const mgrUse = [...document.querySelectorAll<HTMLSpanElement>('span')].find((s) => s.textContent?.trim() === '可被管理者使用')
  assert.equal(mgrUse, undefined, '管理者角色不顯示「可被管理者使用」')

  const advCard = [...document.querySelectorAll<HTMLLabelElement>('.expert-role-card')].find((c) => c.textContent?.includes('顧問'))!
  await click(advCard)
  await settle()

  const advMgrUse = [...document.querySelectorAll<HTMLSpanElement>('span')].find((s) => s.textContent?.trim() === '可被管理者使用')
  assert.ok(advMgrUse, '顧問角色應顯示「可被管理者使用」')
})

test('專家模式：選專家 → 強度預選 medium；手動改 high 後切換模型仍是 high；改選顧問 → high', async () => {
  useStore.setState({
    projects: [project('p-expert', 'expert')],
    bots: [bot('mgr-1', 'p-expert', 'manager', 'existing-mgr')],
    selectedProjectId: 'p-expert',
    selectedBotId: null,
    models: {
      'claude@local@': [
        {
          id: 'claude-sonnet-4-6',
          display_name: 'Claude Sonnet 4.6',
          description: '',
          is_default: true,
          default_effort: 'medium',
          account_default_effort: 'high',
          efforts: ['low', 'medium', 'high'],
          service_tiers: [],
        },
        {
          id: 'claude-opus-4-6',
          display_name: 'Claude Opus 4.6',
          description: '',
          is_default: false,
          default_effort: 'high',
          account_default_effort: 'high',
          efforts: ['low', 'medium', 'high'],
          service_tiers: [],
        },
      ],
      'codex@local@': [
        {
          id: 'codex-astra',
          display_name: 'Codex Astra',
          description: '',
          is_default: true,
          default_effort: 'high',
          account_default_effort: 'high',
          efforts: ['low', 'medium', 'high'],
          service_tiers: [],
        },
      ],
    },
  } as never)

  await openAddBot()

  const specCard = [...document.querySelectorAll<HTMLLabelElement>('.expert-role-card')].find((c) => c.textContent?.includes('專家'))!
  await click(specCard)
  await settle()

  const effortGroup = document.querySelector('[role="radiogroup"][aria-label="強度"]')
  assert.ok(effortGroup, '應顯示強度選項組')

  const mediumBtn = [...effortGroup.querySelectorAll<HTMLButtonElement>('.opt')].find((b) => b.textContent?.includes('M'))
  assert.ok(mediumBtn, '應有 medium 按鈕')
  assert.equal(mediumBtn.getAttribute('aria-checked'), 'true', '專家模式下選專家強度應預選 medium')
  assert.ok(mediumBtn.querySelector('.effort-recommended')?.textContent?.includes('建議'), 'medium 應標記「建議」')

  const highBtn = [...effortGroup.querySelectorAll<HTMLButtonElement>('.opt')].find((b) => b.textContent?.includes('H'))
  assert.ok(highBtn, '應有 high 按鈕')
  assert.equal(highBtn.getAttribute('aria-checked'), 'false', 'high 不應被預選')
  assert.ok(highBtn.querySelector('.effort-account')?.textContent?.includes('此帳號預設'), 'high 應保留「此帳號預設」標記')

  await click(highBtn)
  await settle()
  assert.equal(highBtn.getAttribute('aria-checked'), 'true', '手動點選後 high 應為 checked')

  const opusModelBtn = [...document.querySelectorAll<HTMLButtonElement>('[role="radiogroup"][aria-label="模型"] .opt')].find(
    (b) => b.title?.includes('claude-opus-4-6') || b.textContent?.includes('Opus')
  )
  assert.ok(opusModelBtn, '應有 Opus 模型按鈕')
  await click(opusModelBtn)
  await settle()

  const highBtnAfterModelSwitch = [...document.querySelectorAll<HTMLButtonElement>('[role="radiogroup"][aria-label="強度"] .opt')].find(
    (b) => b.textContent?.includes('H')
  )
  assert.equal(highBtnAfterModelSwitch?.getAttribute('aria-checked'), 'true', '切換模型後手動選擇的 high 仍應被保留')

  const advCard = [...document.querySelectorAll<HTMLLabelElement>('.expert-role-card')].find((c) => c.textContent?.includes('顧問'))!
  await click(advCard)
  await settle()

  const advHighBtn = [...document.querySelectorAll<HTMLButtonElement>('[role="radiogroup"][aria-label="強度"] .opt')].find(
    (b) => b.textContent?.includes('H')
  )
  assert.equal(advHighBtn?.getAttribute('aria-checked'), 'true', '改選顧問後強度應預選 high')
})

test('專家模式：選了 claude 身份後改選顧問（kind 變 codex），身份清掉、不把 claude 身份送給 codex', async () => {
  useStore.setState({
    projects: [project('p-expert', 'expert')],
    bots: [],
    selectedProjectId: 'p-expert',
    selectedBotId: null,
    identities: [{ name: 'cc1', kind: 'claude', env: {}, args: [], host: 'local' }],
  } as never)

  await openAddBot()
  const card = (label: string) => [...document.querySelectorAll<HTMLLabelElement>('.expert-role-card')].find((c) => c.textContent?.includes(label))!
  await click(card('執行者'))
  await settle()
  const cc1 = [...document.querySelectorAll<HTMLButtonElement>('.identity-field [role=radio]')].find((b) => b.textContent?.includes('cc1'))
  assert.ok(cc1, 'claude 身份 cc1 可選')
  await click(cc1)
  await settle()
  await click(card('顧問'))
  await settle()
  const submit = [...document.querySelectorAll<HTMLButtonElement>('button')].find((b) => b.textContent?.trim() === '新增並啟動')!
  await click(submit)
  await until(() => requests.some((r) => r.method === 'POST' && /\/projects\/p-expert\/bots$/.test(r.path)), '應有 POST 建立 bot')
  const body = requests.find((r) => r.method === 'POST' && /\/projects\/p-expert\/bots$/.test(r.path))!.body as { kind?: string; identity?: string | null }
  assert.equal(body.kind, 'codex')
  assert.equal(body.identity ?? null, null)
})

test('專家模式：claude-api 只在顧問可選；其他角色 disabled 並說明原因；切離顧問時改回建議 kind', async () => {
  useStore.setState({
    projects: [project('p-expert', 'expert')],
    bots: [],
    selectedProjectId: 'p-expert',
    selectedBotId: null,
  } as never)
  await openAddBot()
  const apiBtn = () => [...document.querySelectorAll<HTMLButtonElement>('[aria-label="kind"] .opt')].find((b) => b.textContent?.includes('claude-api'))!
  const card = (label: string) => [...document.querySelectorAll<HTMLLabelElement>('.expert-role-card')].find((c) => c.textContent?.includes(label))!

  assert.ok(apiBtn(), 'claude-api 要列出來')
  assert.equal(apiBtn().disabled, true)
  assert.match(apiBtn().title, /只能當顧問/)
  assert.ok(apiBtn().closest('.opt-wrap')?.querySelector('.kind-missing-reason')?.textContent?.includes('限顧問'), '要有可見的限顧問原因標籤')
  for (const label of ['管理者', '專家']) {
    await click(card(label))
    await settle()
    assert.equal(apiBtn().disabled, true, `${label} 不能選 claude-api`)
  }

  await click(card('顧問'))
  await settle()
  assert.equal(apiBtn().disabled, false, '顧問可選 claude-api')
  assert.match(document.querySelector('.field-note')?.textContent ?? '', /Codex Astra \(high\) \/ Claude API Opus \(high\)/)
  await click(apiBtn())
  await settle()
  assert.equal(apiBtn().getAttribute('aria-checked'), 'true')

  const text = document.querySelector('form')!.textContent ?? ''
  assert.doesNotMatch(text, /context 與保溫/)
  assert.doesNotMatch(text, /分享/)

  await click(card('執行者'))
  await settle()
  assert.equal(apiBtn().getAttribute('aria-checked'), 'false')
  assert.equal(apiBtn().disabled, true)
  const claudeBtn = [...document.querySelectorAll<HTMLButtonElement>('[aria-label="kind"] .opt')].find((b) => b.textContent?.trim() === 'claude')!
  assert.equal(claudeBtn.getAttribute('aria-checked'), 'true')
})

test('專家模式：建 claude-api 顧問只送 daemon 收的欄位，PATCH 帶 role／manager_use、不帶 runtime_override', async () => {
  useStore.setState({
    projects: [project('p-expert', 'expert')],
    bots: [],
    selectedProjectId: 'p-expert',
    selectedBotId: null,
  } as never)
  await openAddBot()
  const card = (label: string) => [...document.querySelectorAll<HTMLLabelElement>('.expert-role-card')].find((c) => c.textContent?.includes(label))!
  await click(card('顧問'))
  await settle()
  const apiBtn = [...document.querySelectorAll<HTMLButtonElement>('[aria-label="kind"] .opt')].find((b) => b.textContent?.includes('claude-api'))!
  await click(apiBtn)
  await settle()
  const submit = [...document.querySelectorAll<HTMLButtonElement>('button')].find((b) => b.textContent?.trim() === '新增並啟動')!
  assert.equal(submit.disabled, false, 'claude-api 不看 CLI 安裝，可送出')
  await click(submit)
  await settle(50)

  const post = requests.find((r) => r.method === 'POST' && /\/projects\/p-expert\/bots$/.test(r.path))!
  const body = post.body as Record<string, unknown>
  assert.equal(body.kind, 'claude-api')
  assert.equal(body.autostart, false)
  assert.ok(!body.identity, '不送 identity')
  for (const k of ['share_profile', 'share_folder', 'confirm_trusted', 'args', 'env']) assert.ok(!(k in body) || !body[k] || (Array.isArray(body[k]) && !(body[k] as unknown[]).length), `不送 ${k}`)
  assert.equal(body.persona ?? null, null, '沒填人設送 null（claude-api 的 system prompt 也吃人設，欄位照常顯示）')

  const patch = requests.find((r) => r.method === 'PATCH' && /\/bots\/new-b1$/.test(r.path))!
  const patchBody = patch.body as Record<string, unknown>
  assert.equal(patchBody.role, 'advisor')
  assert.equal(patchBody.manager_use, true)
  assert.ok(!('runtime_override' in patchBody), 'claude-api 不送 runtime_override')
})

test('專家模式：角色 PATCH 失敗時不啟動 Bot，表單留著並顯示錯誤', async () => {
  useStore.setState({
    projects: [project('p-expert', 'expert')],
    bots: [],
    selectedProjectId: 'p-expert',
    selectedBotId: null,
  } as never)

  await openAddBot()
  const routed = globalThis.fetch
  globalThis.fetch = (async (input: string, init?: { method?: string; body?: string }) => {
    if (init?.method === 'PATCH' && /\/bots\/new-b1$/.test(String(input))) {
      requests.push({ method: 'PATCH', path: String(input), body: init.body ? JSON.parse(init.body) : undefined })
      return new Response(JSON.stringify({ error: 'boom' }), { status: 500 })
    }
    return routed(input, init as RequestInit)
  }) as unknown as typeof fetch

  const specCard = [...document.querySelectorAll<HTMLLabelElement>('.expert-role-card')].find((c) => c.textContent?.includes('專家'))!
  await click(specCard)
  await settle()
  const trackInput = [...document.querySelectorAll<HTMLInputElement>('input')].find((i) => i.placeholder?.includes('billing'))!
  await change(trackInput, 'billing', 'input')
  await change(trackInput, 'billing', 'change')
  const submit = [...document.querySelectorAll<HTMLButtonElement>('button')].find((b) => b.textContent?.trim() === '新增並啟動')!
  await click(submit)
  await until(() => requests.some((r) => r.method === 'PATCH' && /\/bots\/new-b1$/.test(r.path)), '應有 PATCH')
  await settle(100)

  assert.equal(requests.some((r) => r.method === 'POST' && /\/bots\/new-b1\/start/.test(r.path)), false, 'PATCH 失敗不應啟動')
  assert.ok(document.querySelector('.new-expert-bot-form')?.textContent?.includes('角色設定失敗'), '表單要留著並顯示錯誤')
})

test('專家模式：工作模式開著時新增 codex 顧問不顯示「不保溫」，沒開就顯示', async () => {
  for (const work_mode of [true, false]) {
    await unmountAll()
    useStore.setState({
      projects: [{ ...project('p-expert', 'expert'), work_mode }],
      bots: [],
      selectedProjectId: 'p-expert',
      selectedBotId: null,
    } as never)
    await openAddBot()
    await click([...document.querySelectorAll<HTMLLabelElement>('.expert-role-card')].find((c) => c.textContent?.includes('顧問'))!)
    await settle()
    await click([...document.querySelectorAll<HTMLButtonElement>('[aria-label="kind"] .opt')].find((b) => b.textContent?.trim() === 'codex')!)
    await settle()
    await click([...document.querySelectorAll<HTMLButtonElement>('button')].find((b) => b.textContent?.trim() === '自訂')!)
    await settle()
    const editor = document.querySelector('.expert-runtime-editor')
    assert.ok(editor)
    assert.equal(/非主力的 codex 不保溫/.test(editor.textContent ?? ''), !work_mode)
  }
})
