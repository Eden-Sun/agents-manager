import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { PHONE_LANDSCAPE_QUERY } from './hooks/useMediaQuery'

const shellCss = readFileSync(new URL('./components/composerPhoneCard.css', import.meta.url), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '')
const cardCss = readFileSync(new URL('./components/phoneComposerCard.css', import.meta.url), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '')
const chatCss = readFileSync(new URL('./components/chatPanel.css', import.meta.url), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '')
const trayCss = readFileSync(new URL('./components/phoneOutboxTray.css', import.meta.url), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '')
const trayTsx = readFileSync(new URL('./components/PhoneOutboxTray.tsx', import.meta.url), 'utf8')

const PHONE_MEDIA = '@media (width <= 640px), (height <= 500px) and (width >= 500px) and (width <= 1000px) and (pointer: coarse) {'
const LANDSCAPE_MEDIA = '@media (height <= 500px) and (width >= 500px) and (width <= 1000px) and (pointer: coarse) {'
const SHORT_LANDSCAPE_MEDIA = '@media (height <= 340px) and (width >= 500px) and (width <= 1000px) and (pointer: coarse) {'

function blockFrom(header: string, css = shellCss): string {
  const start = css.indexOf(header)
  assert.ok(start >= 0, `要有 ${header}`)
  let depth = 0
  for (let i = start; i < css.length; i++) {
    if (css[i] === '{') depth++
    else if (css[i] === '}') {
      depth--
      if (depth === 0) return css.slice(start, i + 1)
    }
  }
  return css.slice(start)
}

function ruleIn(block: string, selector: string): string {
  const i = block.indexOf(`${selector} {`)
  assert.ok(i >= 0, `區塊要有 ${selector}`)
  return block.slice(i, block.indexOf('}', i))
}

function phoneRule(selector: string): string {
  return ruleIn(blockFrom(PHONE_MEDIA), selector)
}

function cardRule(selector: string): string {
  return ruleIn(blockFrom(PHONE_MEDIA, cardCss), `  ${selector}`)
}

function cardLandscapeRule(selector: string): string {
  return ruleIn(blockFrom(LANDSCAPE_MEDIA, cardCss), `  ${selector}`)
}

function landscapeRule(selector: string): string {
  return ruleIn(blockFrom(LANDSCAPE_MEDIA), selector)
}

test('手機費用 chip 可收縮、不換行，文字省略號，壓縮鍵不縮', () => {
  const chip = cardRule('.phone-card .composer-cost-chip')
  assert.match(chip, /flex:\s*0 1 auto/)
  assert.match(chip, /min-width:\s*0/)
  assert.match(chip, /white-space:\s*nowrap/)
  const label = cardRule('.phone-card .composer-cost-chip > span:first-child')
  assert.match(label, /text-overflow:\s*ellipsis/)
  assert.match(label, /min-width:\s*0/)
  assert.match(cardRule('.phone-card .composer-cost-chip .compact-btn'), /flex:\s*none/)
})

test('手機大鈕固定 76×44（claude-api 96），補充與中斷不收縮', () => {
  const slot = cardRule('.phone-card .big-slot')
  assert.match(slot, /flex:\s*none/)
  assert.match(slot, /width:\s*76px/)
  assert.match(slot, /height:\s*44px/)
  assert.match(cardRule('.phone-card .big-slot.dual'), /width:\s*96px/)
  const button = cardRule('.phone-card .big-slot > button')
  assert.match(button, /width:\s*100%/)
  assert.match(button, /white-space:\s*nowrap/)
  assert.match(cardRule('.phone-card :is(.composer-tool-stop, .composer-tool-steer)'), /flex:\s*none/)
})

