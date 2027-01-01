import test from 'node:test'
import assert from 'node:assert/strict'
import { apiProvider, isApiKind, KIND_LABEL } from './kindMeta'
import { shortModel } from '../lib/shortModel'
import { ensureCurrentModel, parseModelSeries } from '../lib/modelSeries'
import { toToolMap } from '../api/normalize'
import { CREATABLE_KINDS, MODEL_OPTIONS, museEffortsFor, openAiApiEffortsFor } from '../api/types'
import { cliLoginCommand } from '../lib/quotaLogin'

test('isApiKind：claude-api 與 openai-api 是 API kind；CLI kind 不是', () => {
  assert.equal(isApiKind('claude-api'), true)
  assert.equal(isApiKind('openai-api'), true)
  for (const k of ['claude', 'codex', 'grok', 'agy', 'muse']) assert.equal(isApiKind(k), false, k)
  assert.equal(KIND_LABEL.muse, 'muse')
  assert.ok(CREATABLE_KINDS.includes('muse'))
  assert.equal(isApiKind(null), false)
  assert.equal(isApiKind(undefined), false)
})

test('apiProvider：依 kind 回供應商，非 API kind 回 null', () => {
  assert.equal(apiProvider('claude-api'), 'anthropic')
  assert.equal(apiProvider('openai-api'), 'openai')
  assert.equal(apiProvider('codex'), null)
})

test('openai-api 標籤是 OpenAI，可建立，核准模型 astra（預設）／sol／luna', () => {
  assert.equal(KIND_LABEL['openai-api'], 'OpenAI')
  assert.ok(CREATABLE_KINDS.includes('openai-api'))
  assert.deepEqual([...MODEL_OPTIONS['openai-api']], ['gpt-6-luna', 'gpt-6.2-sol', 'gpt-6.2-astra'])
  assert.equal(MODEL_OPTIONS['openai-api'][2], 'gpt-6.2-astra', '建立表單 astra 排最後（依家族便宜到貴）')
  assert.equal(openAiApiEffortsFor('gpt-6.2-astra').includes('none'), false, 'astra 不收 none')
  assert.equal(openAiApiEffortsFor('gpt-6-luna').includes('none'), true, 'luna 收 none')
})

test('shortModel：openai-api 留下版本與名稱（gpt-6.2-astra → 6.2-astra）', () => {
  assert.equal(shortModel('openai-api', 'gpt-6.2-astra'), '6.2-astra')
  assert.equal(shortModel('openai-api', 'gpt-6-luna'), '6-luna')
  assert.equal(shortModel('openai-api', 'gpt-6.2-sol'), '6.2-sol')
})

test('muse kind：保底模型含 contributor 變體、minimal~max（spark-1.2 無 max）、去 muse- 前綴縮寫、禁自動更新 login 指令', () => {
  assert.deepEqual([...MODEL_OPTIONS.muse], [
    'muse-wonder-1.0',
    'muse-wonder-1.0-contributor',
    'muse-ember-1.1',
    'muse-ember-1.0',
    'muse-spark-1.3',
    'muse-spark-1.3-contributor',
    'muse-spark-1.2',
    'muse-spark-1.2-contributor',
  ])
  assert.deepEqual([...museEffortsFor('muse-wonder-1.0')], ['minimal', 'low', 'medium', 'high', 'xhigh', 'max'])
  assert.deepEqual([...museEffortsFor('muse-wonder-1.0-contributor')], ['minimal', 'low', 'medium', 'high', 'xhigh', 'max'])
  assert.deepEqual([...museEffortsFor('muse-spark-1.2')], ['minimal', 'low', 'medium', 'high', 'xhigh'])
  assert.deepEqual([...museEffortsFor('muse-spark-1.2-contributor')], ['minimal', 'low', 'medium', 'high', 'xhigh'])
  assert.equal(shortModel('muse', 'muse-spark-1.3'), 'spark-1.3')
  assert.equal(shortModel('muse', 'muse-wonder-1.0'), 'wonder-1.0')
  assert.equal(cliLoginCommand('muse', 'local', 'linux'), 'MUSE_NO_AUTO_UPDATE=1 muse login')
  assert.equal(cliLoginCommand('muse', 'far', 'windows'), 'MUSE_NO_AUTO_UPDATE=1 muse login')
  assert.equal(
    cliLoginCommand('muse', 'local', 'windows'),
    "& { $o0 = $env:MUSE_NO_AUTO_UPDATE; try { $env:MUSE_NO_AUTO_UPDATE = '1'; muse login } finally { $env:MUSE_NO_AUTO_UPDATE = $o0; } }",
  )
  assert.equal(cliLoginCommand('codex', 'local', 'windows'), 'codex login --device-auth')
  const fallback = ensureCurrentModel([], 'muse-custom', 'muse').models[0]
  assert.deepEqual(fallback.efforts, ['minimal', 'low', 'medium', 'high', 'xhigh', 'max'])
  assert.equal(fallback.default_effort, 'high')
  const sparkFallback = ensureCurrentModel([], 'muse-spark-1.2', 'muse').models[0]
  assert.deepEqual(sparkFallback.efforts, ['minimal', 'low', 'medium', 'high', 'xhigh'])
  assert.equal(toToolMap({ claude: { installed: true } }).muse.installed, false)
  assert.equal(toToolMap(undefined).muse.installed, true)
})

test('parseModelSeries：openai-api 的系列與 codex 分開', () => {
  assert.deepEqual(parseModelSeries('openai-api', 'gpt-6-luna'), { series: 'openai:luna', version: [6] })
  assert.deepEqual(parseModelSeries('codex', 'gpt-6-luna'), { series: 'codex:luna', version: [6] })
})
