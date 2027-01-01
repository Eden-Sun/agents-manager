import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { act, click, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { StaleBundleBanner } from './StaleBundleBanner'
import { resetStaleBundleForTest } from '../lib/staleBundle'
import { setLangOverride } from '../lib/i18n'
import type { DeployWhatsNew } from '../api/whatsNew'

before(setupDom)
afterEach(async () => {
  await unmountAll()
  resetStaleBundleForTest()
  setLangOverride(null)
})
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const realFetch = globalThis.fetch
function serve(script: string) {
  globalThis.fetch = (async () => new Response(`<script type="module" src="${script}"></script>`, { status: 200 })) as typeof fetch
}
after(() => {
  globalThis.fetch = realFetch
})

async function openSocket() {
  await act(() => useStore.setState({ socket: 'open' } as never))
}

async function expand() {
  await until(() => document.querySelector('.stale-bundle-expand') !== null)
  await click(document.querySelector('.stale-bundle-expand')!)
}

const emptyWhatsNew = async (): Promise<DeployWhatsNew | null> => null

test('換版：連上後跳橫幅；相同版不跳', async () => {
  serve('/assets/index-NEW.js')
  await mount(<StaleBundleBanner loaded="/assets/index-OLD.js" fetchWhatsNew={emptyWhatsNew} />)
  await openSocket()
  await until(() => document.querySelector('.stale-bundle-banner') !== null)
  assert.match(document.querySelector('.stale-bundle-banner')!.textContent ?? '', /請重新整理頁面/)
  assert.ok(document.querySelector('.stale-bundle-reload'))
})

test('相同版不跳橫幅', async () => {
  serve('/assets/index-SAME.js')
  await mount(<StaleBundleBanner loaded="/assets/index-SAME.js" fetchWhatsNew={emptyWhatsNew} />)
  await openSocket()
  await new Promise((r) => setTimeout(r, 20))
  assert.equal(document.querySelector('.stale-bundle-banner'), null)
})

test('dev 模式（載入的不是 /assets/）跳過，不查', async () => {
  let calls = 0
  globalThis.fetch = (async () => {
    calls += 1
    return new Response('', { status: 200 })
  }) as typeof fetch
  await mount(<StaleBundleBanner loaded={null} fetchWhatsNew={emptyWhatsNew} />)
  await openSocket()
  await new Promise((r) => setTimeout(r, 20))
  assert.equal(calls, 0)
  assert.equal(document.querySelector('.stale-bundle-banner'), null)
})

test('收起後同一版不再跳；30 秒內不重查', async () => {
  serve('/assets/index-NEW.js')
  await mount(<StaleBundleBanner loaded="/assets/index-OLD.js" fetchWhatsNew={emptyWhatsNew} />)
  await openSocket()
  await until(() => document.querySelector('.stale-bundle-banner') !== null)
  await click(document.querySelector('.stale-bundle-dismiss')!)
  assert.equal(document.querySelector('.stale-bundle-banner'), null, '收起')
  await act(() => useStore.setState({ socket: 'connecting' } as never))
  await act(() => useStore.setState({ socket: 'open' } as never))
  await new Promise((r) => setTimeout(r, 20))
  assert.equal(document.querySelector('.stale-bundle-banner'), null, '同一版不再跳')
})

test('橫幅立刻出現，不等摘要；摘要到達後以純文字顯示並保留 aria', async () => {
  serve('/assets/index-NEW.js')
  let resolveSummary!: (v: DeployWhatsNew | null) => void
  let seenFrom: string | null = null
  let seenLang = ''
  const pending = (from: string | null, lang: string) => {
    seenFrom = from
    seenLang = lang
    return new Promise<DeployWhatsNew | null>((r) => {
      resolveSummary = r
    })
  }
  await mount(<StaleBundleBanner loaded="/assets/index-OLD.js" loadedSha="a1b2c3d4e" fetchWhatsNew={pending} />)
  await openSocket()
  await until(() => document.querySelector('.stale-bundle-banner') !== null)
  assert.equal(document.querySelector('.stale-bundle-text')?.getAttribute('role'), 'alert')
  assert.equal(document.querySelector('.stale-bundle-whats-new')?.getAttribute('aria-live'), 'polite')
  assert.equal(document.querySelectorAll('.stale-bundle-list li').length, 0)

  await act(async () => {
    resolveSummary({
      from: 'a1b2c3d4e',
      to: 'f5e6d7c8b',
      lang: 'zh-TW',
      source: 'fallback',
      items: ['更新橫幅顯示重點', '<img src=x onerror=alert(1)>'],
      total: 5,
      more: 3,
    })
    await Promise.resolve()
  })
  await until(() => document.querySelector('.stale-bundle-first')?.textContent === '更新橫幅顯示重點')
  assert.equal(document.querySelector('.stale-bundle-first')?.getAttribute('aria-live'), 'polite')
  await expand()
  assert.equal(seenFrom, 'a1b2c3d4e')
  assert.equal(seenLang, 'zh-TW')
  assert.equal(document.querySelector('.stale-bundle-list img'), null)
  const texts = [...document.querySelectorAll('.stale-bundle-list li')].map((el) => el.textContent)
  assert.deepEqual(texts, ['更新橫幅顯示重點', '<img src=x onerror=alert(1)>', '還有 3 項'])
})

test('桌機收合時只有一行：標題、第一項、「還有 N 項」、重新整理、×；展開列出全部並可再折回，焦點留在同一顆鈕', async () => {
  serve('/assets/index-NEW.js')
  const fetchList = async (): Promise<DeployWhatsNew> => ({
    from: 'a1b2c3d4e',
    to: 'f5e6d7c8b',
    lang: 'zh-TW',
    source: 'fallback',
    items: ['第一項', '第二項', '第三項', '第四項', '第五項'],
    total: 8,
    more: 3,
  })
  await mount(<StaleBundleBanner loaded="/assets/index-OLD.js" loadedSha="a1b2c3d4e" fetchWhatsNew={fetchList} />)
  const before = document.activeElement
  await openSocket()
  await until(() => document.querySelector('.stale-bundle-expand') !== null)
  assert.equal(document.activeElement, before, '出現時不搶焦點')
  const head = document.querySelector('.stale-bundle-head')!
  assert.deepEqual([...head.children].map((el) => el.textContent), ['AG Man 已更新，請重新整理頁面', '第一項', '還有 7 項', '重新整理', '×'])
  assert.equal(document.querySelector('.stale-bundle-whats-new')!.childElementCount, 0)
  const toggle = document.querySelector<HTMLButtonElement>('.stale-bundle-expand')!
  assert.equal(toggle.getAttribute('aria-expanded'), 'false')

  toggle.focus()
  await click(toggle)
  assert.deepEqual([...document.querySelectorAll('.stale-bundle-list li')].map((el) => el.textContent), ['第一項', '第二項', '第三項', '第四項', '第五項', '還有 3 項'])
  assert.equal(document.querySelectorAll('.stale-bundle-expand').length, 1)
  assert.equal(document.querySelector('.stale-bundle-first')!.textContent, '')
  assert.equal(toggle.textContent, '收合')
  assert.equal(toggle.getAttribute('aria-expanded'), 'true')
  assert.equal(document.activeElement, toggle)

  await click(toggle)
  assert.equal(document.querySelector('.stale-bundle-list'), null)
  assert.equal(toggle.textContent, '還有 7 項')
})

test('桌機只有一項時按鈕是「展開」，長到被截斷也讀得到全文', async () => {
  serve('/assets/index-NEW.js')
  const one = async (): Promise<DeployWhatsNew> => ({ from: 'a', to: 'b', lang: 'zh-TW', source: 'summary', items: ['唯一一項'], total: 1, more: 0 })
  await mount(<StaleBundleBanner loaded="/assets/index-OLD.js" loadedSha="a1b2c3d4e" fetchWhatsNew={one} />)
  await openSocket()
  await until(() => document.querySelector('.stale-bundle-expand')?.textContent === '展開')
  await expand()
  assert.equal(document.querySelector('.stale-bundle-list li')?.textContent, '唯一一項')
})

test('桌機 CSS：橫幅排在版面流裡、第一項截斷、清單限高自捲；沒有對話欄時才浮動，對話欄裡開彈窗也不浮起來', () => {
  const css = readFileSync(resolve(import.meta.dirname, 'staleBundleBanner.css'), 'utf8')
  const desktop = css.slice(css.indexOf('@media (width >= 641px)'))
  assert.match(/\.stale-bundle-banner \{([^}]*)\}/.exec(desktop)![1]!, /position: static;/)
  assert.match(/\.stale-bundle-text,\s*\.stale-bundle-first \{([^}]*)\}/.exec(desktop)![1]!, /text-overflow: ellipsis;/)
  const list = /\.stale-bundle-whats-new \{([^}]*)\}/.exec(css)![1]!
  assert.match(list, /max-height: min\(20dvh, 160px\);/)
  assert.match(list, /overflow-y: auto;/)
  assert.match(desktop, /\n  \.notices-host > \.notices-host:has\(> \.stale-bundle-banner\) \{\s*position: fixed;/)
  assert.doesNotMatch(css, /notices-slot/)
})

