import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { setupDom, teardownDom } from '../../testing/domHarness'
import { EN } from '../../i18n/en'
import { enDict, seedEnDict, setEnLoaderForTest } from './enDict'
import { getLang, getLangPref, langFromStorageEvent, onEnLoadFailed, onEnRetryByReload, prepareLang, resetLangForTest, setLangPref } from './lang'
import { t } from './index'

before(setupDom)
after(teardownDom)
afterEach(() => {
  localStorage.clear()
  resetLangForTest()
  setEnLoaderForTest(null)
  seedEnDict(EN)
})

const dict = { '已連線': 'Connected' }
const flush = () => new Promise<void>((r) => setTimeout(r, 0))

function gated() {
  let resolve!: (v: { EN: typeof dict }) => void
  let reject!: (e: unknown) => void
  const p = new Promise<{ EN: typeof dict }>((a, b) => {
    resolve = a
    reject = b
  })
  return { p, resolve, reject }
}

test('中文不載英文字典；切英文 pref 立刻變、生效語言等字典到齊才換', async () => {
  let calls = 0
  const g = gated()
  setEnLoaderForTest(() => {
    calls++
    return g.p
  })
  assert.equal(getLang(), 'zh-TW')
  assert.equal(calls, 0)
  setLangPref('en')
  assert.equal(getLangPref(), 'en')
  assert.equal(getLang(), 'zh-TW', '字典還沒到齊，畫面不可半中半英')
  assert.equal(calls, 1)
  g.resolve({ EN: dict })
  await flush()
  assert.equal(getLang(), 'en')
  assert.equal(t('已連線'), 'Connected')
})

test('載入中又切回中文：晚到的載入不可把畫面翻成英文', async () => {
  const g = gated()
  setEnLoaderForTest(() => g.p)
  setLangPref('en')
  setLangPref('zh-TW')
  g.resolve({ EN: dict })
  await flush()
  assert.equal(getLang(), 'zh-TW')
  assert.equal(getLangPref(), 'zh-TW')
})

test('重複切英文只載一次；載入中反覆切換也不重新下載', async () => {
  let calls = 0
  const g = gated()
  setEnLoaderForTest(() => {
    calls++
    return g.p
  })
  setLangPref('en')
  setLangPref('zh-TW')
  setLangPref('en')
  assert.equal(calls, 1)
  g.resolve({ EN: dict })
  await flush()
  assert.equal(getLang(), 'en')
  setLangPref('zh-TW')
  setLangPref('en')
  assert.equal(calls, 1)
  assert.equal(getLang(), 'en')
})

test('載入失敗：維持中文、通知一次、再切一次可重試', async () => {
  let calls = 0
  const failures: number[] = []
  setEnLoaderForTest(() => {
    calls++
    return calls === 1 ? Promise.reject(new Error('404')) : Promise.resolve({ EN: dict })
  })
  onEnLoadFailed(() => failures.push(1))
  setLangPref('en')
  await flush()
  assert.equal(getLang(), 'zh-TW')
  assert.equal(getLangPref(), 'en')
  assert.deepEqual(failures, [1])
  setLangPref('en')
  await flush()
  assert.equal(calls, 2)
  assert.equal(getLang(), 'en')
  assert.deepEqual(failures, [1])
})

test('失敗通知可以晚於失敗註冊：開機失敗時 services 還沒接上也會收到', async () => {
  localStorage.setItem('am-lang', 'en')
  setEnLoaderForTest(() => Promise.reject(new Error('boom')))
  resetLangForTest()
  await prepareLang()
  assert.equal(getLang(), 'zh-TW')
  const failures: number[] = []
  onEnLoadFailed(() => failures.push(1))
  assert.deepEqual(failures, [1])
})

test('開機是英文：prepareLang 等字典到齊才 resolve，之後 getLang 直接是英文', async () => {
  localStorage.setItem('am-lang', 'en')
  let calls = 0
  setEnLoaderForTest(() => {
    calls++
    return Promise.resolve({ EN: dict })
  })
  resetLangForTest()
  await prepareLang()
  assert.equal(getLang(), 'en')
  assert.equal(calls, 1)
})

test('開機是中文：prepareLang 不下載字典', async () => {
  let calls = 0
  setEnLoaderForTest(() => {
    calls++
    return Promise.resolve({ EN: dict })
  })
  resetLangForTest()
  await prepareLang()
  assert.equal(getLang(), 'zh-TW')
  assert.equal(calls, 0)
  assert.equal(enDict(), null)
})

test('storage 事件切成英文會載入字典', async () => {
  let calls = 0
  setEnLoaderForTest(() => {
    calls++
    return Promise.resolve({ EN: dict })
  })
  assert.equal(langFromStorageEvent('am-lang', 'en'), true)
  await flush()
  assert.equal(calls, 1)
  assert.equal(getLang(), 'en')
})

test('失敗後再按英文：交給重新整理（同一頁不重抓），自動路徑（storage）不觸發重整', async () => {
  let calls = 0
  let reloads = 0
  setEnLoaderForTest(() => {
    calls++
    return Promise.reject(new Error('404'))
  })
  onEnRetryByReload(() => reloads++)
  setLangPref('en')
  await flush()
  assert.equal(calls, 1)
  assert.equal(getLang(), 'zh-TW')
  langFromStorageEvent('am-lang', 'en')
  await flush()
  assert.equal(reloads, 0)
  assert.equal(calls, 1)
  setLangPref('en')
  assert.equal(reloads, 1)
  assert.equal(calls, 1, '按英文不在頁面裡重試 import，交給重新整理')
  assert.equal(getLangPref(), 'en')
})
