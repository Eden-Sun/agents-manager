import assert from 'node:assert/strict'
import { afterEach, test } from 'node:test'
import { installMockTransport, outboxFilePageUrl } from './index'
import { HttpTransport, type Transport } from './transport'

afterEach(() => installMockTransport(new HttpTransport()))

test('outboxFilePageUrl POSTs name and returns the preview proxy url', async () => {
  const calls: unknown[] = []
  const fake = {
    mock: false,
    request: async (method: string, path: string, body?: unknown) => {
      calls.push([method, path, body])
      return { url: 'http://127.0.0.1:7800/__agm_preview/enter?t=tok' }
    },
  } as unknown as Transport
  installMockTransport(fake)
  const url = await outboxFilePageUrl('b1', 'sub/page.html')
  assert.equal(url, 'http://127.0.0.1:7800/__agm_preview/enter?t=tok')
  assert.deepEqual(calls, [['POST', '/bots/b1/outbox/file-page', { name: 'sub/page.html' }]])
})

test('outboxFilePageUrl rejects a response without url', async () => {
  const fake = { mock: false, request: async () => ({}) } as unknown as Transport
  installMockTransport(fake)
  await assert.rejects(() => outboxFilePageUrl('b1', 'page.html'))
})
