import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, mockApi, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { sharedMock, virtualMockTime } from '../testing/sharedMock'
import { dispatchFrameForTest, resetStoreForTest, useStore } from '../store/store'
import type { ToolMap } from '../api/types'
import { OnboardingBanner, OnboardingChecklist } from './OnboardingChecklist'
import { QuickAddBots } from './QuickAddBots'
import { ApiError } from '../api/types'
import { resetLangForTest, setLangPref } from '../lib/i18n'

virtualMockTime()
async function closeShells() {
  const api = await import('../api')
  for (const sh of await api.fetchHostShells('local')) await api.closeHostShell('local', sh.pane_id, true)
}
afterEach(async () => {
  await unmountAll()
  localStorage.clear()
  resetLangForTest()
  await closeShells()
})
before(setupDom)
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const it = (name: string, fn: () => Promise<void>) => test(name, { timeout: 30_000 }, fn)
const btn = (root: ParentNode, text: string) => [...root.querySelectorAll('button')].find((b) => b.textContent?.includes(text))
const row = (kind: string) => document.querySelector(`.onb-row[data-kind="${kind}"]`)!
const step = (id: string) => document.querySelector(`.onb-step[data-step="${id}"]`)!
const none = { installed: false, path: null, version: null, logged_in: null }
const fresh = (over: Partial<ToolMap> = {}): ToolMap => ({ claude: none, codex: none, grok: none, agy: none, muse: none, 'muse-claude': none, 'claude-api': none, 'openai-api': none, ...over })

type MockInternals = { localTools: ToolMap; localIdentityStatus: Record<string, unknown> }
const internals = sharedMock as unknown as MockInternals
const originalMock = { tools: { ...internals.localTools }, identities: internals.localIdentityStatus }
after(() => {
  internals.localTools = originalMock.tools
  internals.localIdentityStatus = originalMock.identities
})

async function setLocal(tools: ToolMap, projects = false) {
  internals.localTools = { ...tools }
  internals.localIdentityStatus = {}
  await act(async () => {
    useStore.setState((s) => ({ localTools: tools, localIdentityStatus: {}, connected: true, projects: projects ? s.projects : [] }))
  })
}

it('一個 CLI 都沒裝：四列都是未安裝＋安裝鈕，下一步引導先裝 CLI', async () => {
  await setLocal(fresh())
  await mount(<OnboardingBanner compact={false} />)
  for (const k of ['claude', 'codex', 'grok', 'agy', 'muse']) assert.equal(row(k).getAttribute('data-state'), 'missing', k)
  assert.equal(step('herdr').getAttribute('data-state'), 'done')
  assert.equal(step('cli').getAttribute('data-state'), 'now')
  assert.match(document.body.textContent ?? '', /還沒有可用的 agent CLI/)
  assert.ok(btn(row('claude'), '安裝'))
  assert.equal(step('project').getAttribute('data-state'), 'todo')
  assert.equal(btn(document.body, '新增 Project'), undefined, 'CLI 還沒就緒前不能新增 Project')
})

it('claude 安裝：不帶 via_bot_id，daemon 開 shell；裝好後那列翻成已安裝・未登入並出現登入鈕', async () => {
  await setLocal(fresh())
  const requests = mockApi(sharedMock)
  await mount(<OnboardingBanner compact={false} />)
  await click(btn(row('claude'), '安裝')!)
  const post = requests.find((r) => r.method === 'POST' && /\/hosts\/local\/tools\/install$/.test(r.path))
  assert.ok(post, '打了 tools/install')
  assert.equal((post.body as Record<string, unknown>).kind, 'claude')
  assert.equal((post.body as Record<string, unknown>).via_bot_id, undefined)
  assert.equal(typeof (post.body as Record<string, unknown>).install_id, 'string')
  assert.ok(useStore.getState().shellView, '畫面切到安裝的 shell pane')
  await until(async () => {
    await useStore.getState().refreshTools('local')
    return row('claude').getAttribute('data-state') === 'out'
  }, '裝好後翻成未登入')
  assert.ok(btn(row('claude'), '開 shell 登入'), '未登入有登入鈕')
})

it('問不到登入狀態（null）顯示「問不到」，不說未登入，也沒有登入鈕', async () => {
  await setLocal(fresh({ grok: { installed: true, path: '/bin/grok', version: '1.0.0', logged_in: null } }))
  await mount(<OnboardingChecklist />)
  assert.equal(row('grok').getAttribute('data-state'), 'unknown')
  assert.match(row('grok').textContent ?? '', /問不到/)
  assert.doesNotMatch(row('grok').textContent ?? '', /未登入/)
  assert.equal(btn(row('grok'), '登入'), undefined)
})

