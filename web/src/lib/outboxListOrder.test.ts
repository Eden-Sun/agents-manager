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

test('share cache: a copy that inherits a row key is not served the previous owner file', async () => {
  const { primeOutboxShare, outboxShareStatus, clearOutboxShares } = await import('./outboxShare')
  clearOutboxShares()
  const own = f('report.pdf', { size: 3, landed: 500, modified: 500, version: 'v1' })
  const rowA = mergeOutboxFiles([own], 'self')[0]
  const rowB = { ...mergeOutboxFiles([{ ...own, owner: 'worker-a' }], 'self')[0], key: rowA.key }
  primeOutboxShare(rowA, new Blob(['AAA']), 'report.pdf')
  assert.equal(outboxShareStatus(rowA).state, 'ready')
  assert.equal(outboxShareStatus(rowB).state, 'idle')
  clearOutboxShares()
})

test('mixed precision: a copy without versionNs loses to a newer-mtime copy even when the other has ns', () => {
  const local = f('report.pdf', { landed: 500, modified: 100, version: 'v-local', versionNs: '500000000001' })
  const remote = { ...f('report.pdf', { landed: 500, modified: 500 }), owner: 'worker-a' }
  const rows = mergeOutboxFiles([local, remote], 'self')
  assert.equal(rows[0].copies[0], remote)
})

test('identity: a same-size overwrite with the same future mtime changes the version', () => {
  const before = outboxFileVersion({ modified: 9_000, landed: 200, size: 10, version: 'ino-10-9000-200' })
  const after = outboxFileVersion({ modified: 9_000, landed: 300, size: 10, version: 'ino-10-9000-300' })
  assert.notEqual(before, after)
  assert.notEqual(
    outboxFileVersion({ modified: 9_000, landed: 200, size: 10, version: 'ino-10-9000-200' }),
    outboxFileVersion({ modified: 9_000, landed: 200, size: 10, version: 'ino-11-9000-200' }),
  )
})

function permutations<T>(items: readonly T[]): T[][] {
  if (items.length <= 1) return [[...items]]
  return items.flatMap((item, i) =>
    permutations([...items.slice(0, i), ...items.slice(i + 1)]).map((rest) => [item, ...rest]),
  )
}

const threeCopies = (): OutboxFile[] => [
  f('report.pdf', { landed: 500, modified: 100, version: 'va', versionNs: '500900000000' }),
  f('report.pdf', { owner: 'worker-b', landed: 500, modified: 300, version: 'vb', versionNs: '500100000000' }),
  f('report.pdf', { owner: 'worker-c', landed: 500, modified: 200 }),
]

test('three copies, mixed precision: all six input orders pick the same primary (newest modified)', () => {
  const base = threeCopies()
  const picks = permutations(base).map((order) => {
    const row = mergeOutboxFiles(order, 'self')[0]
    return `${row.owner ?? 'self'}|${row.copies.map((c) => c.owner ?? 'self').join(',')}`
  })
  assert.equal(new Set(picks).size, 1, picks.join(' / '))
  assert.equal(picks[0], 'worker-b|worker-b,worker-c,self')
})

test('any permutation of N copies picks the same primary and copy order (seeded property check)', () => {
  let seed = 20261228
  const rand = (n: number) => {
    seed = (seed * 1103515245 + 12345) & 0x7fffffff
    return seed % n
  }
  for (let n = 2; n <= 6; n++) {
    for (let trial = 0; trial < 20; trial++) {
      const copies = Array.from({ length: n }, (_, i) => {
        const hasNs = rand(2) === 0
        return f('same.pdf', {
          ...(i === 0 ? {} : { owner: `worker-${String.fromCharCode(97 + i)}` }),
          landed: 500 + rand(2),
          modified: 100 + rand(3) * 100,
          remainingSecs: rand(5000),
          version: `v${i}-${rand(1000)}`,
          ...(hasNs ? { versionNs: `${500_000_000_000 + rand(1_000_000)}` } : {}),
        })
      })
      const reference = mergeOutboxFiles(copies, 'self')[0]
      const expected = JSON.stringify(reference.copies.map((c) => [c.owner ?? 'self', c.modified, c.landed]))
      for (let k = 0; k < 30; k++) {
        const shuffled = [...copies]
        for (let i = shuffled.length - 1; i > 0; i--) {
          const j = rand(i + 1)
          ;[shuffled[i], shuffled[j]] = [shuffled[j], shuffled[i]]
        }
        const row = mergeOutboxFiles(shuffled, 'self')[0]
        assert.equal(
          JSON.stringify(row.copies.map((c) => [c.owner ?? 'self', c.modified, c.landed])),
          expected,
          `n=${n} trial=${trial}`,
        )
      }
    }
  }
})