test('手機寬度先顯示 2 行與「還有 N 項」，點開後變「收合」並可再折回', async () => {
  serve('/assets/index-NEW.js')
  const origMatchMedia = window.matchMedia
  window.matchMedia = ((query: string) =>
    ({
      matches: query.includes('640px'),
      media: query,
      addEventListener: () => {},
      removeEventListener: () => {},
    }) as unknown as MediaQueryList) as typeof window.matchMedia
  try {
    const fetchList = async (): Promise<DeployWhatsNew> => ({
      from: 'a1b2c3d4e',
      to: 'f5e6d7c8b',
      lang: 'zh-TW',
      source: 'fallback',
      items: ['第一項', '第二項', '第三項', '第四項'],
      total: 6,
      more: 2,
    })
    await mount(<StaleBundleBanner loaded="/assets/index-OLD.js" loadedSha="a1b2c3d4e" fetchWhatsNew={fetchList} />)
    await openSocket()
    await until(() => document.querySelectorAll('.stale-bundle-list li').length === 2)
    const expandBtn = document.querySelector('.stale-bundle-expand')
    assert.ok(expandBtn)
    assert.equal(expandBtn.textContent, '還有 4 項')
    await click(expandBtn)
    await until(() => document.querySelectorAll('.stale-bundle-list li').length === 5)
    const collapseBtn = document.querySelector('.stale-bundle-expand')
    assert.ok(collapseBtn)
    assert.equal(collapseBtn.textContent, '收合')
    assert.equal(collapseBtn.getAttribute('aria-expanded'), 'true')
    assert.equal(document.querySelector('.stale-bundle-more')?.textContent, '還有 2 項')

    await click(collapseBtn)
    await until(() => document.querySelectorAll('.stale-bundle-list li').length === 2)
    assert.equal(document.querySelector('.stale-bundle-expand')?.textContent, '還有 4 項')
  } finally {
    window.matchMedia = origMatchMedia
  }
})

