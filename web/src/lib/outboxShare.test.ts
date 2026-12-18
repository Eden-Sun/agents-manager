import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { setupDom, teardownDom } from '../testing/domHarness'
import { clearOutboxShares, forgetOutboxShare, MAX_SHARE_BYTES, openOutboxTicket, outboxShareStatus, PopupBlockedError, prefetchableOutboxShare, prepareOutboxShare, pruneOutboxShares, primeOutboxShare, PREFETCH_MAX_BYTES, shareFailureText, shareOutboxFileNow } from './outboxShare'
import { mergeOutboxFiles, type OutboxRow } from './outboxList'
import { shareOrSave } from '../share/shareImage'
import type { OutboxFile } from '../api'

const realFetch = globalThis.fetch
const realCreate = URL.createObjectURL
const realRevoke = URL.revokeObjectURL
let realOpen: typeof window.open
let blobs = new Map<string, Blob>()
let fileBlob: Blob = new Blob(['hello'], { type: '' })
let fileGets = 0
let fileFails = false
let seq = 0
let shared: unknown[] = []
let shareImpl: (d: unknown) => Promise<void> = async () => {}
let canShareResult = true

before(async () => {
  await setupDom()
  realOpen = window.open
  globalThis.fetch = ((input: string) => {
    const url = String(input)
    if (url.startsWith('blob:')) return Promise.resolve(new Response(blobs.get(url) ?? new Blob(['?'])))
    fileGets++
    if (fileFails) return Promise.reject(new TypeError('network'))
    return Promise.resolve(new Response(fileBlob, { status: 200 }))
  }) as typeof fetch
  URL.createObjectURL = ((b: Blob) => {
    const u = `blob:s${++seq}`
    blobs.set(u, b)
    return u
  }) as typeof URL.createObjectURL
  URL.revokeObjectURL = (() => {}) as typeof URL.revokeObjectURL
})

afterEach(() => {
  clearOutboxShares()
  blobs = new Map()
  fileBlob = new Blob(['hello'], { type: '' })
  fileGets = 0
  fileFails = false
  shared = []
  shareImpl = async () => {}
  canShareResult = true
  window.open = realOpen
  delete (navigator as { share?: unknown }).share
  delete (navigator as { canShare?: unknown }).canShare
})

after(async () => {
  globalThis.fetch = realFetch
  URL.createObjectURL = realCreate
  URL.revokeObjectURL = realRevoke
  window.open = realOpen
  await teardownDom()
})

function installShare() {
  Object.defineProperty(navigator, 'share', {
    configurable: true,
    value: (d: unknown) => {
      shared.push(d)
      return shareImpl(d)
    },
  })
  Object.defineProperty(navigator, 'canShare', { configurable: true, value: () => canShareResult })
}

function row(name: string, over: Partial<OutboxFile> = {}): OutboxRow {
  const file = { name, size: 5, modified: 1, remainingSecs: 1800, ...over } as OutboxFile
  return mergeOutboxFiles([file], 'a')[0]
}

const flush = () => new Promise((r) => setTimeout(r, 0))

test('準備好的檔案：分享同步呼叫 navigator.share，參數只有 files（沒有 url／text／title）', async () => {
  installShare()
  const r = row('report.pdf')
  await prepareOutboxShare('a', r)
  const file = outboxShareStatus(r)
  assert.equal(file.state, 'ready')
  const fallback = { calls: 0 }
  void shareOutboxFileNow(file.state === 'ready' ? file.file : null, async () => {
    fallback.calls++
  })
  assert.equal(shared.length, 1, '呼叫在 share 之前沒有任何 await')
  const arg = shared[0] as Record<string, unknown>
  assert.deepEqual(Object.keys(arg), ['files'])
  const [f] = (arg as { files: File[] }).files
  assert.equal(f.name, 'report.pdf')
  await flush()
  assert.equal(fallback.calls, 0)
})

test('canShare 回 false：不呼叫 share，直接走 fallback（附件 ticket）', async () => {
  installShare()
  canShareResult = false
  const r = row('a.pdf')
  await prepareOutboxShare('a', r)
  const st = outboxShareStatus(r)
  let fallbacks = 0
  await shareOutboxFileNow(st.state === 'ready' ? st.file : null, async () => {
    fallbacks++
  })
  assert.equal(shared.length, 0)
  assert.equal(fallbacks, 1)
})

