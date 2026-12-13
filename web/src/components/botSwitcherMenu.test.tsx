import test from 'node:test'
import assert from 'node:assert/strict'
import { renderToStaticMarkup } from 'react-dom/server'
import { BotSwitcherMenu } from './BotSwitcher.tsx'
import { setLangOverride } from '../lib/i18n'
import type { Bot, Project } from '../api/types'

setLangOverride('zh-TW')

const project = { id: 'p1', label: 'proj' } as Project
const bots = [{ id: 'b1', name: 'one', kind: 'claude', project_id: 'p1' }, { id: 'b2', name: 'two', kind: 'codex', project_id: 'p1' }] as Bot[]

test('換 bot 選單：menu＋menuitemradio，目前那顆 aria-checked，項目 tabIndex=-1（由 useMenuKeys 管焦點）', () => {
  const html = renderToStaticMarkup(<BotSwitcherMenu groups={[{ project, bots }]} botId="b2" onPick={() => {}} />)
  assert.match(html, /role="menu"/)
  assert.equal((html.match(/role="menuitemradio"/g) ?? []).length, 2)
  assert.equal((html.match(/aria-checked="true"/g) ?? []).length, 1)
  assert.doesNotMatch(html, /role="(listbox|option)"/)
  assert.equal((html.match(/tabindex="-1"/g) ?? []).length, 2)
})

test('專家模式：副管理者在管理者之後，且帶副標示', () => {
  const expert = { ...project, mode: 'expert', deputy: { bot_id: 'b2', after_sec: 120 } } as Project
  const members = [{ ...bots[1], role: 'advisor' }, { ...bots[0], role: 'manager' }, { id: 'b3', name: 'other', kind: 'claude', project_id: 'p1', role: 'advisor' }] as Bot[]
  const html = renderToStaticMarkup(<BotSwitcherMenu groups={[{ project: expert, bots: members }]} onPick={() => {}} />)
  assert.ok(html.indexOf('one') < html.indexOf('two'))
  assert.ok(html.indexOf('two') < html.indexOf('顧問'))
  assert.equal((html.match(/bot-deputy-tag/g) ?? []).length, 1)
  assert.match(html, /副管理者.*120/)
})

test('專家模式：分享 bot 歸「分享用」分段，排在執行者之後，沒有段縮寫', () => {
  const expert = { ...project, mode: 'expert' } as Project
  const members = [
    { ...bots[0], role: 'executor', share_profile: null },
    { ...bots[1], role: null, share_profile: 'restricted' },
  ] as Bot[]
  const html = renderToStaticMarkup(<BotSwitcherMenu groups={[{ project: expert, bots: members }]} onPick={() => {}} />)
  assert.ok(html.indexOf('執行者') < html.indexOf('分享用'))
  assert.ok(html.indexOf('分享用') < html.indexOf('two'))
  assert.ok(html.indexOf('one') < html.indexOf('分享用'))
})

test('專家模式：執行者 role_pending 不掛重複「執」標籤，專家 role_pending 改用小黃點提示', () => {
  const expert = { ...project, mode: 'expert' } as Project
  const members = [
    { ...bots[0], role: 'executor', role_pending: true },
    { ...bots[1], role: 'specialist', track: 'infra', role_pending: true },
  ] as Bot[]
  const html = renderToStaticMarkup(<BotSwitcherMenu groups={[{ project: expert, bots: members }]} onPick={() => {}} />)
  assert.doesNotMatch(html, /bot-role-tag/, '選單分段列上不掛重複角色文字標籤')
  assert.equal((html.match(/bot-role-pending-dot/g) ?? []).length, 1, '只有影響分派的專家保留待套用黃點')
})
