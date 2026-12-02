import assert from 'node:assert/strict'
import { IncomingMessage } from 'node:http'
import { Socket } from 'node:net'
import test from 'node:test'
import type { ProxyOptions, UserConfig } from 'vite'
import config from '../../vite.config.ts'

function request(host: string, peer: string, upgrade = false): IncomingMessage {
  const socket = new Socket()
  const message = new IncomingMessage(socket)
  Object.defineProperty(message.socket, 'remoteAddress', { value: peer })
  message.headers = upgrade ? { host, upgrade: 'websocket' } : { host }
  return message
}

const routes = (config as UserConfig).server!.proxy!

for (const path of ['/api', '/hook', '/ws']) {
  const route = routes[path] as ProxyOptions
  const bypass = (host: string, peer: string, upgrade = false) =>
    route.bypass?.(request(host, peer, upgrade), undefined, route)

  test(`${path} leaves Host and Origin for the daemon to validate`, () => {
    assert.equal(route.changeOrigin ?? false, false)
    assert.equal(bypass('agm.example.ts.net:5443', '127.0.0.1', route.ws), undefined)
    assert.equal(bypass('192.0.2.2:5173', '192.0.2.3', route.ws), undefined)
  })

  test(`${path} accepts forwarded protocol only from a loopback peer`, () => {
    const host = 'agm.example.ts.net:5443'
    const origin = `https://${host}`
    for (const [peer, protocol] of [['127.0.0.1', 'https'], ['192.0.2.3', undefined]] as const) {
      for (const upgrade of route.ws ? [false, true] : [false]) {
        const incoming = request(host, peer, upgrade)
        incoming.headers.origin = origin
        incoming.headers['x-forwarded-proto'] = 'https'
        incoming.headers.authorization = 'Bearer fixture'
        assert.equal(route.bypass?.(incoming, undefined, route), undefined)
        assert.equal(incoming.headers.host, host)
        assert.equal(incoming.headers.origin, origin)
        assert.equal(incoming.headers.authorization, 'Bearer fixture')
        assert.equal(incoming.headers['x-forwarded-proto'], protocol)
      }
    }
  })

  test(`${path} requires a loopback peer to use a loopback Host`, () => {
    assert.equal(bypass('localhost:5173', '::ffff:127.0.0.1', route.ws), undefined)
    assert.equal(bypass('[::1]:5173', '::1', route.ws), undefined)
    assert.equal(bypass('localhost:5173', '192.0.2.3', route.ws), false)
    assert.equal(bypass('[::1]:5173', '2001:db8::1', route.ws), false)
  })
}

test('API and WebSocket upgrades keep the dev host allowlist', () => {
  for (const path of ['/api', '/ws']) {
    const route = routes[path] as ProxyOptions
    assert.equal(route.bypass?.(request('untrusted.example', '127.0.0.1', true), undefined, route), false)
  }
})
