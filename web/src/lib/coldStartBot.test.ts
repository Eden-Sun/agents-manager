import test from 'node:test'
import assert from 'node:assert/strict'
import { takeBotFromColdStart } from './pushNotify'

test('takeBotFromColdStart：冷啟動網址是 /bots/<id> 就取出 id，並把網址換回 /（比照 reset_offer）', () => {
  const calls: Array<[unknown, string, string]> = []
  const hist = { state: { k: 1 }, replaceState: (s: unknown, t: string, u: string) => calls.push([s, t, u]) }
  assert.equal(takeBotFromColdStart({ href: 'https://agm.example/bots/b%2F1', pathname: '/bots/b%2F1' }, hist), 'b/1')
  assert.deepEqual(calls, [[{ k: 1 }, '', '/']])
})

test('takeBotFromColdStart：不是 bot 網址就不動歷史', () => {
  const calls: unknown[] = []
  const hist = { state: null, replaceState: () => calls.push(1) }
  assert.equal(takeBotFromColdStart({ href: 'https://agm.example/', pathname: '/' }, hist), null)
  assert.equal(takeBotFromColdStart({ href: 'https://agm.example/?reset_offer=x', pathname: '/' }, hist), null)
  assert.deepEqual(calls, [])
})