test('share 非同步拒絕 NotAllowedError：不開彈出視窗，改存檔', async () => {
  installShare()
  shareImpl = async () => {
    throw new DOMException('no activation', 'NotAllowedError')
  }
  const r = row('a.pdf')
  await prepareOutboxShare('a', r)
  const st = outboxShareStatus(r)
  const created = seq
  let fallbacks = 0
  await shareOutboxFileNow(st.state === 'ready' ? st.file : null, async () => {
    fallbacks++
  })
  assert.equal(fallbacks, 0)
  assert.equal(seq, created + 1, '存檔走 saveBlob（建立一次 object URL）')
})

test('share 同步丟出 NotAllowedError：走 fallback', async () => {
  installShare()
  Object.defineProperty(navigator, 'share', {
    configurable: true,
    value: () => {
      throw new DOMException('no activation', 'NotAllowedError')
    },
  })
  const r = row('a.pdf')
  await prepareOutboxShare('a', r)
  const st = outboxShareStatus(r)
  let fallbacks = 0
  await shareOutboxFileNow(st.state === 'ready' ? st.file : null, async () => {
    fallbacks++
  })
  assert.equal(fallbacks, 1)
})

test('使用者取消 AbortError：什麼都不做，不走 fallback', async () => {
  installShare()
  shareImpl = async () => {
    throw new DOMException('cancelled', 'AbortError')
  }
  const r = row('a.pdf')
  await prepareOutboxShare('a', r)
  const st = outboxShareStatus(r)
  let fallbacks = 0
  await shareOutboxFileNow(st.state === 'ready' ? st.file : null, async () => {
    fallbacks++
  })
  assert.equal(fallbacks, 0)
})

test('還沒準備好：狀態是 preparing，不分享、不自動分享；準備完只改狀態', async () => {
  installShare()
  const r = row('a.pdf')
  const pending = prepareOutboxShare('a', r)
  assert.equal(outboxShareStatus(r).state, 'preparing')
  await pending
  assert.equal(shared.length, 0, '準備完成不自動分享')
  assert.equal(outboxShareStatus(r).state, 'ready')
})

test('超過 100 MB 不下載，直接 fallback', async () => {
  installShare()
  const r = row('big.mov', { size: MAX_SHARE_BYTES + 1 })
  assert.equal(await prepareOutboxShare('a', r), null)
  assert.equal(fileGets, 0)
  assert.equal(outboxShareStatus(r).state, 'fallback')
  let fallbacks = 0
  await shareOutboxFileNow(null, async () => {
    fallbacks++
  })
  assert.equal(fallbacks, 1)
  assert.equal(shared.length, 0)
})

test('下載失敗：狀態是 fallback，不卡在準備中；下一次準備會重試', async () => {
  fileFails = true
  const r = row('a.pdf')
  assert.equal(await prepareOutboxShare('a', r), null)
  assert.equal(outboxShareStatus(r).state, 'fallback')
  fileFails = false
  const again = await prepareOutboxShare('a', r)
  assert.equal(again?.name, 'a.pdf')
  assert.equal(outboxShareStatus(r).state, 'ready')
  assert.equal(fileGets, 2)
})

test('只預抓 20 MB 以下的檔案；較大的等第一次點擊才準備', async () => {
  assert.equal(prefetchableOutboxShare(row('a.pdf', { size: PREFETCH_MAX_BYTES })), true)
  assert.equal(prefetchableOutboxShare(row('b.mov', { size: PREFETCH_MAX_BYTES + 1 })), false)
  const big = row('b.mov', { size: PREFETCH_MAX_BYTES + 1 })
  assert.equal(outboxShareStatus(big).state, 'idle')
  assert.equal(fileGets, 0)
  await prepareOutboxShare('a', big)
  assert.equal(fileGets, 1)
})

test('列表更新後移除已不在清單裡的檔案快取，留下的檔案不變', async () => {
  const keep = row('keep.pdf')
  const gone = row('gone.pdf')
  await prepareOutboxShare('a', keep)
  await prepareOutboxShare('a', gone)
  pruneOutboxShares(new Set([keep.key]))
  assert.equal(outboxShareStatus(keep).state, 'ready')
  assert.equal(outboxShareStatus(gone).state, 'idle')
})

