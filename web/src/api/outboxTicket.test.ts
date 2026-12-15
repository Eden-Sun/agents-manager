import assert from 'node:assert/strict'
import { afterEach, test } from 'node:test'
import { installMockTransport, outboxFileTicketUrl } from './index'
import { HttpTransport, type Transport } from './transport'

afterEach(() => installMockTransport(new HttpTransport()))

test('outboxFileTicketUrl POSTs name/inline and returns url', async () => {
  const calls: unknown[] = []
  const fake = {
    mock: false,
    request: async (method: string, path: string, body?: unknown) => {
      calls.push([method, path, body])
      return { url: '/api/outbox-ticket/tok/report.pdf' }
    },
  } as unknown as Transport
  installMockTransport(fake)
  const url = await outboxFileTicketUrl('b1', 'report.pdf', true)
  assert.equal(url, '/api/outbox-ticket/tok/report.pdf')
  assert.deepEqual(calls, [['POST', '/bots/b1/outbox/ticket', { name: 'report.pdf', inline: true }]])
})

test('outboxFileTicketUrl rejects a response without url', async () => {
  const fake = { mock: false, request: async () => ({}) } as unknown as Transport
  installMockTransport(fake)
  await assert.rejects(() => outboxFileTicketUrl('b1', 'report.pdf', true))
})