test('手機版面 CSS 置於畫面中間、限高 1/3、鍵盤開啟時跟隨 --vvh', () => {
  const css = readFileSync(resolve(import.meta.dirname, 'staleBundleBanner.css'), 'utf8')
  const phoneStart = css.indexOf('@media (width <= 640px)')
  assert.ok(phoneStart > 0)
  const phoneBlock = css.slice(phoneStart)
  const bannerMatch = phoneBlock.match(/\.stale-bundle-banner\s*\{([^}]+)\}/)
  assert.ok(bannerMatch)
  const bannerBody = bannerMatch[1]
  assert.match(bannerBody, /top:\s*50%;/)
  assert.match(bannerBody, /transform:\s*translateY\(-50%\);/)
  assert.match(bannerBody, /left:\s*12px;/)
  assert.match(bannerBody, /right:\s*12px;/)
  assert.match(bannerBody, /padding:\s*12px 14px;/)
  assert.match(bannerBody, /max-height:\s*calc\(var\(--vvh, 100dvh\) \/ 3\);/)
  assert.match(phoneBlock, /:root\[data-kb-open='1'\]\s*\.stale-bundle-banner\s*\{[^}]*top:\s*calc\(var\(--vvh, 100dvh\) \/ 2\);/)
})

test('zh-TW fallback 顯示「翻譯」按鈕，點擊送 retry=1 呈現翻譯中／失敗／成功／上限拒絕', async () => {
  serve('/assets/index-NEW.js')
  const calls: Array<{ retry: boolean }> = []
  let resolveRetry!: (v: DeployWhatsNew | null) => void
  const fetcher = (_from: string | null, _lang: string, opts?: { retry?: boolean }) => {
    const retry = Boolean(opts?.retry)
    calls.push({ retry })
    if (!retry) {
      return Promise.resolve<DeployWhatsNew>({
        from: 'a1b2c3d4e',
        to: 'f5e6d7c8b',
        lang: 'zh-TW',
        source: 'fallback',
        items: ['raw english one', 'raw english two', 'raw english three', 'raw english four'],
        total: 6,
        more: 2,
      })
    }
    return new Promise<DeployWhatsNew | null>((r) => {
      resolveRetry = r
    })
  }
  await mount(<StaleBundleBanner loaded="/assets/index-OLD.js" loadedSha="a1b2c3d4e" fetchWhatsNew={fetcher} autoRetryDelayMs={60_000} />)
  await openSocket()
  await expand()
  await until(() => document.querySelector('.stale-bundle-translate') !== null)
  const btn = document.querySelector<HTMLButtonElement>('.stale-bundle-translate')!
  assert.equal(btn.textContent, '翻譯')
  assert.equal(btn.disabled, false)

  await click(btn)
  assert.equal(btn.textContent, '翻譯中…')
  assert.equal(btn.disabled, true)
  assert.equal(calls.length, 2)
  assert.equal(calls[1].retry, true)

  await act(async () => {
    resolveRetry({
      from: 'a1b2c3d4e',
      to: 'f5e6d7c8b',
      lang: 'zh-TW',
      source: 'fallback',
      items: ['raw english one', 'raw english two', 'raw english three', 'raw english four'],
      total: 6,
      more: 2,
    })
    await Promise.resolve()
  })
  await until(() => document.querySelector('.stale-bundle-translate')?.textContent === '翻譯失敗，再試一次')
  assert.equal(document.querySelector<HTMLButtonElement>('.stale-bundle-translate')!.disabled, false)

  await click(document.querySelector('.stale-bundle-translate')!)
  await act(async () => {
    resolveRetry({
      from: 'a1b2c3d4e',
      to: 'f5e6d7c8b',
      lang: 'zh-TW',
      source: 'fallback',
      items: ['raw english one', 'raw english two', 'raw english three', 'raw english four'],
      total: 6,
      more: 2,
      retryRefused: 'attempts_cap',
    })
    await Promise.resolve()
  })
  await until(() => document.querySelector('.stale-bundle-translate')?.textContent === '已達翻譯上限')
  assert.equal(document.querySelector<HTMLButtonElement>('.stale-bundle-translate')!.disabled, true)
})