test('快取上限 150 MB：超過時淘汰最久沒用的 ready 檔案，淘汰後降為 fallback', () => {
  const a = row('a.bin', { size: 60 * 1024 * 1024 })
  const b = row('b.bin', { size: 60 * 1024 * 1024 })
  const c = row('c.bin', { size: 60 * 1024 * 1024 })
  primeOutboxShare(a, new Blob(['1']), 'a.bin')
  primeOutboxShare(b, new Blob(['2']), 'b.bin')
  assert.equal(outboxShareStatus(a).state, 'ready')
  primeOutboxShare(c, new Blob(['3']), 'c.bin')
  assert.equal(outboxShareStatus(b).state, 'fallback')
  assert.equal(outboxShareStatus(a).state, 'ready')
  assert.equal(outboxShareStatus(c).state, 'ready')
})

test('MIME 依副檔名：Blob 沒帶型別或是 octet-stream 時照副檔名給', async () => {
  const cases: Array<[string, string]> = [
    ['a.pdf', 'application/pdf'],
    ['b.xlsx', 'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet'],
    ['c.docx', 'application/vnd.openxmlformats-officedocument.wordprocessingml.document'],
    ['d.pptx', 'application/vnd.openxmlformats-officedocument.presentationml.presentation'],
    ['e.csv', 'text/csv'],
    ['f.zip', 'application/zip'],
    ['g.jpg', 'image/jpeg'],
    ['h.png', 'image/png'],
    ['i.heic', 'image/heic'],
    ['j.mp4', 'video/mp4'],
    ['k.mov', 'video/quicktime'],
  ]
  for (const [name, mime] of cases) {
    for (const type of ['', 'application/octet-stream']) {
      const r = row(name, { size: 3 + name.length })
      fileBlob = new Blob(['x'], { type })
      await prepareOutboxShare('a', r)
      const st = outboxShareStatus(r)
      assert.equal(st.state, 'ready', name)
      assert.equal(st.state === 'ready' ? st.file.type : '', mime, `${name} (${type || 'no type'})`)
      clearOutboxShares()
    }
  }
})

test('快取：同一版本重用不重抓；mtime 或大小變了就重抓', async () => {
  const a = row('a.pdf', { modified: 5, size: 5 })
  await prepareOutboxShare('a', a)
  await prepareOutboxShare('a', a)
  assert.equal(fileGets, 1)
  await prepareOutboxShare('a', row('a.pdf', { modified: 6, size: 5 }))
  assert.equal(fileGets, 2, 'mtime 變了重抓')
  await prepareOutboxShare('a', row('a.pdf', { modified: 6, size: 9 }))
  assert.equal(fileGets, 3, '大小變了重抓')
})

test('primeOutboxShare：已經在手上的 blob 直接成為分享用檔案，不再抓', async () => {
  const r = row('clip.mp4')
  primeOutboxShare(r, new Blob(['vid'], { type: 'video/mp4' }), 'clip.mp4')
  const st = outboxShareStatus(r)
  assert.equal(st.state, 'ready')
  assert.equal(st.state === 'ready' ? st.file.type : '', 'video/mp4')
  assert.equal(fileGets, 0)
})

test('刪除後 forgetOutboxShare 清掉，下次重新準備', async () => {
  const r = row('a.pdf')
  await prepareOutboxShare('a', r)
  forgetOutboxShare('a', 'a.pdf')
  assert.equal(outboxShareStatus(r).state, 'idle')
})

test('彈出視窗被擋：openOutboxTicket 丟 PopupBlockedError，提示請再按一次', async () => {
  window.open = (() => null) as typeof window.open
  await assert.rejects(openOutboxTicket('a', row('a.pdf')), PopupBlockedError)
  assert.match(shareFailureText('a.pdf', new PopupBlockedError('popup_blocked')), /再按一次/)
})

test('shareOrSave：NotAllowedError 回 failed，不靜默存檔（呼叫端自己決定備援）', async () => {
  const realMatchMedia = window.matchMedia
  window.matchMedia = ((q: string) => ({ matches: q.includes('pointer: coarse'), media: q, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia
  installShare()
  shareImpl = async () => {
    throw new DOMException('no activation', 'NotAllowedError')
  }
  let objectUrls = 0
  const mockCreate = URL.createObjectURL
  URL.createObjectURL = ((b: Blob) => {
    objectUrls++
    return mockCreate(b)
  }) as typeof URL.createObjectURL
  try {
    assert.equal(await shareOrSave(new Blob(['x'], { type: 'application/pdf' }), 'a.pdf', 'application/pdf'), 'failed')
    assert.equal(objectUrls, 0, '沒有走 saveBlob')
  } finally {
    window.matchMedia = realMatchMedia
    URL.createObjectURL = mockCreate
  }
})