test('手機圖示鍵 44×44；兩種版面共用內距與大鈕位置，卡片沒有動畫', () => {
  const icon = cardRule('.bot-composer .phone-card .icon-btn')
  assert.match(icon, /width:\s*44px/)
  assert.match(icon, /min-width:\s*44px/)
  assert.match(icon, /height:\s*44px/)
  const box = cardRule('.bot-composer .composer-box.phone-card')
  assert.match(box, /gap:\s*8px/)
  assert.match(box, /padding:\s*7px/)
  const two = cardRule(".bot-composer .composer-box.phone-card[data-layout='two']")
  assert.doesNotMatch(two, /padding|gap/)
  const side = cardRule(".phone-card[data-layout='two'] .pc-side")
  assert.match(side, /justify-content:\s*flex-end/)
  assert.match(side, /align-items:\s*flex-end/)
  assert.doesNotMatch(cardCss, /transition|animation/)
})

test('手機 composer 不超出視窗：容器與輸入框區都 min-width 0、max-width 100%', () => {
  assert.match(phoneRule('.bot-composer'), /max-width:\s*100%/)
  const box = cardRule('.bot-composer .composer-box.phone-card')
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
  assert.ok(shellCss.includes(":root[data-kb-open='1'] .app > .shelf,"))
  assert.match(phoneRule(":root[data-kb-open='1'] .chat > .msg-list-wrap"), /min-height:\s*0/)
  assert.match(phoneRule('.chat > .chat-dock'), /min-height:\s*114px/)
  assert.match(phoneRule('.chat-dock > .bot-composer'), /min-height:\s*114px/)
})

