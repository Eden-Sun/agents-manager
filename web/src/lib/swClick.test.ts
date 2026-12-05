import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

type Handler = (ev: unknown) => void

function loadSw(clients: unknown[]) {
  const handlers: Record<string, Handler[]> = {}
  const waits: Promise<unknown>[] = []
  const opened: string[] = []
  const self = {
    addEventListener: (type: string, fn: Handler) => (handlers[type] ??= []).push(fn),
    skipWaiting: () => undefined,
    registration: { showNotification: async () => undefined, getNotifications: async () => [] },
    clients: {
      claim: async () => undefined,
      matchAll: async () => clients,
      openWindow: async (url: string) => {
        opened.push(url)
      },
    },
  }
  new Function('self', readFileSync(new URL('../../public/sw.js', import.meta.url), 'utf8'))(self)
  const click = async (url: string) => {
    waits.length = 0
    handlers.notificationclick[0]({ notification: { data: { url }, close: () => undefined }, waitUntil: (p: Promise<unknown>) => waits.push(p) })
    await Promise.all(waits)
  }
  return { click, opened }
}

function win(extra: Record<string, unknown> = {}) {
  const log: string[] = []
  return {
    log,
    client: {
      focus: async () => {
        log.push('focus')
      },
      postMessage: (m: { url: string }) => log.push(`post:${m.url}`),
      ...extra,
    },
  }
}

test('notificationclick：有 navigate 的視窗 focus 後直接 navigate 到 bot 網址（iOS 凍結頁收不到 postMessage）', async () => {
  const w = win({ navigate: async (u: string) => w.log.push(`navigate:${u}`) })
  const { click, opened } = loadSw([w.client])
  await click('/bots/b1')
  assert.deepEqual(w.log, ['focus', 'navigate:/bots/b1'])
  assert.deepEqual(opened, [])
})

test('notificationclick：不支援 navigate 或 navigate 失敗時退回 postMessage', async () => {
  const plain = win()
  await loadSw([plain.client]).click('/bots/b2')
  assert.deepEqual(plain.log, ['focus', 'post:/bots/b2'])
  const failing = win({ navigate: async () => Promise.reject(new Error('nope')) })
  await loadSw([failing.client]).click('/bots/b3')
  assert.deepEqual(failing.log, ['focus', 'post:/bots/b3'])
})

test('notificationclick：沒有視窗就 openWindow', async () => {
  const { click, opened } = loadSw([])
  await click('/bots/b4')
  assert.deepEqual(opened, ['/bots/b4'])
})