it('agy 的安裝沿用確認框（不直接打 agy/install）', async () => {
  await setLocal(fresh())
  const requests = mockApi(sharedMock)
  await mount(<OnboardingChecklist />)
  await click(btn(row('agy'), '安裝 agy')!)
  await until(() => (document.body.textContent ?? '').includes('尚未安裝 agy，要自動安裝嗎？'), '確認框出現')
  assert.equal(requests.filter((r) => /agy\/install$/.test(r.path)).length, 0)
})

it('有 Project 且有就緒的 CLI：主畫面自動收起；環境設定用的清單照樣畫得出來', async () => {
  const ready = { installed: true, path: '/bin/claude', version: '2.1.0', logged_in: true }
  await setLocal(fresh({ claude: ready }))
  await act(async () => {
    useStore.setState({ projects: [{ id: 'p1', label: 'p', path: '/tmp', host: 'local' } as never] })
  })
  await mount(<OnboardingBanner compact={false} />)
  assert.equal(document.querySelector('.onb-banner'), null)
  await unmountAll()
  await mount(<OnboardingChecklist />)
  assert.equal(row('claude').getAttribute('data-state'), 'ok')
  assert.match(document.body.textContent ?? '', /環境已就緒/)
  assert.deepEqual([...document.querySelectorAll('.onb-step')].map((el) => [el.getAttribute('data-step'), el.getAttribute('data-state')]), [['herdr', 'done'], ['cli', 'done']], '環境就緒時不顯示矛盾的引導步驟')
})

it('新增 Bot 快速鈕：未登入的 kind 可點、點了開登入終端（不是新增 Bot）', async () => {
  await act(async () => {
    useStore.setState({
      localTools: fresh({ codex: { installed: true, path: '/bin/codex', version: '0.1.0', logged_in: false } }),
      projects: [{ id: 'p1', label: 'p', path: '/tmp', host: 'local' } as never],
      bots: [],
    })
  })
  const requests = mockApi(sharedMock)
  await mount(<QuickAddBots projectId="p1" />)
  const chip = btn(document.body, 'codex')!
  assert.equal(chip.disabled, false, '未登入的 chip 不再 disabled')
  assert.match(chip.textContent ?? '', /未登入/)
  await click(chip)
  await until(() => requests.some((r) => r.method === 'POST' && /\/hosts\/local\/shells$/.test(r.path)), '開了登入 shell')
  assert.equal(requests.some((r) => /\/projects\/p1\/bots$/.test(r.path)), false, '沒有新增 Bot')
  await until(() => Boolean(btn(document.body, '登入好了，重新偵測')), '提供重驗入口')
  internals.localTools = fresh({ codex: { installed: true, path: '/bin/codex', version: '0.1.0', logged_in: true } })
  await click(btn(document.body, '登入好了，重新偵測')!)
  await until(() => !btn(document.body, 'codex')?.textContent?.includes('未登入'), '重驗後 chip 恢復新增')
  assert.ok(requests.some((r) => /tools\/refresh$/.test(r.path)))
})

it('安裝中鈕維持「安裝中…」，tool_install_done 沒裝成：放開鈕、講逾時、不重新解析舊 pane', async () => {
  await setLocal(fresh())
  const requests = mockApi(sharedMock)
  await mount(<OnboardingBanner compact={false} />)
  await click(btn(row('codex'), '安裝')!)
  assert.match(row('codex').textContent ?? '', /安裝中…/)
  const pane = useStore.getState().shellView!.paneId
  await act(async () => {
    useStore.setState({ shellView: null, notices: [] })
    dispatchFrameForTest({ type: 'tool_install_done', data: { host: 'local', kind: 'codex', install_id: (requests.find((r) => /tools\/install$/.test(r.path))!.body as Record<string, unknown>).install_id, installed: false, pane_id: pane, pane_kept: true, timed_out: true } })
  })
  assert.equal(useStore.getState().shellView, null, '完成事件不可按舊 pane ID 重新開主機終端')
  assert.match(row('codex').textContent ?? '', /安裝/)
  assert.doesNotMatch(row('codex').textContent ?? '', /安裝中…/)
  assert.ok(useStore.getState().notices.some((n) => /逾時/.test(n.text)), '通知講清楚是逾時')
})

