import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { draftSync, resetStoreForTest, useStore } from '../store/store'
import { removeAttachmentDraft, resetAttachmentDraftsForTest, saveAttachmentDraft } from '../store/composerAttachmentDrafts'
import { reloadLosesWork } from '../store/reloadLosesWork'
import { setupDom, teardownDom } from '../testing/domHarness'
import { hasTypedText, reloadIfStale, type ChunkReloadDeps } from './chunkReload'
import { fetchServedScript } from './staleBundle'

before(setupDom)
afterEach(() => {
  document.body.innerHTML = ''
  resetAttachmentDraftsForTest()
})
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

function memoryStorage(): Storage {
  const m = new Map<string, string>()
  return { getItem: (k: string) => m.get(k) ?? null, setItem: (k: string, v: string) => void m.set(k, v) } as unknown as Storage
}

function setup(over: Partial<ChunkReloadDeps> = {}) {
  const seen = { reloads: 0, stale: [] as string[] }
  const storage = memoryStorage()
  const deps: ChunkReloadDeps = {
    loaded: '/assets/main-A.js',
    served: async () => '/assets/main-B.js',
    blocked: () => false,
    storage: () => storage,
    reload: () => void seen.reloads++,
    onStale: (v) => void seen.stale.push(v),
    ...over,
  }
  return { deps, seen }
}

test('換版後同一版只自動重整一次，再失敗改顯示提示；更新的一版可以再重整', async () => {
  const { deps, seen } = setup()
  assert.equal(await reloadIfStale(deps), true)
  assert.equal(await reloadIfStale(deps), false)
  assert.equal(seen.reloads, 1)
  assert.deepEqual(seen.stale, ['/assets/main-B.js'])
  assert.equal(await reloadIfStale({ ...deps, served: async () => '/assets/main-C.js' }), true)
  assert.equal(await reloadIfStale(deps), false, '版本來回切換也不重複')
})

test('沒換版、dev 模式、斷網、伺服器回錯誤都不重整', async () => {
  const real = globalThis.fetch
  try {
    globalThis.fetch = (async () => { throw new TypeError('Failed to fetch') }) as unknown as typeof fetch
    assert.equal(await fetchServedScript('/index.html'), null)
    globalThis.fetch = (async () => new Response('', { status: 502 })) as unknown as typeof fetch
    assert.equal(await fetchServedScript('/index.html'), null)
  } finally {
    globalThis.fetch = real
  }
  for (const over of [{ served: async () => null }, { served: async () => '/assets/main-A.js' }, { loaded: null }]) {
    const { deps, seen } = setup(over)
    assert.equal(await reloadIfStale(deps), false)
    assert.equal(seen.reloads, 0)
    assert.deepEqual(seen.stale, [])
  }
})

test('sessionStorage 拿不到、寫入拋錯或寫了沒留下都不重整', async () => {
  const broken = [
    () => { throw new Error('SecurityError') },
    () => ({ getItem: () => null, setItem: () => { throw new Error('QuotaExceeded') } }) as unknown as Storage,
    () => ({ getItem: () => null, setItem: () => {} }) as unknown as Storage,
  ]
  for (const storage of broken) {
    const { deps, seen } = setup({ storage })
    assert.equal(await reloadIfStale(deps), false)
    assert.equal(seen.reloads, 0)
  }
})

test('版本查完才看有沒有未存內容；被擋時不用掉那一次機會', async () => {
  let blocked = false
  const { deps, seen } = setup({ blocked: () => blocked, served: async () => { blocked = true; return '/assets/main-B.js' } })
  assert.equal(await reloadIfStale(deps), false)
  assert.equal(seen.reloads, 0)
  assert.equal(await reloadIfStale({ ...deps, blocked: () => false }), true)
})

test('主站：草稿附件、未同步文字、錄音、表單文字、對話框、直通中的 Shell 都擋', () => {
  const left = draftSync as unknown as Record<'dirty' | 'inflight' | 'rejected', Set<string>>
  for (const set of [left.dirty, left.inflight, left.rejected]) for (const key of [...set]) {
    draftSync.forget(key)
    set.delete(key)
  }
  assert.equal(reloadLosesWork(), false)
  saveAttachmentDraft('b1', { key: 'a1', fp: 'f', name: 'a.png', size: 1, isImage: true, id: null, addedAt: Date.now() })
  assert.equal(reloadLosesWork(), true, '草稿附件')
  removeAttachmentDraft('b1', 'a1')
  for (const html of [
    '<button class="voice-btn" aria-pressed="true"></button>',
    '<div class="attach-thumb uploading"></div>',
    '<textarea data-draft-key="bot:b1" disabled>送出中</textarea>',
    '<input type="text" value="排程名稱">',
    '<textarea>issue 內容</textarea>',
    '<div aria-modal="true"></div>',
  ]) {
    document.body.innerHTML = html
    assert.equal(reloadLosesWork(), true, html)
  }
  document.body.innerHTML = '<pre class="shell-term" tabindex="0"></pre>'
  assert.equal(reloadLosesWork(), false, '只是開著 Shell 不擋')
  document.querySelector<HTMLElement>('.shell-term')!.focus()
  assert.equal(reloadLosesWork(), true, '鍵盤直通中')
  document.body.innerHTML = '<textarea data-draft-key="bot:b1">daemon 已存的草稿</textarea><input type="checkbox" value="on"><input type="text" value="">'
  assert.equal(reloadLosesWork(), false, '已同步的草稿會還原')
  useStore.getState().setDraft('bot:chunk-reload', '剛打的字')
  assert.equal(reloadLosesWork(), true, '還沒存到 daemon')
  useStore.getState().setDraft('bot:chunk-reload', '')
  draftSync.forget('bot:chunk-reload')
})

test('分享頁輸入框有字就擋，空白不擋', () => {
  document.body.innerHTML = '<textarea>打到一半</textarea>'
  assert.equal(hasTypedText(document), true)
  document.body.innerHTML = '<textarea>  </textarea>'
  assert.equal(hasTypedText(document), false)
})