test('手機橫向（高 ≤ 500、寬 500–1000、粗指標）與 PHONE_LANDSCAPE_QUERY 一致，且維持單列輸入框與整列捲動', () => {
  assert.equal(PHONE_LANDSCAPE_QUERY, '(max-height: 500px) and (min-width: 500px) and (max-width: 1000px) and (pointer: coarse)')
  assert.ok(chatCss.includes(PHONE_MEDIA))
  assert.match(landscapeRule('.main > .context-bar'), /display:\s*none/)
  assert.doesNotMatch(cardCss, /flex-wrap:\s*wrap/)
  assert.match(cardLandscapeRule('.bot-composer .composer-box.phone-card'), /align-items:\s*flex-end/)
  assert.match(cardRule('.bot-composer .phone-card textarea'), /flex:\s*1 1 0/)
  assert.match(cardLandscapeRule('.bot-composer .phone-card textarea'), /min-width:\s*120px/)
  assert.match(landscapeRule('.chat > .active-workers'), /overflow-y:\s*auto/)
  assert.match(landscapeRule('.app > .shelf:not(.has-items)'), /display:\s*none/)
  assert.match(landscapeRule('.phone-outbox-body'), /scroll-snap-type:\s*y mandatory/)
  assert.match(landscapeRule('.phone-outbox-item'), /scroll-snap-align:\s*start/)
  const kbHide = blockFrom(LANDSCAPE_MEDIA)
  assert.ok(kbHide.includes(":root[data-kb-open='1'] .main > :is(.unread-bar-wrap, .tools-hint),"))
  assert.ok(kbHide.includes(":root[data-kb-open='1'] .chat > .bot-stopped-bar,"))
  assert.ok(kbHide.includes(":root[data-kb-open='1'] .bot-composer .composer-extras,"))
  assert.match(landscapeRule(":root[data-kb-open='1'] .chat > .blocked > .blocked-head"), /display:\s*none/)
  assert.match(cardLandscapeRule(":root[data-kb-open='1'] .bot-composer .phone-card textarea"), /max-height:\s*max\(52px/)
  assert.match(landscapeRule(":root[data-kb-open='1'] .notices"), /top:\s*8px/)
  assert.match(landscapeRule('.chat > .blocked,\n  .chat > .blocked:has(.blocked-choices)'), /display:\s*flex/)
  assert.match(landscapeRule('.chat > .blocked,\n  .chat > .blocked:has(.blocked-choices)'), /overflow:\s*hidden/)
  assert.match(landscapeRule('.chat > .blocked:has(.blocked-choices) .bc-top'), /position:\s*static/)
  assert.ok(kbHide.includes('.app:has(.chat > .blocked) > .shelf,'))
  assert.ok(kbHide.includes('.chat:has(> .blocked) .composer-lock {'))
  assert.doesNotMatch(kbHide, /\.chat > \.blocked \.bc-tr\s*\{\s*display:\s*none/)
  assert.match(landscapeRule('.chat > .blocked > .blocked-head .bc-tr .msg-translate'), /min-height:\s*28px/)
  assert.match(kbHide, /\.chat > \.blocked > \.keypad \{\s*flex-wrap:\s*nowrap/)
  const shortBlock = blockFrom(SHORT_LANDSCAPE_MEDIA)
  assert.ok(shortBlock.includes(":root:not([data-kb-open='1']) .main:has(.phone-outbox.open) > .unread-bar-wrap,"))
  assert.ok(shortBlock.includes(":root:not([data-kb-open='1']) .main:has(.chat > .blocked) > .unread-bar-wrap"))
  assert.match(ruleIn(shortBlock, ":root:not([data-kb-open='1']) .chat:has(> .blocked) > .chat-dock"), /display:\s*none/)
  assert.match(ruleIn(shortBlock, ":root:not([data-kb-open='1']) .chat:not(:has(> .blocked)) > .msg-list-wrap"), /min-height:\s*20px/)
  assert.doesNotMatch(shortBlock, /\.phone-outbox-body\s*\{\s*display:\s*none/)
  assert.ok(trayTsx.includes('className="mini-btn outbox-share-btn"'))
  assert.match(trayCss, /\.phone-outbox-item \.outbox-share-btn:active:not\(:disabled\)/)
})

const tokens = readFileSync(new URL('./styles.css', import.meta.url), 'utf8')
type Rgb = number[]
const hex = (v: string): Rgb => [1, 3, 5].map((i) => parseInt((v.length === 4 ? v.replace(/[^#]/g, '$&$&') : v).slice(i, i + 2), 16))
function luminance(c: Rgb): number {
  const [r, g, b] = c.map((v) => (v / 255 <= 0.04045 ? v / 255 / 12.92 : ((v / 255 + 0.055) / 1.055) ** 2.4))
  return 0.2126 * r! + 0.7152 * g! + 0.0722 * b!
}
function contrast(a: Rgb, b: Rgb): number {
  const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x)
  return (hi! + 0.05) / (lo! + 0.05)
}

test('大鈕不能按、等待與「✓ 已送出」的字在深淺色都有 4.5:1 以上', () => {
  for (const [theme, header] of [['light', ':root {'], ['dark', ':root[data-theme="dark"] {']] as const) {
    const block = ruleIn(tokens, header.slice(0, -2))
    const color = (v: string): Rgb => {
      const mix = v.match(/^color-mix\(in srgb, (.+?) (\d+)%, (.+)\)$/)
      if (mix) {
        const [a, b, p] = [color(mix[1]!), color(mix[3]!), Number(mix[2]) / 100]
        return a.map((x, i) => x * p + b[i]! * (1 - p))
      }
      const name = v.match(/^var\((--[\w-]+)\)$/)?.[1]
      return hex(name ? block.match(new RegExp(`${name}:\\s*(#[0-9a-f]{6})`))![1]! : v)
    }
    const prop = (rule: string, name: string) => rule.match(new RegExp(`\\n\\s*${name}:\\s*([^;]+);`))![1]!
    for (const selector of ['.phone-card .send-btn:disabled', '.phone-card .call-btn.waiting', '.phone-card .call-btn.waiting.sent-note', '.phone-card .call-btn', '.phone-card .call-btn.elsewhere']) {
      const at = selector.endsWith('sent-note') ? '.phone-card .big-slot > .call-btn.waiting.sent-note' : selector
      const rule = cardRule(at)
      const ratio = contrast(color(prop(rule, 'color')), color(prop(rule, 'background')))
      assert.ok(ratio >= 4.5, `${theme} ${selector} ${ratio.toFixed(2)}`)
    }
  }
  assert.match(cardRule('.phone-card .send-btn:disabled'), /opacity:\s*1/)
  assert.match(cardRule('.phone-card .call-btn:disabled'), /opacity:\s*1/)
})
