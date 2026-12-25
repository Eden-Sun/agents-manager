import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { click, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { QuotaStrip } from './QuotaStrip'

afterEach(unmountAll)
before(setupDom)
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const HOUR = 3600_000
const at = (ms: number) => new Date(Date.now() + ms).toISOString()
const win = (used: number, resetsInH: number, observedAt: string | null) => ({
  used_pct: used,
  resets_at: at(resetsInH * HOUR),
  observed_at: observedAt,
  low: false,
  critical: false,
})

function quota(over: Record<string, unknown>) {
  return {
    five_hour: win(20, 3, at(-12 * 60_000)),
    seven_day: win(30, 100, at(-2 * HOUR)),
    fable: null,
    reset_credits: null,
    limit_hit: null,
    plan: 'plus',
    updated_at: at(-12 * 60_000),
    stale: false,
    host: 'local',
    ...over,
  }
}

async function mountQuota(entries: Record<string, unknown>) {
  resetStoreForTest()
  useStore.setState({ quota: entries, identities: [] } as never)
  await mount(<QuotaStrip />)
  await until(() => document.querySelector('.quota-bars-open') !== null, '額度列畫出來')
}

test('明細每一格寫更新時間，條上過期讀數只留名字旁黃點（年歲在 tooltip），codex 登入過期有醒目說明與登入', async () => {
  await mountQuota({
    codex: quota({ error_reason: 'login_expired' }),
    claude: quota({ plan: 'Max', five_hour: win(10, 3, null), seven_day: win(40, 100, null), updated_at: at(-30_000) }),
  })
  const codex = document.querySelector<HTMLElement>('.quota-hp.codex')!
  assert.ok(codex, 'codex 格存在')
  const dot = codex.querySelector('.q-stale-dot')
  assert.ok(dot, 'codex 12 分鐘沒更新，名字旁有黃點')
  assert.match(dot!.getAttribute('title') ?? '', /12 分鐘/, '年齡只在點的 tooltip')
  assert.equal(codex.querySelector('.quota-age-hint'), null, '條上不再寫 12m 小字')
  assert.match(codex.getAttribute('title') ?? '', /登入過期，需重新登入/)
  const claude = document.querySelector<HTMLElement>('.quota-hp.claude')!
  assert.ok(claude, 'claude 格存在')
  assert.equal(claude.querySelector('.q-stale-dot'), null, 'claude 剛更新，名字旁沒有黃點')

  await click(codex.querySelector('.quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop-row') !== null, '明細出現')
  const codexRow = [...document.querySelectorAll<HTMLElement>('.quota-pop-row')].find((r) => r.querySelector('.quota-name')?.textContent?.includes('codex'))!
  assert.ok(codexRow, 'codex 明細列存在')
  assert.match(codexRow.textContent ?? '', /12 分鐘前更新/)
  assert.match(codexRow.textContent ?? '', /2 小時前更新/)
  assert.match(codexRow.textContent ?? '', /登入過期，需重新登入/)
  assert.ok([...codexRow.querySelectorAll('button')].some((b) => b.textContent?.includes('登入')), '有重新登入入口')
})

test('沒有 error_reason 的舊讀數，明細只寫時間、不寫登入過期', async () => {
  await mountQuota({ codex: quota({}) })
  const codex = document.querySelector<HTMLElement>('.quota-hp.codex')!
  await click(codex.querySelector('.quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop-row') !== null, '明細出現')
  const text = document.querySelector('.quota-pop-row')?.textContent ?? ''
  assert.match(text, /12 分鐘前更新/)
  assert.doesNotMatch(text, /登入過期/)
})

async function mountClaudeExpiry(expiresAt: number) {
  resetStoreForTest()
  useStore.setState({
    quota: { claude: quota({ plan: 'Max', updated_at: at(-40 * 60_000), stale: true }) },
    identities: [],
    localClaudeLoginExpiresAt: { cc0: expiresAt },
  } as never)
  await mount(<QuotaStrip />)
  await until(() => document.querySelector('.quota-bars-open') !== null, '額度列畫出來')
  const claude = document.querySelector<HTMLElement>('.quota-hp.claude')!
  assert.ok(claude, 'claude 格存在')
  await click(claude.querySelector('.quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop-row') !== null, '明細出現')
  return { claude, row: document.querySelector<HTMLElement>('.quota-pop-row')! }
}

test('claude 登入到期時刻已過，明細跟 codex 一樣寫登入過期、不再只寫上次讀數', async () => {
  const { claude, row } = await mountClaudeExpiry(Date.now() - HOUR)
  assert.match(claude.getAttribute('title') ?? '', /登入過期，需重新登入/)
  const text = row.textContent ?? ''
  assert.match(text, /登入過期，需重新登入，上面是過期前的舊讀數/)
  assert.doesNotMatch(text, /上次讀數/)
  assert.doesNotMatch(text, /Claude 登入已過期/, '不重複寫第二句過期說明')
  assert.ok([...row.querySelectorAll('button')].some((b) => b.textContent?.includes('登入')), '有重新登入入口')
})

test('claude 登入還沒到期（只是快到），明細不寫登入過期', async () => {
  const { claude, row } = await mountClaudeExpiry(Date.now() + 2 * 86_400_000)
  assert.doesNotMatch(claude.getAttribute('title') ?? '', /登入過期/)
  const text = row.textContent ?? ''
  assert.doesNotMatch(text, /登入過期/)
  assert.match(text, /Claude 登入將於 .* 到期/)
})