test('fallback 約 10 秒後自動再問一次並切回翻譯摘要；英文介面不顯示翻譯按鈕', async () => {
  serve('/assets/index-NEW.js')
  let count = 0
  const fetcher = async (_from: string | null, lang: string, opts?: { retry?: boolean }): Promise<DeployWhatsNew> => {
    count++
    if (count === 1) {
      return {
        from: 'a1b2c3d4e',
        to: 'f5e6d7c8b',
        lang,
        source: 'fallback',
        items: ['raw english change'],
        total: 1,
        more: 0,
      }
    }
    assert.equal(Boolean(opts?.retry), false)
    return {
      from: 'a1b2c3d4e',
      to: 'f5e6d7c8b',
      lang,
      source: 'summary',
      items: ['自動補回的中文摘要'],
      total: 1,
      more: 0,
    }
  }
  await mount(<StaleBundleBanner loaded="/assets/index-OLD.js" loadedSha="a1b2c3d4e" fetchWhatsNew={fetcher} autoRetryDelayMs={25} />)
  await openSocket()
  await expand()
  await until(() => document.querySelector('.stale-bundle-translate') !== null)
  await until(() => document.querySelector('.stale-bundle-list li')?.textContent === '自動補回的中文摘要')
  assert.equal(document.querySelector('.stale-bundle-translate'), null)

  await unmountAll()
  resetStaleBundleForTest()
  setLangOverride('en')
  const enFallback = async (): Promise<DeployWhatsNew> => ({
    from: 'a1b2c3d4e',
    to: 'f5e6d7c8b',
    lang: 'en',
    source: 'fallback',
    items: ['raw english change'],
    total: 1,
    more: 0,
  })
  await mount(<StaleBundleBanner loaded="/assets/index-OLD.js" loadedSha="a1b2c3d4e" fetchWhatsNew={enFallback} autoRetryDelayMs={60_000} />)
  await openSocket()
  await expand()
  await until(() => document.querySelectorAll('.stale-bundle-list li').length === 1)
  assert.equal(document.querySelector('.stale-bundle-translate'), null)
})

