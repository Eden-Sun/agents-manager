import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { click, mount, settle, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest } from '../store/store'
import { VoiceAndTranslatePanel } from './VoiceAndTranslatePanel'
import type { EnvTabId } from '../lib/envTabs'

afterEach(unmountAll)
before(setupDom)
after(() => {
  resetStoreForTest()
  teardownDom()
})

const claudeSettings = {
  enabled: true,
  key_present: true,
  key_error: null,
  models: ['claude-haiku-5-5'],
  efforts: ['low'],
  uses: [],
  groups: [
    { id: 'translate', label: '翻譯', uses: ['message_translate', 'changelog_translate'], enabled: true, model: 'claude-haiku-5-5', effort: 'low', max_per_hour: 120, default_model: 'claude-haiku-5-5', default_effort: 'low', default_max_per_hour: 120, auto: true },
  ],
  groupsApi: true,
}
const openaiSettings = {
  enabled: true,
  key_file: '~/.config/agents-manager/openai-api-key',
  key_present: true,
  key_error: null,
  spent_usd: 0,
  spent_bots_usd: 0,
  spent_uses_usd: 0,
  voice_input: { enabled: true, provider: 'openai', backup: true, gemini_available: true, openai_available: true },
}
const geminiSettings = { enabled: false, key_file: '~/.config/agents-manager/gemini-api-key', key_present: false, key_error: null, spent_month_usd: 0 }

function stub(puts: unknown[]) {
  globalThis.fetch = (async (input: string, init?: RequestInit) => {
    const path = String(input).replace(/^\/api/, '').split('?')[0]
    if (path === '/session') return new Response(JSON.stringify({ token: 'test-token' }), { status: 200 })
    if (path === '/claude-api/settings' && init?.method === 'PUT') {
      puts.push({ url: path, body: JSON.parse(String(init.body)) })
      return new Response(JSON.stringify(claudeSettings), { status: 200 })
    }
    if (path === '/claude-api/settings') return new Response(JSON.stringify(claudeSettings), { status: 200 })
    if (path === '/openai-api/settings' && init?.method === 'PUT') {
      puts.push({ url: path, body: JSON.parse(String(init.body)) })
      return new Response(JSON.stringify({ ...openaiSettings, voice_input: { ...openaiSettings.voice_input, provider: 'gemini' } }), { status: 200 })
    }
    if (path === '/openai-api/settings') return new Response(JSON.stringify(openaiSettings), { status: 200 })
    if (path === '/gemini-api/settings') return new Response(JSON.stringify(geminiSettings), { status: 200 })
    return new Response('{}', { status: 404 })
  }) as unknown as typeof fetch
}

test('語音與翻譯分頁：供應商狀態列、翻譯、語音輸入、朗讀四區齊全，跳轉按鈕正確', async () => {
  stub([])
  const jumps: EnvTabId[] = []
  const root = await mount(<VoiceAndTranslatePanel onJump={(tab) => jumps.push(tab)} />)
  await settle()
  assert.ok(root.querySelector('[data-testid=voice-translate-provider-claude-api]')?.textContent?.includes('啟用中'), 'Claude 狀態啟用中')
  assert.ok(root.querySelector('[data-testid=voice-translate-provider-openai-api]')?.textContent?.includes('啟用中'), 'OpenAI 狀態啟用中')
  assert.ok(root.querySelector('[data-testid=voice-translate-provider-gemini-api]')?.textContent?.includes('未設定'), 'Gemini 狀態未設定')
  assert.ok(root.querySelector('[data-testid=message-translation-settings]'), '翻譯區存在')
  assert.ok(root.querySelector('[data-testid=voice-input-settings]'), '語音輸入區存在')
  assert.ok(root.querySelector('[data-testid=voice-translate-section-voice-output]'), '朗讀區存在')
  await click(root.querySelector<HTMLButtonElement>('[data-testid=voice-translate-jump-gemini-api]')!)
  await click(root.querySelector<HTMLButtonElement>('[data-testid=voice-translate-jump-claude-api]')!)
  assert.deepEqual(jumps, ['gemini-api', 'claude-api'])
})

test('語音輸入只送 voice_input 改動', async () => {
  const puts: unknown[] = []
  stub(puts)
  const root = await mount(<VoiceAndTranslatePanel onJump={() => {}} />)
  await settle()
  const sel = root.querySelector<HTMLSelectElement>('[data-testid=openai-api-voice-provider]')!
  const setter = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'value')!.set!
  setter.call(sel, 'gemini')
  sel.dispatchEvent(new Event('change', { bubbles: true }))
  await settle()
  root.querySelector<HTMLFormElement>('[data-testid=voice-input-settings]')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
  await settle()
  assert.deepEqual(puts, [{ url: '/openai-api/settings', body: { voice_input: { provider: 'gemini' } } }])
})

test('語音輸入語言：舊 daemon 沒回時顯示繁中，改選只送 language', async () => {
  const puts: unknown[] = []
  stub(puts)
  const root = await mount(<VoiceAndTranslatePanel onJump={() => {}} />)
  await settle()
  const sel = root.querySelector<HTMLSelectElement>('[data-testid=voice-input-language]')!
  assert.equal(sel.value, 'zh-tw')
  assert.deepEqual([...sel.options].map((o) => o.value), ['zh-tw', 'zh-cn', 'en', 'ja', 'auto'])
  Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'value')!.set!.call(sel, 'ja')
  sel.dispatchEvent(new Event('change', { bubbles: true }))
  await settle()
  root.querySelector<HTMLFormElement>('[data-testid=voice-input-settings]')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
  await settle()
  assert.deepEqual(puts, [{ url: '/openai-api/settings', body: { voice_input: { language: 'ja' } } }])
})
