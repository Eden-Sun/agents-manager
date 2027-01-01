import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { mount, act, typeInto, setupDom, teardownDom, unmountAll, click } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import type { Bot, PatchBotInput, Project } from '../api/types'
import { BotSettingsPanel } from './BotSettingsPanel'

before(setupDom)
afterEach(async () => {
  await unmountAll()
})
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const mk = (role: Bot['role'], track: string | null = null) =>
  ({ id: 'b1', name: 'one', project_id: 'p1', kind: 'claude', role, track, model: 'opus', effort: 'medium', fast: false, identity: null, persona: null, live_apply_deferred: false, needs_restart: false }) as unknown as Bot

const expert = { id: 'p1', label: 'proj', path: '/p1', host: 'local', mode: 'expert', workspace_id: null, github: null, created_at: '' } as unknown as Project

function Harness() {
  const open = useStore((s) => s.settingsBotId === 'b1')
  return open ? <BotSettingsPanel botId="b1" /> : null
}

const pill = (label: string) => [...document.querySelectorAll<HTMLButtonElement>('.role-field button[role="radio"]')].find((b) => b.textContent?.trim() === label)!
const trackInput = () => document.querySelector<HTMLInputElement>('.track-field input')
const saveButton = () => document.querySelector<HTMLButtonElement>('button[form="bot-settings-form-b1"]')!

async function setup(bot: Bot) {
  const sent: PatchBotInput[] = []
  useStore.setState({
    bots: [bot],
    projects: [expert],
    runs: {},
    busy: {},
    selectedBotId: 'b1',
    settingsBotId: 'b1',
    refreshState: async () => {},
    patchBot: async (_id: string, input: PatchBotInput) => {
      sent.push(input)
      return { needsRestart: false, deferred: false, remappedModel: null }
    },
  } as never)
  await mount(<Harness />)
  return sent
}

test('選專家後出現 track 欄；空白時儲存停用，且不送出', async () => {
  const sent = await setup(mk(null))
  await click(pill('專家'))
  assert.ok(trackInput(), '選了專家就出現 track 欄位')
  assert.equal(saveButton().disabled, true, '空白 track 不能儲存')
  assert.match(document.querySelector('.track-field')?.textContent ?? '', /空白不能儲存/)
  assert.deepEqual(sent, [], '選角色本身不送出，要按儲存')
})

test('填了 track 後按底部儲存：一次 PATCH {role:"specialist", track}', async () => {
  const sent = await setup(mk(null))
  await click(pill('專家'))
  await typeInto(trackInput()!, ' infra ')
  await act(async () => {})
  assert.equal(saveButton().disabled, false)
  await click(saveButton())
  assert.deepEqual(sent, [{ role: 'specialist', track: 'infra' }])
})

test('已是專家時 track 欄位帶入現有值，選其他角色不出現 track 欄', async () => {
  await setup(mk('specialist', 'ui'))
  assert.equal(pill('專家').getAttribute('aria-checked'), 'true')
  assert.equal(trackInput()?.value, 'ui')
  await click(pill('顧問'))
  assert.equal(trackInput(), null)
})

test('錯誤碼 track_required 與 user_only 顯示成人話', async () => {
  const { ApiError } = await import('../api/types')
  const { errTextForTest } = await import('../store/store')
  assert.match(errTextForTest(new ApiError(400, { error: 'track_required' }, 'bad request')), /負責任務/)
  assert.match(errTextForTest(new ApiError(403, { error: 'forbidden', reason: 'user_only' }, 'forbidden')), /只有使用者能改/)
})

const standard = { id: 'p1', label: 'proj', path: '/p1', host: 'local', mode: 'parent_child', workspace_id: null, github: null, created_at: '' } as unknown as Project
const kwCheck = () => document.querySelector<HTMLInputElement>('.kw-rounds input[type="checkbox"]')
const kwNumber = () => document.querySelector<HTMLInputElement>('.kw-rounds-count input')
const kwText = () => document.querySelector('.kw-rounds')?.textContent ?? ''

async function setupStandard(bot: Bot) {
  const sent: PatchBotInput[] = []
  useStore.setState({
    bots: [bot],
    projects: [standard],
    runs: {},
    busy: {},
    selectedBotId: 'b1',
    settingsBotId: 'b1',
    refreshState: async () => {},
    patchBot: async (_id: string, input: PatchBotInput) => {
      sent.push(input)
      return { needsRestart: false, deferred: false, remappedModel: null }
    },
  } as never)
  await mount(<Harness />)
  return sent
}