it('tool_install_done 裝成功：放開鈕、不開 pane', async () => {
  await setLocal(fresh())
  const requests = mockApi(sharedMock)
  await mount(<OnboardingBanner compact={false} />)
  await click(btn(row('grok'), '安裝')!)
  await act(async () => {
    useStore.setState({ shellView: null })
    dispatchFrameForTest({ type: 'tool_install_done', data: { host: 'local', kind: 'grok', install_id: (requests.find((r) => /tools\/install$/.test(r.path))!.body as Record<string, unknown>).install_id, installed: true, pane_id: 'w9:s9', pane_kept: false, timed_out: false } })
  })
  assert.equal(useStore.getState().shellView, null)
  assert.doesNotMatch(row('grok').textContent ?? '', /安裝中…/)
})

it('舊完成事件不能解除新安裝，superseded 只解除自己的請求且不開 pane', async () => {
  useStore.setState({ busy: {}, shellView: null })
  await setLocal(fresh())
  const requests = mockApi(sharedMock)
  await mount(<OnboardingBanner compact={false} />)
  await click(btn(row('codex'), '安裝')!)
  const first = (requests.find((r) => /tools\/install$/.test(r.path))!.body as Record<string, unknown>).install_id
  const done = { host: 'local', kind: 'codex', install_id: first, outcome: 'superseded', installed: false, pane_id: '', pane_kept: false, timed_out: false }
  await act(async () => { dispatchFrameForTest({ type: 'tool_install_done', data: done }) })
  assert.doesNotMatch(row('codex').textContent ?? '', /安裝中/)
  await click(btn(row('codex'), '安裝')!)
  await act(async () => {
    useStore.setState({ shellView: null })
    dispatchFrameForTest({ type: 'tool_install_done', data: done })
  })
  assert.match(row('codex').textContent ?? '', /安裝中/)
  assert.equal(useStore.getState().shellView, null)
  const second = (requests.filter((r) => /tools\/install$/.test(r.path)).at(-1)!.body as Record<string, unknown>).install_id
  assert.notEqual(first, second)
  await act(async () => { dispatchFrameForTest({ type: 'tool_install_done', data: { ...done, install_id: second } }) })
  assert.doesNotMatch(row('codex').textContent ?? '', /安裝中/)
})

it('完成事件先於 HTTP 回應到達，不重新打開已失效的安裝 pane', async () => {
  const { installKindOnHost } = await import('../lib/onboardingActions')
  useStore.setState({ busy: {}, shellView: null })
  mockApi({
    request: async (method, path, body) => {
      if (/tools\/install$/.test(path)) {
        const req = body as Record<string, unknown>
        dispatchFrameForTest({ type: 'tool_install_done', data: {
          host: 'local', kind: 'codex', install_id: req.install_id, outcome: 'superseded',
          installed: false, pane_id: '', pane_kept: false, timed_out: false,
        } })
        return { pane_id: 'old-pane', mode: 'shell', install_id: req.install_id }
      }
      return sharedMock.request(method, path, body)
    },
    upload: (...args) => sharedMock.upload(...args),
  })
  await act(async () => { await installKindOnHost('local', 'codex') })
  assert.equal(useStore.getState().busy['install:local:codex'], undefined)
  assert.equal(useStore.getState().shellView, null)
})

it('英文介面：清單文字、插值與複數都換成英文；切回繁中即時換回來（issue #1932）', async () => {
  await setLocal(fresh({ claude: { installed: true, path: '/bin/claude', version: '2.1.0', logged_in: false } }))
  await mount(<OnboardingBanner compact={false} />)
  assert.match(row('claude').textContent ?? '', /已安裝・未登入/)
  await act(async () => setLangPref('en'))
  assert.match(row('claude').textContent ?? '', /Installed · signed out/)
  assert.match(row('codex').textContent ?? '', /Not installed/)
  assert.ok(btn(row('codex'), 'Install'))
  assert.equal(btn(row('codex'), 'Install')?.title, 'Open a shell on this machine and run the official codex installer')
  assert.match(document.body.textContent ?? '', /No usable agent CLI yet/)
  assert.equal(document.querySelector('.onb-banner')?.getAttribute('aria-label'), 'Setup')
  await act(async () => setLangPref('system'))
  assert.match(row('codex').textContent ?? '', /未安裝/)
})

