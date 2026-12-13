import test from 'node:test'
import assert from 'node:assert/strict'
import { TOOL_UNKNOWN, UNKNOWN_HERDR, type IdentityStatusMap, type ToolMap, type ToolStatus } from '../api/types'
import { herdrDropBannerHidden, herdrState, onboardingModel, type HerdrState } from './onboarding'

const missing: ToolStatus = { installed: false, path: null, version: null, logged_in: null }
const tool = (logged_in: boolean | null): ToolStatus => ({ installed: true, path: '/bin/x', version: '1.0.0', logged_in })
const tools = (o: Partial<ToolMap> = {}): ToolMap => ({ claude: missing, codex: missing, grok: missing, agy: missing, muse: missing, 'muse-claude': missing, 'claude-api': missing, 'openai-api': missing, ...o })
const base = { identities: {} as IdentityStatusMap, herdr: 'ok' as HerdrState, projectCount: 1 }

test('一個 CLI 都沒裝：要顯示，下一步是裝 CLI，沒有任何一種就緒', () => {
  const m = onboardingModel({ ...base, tools: tools(), projectCount: 0 })
  assert.equal(m.needed, true)
  assert.equal(m.anyReady, false)
  assert.equal(m.next, 'cli')
  assert.deepEqual(m.rows.map((r) => r.state), ['missing', 'missing', 'missing', 'missing', 'missing'])
})

test('已安裝但未登入不算就緒；登入後才進到「新增 Project」', () => {
  assert.equal(onboardingModel({ ...base, tools: tools({ claude: tool(false) }), projectCount: 0 }).next, 'cli')
  const m = onboardingModel({ ...base, tools: tools({ claude: tool(true) }), projectCount: 0 })
  assert.equal(m.next, 'project')
  assert.equal(m.needed, true)
})

test('logged_in === null 是問不到，不是未登入：已安裝就算可用，狀態另列 unknown', () => {
  const m = onboardingModel({ ...base, tools: tools({ grok: tool(null) }) })
  assert.deepEqual(m.rows.map((r) => [r.kind, r.state]), [['grok', 'unknown']])
  assert.equal(m.anyReady, true)
  assert.equal(m.needed, false)
})

test('預設帳號未登入但有已登入的命名身份：這個 kind 算已登入', () => {
  const identities = { cc1: { name: 'cc1', kind: 'claude', logged_in: true, reason: null, account: 'me@x.com' } } as unknown as IdentityStatusMap
  const m = onboardingModel({ ...base, tools: tools({ claude: tool(false) }), identities })
  assert.equal(m.rows[0].state, 'ok')
  assert.equal(m.rows[0].account, 'me@x.com')
})

test('有 Project、有就緒的 CLI、herdr 連著：自動收起；herdr 斷線或沒有 Project 又出現', () => {
  const ok = { ...base, tools: tools({ codex: tool(true) }) }
  assert.equal(onboardingModel(ok).needed, false)
  assert.equal(onboardingModel(ok).next, 'done')
  assert.equal(onboardingModel({ ...ok, herdr: 'down' }).next, 'herdr')
  assert.equal(onboardingModel({ ...ok, projectCount: 0 }).next, 'project')
})

test('pending 數：缺 herdr 與沒有可用的 CLI 才算，選用的 CLI 不算', () => {
  assert.equal(onboardingModel({ ...base, tools: tools({ claude: tool(true), codex: tool(false) }) }).pending, 0)
  assert.equal(onboardingModel({ ...base, tools: tools({ claude: tool(true) }), herdr: 'down' }).pending, 1)
  assert.equal(onboardingModel({ ...base, tools: tools(), herdr: 'missing' }).pending, 2)
})

test('缺 herdr＋有 CLI：下一步是 herdr，沒裝的 CLI 收進選用', () => {
  const m = onboardingModel({ ...base, tools: tools({ claude: tool(true), codex: tool(false) }), herdr: 'missing', projectCount: 0 })
  assert.equal(m.next, 'herdr')
  assert.deepEqual(m.rows.map((r) => r.kind), ['claude', 'codex'])
  assert.deepEqual(m.optional.map((r) => r.kind), ['grok', 'agy', 'muse'])
})

test('缺 herdr＋沒 CLI：下一步仍是 herdr，五種 CLI 都列出來給人挑', () => {
  const m = onboardingModel({ ...base, tools: tools(), herdr: 'missing', projectCount: 0 })
  assert.equal(m.next, 'herdr')
  assert.equal(m.rows.length, 5)
  assert.equal(m.optional.length, 0)
})

test('herdr 狀態：Windows 分沒裝／太舊／連不上／還在查，其他平台只看有沒有連上', () => {
  const cli = (cli_version: string | null, server_version: string | null = null) => ({ ...UNKNOWN_HERDR, cli_version, server_version })
  const unchecked = tools({ claude: TOOL_UNKNOWN, codex: TOOL_UNKNOWN, grok: TOOL_UNKNOWN, agy: TOOL_UNKNOWN, muse: TOOL_UNKNOWN, 'muse-claude': TOOL_UNKNOWN })
  const win = { platform: 'windows', connected: false, tools: tools() }
  assert.equal(herdrState({ ...win, herdr: cli(null) }), 'missing')
  assert.equal(herdrState({ ...win, herdr: cli(null), tools: unchecked }), 'checking')
  assert.equal(herdrState({ ...win, herdr: cli('0.9.4') }), 'old')
  assert.equal(herdrState({ ...win, herdr: cli('0.9.5', '0.9.4'), connected: true }), 'old')
  assert.equal(herdrState({ ...win, herdr: cli('0.10.0') }), 'down')
  assert.equal(herdrState({ ...win, herdr: cli(null), connected: true }), 'ok')
  for (const platform of ['linux', 'macos', '']) {
    assert.equal(herdrState({ platform, connected: true, herdr: cli('0.9.1', '0.9.1'), tools: tools() }), 'ok')
    assert.equal(herdrState({ platform, connected: false, herdr: cli(null), tools: tools() }), 'down')
  }
})

test('「連線中斷」橫幅：Windows 第一次開、還沒連上過才不顯示；曾連上或其他平台照舊', () => {
  const first = { platform: 'windows', state: 'missing' as HerdrState, everConnected: false, projectCount: 0 }
  assert.equal(herdrDropBannerHidden(first), true)
  assert.equal(herdrDropBannerHidden({ ...first, state: 'down' }), true)
  assert.equal(herdrDropBannerHidden({ ...first, projectCount: 1 }), true)
  assert.equal(herdrDropBannerHidden({ ...first, state: 'down', projectCount: 1 }), false)
  assert.equal(herdrDropBannerHidden({ ...first, everConnected: true }), false)
  assert.equal(herdrDropBannerHidden({ ...first, platform: 'linux' }), false)
})