test('rate_limit 維持可點擊再試且首次回覆帶 rate_limit 仍會自動重問一次；disabled 維持不可點', async () => {
  serve('/assets/index-NEW.js')
  const calls: Array<{ retry: boolean }> = []
  let resolveManual!: (v: DeployWhatsNew | null) => void
  const fetcher = (_from: string | null, _lang: string, opts?: { retry?: boolean }) => {
    const retry = Boolean(opts?.retry)
    calls.push({ retry })
    if (!retry && calls.length === 1) {
      return Promise.resolve<DeployWhatsNew>({
        from: 'a1b2c3d4e',
        to: 'f5e6d7c8b',
        lang: 'zh-TW',
        source: 'fallback',
        items: ['raw english change'],
        total: 1,
        more: 0,
        retryRefused: 'rate_limit',
      })
    }
    if (!retry) {
      return Promise.resolve<DeployWhatsNew>({
        from: 'a1b2c3d4e',
        to: 'f5e6d7c8b',
        lang: 'zh-TW',
        source: 'fallback',
        items: ['raw english change'],
        total: 1,
        more: 0,
        retryRefused: 'rate_limit',
      })
    }
    return new Promise<DeployWhatsNew | null>((r) => {
      resolveManual = r
    })
  }
  await mount(<StaleBundleBanner loaded="/assets/index-OLD.js" loadedSha="a1b2c3d4e" fetchWhatsNew={fetcher} autoRetryDelayMs={25} />)
  await openSocket()
  await expand()
  await until(() => document.querySelector('.stale-bundle-translate')?.textContent === '翻譯次數已達上限，請稍後再試')
  const btn = document.querySelector<HTMLButtonElement>('.stale-bundle-translate')!
  assert.equal(btn.disabled, false)

  await until(() => calls.length === 2)
  assert.equal(calls[1].retry, false)
  assert.equal(btn.disabled, false)

  await click(btn)
  assert.equal(btn.textContent, '翻譯中…')
  assert.equal(btn.disabled, true)
  assert.equal(calls.length, 3)
  assert.equal(calls[2].retry, true)

  await act(async () => {
    resolveManual({
      from: 'a1b2c3d4e',
      to: 'f5e6d7c8b',
      lang: 'zh-TW',
      source: 'fallback',
      items: ['raw english change'],
      total: 1,
      more: 0,
      retryRefused: 'rate_limit',
    })
    await Promise.resolve()
  })
  await until(() => document.querySelector('.stale-bundle-translate')?.textContent === '翻譯次數已達上限，請稍後再試')
  assert.equal(document.querySelector<HTMLButtonElement>('.stale-bundle-translate')!.disabled, false)

  await click(document.querySelector('.stale-bundle-translate')!)
  assert.equal(document.querySelector('.stale-bundle-translate')?.textContent, '翻譯中…')
  await act(async () => {
    resolveManual({
      from: 'a1b2c3d4e',
      to: 'f5e6d7c8b',
      lang: 'zh-TW',
      source: 'summary',
      items: ['重試成功的中文摘要'],
      total: 1,
      more: 0,
    })
    await Promise.resolve()
  })
  await until(() => document.querySelector('.stale-bundle-list li')?.textContent === '重試成功的中文摘要')
  assert.equal(document.querySelector('.stale-bundle-translate'), null)

  await unmountAll()
  resetStaleBundleForTest()
  const disabledFetch = async (): Promise<DeployWhatsNew> => ({
    from: 'a1b2c3d4e',
    to: 'f5e6d7c8b',
    lang: 'zh-TW',
    source: 'fallback',
    items: ['raw english change'],
    total: 1,
    more: 0,
    retryRefused: 'disabled',
  })
  await mount(<StaleBundleBanner loaded="/assets/index-OLD.js" loadedSha="a1b2c3d4e" fetchWhatsNew={disabledFetch} autoRetryDelayMs={60_000} />)
  await openSocket()
  await expand()
  await until(() => document.querySelector('.stale-bundle-translate')?.textContent === '翻譯功能未開啟')
  assert.equal(document.querySelector<HTMLButtonElement>('.stale-bundle-translate')!.disabled, true)
})