test('一般模式：自動保溫開關預設 3 次、範圍 1–12，存成 runtime_override.keep_warm_rounds', async () => {
  const sent = await setupStandard(mk('executor'))
  assert.equal(kwCheck()!.checked, false)
  assert.equal(kwNumber(), null)
  await act(async () => kwCheck()!.click())
  assert.equal(kwCheck()!.checked, true)
  assert.equal(kwNumber()!.value, '3')
  assert.equal(kwNumber()!.min, '1')
  assert.equal(kwNumber()!.max, '12')
  await typeInto(kwNumber()!, '7')
  await act(async () => {})
  await click(saveButton())
  assert.deepEqual(sent, [{ runtime_override: { keep_warm_rounds: 7 } }])
})

test('一般模式的子 Bot（managed_by=child）也能設自動保溫並儲存', async () => {
  const sent = await setupStandard({ ...mk('executor'), managed_by: 'child' } as Bot)
  assert.equal(kwCheck()!.disabled, false)
  await act(async () => kwCheck()!.click())
  await act(async () => {})
  await click(saveButton())
  assert.deepEqual(sent, [{ runtime_override: { keep_warm_rounds: 3 } }])
})

test('非 claude、codex 的種類：自動保溫停用並寫明原因（muse-claude 也一樣）', async () => {
  await setupStandard({ ...mk('executor'), kind: 'grok' } as Bot)
  assert.equal(kwCheck()!.disabled, true)
  assert.match(kwText(), /目前只支援 claude 與 codex/)
  await unmountAll()
  await setupStandard({ ...mk('executor'), kind: 'muse-claude' } as Bot)
  assert.equal(kwCheck()!.disabled, true)
  assert.match(kwText(), /目前只支援 claude 與 codex/)
})

test('專家模式忽略自動保溫次數：非主力 codex 留有舊次數時仍顯示「不保溫」', async () => {
  await setup({ ...mk('executor'), kind: 'codex', primary: false, runtime_override: { keep_warm_rounds: 3 } } as Bot)
  assert.match(document.querySelector('.rt-fields')?.textContent ?? '', /非主力的 codex 不保溫/)
})

test('工作模式開著的 codex 顧問會保溫，不顯示「不保溫」；關掉工作模式、關保溫或不是顧問就顯示', async () => {
  const shown = async (role: Bot['role'], work_mode: boolean, override: Bot['runtime_override'] = null, role_policy: Project['role_policy'] = null) => {
    await unmountAll()
    const bot = { ...mk(role), kind: 'codex', primary: false, runtime_override: override } as Bot
    await setup(bot)
    await act(async () => useStore.setState({ projects: [{ ...expert, work_mode, role_policy }] }))
    return /非主力的 codex 不保溫/.test(document.querySelector('.rt-fields')?.textContent ?? '')
  }
  assert.equal(await shown('advisor', true), false)
  assert.equal(await shown('advisor', true, { keep_warm_rounds: 3 }), false)
  assert.equal(await shown('advisor', false), true)
  assert.equal(await shown('executor', true), true)
  assert.equal(await shown('advisor', true, { keep_warm: false }), true)
  assert.equal(await shown('advisor', true, null, { advisor: { keep_warm: false } }), true)
  assert.equal(await shown('advisor', true, { keep_warm: true }, { advisor: { keep_warm: false } }), false)
})

test('自動保溫的說明寫明次數用完後回到原本的排程', async () => {
  await setupStandard(mk('executor'))
  assert.match(kwText(), /用完就回到原本的排程/)
})

test('專家模式專案不顯示自動保溫', async () => {
  await setup(mk('executor'))
  assert.equal(document.querySelector('.kw-rounds'), null)
})

test('釘成主力：顯示剩餘次數與取代主力保溫排程的提示；超出 1–12 時儲存停用', async () => {
  await setupStandard({ ...mk('executor'), primary: true, runtime_override: { keep_warm_rounds: 3 }, keep_warm_rounds_max: 3, keep_warm_rounds_left: 2 } as Bot)
  assert.match(kwText(), /目前剩餘 2\/3 次/)
  assert.match(kwText(), /取代主力預設的保溫排程/)
  await typeInto(kwNumber()!, '13')
  await act(async () => {})
  assert.equal(saveButton().disabled, true)
  assert.match(kwText(), /次數請填 1 到 12 的整數/)
})

test('非主力 codex：設了自動保溫次數就不再顯示「非主力的 codex 不保溫」；沒設仍顯示', async () => {
  await setupStandard({ ...mk('executor'), kind: 'codex', primary: false } as Bot)
  assert.match(document.querySelector('.rt-fields')?.textContent ?? '', /非主力的 codex 不保溫/)
  await act(async () => kwCheck()!.click())
  await act(async () => {})
  assert.equal(document.querySelector('.rt-fields')?.textContent?.includes('非主力的 codex 不保溫'), false)
})
