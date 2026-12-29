import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { click, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import type { Bot, ModelInfo, PatchBotInput } from '../api/types'
import { ApiModelFields, ModelQuickPicker } from './ModelPicker'

before(setupDom)
afterEach(async () => {
  await unmountAll()
})
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const model = (id: string, over: Partial<ModelInfo> = {}): ModelInfo => ({
  id,
  display_name: id,
  description: '',
  is_default: false,
  default_effort: null,
  efforts: ['low', 'medium', 'high'],
  service_tiers: [],
  ...over,
})

const CLAUDE_MODELS = [
  model('opus', { is_default: true, default_effort: 'high' }),
  model('sonnet', { default_effort: 'high' }),
  model('haiku', { default_effort: 'medium' }),
]

function setup(botModel: string | null, effort: string | null = null) {
  const bot = { id: 'b1', name: 'b1', project_id: 'p1', kind: 'claude', model: botModel, effort, fast: false, identity: null, needs_restart: false } as unknown as Bot
  const patches: PatchBotInput[] = []
  useStore.setState({
    bots: [bot],
    models: { 'claude@local@': CLAUDE_MODELS },
    busy: {},
    patchBot: (async (_id: string, input: PatchBotInput) => {
      patches.push(input)
      return { needsRestart: false }
    }) as never,
  })
  return patches
}

async function openMenu() {
  await mount(<ModelQuickPicker botId="b1" kind="claude" host="local">模型</ModelQuickPicker>)
  const trigger = document.querySelector<HTMLButtonElement>('button[aria-label="改模型"]')
  assert.ok(trigger)
  await click(trigger)
}

const modelItems = () => [...document.querySelectorAll<HTMLButtonElement>('[aria-label="模型"] button[role="menuitemradio"]')]
const checkedModels = () => modelItems().filter((b) => b.getAttribute('aria-checked') === 'true').map((b) => b.textContent)

test('存完整 id 的 claude bot：對應的別名 chip 亮著（aria-checked 與 on）', async () => {
  setup('claude-sonnet-5-5')
  await openMenu()
  assert.deepEqual(checkedModels(), ['sonnet'])
  assert.deepEqual(modelItems().filter((b) => b.classList.contains('on')).map((b) => b.textContent), ['sonnet'])
})

test('點目前已經選的模型（存的是完整 id）：不送 patchBot，只關選單', async () => {
  const patches = setup('claude-sonnet-5-5')
  await openMenu()
  const sonnet = modelItems().find((b) => b.textContent === 'sonnet')
  assert.ok(sonnet)
  await click(sonnet)
  assert.deepEqual(patches, [], '同一個模型不能把設定改回別名')
  assert.equal(document.querySelector('.model-quick-pop'), null, '選單關掉')
})

test('點另一個模型照常送出', async () => {
  const patches = setup('claude-sonnet-5-5')
  await openMenu()
  const haiku = modelItems().find((b) => b.textContent === 'haiku')
  assert.ok(haiku)
  await click(haiku)
  assert.deepEqual(patches, [{ model: 'haiku' }])
})

test('haiku bot（存完整 id）：「廠推薦」標在 haiku 的預設強度 Medium，不是 opus 的 High', async () => {
  setup('claude-haiku-5-5')
  await openMenu()
  const tagged = [...document.querySelectorAll('.effort-recommended')].map((e) => e.closest('button')?.textContent ?? '')
  assert.equal(tagged.length, 1, tagged.join('|'))
  assert.ok(tagged[0].startsWith('Medium'), tagged[0])
})

test('沒指定模型的 bot：預設那顆亮著', async () => {
  setup(null)
  await openMenu()
  assert.deepEqual(checkedModels(), ['opus'])
  assert.deepEqual(modelItems().filter((b) => b.classList.contains('on')).map((b) => b.textContent), ['opus'])
})

test('沒指定強度：模型的預設強度亮著', async () => {
  setup(null)
  await openMenu()
  const checkedEfforts = [...document.querySelectorAll('[aria-label="強度"] button[aria-checked="true"]')]
  assert.equal(checkedEfforts.length, 1)
  assert.ok(checkedEfforts[0].textContent?.startsWith('High'))
})

test('有指定強度就照指定的', async () => {
  setup(null, 'low')
  await openMenu()
  const checkedEfforts = [...document.querySelectorAll('[aria-label="強度"] button[aria-checked="true"]')]
  assert.equal(checkedEfforts.length, 1)
  assert.ok(checkedEfforts[0].textContent?.startsWith('Low'))
})

test('沒指定時點亮著的預設那顆仍會送出', async () => {
  const patches = setup(null)
  await openMenu()
  const opus = modelItems().find((b) => b.textContent === 'opus')
  assert.ok(opus)
  await click(opus)
  assert.deepEqual(patches, [{ model: 'opus' }])
})

test('帳號記住的強度另標「此帳號預設」，不冒充廠推薦；沒指定時亮帳號值', async () => {
  setup('claude-opus-5-5')
  useStore.setState({
    models: { 'claude@local@': [model('opus', { is_default: true, default_effort: 'high', account_default_effort: 'low' })] },
  })
  await openMenu()
  const buttons = [...document.querySelectorAll<HTMLButtonElement>('[aria-label="強度"] button')]
  const text = (label: string) => buttons.find((b) => b.textContent?.startsWith(label))?.textContent ?? ''
  assert.equal(text('High'), 'High廠推薦')
  assert.equal(text('Low'), 'Low此帳號預設')
  assert.equal(text('Medium'), 'Medium')
  const checked = buttons.filter((b) => b.getAttribute('aria-checked') === 'true').map((b) => b.textContent)
  assert.deepEqual(checked, ['Low此帳號預設'])
})

test('沒有帳號記住的值：只有廠推薦，亮的是廠推薦那一級', async () => {
  setup('claude-opus-5-5')
  useStore.setState({
    models: { 'claude@local@': [model('opus', { is_default: true, default_effort: 'high', account_default_effort: null })] },
  })
  await openMenu()
  assert.equal(document.querySelectorAll('.effort-account').length, 0)
  const checked = [...document.querySelectorAll('[aria-label="強度"] button[aria-checked="true"]')].map((b) => b.textContent)
  assert.deepEqual(checked, ['High廠推薦'])
})

test('方案擋下的 muse 模型：列出但停用並寫方案名，點了不送 patch', async () => {
  const bot = { id: 'b1', name: 'b1', project_id: 'p1', kind: 'muse', model: 'muse-ember-1.1', effort: null, fast: false, identity: null, needs_restart: false } as unknown as Bot
  const patches: PatchBotInput[] = []
  useStore.setState({
    bots: [bot],
    models: {
      'muse@local@': [
        model('muse-ember-1.1'),
        model('muse-wonder-1.0', { plan_blocked: 'Muse Code Everyday Usage' }),
      ],
    },
    busy: {},
    patchBot: (async (_id: string, input: PatchBotInput) => {
      patches.push(input)
      return { needsRestart: false }
    }) as never,
  })
  await mount(<ModelQuickPicker botId="b1" kind="muse" host="local">模型</ModelQuickPicker>)
  const trigger = document.querySelector<HTMLButtonElement>('button[aria-label="改模型"]')
  assert.ok(trigger)
  await click(trigger)
  const items = [...document.querySelectorAll<HTMLButtonElement>('[aria-label="模型"] button[role="menuitemradio"]')]
  const wonder = items.find((b) => b.textContent?.includes('muse-wonder-1.0'))
  assert.ok(wonder)
  assert.equal(wonder.disabled, true, '被方案擋下的列必須停用')
  assert.ok(wonder.textContent?.includes('Muse Code Everyday Usage'), wonder.textContent)
  await click(wonder)
  assert.deepEqual(patches, [], '被擋下的模型不能送出')
  assert.ok(document.querySelector('.model-quick-pop'), '選單保持開著，理由還看得到')
})

const MUSE_BLOCKED_DEFAULT = [
  model('muse-ember-1.1'),
  model('muse-wonder-1.0', { is_default: true, plan_blocked: 'Muse Code Everyday Usage' }),
]

function setupMuseNoModel(models: ModelInfo[]) {
  const bot = { id: 'b1', name: 'b1', project_id: 'p1', kind: 'muse', model: null, effort: null, fast: false, identity: null, needs_restart: false } as unknown as Bot
  const patches: PatchBotInput[] = []
  useStore.setState({
    bots: [bot],
    models: { 'muse@local@': models },
    busy: {},
    patchBot: (async (_id: string, input: PatchBotInput) => {
      patches.push(input)
      return { needsRestart: false }
    }) as never,
  })
  return patches
}

test('沒設模型且預設被方案擋下：不亮任何列，顯示先選可用模型的提示，點可用模型會存', async () => {
  const patches = setupMuseNoModel(MUSE_BLOCKED_DEFAULT)
  await mount(<ModelQuickPicker botId="b1" kind="muse" host="local">模型</ModelQuickPicker>)
  const trigger = document.querySelector<HTMLButtonElement>('button[aria-label="改模型"]')
  assert.ok(trigger)
  await click(trigger)
  assert.deepEqual(checkedModels(), [], '沒有模型時不能把可用列亮成目前選擇')
  assert.equal(modelItems().some((b) => b.classList.contains('on')), false, '沒有模型時不能有亮著的列')
  assert.ok(document.body.textContent?.includes('不能用預設模型 muse-wonder-1.0'), document.body.textContent)
  const ember = modelItems().find((b) => b.textContent?.includes('muse-ember-1.1'))
  assert.ok(ember)
  await click(ember)
  assert.equal(patches.length, 1, '點可用模型必須送出儲存')
  assert.equal(patches[0].model, 'muse-ember-1.1')
})

test('沒設模型且預設可用：照舊亮預設列', async () => {
  setupMuseNoModel([model('muse-ember-1.1', { is_default: true }), model('muse-wonder-1.0')])
  await mount(<ModelQuickPicker botId="b1" kind="muse" host="local">模型</ModelQuickPicker>)
  const trigger = document.querySelector<HTMLButtonElement>('button[aria-label="改模型"]')
  assert.ok(trigger)
  await click(trigger)
  assert.deepEqual(checkedModels().map((x) => x.trim()), ['muse-ember-1.1'])
})

test('設定面板（既有 bot）：沒設模型且預設被擋下時不亮任何列並顯示提示；建立表單模式照舊亮可用列', async () => {
  useStore.setState({
    models: { 'muse@local@': MUSE_BLOCKED_DEFAULT },
    busy: {},
  })
  await mount(<ApiModelFields kind="muse" host="local" existingBot model={null} onModel={() => {}} effort={null} onEffort={() => {}} fast={false} onFast={() => {}} />)
  const radios = [...document.querySelectorAll<HTMLButtonElement>('[role="radio"]')]
  assert.equal(radios.some((b) => b.classList.contains('on')), false, '既有 bot 沒設模型時不能亮起可用列假裝已選')
  assert.ok(document.body.textContent?.includes('不能用預設模型 muse-wonder-1.0'), document.body.textContent)
  await unmountAll()
  await mount(<ApiModelFields kind="muse" host="local" model={null} onModel={() => {}} effort={null} onEffort={() => {}} fast={false} onFast={() => {}} />)
  const radios2 = [...document.querySelectorAll<HTMLButtonElement>('[role="radio"]')]
  const onRow = radios2.find((b) => b.classList.contains('on'))
  assert.ok(onRow?.textContent?.includes('muse-ember-1.1'), '建立表單要亮起將送出的可用模型')
})
