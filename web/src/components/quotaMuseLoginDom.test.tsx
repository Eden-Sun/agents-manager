import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { click, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { quotaKey } from '../api/types'
import { QuotaStrip } from './QuotaStrip'

afterEach(unmountAll)
before(setupDom)
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

test('m4p muse 空額度但探測回報登入過期：格子顯示未登入，明細有開 shell 登入', async () => {
  resetStoreForTest()
  useStore.setState({
    quota: {
      [quotaKey('m4p', 'muse')]: {
        five_hour: null,
        seven_day: null,
        fable: null,
        reset_credits: null,
        limit_hit: null,
        plan: null,
        error_reason: 'login_expired',
        updated_at: new Date().toISOString(),
        stale: false,
        host: 'm4p',
      },
    },
    identities: [],
    hosts: [{
      name: 'm4p',
      connected: true,
      tools: { muse: { installed: true, path: '/Users/m4p/.local/bin/muse', version: '1.0.0', logged_in: true } },
    }],
  } as never)
  await mount(<QuotaStrip host="m4p" />)
  await until(() => document.querySelector('.quota-hp.muse') !== null, 'm4p muse 格畫出來')
  const muse = document.querySelector<HTMLElement>('.quota-hp.muse')!
  assert.equal(muse.querySelector('.quota-placeholder')?.textContent, '未登入', '空額度格顯示未登入，不是查詢中')
  assert.match(muse.getAttribute('title') ?? '', /登入過期，需重新登入/)

  await click(muse.querySelector('.quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop-row') !== null, '明細出現')
  const row = document.querySelector<HTMLElement>('.quota-pop-row')!
  assert.match(row.textContent ?? '', /登入過期，需重新登入/)
  assert.ok(
    [...row.querySelectorAll('button')].some((b) => b.textContent?.includes('開 shell 登入')),
    '有直接開 shell 登入的入口',
  )
})
