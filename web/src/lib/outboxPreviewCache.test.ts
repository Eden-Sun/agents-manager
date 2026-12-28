import { test as nodeTest } from 'node:test'
import assert from 'node:assert/strict'
import { blobFor, clearOutboxPreviews } from './outboxPreviewCache.ts'

type Pending = { resolve: (u: string) => void; reject: (e: Error) => void }
const requests: Pending[] = []
const revoked: string[] = []
const load = () =>
  new Promise<string>((resolve, reject) => {
    requests.push({ resolve, reject })
  })

const stubRevoke = (u: string) => {
  revoked.push(u)
}
const test = (name: string, fn: () => Promise<void>) =>
  nodeTest(name, async () => {
    const prev = URL.revokeObjectURL
    URL.revokeObjectURL = stubRevoke
    try {
      await fn()
    } finally {
      URL.revokeObjectURL = prev
    }
  })

const flush = () => new Promise((r) => setTimeout(r, 0))

test('舊請求在 clear 之後才失敗，不會刪掉同 key 的新快取', async () => {
  requests.length = 0
  revoked.length = 0
  clearOutboxPreviews()

  const old = blobFor('bot', 'a.png', 1, load).url
  clearOutboxPreviews()
  const current = blobFor('bot', 'a.png', 1, load).url
  assert.equal(requests.length, 2)

  requests[0].reject(new Error('old request failed'))
  await old.catch(() => {})
  await flush()

  const again = blobFor('bot', 'a.png', 1, load).url
  assert.equal(again, current, '新 promise 應仍在快取，不該再發請求')
  assert.equal(requests.length, 2, '總請求數應為 2')

  requests[1].resolve('blob:current')
  assert.equal(await again, 'blob:current')

  clearOutboxPreviews()
  await flush()
  assert.ok(revoked.includes('blob:current'), 'clear 應 revoke 新的 blob URL')
})

test('單純失敗仍會從快取移除，下次滑過重抓', async () => {
  requests.length = 0
  clearOutboxPreviews()

  const first = blobFor('bot', 'b.png', 2, load).url
  requests[0].reject(new Error('network'))
  await first.catch(() => {})
  await flush()

  blobFor('bot', 'b.png', 2, load)
  assert.equal(requests.length, 2, '失敗後應重新抓一次')
  requests[1].resolve('blob:retry')
  clearOutboxPreviews()
})

test('一次掛上超過 12 張：每一張拿到的 URL 在畫出來之前都沒被 revoke（#2074）', async () => {
  clearOutboxPreviews()
  revoked.length = 0
  const leases = Array.from({ length: 15 }, (_, i) =>
    blobFor('bot', `shot-${i + 1}.png`, 1, async (_b, name) => `blob:${name}`),
  )
  const got = await Promise.all(leases.map((l) => l.url))
  await flush()
  assert.equal(got.length, 15)
  assert.deepEqual(got.filter((u) => revoked.includes(u)), [], '還在用的 URL 不能被 revoke')

  for (const l of leases) l.release()
  await flush()
  assert.deepEqual(revoked.sort(), ['blob:shot-1.png', 'blob:shot-2.png', 'blob:shot-3.png'])
  clearOutboxPreviews()
})

test('限流：同時在飛的取檔數不超過上限，完成一個才放下一個；失敗不卡住佇列', async () => {
  const { createLimiter } = await import('./outboxPreviewCache.ts')
  const limited = createLimiter(3)
  let running = 0
  let peak = 0
  const gates: Array<(ok: boolean) => void> = []
  const task = () =>
    new Promise<string>((resolve, reject) => {
      running++
      peak = Math.max(peak, running)
      gates.push((ok) => {
        running--
        if (ok) {
          resolve('x')
        } else {
          reject(new Error('boom'))
        }
      })
    })
  const all = Array.from({ length: 40 }, () => limited(task).catch(() => 'failed'))
  await flush()
  assert.equal(gates.length, 3, '一開始只送出 3 個')
  for (let i = 0; i < 40; i++) {
    while (gates.length <= i) await flush()
    gates[i](i % 5 !== 0)
    await flush()
  }
  await Promise.all(all)
  assert.equal(peak, 3)
  assert.equal(gates.length, 40, '40 個全部都跑過（失敗的不卡住後面）')
})

test('same-name overwrite with updated landed or size busts preview cache', async () => {
  const { outboxFileVersion } = await import('./outboxList.ts')
  clearOutboxPreviews()
  let loads = 0
  const loader = async (_b: string, name: string) => `blob:${name}:${++loads}`
  const v1 = outboxFileVersion({ modified: 100, landed: 100, size: 10 })
  const v2 = outboxFileVersion({ modified: 100, landed: 200, size: 10 })
  const v3 = outboxFileVersion({ modified: 100, landed: 200, size: 12 })

  const l1 = blobFor('bot', 'shot.png', v1, loader)
  assert.equal(await l1.url, 'blob:shot.png:1')
  const l2 = blobFor('bot', 'shot.png', v2, loader)
  assert.equal(await l2.url, 'blob:shot.png:2')
  const l3 = blobFor('bot', 'shot.png', v3, loader)
  assert.equal(await l3.url, 'blob:shot.png:3')
  assert.equal(loads, 3)
  l1.release()
  l2.release()
  l3.release()
  clearOutboxPreviews()
})
