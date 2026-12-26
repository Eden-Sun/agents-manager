import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

const css = readFileSync(new URL('./components/composerPhoneCard.css', import.meta.url), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '')

function phoneRule(selector: string): string {
  const start = css.indexOf('@media (width <= 640px) {')
  assert.ok(start >= 0, '手機區塊要在 @media (width <= 640px)')
  const block = css.slice(start)
  const i = block.indexOf(`${selector} {`)
  assert.ok(i >= 0, `手機區塊要有 ${selector}`)
  return block.slice(i, block.indexOf('}', i))
}

test('手機工具列不換行：chip 用 basis 0 收縮、不撐寬，文字省略號，壓縮鍵不縮', () => {
  const chip = phoneRule('.bot-composer .composer-cost-chip')
  assert.match(chip, /flex:\s*1 1 0/)
  assert.match(chip, /min-width:\s*0/)
  assert.match(chip, /white-space:\s*nowrap/)
  const label = phoneRule('.bot-composer .composer-cost-chip > span:first-child')
  assert.match(label, /text-overflow:\s*ellipsis/)
  assert.match(label, /min-width:\s*0/)
  assert.match(phoneRule('.bot-composer .composer-cost-chip .compact-btn'), /flex:\s*none/)
})

test('手機送出、補充、中斷不收縮，送出鍵寬度固定（空與送出中位置不跳）', () => {
  assert.match(phoneRule('.bot-composer .composer-box > .send-btn'), /flex:\s*none/)
  assert.match(phoneRule('.bot-composer .composer-box > .send-btn'), /min-width:\s*72px/)
  assert.match(phoneRule('.bot-composer .composer-tool-steer'), /flex:\s*none/)
  assert.match(phoneRule('.bot-composer .composer-tool-stop'), /flex:\s*none/)
})

test('手機 390 一列放得下附件、語音、補充、中斷與排隊：圖示鍵 34px、送出鍵 72px', () => {
  const icon = phoneRule('.bot-composer .composer-box > .icon-btn')
  assert.match(icon, /width:\s*34px/)
  assert.match(icon, /min-width:\s*34px/)
  const send = phoneRule('.bot-composer .composer-box > .send-btn')
  assert.match(send, /min-width:\s*72px/)
})

test('手機 composer 不超出視窗：容器與輸入框區都 min-width 0、max-width 100%', () => {
  assert.match(phoneRule('.bot-composer'), /max-width:\s*100%/)
  const box = phoneRule('.bot-composer .composer-box')
  assert.match(box, /min-width:\s*0/)
  assert.match(box, /max-width:\s*100%/)
  assert.match(box, /box-sizing:\s*border-box/)
})

test('phone focus cannot scroll the shell and crowded dock content scrolls locally', () => {
  assert.match(phoneRule('.app:has(.chat-dock)'), /overflow: clip/)
  assert.match(phoneRule('.chat > .msg-list-wrap'), /flex: 1 0 min/)
  const dock = phoneRule('.chat > .chat-dock')
  assert.match(dock, /flex: 0 1 auto/)
  assert.match(dock, /min-height: 114px/)
  assert.doesNotMatch(dock, /overflow/)
  assert.match(phoneRule('.bot-composer .composer-extras'), /overflow-y: auto/)
  assert.match(phoneRule('.bot-composer .attach-peek'), /position: fixed/)
  assert.match(phoneRule('.composer-extras > .phone-outbox'), /flex-shrink: 1/)
  const queue = phoneRule('.composer-extras > .composer-queued')
  assert.match(queue, /overflow-y: auto/)
  assert.match(queue, /flex-shrink: 1/)
  assert.doesNotMatch(queue, /max-height/)
  assert.match(phoneRule('.composer-extras > .composer-queued-multi'), /flex-wrap: nowrap/)
})

test('鍵盤打開時收起暫存區與狀態列，輸入框高度不會被壓縮', () => {
  assert.match(phoneRule(":root[data-kb-open='1'] .chat > :is(.active-workers, .bg-jobs-bar, .compact-hint)"), /display:\s*none/)
  assert.ok(css.includes(":root[data-kb-open='1'] .app > .shelf,"))
  assert.match(phoneRule(":root[data-kb-open='1'] .chat > .msg-list-wrap"), /min-height:\s*0/)
  assert.match(phoneRule('.chat > .chat-dock'), /min-height:\s*114px/)
  assert.match(phoneRule('.chat-dock > .bot-composer'), /min-height:\s*114px/)
})
