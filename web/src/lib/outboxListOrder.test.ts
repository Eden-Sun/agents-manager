import { test } from 'node:test'
import assert from 'node:assert/strict'
import type { OutboxFile } from '../api'
import { mergeOutboxFiles, orderFiles, outboxFileVersion, outboxLanded } from './outboxList'
import { blobFor, clearOutboxPreviews } from './outboxPreviewCache.ts'

const f = (name: string, o: Partial<OutboxFile> = {}): OutboxFile => ({ name, size: 5, modified: 100, remainingSecs: 3600, ...o })

test('landed tie: the newer modified goes first, not the name', () => {
  const out = orderFiles([f('a.pdf', { landed: 500, modified: 100 }), f('b.pdf', { landed: 500, modified: 200 })])
  assert.deepEqual(out.map((x) => x.name), ['b.pdf', 'a.pdf'])
})

test('landed and modified tie: names compare by UTF-16 code units, not the locale', () => {
  const out = orderFiles([f('a.pdf', { landed: 500, modified: 200 }), f('B.pdf', { landed: 500, modified: 200 }), f('b.pdf', { landed: 500, modified: 200 })])
  assert.deepEqual(out.map((x) => x.name), ['B.pdf', 'a.pdf', 'b.pdf'])
})

test('a version with versionNs differs on a same-second, same-size overwrite', () => {
  const base = { modified: 100, landed: 200, size: 10 }
  const v1 = outboxFileVersion({ ...base, versionNs: '1700000000000000001' })
  const v2 = outboxFileVersion({ ...base, versionNs: '1700000000000000002' })
  assert.notEqual(v1, v2)
})

test('without versionNs the version still falls back to landed, then modified', () => {
  assert.equal(outboxLanded({ modified: 100 }), 100)
  assert.equal(outboxLanded({ modified: 100, landed: 200 }), 200)
  assert.notEqual(outboxFileVersion({ modified: 100, landed: 200, size: 10 }), outboxFileVersion({ modified: 100, landed: 300, size: 10 }))
})

test('same-second same-size overwrite busts the preview cache: two loads, not one', async () => {
  clearOutboxPreviews()
  let loads = 0
  const loader = async (_bot: string, name: string) => `blob:${name}:${++loads}`
  const v1 = outboxFileVersion({ modified: 100, landed: 200, size: 10, versionNs: '1700000000000000001' })
  const v2 = outboxFileVersion({ modified: 100, landed: 200, size: 10, versionNs: '1700000000000000002' })
  const first = await blobFor('bot', 'report.pdf', v1, loader).url
  const second = await blobFor('bot', 'report.pdf', v2, loader).url
  assert.notEqual(first, second)
  assert.equal(loads, 2)
  clearOutboxPreviews()
})

test('copies of one name: the newest copy is first, and the row time is that copy time', () => {
  const self = f('report.pdf', { landed: 500, modified: 100 })
  const worker = f('report.pdf', { landed: 900, modified: 900, owner: 'worker-a' })
  const rows = mergeOutboxFiles([self, worker], 'self')
  assert.equal(rows.length, 1)
  assert.equal(rows[0].copies[0], worker)
  assert.equal(rows[0].landed, outboxLanded(worker))
})

test('identical copies keep the local-first choice', () => {
  const self = f('report.pdf', { landed: 500, modified: 100 })
  const worker = { ...self, owner: 'worker-a' }
  const rows = mergeOutboxFiles([worker, self], 'self')
  assert.equal(rows[0].copies[0], self)
})

test('fetchOutbox keeps version_ns only when it is a digit string', async () => {
  const api = await import('../api')
  const prev = api.rawTransport
  api.installMockTransport({
    mock: true,
    request: async () => ({
      dir: '',
      reason: null,
      ttl_secs: 3600,
      files: [
        { name: 'a.pdf', size: 1, modified: 100, landed: 200, version_ns: '1700000000123456789', remaining_secs: 60 },
        { name: 'b.pdf', size: 1, modified: 100, version_ns: 12, remaining_secs: 60 },
      ],
    }),
  } as never)
  try {
    const out = await api.fetchOutbox('bot')
    assert.equal(out.files[0].versionNs, '1700000000123456789')
    assert.equal(out.files[1].versionNs, undefined)
  } finally {
    api.installMockTransport(prev as never)
  }
})
