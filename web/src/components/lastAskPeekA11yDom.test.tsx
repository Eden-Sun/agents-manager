import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { click, mount, settle, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { LastAskPeek } from './ChatPanel'

afterEach(unmountAll)
before(setupDom)
after(teardownDom)

const ask = (content: string) => ({
  id: 'u1', conversation_id: 'c1', turn_id: 't1', bot_id: 'b1', role: 'user', content, source: 'web',
  incomplete: false, group_id: null, attachments: [], relay_from: null,
  terminal_snapshot: null, created_at: '2026-10-10T00:00:00.000Z',
})

async function renderAsk(content: string, onJump: () => void = () => {}) {
  await mount(<LastAskPeek msg={ask(content) as never} turnId="t1" onJump={onJump} />)
  return document.querySelector<HTMLButtonElement>('.lastq-body')!
}

test('沒被夾掉的提問：展開鈕不宣告 aria-expanded（點了是捲到那則，不是展開）', async () => {
  const button = await renderAsk('短問題')
  assert.ok(button, '要畫出提問浮窗')
  assert.equal(button.hasAttribute('aria-expanded'), false, '不能宣告成收合中的折疊鈕')
})

test('被夾掉的提問：收合時 aria-expanded=false，點開後變 true', async () => {
  const proto = HTMLElement.prototype
  const ownClientHeight = Object.getOwnPropertyDescriptor(proto, 'clientHeight')!
  Object.defineProperty(proto, 'scrollHeight', { configurable: true, get: () => 200 })
  Object.defineProperty(proto, 'clientHeight', { configurable: true, get: () => 40 })
  try {
    const button = await renderAsk('很長很長的提問'.repeat(40))
    await settle(20)
    assert.equal(button.getAttribute('aria-expanded'), 'false', '收合時宣告 false')
    await click(document.querySelector('.lastq-body')!)
    await settle(20)
    assert.equal(document.querySelector('.lastq-body')!.getAttribute('aria-expanded'), 'true', '展開後宣告 true')
  } finally {
    delete (proto as { scrollHeight?: number }).scrollHeight
    Object.defineProperty(proto, 'clientHeight', ownClientHeight)
  }
})

test('關閉鈕收掉提問浮窗', async () => {
  await renderAsk('短問題')
  assert.ok(document.querySelector('.lastq'))
  await click(document.querySelector('.lastq-x')!)
  await settle(20)
  assert.equal(document.querySelector('.lastq'), null)
})

test('被夾掉的提問：第一下展開，第二下才捲到那則', async () => {
  const proto = HTMLElement.prototype
  const ownClientHeight = Object.getOwnPropertyDescriptor(proto, 'clientHeight')!
  Object.defineProperty(proto, 'scrollHeight', { configurable: true, get: () => 200 })
  Object.defineProperty(proto, 'clientHeight', { configurable: true, get: () => 40 })
  let jumps = 0
  try {
    await renderAsk('很長很長的提問'.repeat(40), () => {
      jumps += 1
    })
    await settle(20)
    await click(document.querySelector('.lastq-body')!)
    await settle(20)
    assert.equal(jumps, 0, '第一下只展開')
    assert.equal(document.querySelector('.lastq')!.classList.contains('open'), true)
    await click(document.querySelector('.lastq-body')!)
    await settle(20)
    assert.equal(jumps, 1, '第二下捲到這則')
  } finally {
    delete (proto as { scrollHeight?: number }).scrollHeight
    Object.defineProperty(proto, 'clientHeight', ownClientHeight)
  }
})

test('手機上提問浮窗是輸入列上方的正常流條，不再浮在訊息上；× 在手機上看得到', () => {
  const css = readFileSync(new URL('./chatPanel.css', import.meta.url), 'utf8')
  const at = css.indexOf('.lastq-host {')
  assert.ok(at > 0, '手機列要有 .lastq-host')
  const phone = css.slice(css.lastIndexOf('@media', at), at + 3000)
  assert.match(phone, /^@media \(width <= 640px\)/)
  assert.match(phone, /\.lastq-slot \{\s*position: static;/)
  assert.match(phone, /\.lastq button\.lastq-x \{\s*display: grid;/)
  assert.match(phone, /\.lastq-text \{[^}]*-webkit-line-clamp: 2;/)
})

test('標籤和時間是浮在條上緣、跟訊息時間同一套樣式的小字，提問文字吃滿整條寬度', async () => {
  await renderAsk('短問題')
  const cap = document.querySelector('.lastq-cap')!
  assert.deepEqual([...cap.children].map((c) => c.className), ['lastq-tag', 'lastq-time'])
  assert.equal(document.querySelector('.lastq-body > .lastq-text')!.textContent, '短問題')
  const css = readFileSync(new URL('./chatPanel.css', import.meta.url), 'utf8')
  assert.match(css, /\n\.lastq-text \{\s*display: contents;/)
  assert.ok(document.querySelector('.lastq > .lastq-shine'))
  assert.match(css, /\.lastq-shine \{[^}]*overflow: hidden;[^}]*border-radius: inherit;/)
  assert.doesNotMatch(css, /background-position/)
  const phone = css.slice(css.indexOf('.lastq-host {'))
  assert.ok(cap.classList.contains('msg-time'), '沿用訊息時間的字級與顏色')
  const capRules = [...css.matchAll(/\.lastq-cap \{([^}]*)\}/g)]
  assert.equal(capRules.length, 1, '桌機和手機共用同一條規則')
  const capRule = capRules[0][1]
  assert.match(capRule, /position: absolute;[^}]*bottom: 100%;[^}]*right: 4px;/)
  assert.doesNotMatch(capRule, /background|border|font-size|color|font-weight/)
  assert.doesNotMatch(css, /\.lastq-(tag|time)\b/, '標籤和時間不再有自己的樣式')
  assert.match(phone, /\.lastq \{[^}]*grid-template-columns: minmax\(0, 1fr\) auto;[^}]*overflow: visible;/)
})

test('桌機：浮窗不裁掉上緣外的標籤，全高展開時上緣留得下標籤', () => {
  const css = readFileSync(new URL('./chatPanel.css', import.meta.url), 'utf8')
  assert.doesNotMatch(css.match(/\n\.lastq \{([^}]*)\}/)![1], /overflow/)
  assert.match(css.match(/\n\.lastq-slot \{([^}]*)\}/)![1], /padding: 18px /)
  assert.match(css.match(/\n\.lastq-body \{([^}]*)\}/)![1], /overflow: hidden;/)
})