it('Windows：只有一顆「重新檢查」，herdr 是目前這一步；CLI 給可複製的 winget 指令，沒有安裝鈕', async () => {
  await setLocal(fresh())
  await act(async () => {
    useStore.setState({ platform: 'windows', connected: false, localHerdr: { server_version: null, protocol: null, protocol_supported: null, cli_version: null, mismatch: false } })
  })
  try {
    await mount(<OnboardingChecklist />)
    const recheck = () => [...document.querySelectorAll('button')].filter((b) => /重試|重新/.test(b.textContent ?? '')).map((b) => b.textContent)
    assert.equal(step('herdr').getAttribute('data-state'), 'now')
    assert.match(step('herdr').textContent ?? '', /還沒有安裝.*winget install --id Herdr\.Herdr -e.*複製指令.*不必重開 AG Man/)
    assert.deepEqual(recheck(), ['重新檢查'])
    for (const [kind, id] of [['claude', 'Anthropic.ClaudeCode'], ['codex', 'OpenAI.Codex'], ['agy', 'Google.AntigravityCLI'], ['grok', 'xAI.GrokBuild']]) {
      assert.ok(row(kind).textContent?.includes(`winget install --id ${id} -e`), kind)
      assert.equal(btn(row(kind), '安裝'), undefined, kind)
    }
    const herdr = (cli: string) => act(async () => useStore.setState((s) => ({ localHerdr: { ...s.localHerdr, cli_version: cli } })))
    await herdr('0.9.4')
    assert.match(step('herdr').textContent ?? '', /0\.9\.4 太舊，需要 0\.9\.5 以上.*winget/)
    assert.doesNotMatch(step('herdr').textContent ?? '', /server stop/)
    await herdr('0.10.0')
    assert.match(step('herdr').textContent ?? '', /已安裝，但還沒連上.*herdr --session agents-manager server/)
    assert.doesNotMatch(step('herdr').textContent ?? '', /winget/)
    assert.deepEqual(recheck(), ['重新檢查'])
    await act(async () => useStore.setState({ connected: true }))
    assert.equal(step('herdr').getAttribute('data-state'), 'done')
    assert.deepEqual(recheck(), ['重新檢查'])
  } finally {
    await act(async () => useStore.setState({ platform: '' }))
  }
})

it('已有可用的 CLI：沒裝的收在「其他 CLI（選用）」，預設收合；缺 herdr 時標題只講這件事', async () => {
  await setLocal(fresh({ claude: { installed: true, path: '/bin/claude', version: '2.1.0', logged_in: true } }))
  await act(async () => useStore.setState({ platform: 'windows', connected: false, localHerdr: { server_version: null, protocol: null, protocol_supported: null, cli_version: null, mismatch: false } }))
  try {
    await mount(<OnboardingBanner compact={false} />)
    assert.equal(document.querySelector('.onb-head h2')?.textContent, '還差一步：安裝 herdr')
    const more = document.querySelector<HTMLDetailsElement>('.onb-more')!
    assert.equal(more.open, false)
    assert.deepEqual([...more.querySelectorAll('.onb-row')].map((r) => r.getAttribute('data-kind')), ['codex', 'grok', 'agy', 'muse'])
    assert.equal(document.querySelector('.onb')?.textContent?.includes('✗'), false)
    assert.equal(btn(document.body, '新增 Project'), undefined)
  } finally {
    await act(async () => useStore.setState({ platform: '', connected: true }))
  }
})

it('「重新檢查」重讀 CLI 與整份狀態', async () => {
  await setLocal(fresh())
  const requests = mockApi(sharedMock)
  await mount(<OnboardingChecklist />)
  await click(btn(document.body, '重新檢查')!)
  await until(() => requests.some((r) => r.method === 'GET' && /\/state$/.test(r.path)), '重讀狀態')
  assert.ok(requests.some((r) => r.method === 'POST' && /\/hosts\/local\/tools\/refresh$/.test(r.path)))
})

it('daemon 回 unsupported_on_windows 時，錯誤訊息是「Windows 尚不支援」', async () => {
  const coded = new ApiError(422, { error: 'unsupported_on_windows', reason: 'unsupported_on_windows', feature: 'SSH remote host' }, 'x')
  assert.equal(coded.message, 'Windows 尚不支援（SSH remote host）')
  assert.equal(coded.body.message, coded.message)
  assert.equal(coded.body.reason, 'unsupported_on_windows')
  assert.equal(
    new ApiError(422, { error: 'unsupported_on_windows', reason: 'unsupported_on_windows', feature: 'separate agy account' }, 'x').message,
    'Windows 尚不支援獨立 agy 帳號的登入與登出（避免覆蓋預設帳號，請直接用預設 agy 帳號）',
  )
  assert.equal(new ApiError(500, { error: 'run: unsupported_on_windows: local shell' }, 'x').message, 'Windows 尚不支援（local shell）')
  assert.equal(new ApiError(500, { error: 'boom' }, 'x').message, 'boom')
})
