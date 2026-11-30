import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { Bubble } from './ChatPanel'

afterEach(unmountAll)
before(setupDom)
after(teardownDom)

const msg = (role: string, content: string) => ({
  id: `${role}1`, conversation_id: 'c1', turn_id: 't1', bot_id: 'b1', role, content, source: role === 'system' ? 'system' : 'web',
  incomplete: false, group_id: null, attachments: [], relay_from: null,
  terminal_snapshot: null, created_at: '2026-11-30T01:10:00.000Z',
}) as never

test('被撤回的使用者泡泡：淡化並標「已撤回・沒有送出」', async () => {
  await mount(<Bubble msg={msg('user', '分析後派給child')} ended="withdrawn" />)
  const article = document.querySelector('article.msg.user')!
  assert.ok(article.classList.contains('withdrawn'))
  assert.equal(article.querySelector('.ended-tag')?.textContent, '已撤回・沒有送出')
})

test('被中斷的使用者泡泡：標「已中斷」，不淡化', async () => {
  await mount(<Bubble msg={msg('user', '修W專案 排程問題')} ended="interrupted" />)
  const article = document.querySelector('article.msg.user')!
  assert.equal(article.querySelector('.ended-tag')?.textContent, '已中斷')
  assert.equal(article.classList.contains('withdrawn'), false)
})

test('中斷的系統說明顯示中文，不顯示 interrupted by user 原文', async () => {
  await mount(<Bubble msg={msg('system', 'interrupted by user')} />)
  const text = document.querySelector('article.msg.system .bubble')!.textContent ?? ''
  assert.match(text, /^已中斷：你按了停止，這則沒有做完。/)
  assert.doesNotMatch(text, /interrupted by user/)
})

test('一般使用者泡泡沒有收尾小標', async () => {
  await mount(<Bubble msg={msg('user', 'hi')} />)
  assert.equal(document.querySelector('.ended-tag'), null)
})
