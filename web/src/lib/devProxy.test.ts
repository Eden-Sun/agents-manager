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
    assert.equal(route.configure, undefined)
    assert.equal(bypass('agm.example.ts.net:5443', '127.0.0.1', route.ws), undefined)
    assert.equal(bypass('192.0.2.2:5173', '192.0.2.3', route.ws), undefined)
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