test('busy 不顯示上限文字、靜默重問至多 3 次，之後仍可手動翻譯', async () => {
  serve('/assets/index-NEW.js')
  const calls: Array<{ retry: boolean }> = []
  const busy: DeployWhatsNew = {
    from: 'a1b2c3d4e',
    to: 'f5e6d7c8b',
    lang: 'zh-TW',
    source: 'fallback',
    items: ['raw english change'],
    total: 1,
    more: 0,
    retryRefused: 'busy',
  }
  const fetcher = (_from: string | null, _lang: string, opts?: { retry?: boolean }) => {
    calls.push({ retry: Boolean(opts?.retry) })
    if (calls.length <= 3) return Promise.resolve<DeployWhatsNew>(busy)
    return Promise.resolve<DeployWhatsNew>({
      from: 'a1b2c3d4e',
      to: 'f5e6d7c8b',
      lang: 'zh-TW',
      source: 'summary',
      items: ['忙碌後重問成功的中文摘要'],
      total: 1,
      more: 0,
    })
  }
  await mount(<StaleBundleBanner loaded="/assets/index-OLD.js" loadedSha="a1b2c3d4e" fetchWhatsNew={fetcher} autoRetryDelayMs={25} />)
  await openSocket()
  await expand()
  await until(() => document.querySelector('.stale-bundle-list li')?.textContent === '忙碌後重問成功的中文摘要')
  assert.equal(calls.length, 4)
  assert.equal(calls.every((c) => !c.retry), true)
  assert.equal(document.querySelector('.stale-bundle-translate'), null)

  await unmountAll()
  resetStaleBundleForTest()
  const alwaysBusyCalls: Array<{ retry: boolean }> = []
  const alwaysBusy = (_from: string | null, _lang: string, opts?: { retry?: boolean }) => {
    alwaysBusyCalls.push({ retry: Boolean(opts?.retry) })
    return Promise.resolve<DeployWhatsNew>(busy)
  }
  await mount(<StaleBundleBanner loaded="/assets/index-OLD.js" loadedSha="a1b2c3d4e" fetchWhatsNew={alwaysBusy} autoRetryDelayMs={25} />)
  await openSocket()
  await expand()
  await until(() => alwaysBusyCalls.length === 4)
  await act(() => new Promise((r) => setTimeout(r, 80)))
  assert.equal(alwaysBusyCalls.length, 4)
  const btn = document.querySelector<HTMLButtonElement>('.stale-bundle-translate')!
  assert.equal(btn.textContent, '翻譯')
  assert.equal(btn.disabled, false)
  assert.equal(document.body.textContent?.includes('上限'), false)
})

async function until(pred: () => boolean, ms = 2000) {
  const start = Date.now()
  while (!pred()) {
    if (Date.now() - start > ms) throw new Error('timeout')
    await act(() => new Promise((r) => setTimeout(r, 10)))
  }
}
