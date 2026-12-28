import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { act, mockApi, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { sharedMock, virtualMockTime } from '../testing/sharedMock'
import { resetStoreForTest, useStore } from '../store/store'
import { QUOTA_EXHAUSTED_KEY, quotaPoolKey, setQuotaExhausted } from '../store/quotaExhausted'
import { QuotaStrip } from './QuotaStrip'

const C_KEY = quotaPoolKey('local|agy|', 'c')

const hoursAhead = (h: number) => new Date(Date.now() + h * 3_600_000).toISOString()
const quotaWindow = (remaining: number, h: number) => ({
  used_pct: 100 - remaining,
  resets_at: hoursAhead(h),
  low: remaining < 30,
  critical: remaining < 5,
  observed_at: null,
})

async function withPhone(run: () => Promise<void>) {
  const original = window.matchMedia
  window.matchMedia = ((q: string) => ({ matches: q.includes('max-width: 640px'), media: q, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia
  try {
    await run()
  } finally {
    window.matchMedia = original
  }
}

type PhoneOverride = { g?: Partial<{ five: ReturnType<typeof quotaWindow>; week: ReturnType<typeof quotaWindow> }>; c?: { five?: ReturnType<typeof quotaWindow>; week?: ReturnType<typeof quotaWindow> | null }; limitHit?: { message: string; until: string; at: string; bucket: string | null } | null }

async function mountPhone(o: PhoneOverride = {}) {
  mockApi(sharedMock)
  await useStore.getState().refreshState()
  await useStore.getState().loadQuota()
  await act(async () => {
    useStore.setState((s) => ({ localTools: { ...s.localTools, agy: { ...s.localTools.agy, logged_in: true } } }))
    useStore.setState((s) => ({
      quota: {
        ...s.quota,
        agy: {
          five_hour: o.g?.five ?? quotaWindow(100, 4),
          seven_day: o.g?.week ?? quotaWindow(84, 100),
          fable: null,
          argon_weekly: null,
          claude_gpt_five_hour: o.c?.five ?? quotaWindow(100, 4),
          claude_gpt_weekly: o.c && 'week' in o.c ? o.c.week : quotaWindow(5, 100),
          reset_credits: null,
          limit_hit: o.limitHit ?? null,
          plan: null,
          updated_at: new Date().toISOString(),
          source: 'agy-usage',
          account: null,
          host: 'local',
          stale: false,
        },
      },
    }) as never)
  })
  await mount(<QuotaStrip />)
  await until(() => document.querySelector('.quota-hp.agy') !== null, '一格 agy')
}

const qLabels = (cell: HTMLElement) => [...cell.querySelectorAll('.q-win')].map((n) => n.childNodes[0]?.textContent)
const qNums = (cell: HTMLElement) => [...cell.querySelectorAll('.q-num')].map((n) => n.textContent)
const gRows = (cell: HTMLElement) => [...cell.querySelectorAll<HTMLElement>('.q-cell-body > .q-rows .q-row')]

virtualMockTime()
before(setupDom)
afterEach(async () => {
  setQuotaExhausted(C_KEY, false, null)
  localStorage.removeItem(QUOTA_EXHAUSTED_KEY)
  await unmountAll()
  localStorage.clear()
})
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const it = (name: string, fn: () => Promise<void>) => test(name, { timeout: 30_000 }, fn)

it('手機 AGY 與桌機同格：Gemini 兩列加 Claude 兩列，左欄 icon／身份照常', async () => {
  await withPhone(async () => {
    await mountPhone()
    const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
    assert.deepEqual(qLabels(cell), ['5h', '7d', '5h', '7d'])
    assert.deepEqual(qNums(cell), ['100%', '84%', '100%', '5%'])
    assert.equal(cell.querySelector('.q-subhead .quota-identity')?.textContent, 'Claude')
    assert.equal(cell.querySelector('.quota-head .quota-identity')?.textContent, 'ag0', '手機也畫帳號名')
    assert.equal(cell.querySelector('.quota-mobile-pool'), null, '不再有手機小卡')
    assert.equal(cell.querySelector('.quota-border-meter'), null, '不再有邊框量表')
    assert.equal(cell.querySelector('.quota-compact-win'), null, '不再有單窗緊縮列')
  })
})

it('手機 AGY：週窗隨剩餘時間縮放成 3d／1d', async () => {
  await withPhone(async () => {
    await mountPhone({
      g: { five: quotaWindow(3, 4), week: quotaWindow(84, 60) },
      c: { five: quotaWindow(100, 4), week: quotaWindow(5, 12) },
    })
    const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
    assert.deepEqual(qLabels(cell), ['5h', '3d', '5h', '1d'], '週窗低於 3 天改 3d、低於 1 天改 1d')
    const [g5] = gRows(cell)
    assert.ok(g5.classList.contains('bad'), 'G 5h 剩 3% 是 bad')
    assert.equal(g5.querySelector('.q-num')?.textContent, '3%')
  })
})

it('手機 AGY：5h 用盡改寫「用完」，7d 照常顯示', async () => {
  await withPhone(async () => {
    await mountPhone({ g: { five: quotaWindow(0, 4), week: quotaWindow(75, 100) }, limitHit: { message: 'five hour reached', until: new Date(Date.now() + 14_400_000).toISOString(), at: new Date().toISOString(), bucket: 'five_hour' } })
    const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
    const [g5, g7] = gRows(cell)
    assert.match(g5.querySelector('.q-usedup')?.textContent ?? '', /^0% ↻/, '5h 用盡改寫 0% ↻')
    assert.equal(g7.querySelector('.q-num')?.textContent, '75%')
  })
})

it('手機 AGY：5h 低（18%）是 low 琥珀列', async () => {
  await withPhone(async () => {
    await mountPhone({ g: { five: quotaWindow(18, 4), week: quotaWindow(75, 100) } })
    const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
    const [g5] = gRows(cell)
    assert.equal(g5.querySelector('.q-num')?.textContent, '18%')
    assert.ok(g5.classList.contains('low'), '5h 18% 是 low')
  })
})

it('手機 AGY：週窗用盡改寫「用完」，不寫 0%', async () => {
  await withPhone(async () => {
    await mountPhone({ g: { five: quotaWindow(100, 4), week: quotaWindow(0, 100) }, limitHit: { message: 'weekly reached', until: new Date(Date.now() + 360_000_000).toISOString(), at: new Date().toISOString(), bucket: 'gemini_weekly' } })
    const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
    const [, g7] = gRows(cell)
    assert.match(g7.querySelector('.q-usedup')?.textContent ?? '', /^0% ↻/)
    assert.equal(g7.querySelector('.q-num'), null)
  })
})

it('手機 AGY：被擋只改寫被擋的那窗，bucket 不明每窗改寫「用完」', async () => {
  await withPhone(async () => {
    await mountPhone({ limitHit: { message: 'weekly reached', until: new Date(Date.now() + 7_200_000).toISOString(), at: new Date().toISOString(), bucket: 'gemini_weekly' } })
    const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
    assert.equal(cell.querySelector('.quota-limit-mark'), null, '不再標「限」')
    const [, g7] = gRows(cell)
    assert.match(g7.querySelector('.q-usedup')?.textContent ?? '', /^0% ↻/, '被擋的 7d 改寫 0% ↻')
  })
  await withPhone(async () => {
    await mountPhone({ limitHit: { message: 'quota reached', until: new Date(Date.now() + 7_200_000).toISOString(), at: new Date().toISOString(), bucket: null } })
    const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
    assert.ok(!cell.textContent?.includes('受限'), '不再標「受限」')
    assert.ok(gRows(cell).every((r) => r.querySelector('.q-usedup')), 'bucket 不明時每窗改寫「用完」')
  })
})

it('手機 AGY：趨近零的窗與被擋的窗都改寫「用完」', async () => {
  await withPhone(async () => {
    await mountPhone({
      g: { five: quotaWindow(0.04, 4), week: quotaWindow(0, 100) },
      limitHit: { message: 'weekly reached', until: new Date(Date.now() + 7_200_000).toISOString(), at: new Date().toISOString(), bucket: 'gemini_weekly' },
    })
    const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
    assert.ok(gRows(cell).every((r) => r.querySelector('.q-usedup')), '兩窗都改寫「用完」')
    assert.ok(gRows(cell).every((r) => r.querySelector('.q-num') === null), 'Gemini 兩列都不寫數字')
  })
})

it('手機 AGY：C 池沒有週窗讀數時，Claude 區塊只有 5h 一列', async () => {
  await withPhone(async () => {
    await mountPhone({ c: { five: quotaWindow(42, 4), week: null } })
    const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
    const block = cell.querySelector<HTMLElement>('.q-claude')!
    assert.ok(block, 'Claude 區塊在')
    assert.deepEqual([...block.querySelectorAll('.q-num')].map((n) => n.textContent), ['42%'])
  })
})

it('手機 AGY：C 標記已用盡時 Claude 區塊消失，解除後回來', async () => {
  await withPhone(async () => {
    setQuotaExhausted(C_KEY, true, 5)
    await mountPhone()
    const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
    assert.equal(cell.querySelector('.q-claude, .q-claude-out'), null, 'C 已用盡時 Claude 區塊不在')
    assert.deepEqual(qLabels(cell), ['5h', '7d'], '只剩 Gemini 兩列')
    setQuotaExhausted(C_KEY, false, null)
    await until(() => cell.querySelector('.q-claude, .q-claude-out') !== null, '解除後 Claude 區塊回來')
  })
})

it('手機 Claude 與 Codex 與桌機同格：兩列窗，沒有小卡', async () => {
  await withPhone(async () => {
    await mountPhone()
    const claude = document.querySelector<HTMLElement>('.quota-hp.claude')!
    assert.ok(claude, 'claude 格在')
    assert.equal(claude.querySelector('.quota-mobile-pool'), null)
    assert.equal(claude.querySelector('.quota-compact-win'), null)
    assert.ok(claude.querySelectorAll('.q-row').length >= 1, 'claude 同格畫列')
    const codex = document.querySelector<HTMLElement>('.quota-hp.codex')!
    assert.ok(codex, 'codex 格在')
    assert.equal(codex.querySelector('.quota-mobile-pool'), null)
  })
})

test('手機 ≤640px：popover 重置時間欄固定寬度，量表與 % 欄對齊（CSS）', () => {
  const css = readFileSync(new URL('./quotaStrip.css', import.meta.url), 'utf8')
  const phoneIdx = css.indexOf('.quota-pop .quota-pop-line {', css.indexOf('.quota-pop {'))
  assert.ok(phoneIdx > 0, '手機 popover 規則在')
  const block = css.slice(phoneIdx, phoneIdx + 3000)
  const ruleIdx = block.indexOf('.quota-pop .quota-pop-line .quota-reset')
  assert.ok(ruleIdx >= 0, '手機有 .quota-pop .quota-pop-line .quota-reset 規則')
  const rule = block.slice(ruleIdx, block.indexOf('}', ruleIdx))
  assert.match(rule, /width:\s*7\.8em/, '重置時間欄固定 7.8em（最長「23 小時 59 分」101px，英文最長 95px）')
  assert.match(css, /\.quota-pop \.quota-bar-pct \{[^}]*min-width:\s*3\.2em/, '數字欄固定寬度右對齊，量表起訖對齊')
})

test('popover 列游標：列空白處一律預設游標，只有已用盡開關標籤是 pointer（CSS）', () => {
  const css = readFileSync(new URL('./quotaStrip.css', import.meta.url), 'utf8')
  const rowIdx = css.indexOf('.quota-pop-row {')
  const rowRule = css.slice(rowIdx, css.indexOf('}', rowIdx))
  assert.match(rowRule, /cursor:\s*default/, '列空白處為預設游標，不誤導成整列可點')
  const labelIdx = css.indexOf('.quota-disable {')
  const labelRule = css.slice(labelIdx, css.indexOf('}', labelIdx))
  assert.match(labelRule, /cursor:\s*pointer/, '開關標籤維持 pointer')
})

test('方案 A 色票：健康綠、琥珀、紅各有專用色票，被擋不再畫框（CSS）', () => {
  const limitCss = readFileSync(new URL('./quotaLimitHit.css', import.meta.url), 'utf8')
  assert.doesNotMatch(limitCss, /quota-blocked/, '被擋不再畫紅框')
  assert.doesNotMatch(limitCss, /grayscale/, '不再灰階退色')
  const stripCss = readFileSync(new URL('./quotaStrip.css', import.meta.url), 'utf8')
  assert.doesNotMatch(stripCss, /\.quota-hp\.stale\s*\{[^}]*opacity/, '舊讀數不再半透明退色')
  const styles = readFileSync(new URL('../styles.css', import.meta.url), 'utf8')
  assert.match(styles, /--q-ok:\s*#2f8f5b/, '淺色健康綠')
  assert.match(styles, /--q-ok:\s*#3fc27d/, '深色健康綠')
  assert.match(styles, /--q-low:\s*#c98a00/, '琥珀條')
  assert.match(styles, /--q-bad:\s*#ff8b78/, '深色紅')
})

test('方案 A 列欄寬由同組共用 subgrid：標籤與數字依內容收窄，條維持 34px／33px，數字左距 3px 右對齊（CSS）', () => {
  const stripCss = readFileSync(new URL('./quotaStrip.css', import.meta.url), 'utf8')
  const rowsIdx = stripCss.indexOf('.q-rows {')
  assert.ok(rowsIdx >= 0, '方案 A 組格線規則在')
  const rowsRule = stripCss.slice(rowsIdx, stripCss.indexOf('}', rowsIdx))
  assert.match(rowsRule, /grid-template-columns:\s*max-content 34px max-content 1fr/, '同組共用欄寬，條維持 34px')
  const agyRowsIdx = stripCss.indexOf('.quota-hp.agy .q-rows {')
  assert.ok(agyRowsIdx >= 0, 'agy 組格線規則在')
  const agyRowsRule = stripCss.slice(agyRowsIdx, stripCss.indexOf('}', agyRowsIdx))
  assert.match(agyRowsRule, /grid-template-columns:\s*max-content 33px max-content 1fr/, 'agy 條維持 33px')
  const rowIdx = stripCss.indexOf('.q-row {')
  assert.ok(rowIdx >= 0, '方案 A 列規則在')
  const rowRule = stripCss.slice(rowIdx, stripCss.indexOf('}', rowIdx))
  assert.match(rowRule, /grid-template-columns:\s*subgrid/, '同組各列共用欄寬（subgrid）')
  assert.match(rowRule, /grid-column:\s*1 \/ -1/, '列跨整組欄')
  const numIdx = stripCss.indexOf('.q-num {')
  const numRule = stripCss.slice(numIdx, stripCss.indexOf('}', numIdx))
  assert.match(numRule, /text-align:\s*right/, '數字右對齊')
  assert.match(numRule, /margin-left:\s*3px/, '條尾到數字首字距 3px')
  const usedIdx = stripCss.indexOf('.q-usedup {')
  const usedRule = stripCss.slice(usedIdx, stripCss.indexOf('}', usedIdx))
  assert.match(usedRule, /grid-column:\s*2 \/ 4/, '用完文字只跨條與數字欄、不撐寬格子（2026-12-26）')
  assert.doesNotMatch(usedRule, /max-width:/, '用完文字不自訂截斷寬度（格欄寬即上限）')
  const mobileCss = readFileSync(new URL('./mobileQuota.css', import.meta.url), 'utf8')
  assert.match(mobileCss, /\.main-head \.q-rows\s*\{[^}]*grid-template-columns:\s*max-content 24px max-content 1fr/, '手機條維持 24px 並共用欄寬')
  assert.match(mobileCss, /\.main-head \.quota-hp\.agy \.q-rows\s*\{[^}]*grid-template-columns:\s*max-content 22px max-content 1fr/, '手機 agy 條維持 22px 並共用欄寬')
  assert.match(mobileCss, /\.main-head \.q-num\s*\{[^}]*margin-left:\s*2px/, '手機條尾到數字首字距 2px')
  const limitCss = readFileSync(new URL('./quotaLimitHit.css', import.meta.url), 'utf8')
  assert.doesNotMatch(limitCss, /\.quota-limit-slot/, '不再有記號槽')
})
