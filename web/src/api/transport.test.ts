import { test } from 'node:test'
import assert from 'node:assert/strict'
import { HttpTransport, RequestTimeoutError } from './transport'
import type { VisibilitySource } from './transport'
import { ApiError } from './types'

type Call = { url: string; token: string | undefined; method: string }

function stubFetch(handler: (c: Call) => { status: number; body: unknown }) {
  const calls: Call[] = []
  globalThis.fetch = (async (input: string, init?: RequestInit) => {
    const headers = (init?.headers ?? {}) as Record<string, string>
    const call = { url: String(input), token: headers['X-AM-Token'], method: init?.method ?? 'GET' }
    calls.push(call)
    const { status, body } = handler(call)
    return {
      ok: status >= 200 && status < 300,
      status,
      statusText: String(status),
      text: async () => (typeof body === 'string' ? body : JSON.stringify(body)),
      blob: async () => body as Blob,
    } as unknown as Response
  }) as unknown as typeof fetch
  return calls
}

test('GET 撞 401 會重拿一次 token 再送一次', async () => {
  const t = new HttpTransport()
  const calls = stubFetch((c) => {
    if (c.url === '/api/session') return { status: 200, body: { token: 'good' } }
    return c.token === 'good' ? { status: 200, body: { ok: true } } : { status: 401, body: { error: 'missing or bad X-AM-Token' } }
  })
  assert.deepEqual(await t.request('GET', '/bots/b1/terminal'), { ok: true })
  assert.deepEqual(
    calls.map((c) => c.url),
    ['/api/bots/b1/terminal', '/api/session', '/api/bots/b1/terminal'],
  )
  await t.request('GET', '/state')
  assert.equal(calls[calls.length - 1].token, 'good')
  assert.equal(calls.filter((c) => c.url === '/api/session').length, 1)
})

test('重拿 token 之後還是 401 就照實丟 ApiError，不會一直重試', async () => {
  const t = new HttpTransport()
  const calls = stubFetch((c) =>
    c.url === '/api/session' ? { status: 200, body: { token: 'stale' } } : { status: 401, body: { error: 'missing or bad X-AM-Token' } },
  )
  await assert.rejects(() => t.request('GET', '/state'), (e: unknown) => e instanceof ApiError && e.status === 401)
  assert.equal(calls.length, 3)
})

test('session 本身掛掉時不吞錯：照樣回報原本的 401', async () => {
  const t = new HttpTransport()
  stubFetch((c) => (c.url === '/api/session' ? { status: 500, body: 'boom' } : { status: 401, body: { error: 'nope' } }))
  await assert.rejects(() => t.request('GET', '/state'), (e: unknown) => e instanceof ApiError && e.status === 401)
})

test('寫入撞 401 而 token 沒換：只送一次，不重送', async () => {
  const t = new HttpTransport()
  const calls = stubFetch(() => ({ status: 401, body: { error: 'nope' } }))
  await assert.rejects(() => t.request('POST', '/bots/b1/prompt', { text: 'hi' }), (e: unknown) => e instanceof ApiError && e.status === 401)
  assert.deepEqual(calls.map((c) => `${c.method} ${c.url}`), ['POST /api/bots/b1/prompt', 'GET /api/session'])

  const same = new HttpTransport()
  const sameCalls = stubFetch((c) => (c.url === '/api/session' ? { status: 200, body: { token: 'tok' } } : { status: c.token === 'tok' ? 200 : 401, body: {} }))
  await same.session()
  stubFetch((c) => {
    sameCalls.push(c)
    return c.url === '/api/session' ? { status: 200, body: { token: 'tok' } } : { status: 401, body: { error: 'handler said no' } }
  })
  await assert.rejects(() => same.request('DELETE', '/bots/b1'), (e: unknown) => e instanceof ApiError && e.status === 401)
  assert.equal(sameCalls.filter((c) => c.method === 'DELETE').length, 1, 'token 沒變就代表不是 token 過期，重送可能變成做兩次')
})

test('token 換掉之後的第一個寫入：401 時重拿 token 再送一次（401 是進 handler 前就擋下的，不會做兩次）', async () => {
  for (const method of ['POST', 'PUT', 'PATCH', 'DELETE'] as const) {
    const t = new HttpTransport()
    const calls = stubFetch((c) => {
      if (c.url === '/api/session') return { status: 200, body: { token: 'good' } }
      return c.token === 'good' ? { status: 200, body: { ok: true } } : { status: 401, body: { error: 'missing or bad X-AM-Token' } }
    })
    assert.deepEqual(await t.request(method, '/bots/b1/prompt', { text: 'hi' }), { ok: true })
    assert.deepEqual(calls.map((c) => `${c.method} ${c.url}`), [`${method} /api/bots/b1/prompt`, 'GET /api/session', `${method} /api/bots/b1/prompt`])
  }
})

test('postBlob 撞 401 也重拿 token 再送一次', async () => {
  const t = new HttpTransport()
  const audio = new Blob(['a'])
  const calls = stubFetch((c) => {
    if (c.url === '/api/session') return { status: 200, body: { token: 'good' } }
    return c.token === 'good' ? { status: 200, body: audio } : { status: 401, body: { error: 'missing or bad X-AM-Token' } }
  })
  assert.equal((await t.postBlob('/speech')).blob, audio)
  assert.deepEqual(calls.map((c) => c.url), ['/api/speech', '/api/session', '/api/speech'])
})

function fakeTimers() {
  let next = 1
  const live = new Map<number, () => void>()
  return {
    setTimeout: (fn: () => void) => {
      const id = next++
      live.set(id, fn)
      return id
    },
    clearTimeout: (id: unknown) => void live.delete(id as number),
    pending: () => live.size,
    fireAll: () => {
      for (const [id, fn] of [...live]) {
        live.delete(id)
        fn()
      }
    },
  }
}

test('GET 掛住不回：到時候要中止並丟錯，不能永遠等（否則 singleFlight 的 refreshState 會永遠卡在這一趟）', async () => {
  const timers = fakeTimers()
  const t = new HttpTransport({ timers })
  globalThis.fetch = ((_: string, init?: RequestInit) =>
    new Promise((_resolve, reject) => {
      init?.signal?.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')))
    })) as unknown as typeof fetch
  const pending = t.request('GET', '/state')
  timers.fireAll()
  await assert.rejects(pending, (e: unknown) => e instanceof Error && /逾時/.test(e.message))
  assert.equal(timers.pending(), 0)
})

test('GET 很快就回來：逾時計時器要清掉，不留著', async () => {
  const timers = fakeTimers()
  const t = new HttpTransport({ timers })
  stubFetch(() => ({ status: 200, body: { ok: true } }))
  assert.deepEqual(await t.request('GET', '/state'), { ok: true })
  assert.equal(timers.pending(), 0)
})

test('/api/session 回的是網頁（代理或前端的退回頁、200）：不能拿那串 HTML 當 token', async () => {
  const t = new HttpTransport()
  const html = '<!doctype html><html><body>index</body></html>'
  const sentTokens: (string | undefined)[] = []
  globalThis.fetch = (async (input: string, init?: RequestInit) => {
    const headers = (init?.headers ?? {}) as Record<string, string>
    if (String(input) === '/api/session') {
      return { ok: true, status: 200, headers: new Headers({ 'content-type': 'text/html' }), text: async () => html } as unknown as Response
    }
    sentTokens.push(headers['X-AM-Token'])
    return { ok: true, status: 200, headers: new Headers(), text: async () => '{}' } as unknown as Response
  }) as unknown as typeof fetch
  await assert.rejects(() => t.session(), (e: unknown) => e instanceof Error && !(e instanceof ApiError))
  await t.request('GET', '/state').catch(() => {})
  assert.ok(sentTokens.every((tok) => tok === undefined || !tok.includes('<')), JSON.stringify(sentTokens))
})

test('代理回的 HTML 錯誤頁：錯誤訊息要是短短一句，不能把整頁 HTML 當成提示顯示', async () => {
  const t = new HttpTransport()
  const page = `<!DOCTYPE html><html><head><title>502 Bad Gateway</title></head><body><h1>Bad Gateway</h1>${'<p>nginx</p>'.repeat(40)}</body></html>`
  stubFetch(() => ({ status: 502, body: page }))
  await assert.rejects(
    () => t.request('GET', '/state'),
    (e: unknown) => e instanceof ApiError && e.status === 502 && !e.message.includes('<') && e.message.length < 80,
  )
})

function jsonRes(status: number, body: unknown): Response {
  return {
    ok: status >= 200 && status < 300,
    status,
    headers: new Headers({ 'content-type': 'application/json' }),
    text: async () => JSON.stringify(body),
  } as unknown as Response
}

function refreshFetch(where: 'headers' | 'body') {
  let sessionCalls = 0
  let markStarted!: () => void
  const started = new Promise<void>((r) => (markStarted = r))
  let release!: () => void
  const gate = new Promise<void>((r) => (release = r))
  globalThis.fetch = (async (input: string, init?: RequestInit) => {
    const url = String(input)
    if (url === '/api/session') {
      sessionCalls += 1
      if (sessionCalls > 1) return jsonRes(200, { token: 'good' })
      markStarted()
      if (where === 'headers') {
        await gate
        return jsonRes(200, { token: 'good' })
      }
      return {
        ok: true,
        status: 200,
        headers: new Headers({ 'content-type': 'application/json' }),
        text: async () => {
          await gate
          return JSON.stringify({ token: 'good' })
        },
      } as unknown as Response
    }
    const tok = (init?.headers as Record<string, string> | undefined)?.['X-AM-Token']
    return tok === 'good' ? jsonRes(200, { ok: true }) : jsonRes(401, { error: 'missing or bad X-AM-Token' })
  }) as unknown as typeof fetch
  return { started, release, sessionCalls: () => sessionCalls }
}

async function outcomeAfterTick(p: Promise<unknown>): Promise<unknown> {
  const done = p.then(
    (v) => v,
    (e: unknown) => e,
  )
  return Promise.race([done, new Promise((r) => setTimeout(() => r('hung'), 0))])
}

for (const where of ['headers', 'body'] as const) {
  test(`token 更新掛住（${where} 不回）：GET 有期限會逾時，之後 refreshing 可重建、下一次 GET 能成功`, async () => {
    const timers = fakeTimers()
    const t = new HttpTransport({ timers })
    const f = refreshFetch(where)
    const first = t.request('GET', '/state')
    const second = t.request('GET', '/state')
    await f.started
    timers.fireAll()
    for (const p of [first, second]) {
      const out = await outcomeAfterTick(p)
      assert.ok(out instanceof Error && /逾時/.test(out.message), String(out))
    }
    assert.deepEqual(await t.request('GET', '/state'), { ok: true })
    assert.equal(f.sessionCalls(), 2)
    assert.equal(timers.pending(), 0)
  })
}

test('呼叫端中止只放掉自己那一趟：共用的 token 更新還在，其他等它的 GET 照樣拿到結果', async () => {
  const timers = fakeTimers()
  const t = new HttpTransport({ timers })
  const f = refreshFetch('headers')
  const ctl = new AbortController()
  const mine = t.request('GET', '/state', undefined, ctl.signal)
  const theirs = t.request('GET', '/state')
  await f.started
  ctl.abort()
  const out = await outcomeAfterTick(mine)
  assert.ok(out instanceof Error && out.name === 'AbortError', String(out))
  f.release()
  assert.deepEqual(await theirs, { ok: true })
  assert.equal(f.sessionCalls(), 1)
  assert.equal(timers.pending(), 0)
})

test('blobUrl 掛住不回：GET 有期限會逾時丟錯，計時器清掉', async () => {
  const timers = fakeTimers()
  const t = new HttpTransport({ timers })
  globalThis.fetch = ((_: string, init?: RequestInit) =>
    new Promise((_resolve, reject) => {
      init?.signal?.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')))
    })) as unknown as typeof fetch
  const pending = t.blobUrl('/attachments/a1')
  timers.fireAll()
  const out = await outcomeAfterTick(pending)
  assert.ok(out instanceof Error && /逾時/.test(out.message), String(out))
  assert.equal(timers.pending(), 0)
})

const settle = () => new Promise((r) => setTimeout(r, 0))

test('blobUrl 收到 header 就解除逾時：body 超過 30 秒仍成功（大檔串流）', async () => {
  const timers = fakeTimers()
  const t = new HttpTransport({ timers })
  let finish: (b: Blob) => void = () => {}
  globalThis.fetch = (async () => ({
    ok: true,
    status: 200,
    statusText: '200',
    blob: () => new Promise<Blob>((resolve) => (finish = resolve)),
  })) as unknown as typeof fetch
  const realCreate = URL.createObjectURL
  URL.createObjectURL = () => 'blob:stream-ok'
  try {
    const pending = t.blobUrl('/bots/b1/outbox/file?path=a.mp4')
    await settle()
    assert.equal(timers.pending(), 0, 'header 到了就不該還留著逾時計時器')
    timers.fireAll()
    finish(new Blob(['x']))
    assert.equal(await pending, 'blob:stream-ok')
  } finally {
    URL.createObjectURL = realCreate
  }
})

test('blobUrl body 中途失敗：照實丟出錯誤（不是逾時），不會一直轉', async () => {
  const timers = fakeTimers()
  const t = new HttpTransport({ timers })
  globalThis.fetch = (async () => ({
    ok: true,
    status: 200,
    statusText: '200',
    blob: () => Promise.reject(new TypeError('network error')),
  })) as unknown as typeof fetch
  const out = await outcomeAfterTick(t.blobUrl('/bots/b1/outbox/file?path=a.mp4'))
  assert.ok(out instanceof TypeError && /network error/.test(out.message), String(out))
  assert.equal(timers.pending(), 0)
})

test('blobUrl 錯誤回應的 body 掛住：讀取仍有期限，逾時丟錯', async () => {
  const timers = fakeTimers()
  const t = new HttpTransport({ timers })
  globalThis.fetch = (async () => ({
    ok: false,
    status: 500,
    statusText: '500',
    text: () => new Promise<string>(() => {}),
  })) as unknown as typeof fetch
  const pending = t.blobUrl('/bots/b1/outbox/file?path=a.mp4')
  await settle()
  timers.fireAll()
  const out = await outcomeAfterTick(pending)
  assert.ok(out instanceof Error && /逾時/.test(out.message), String(out))
  assert.equal(timers.pending(), 0)
})

test('FormData 原樣送出，不加 JSON Content-Type（讓瀏覽器帶 multipart boundary）', async () => {
  let seen: RequestInit | undefined
  globalThis.fetch = (async (_input: string, init?: RequestInit) => {
    seen = init
    return { ok: true, status: 200, statusText: '200', text: async () => '{"text":"ok"}' } as unknown as Response
  }) as unknown as typeof fetch
  const form = new FormData()
  form.append('request_id', 'r1')
  const out = await new HttpTransport().request('POST', '/bots/b1/voice/transcriptions', form)
  assert.deepEqual(out, { text: 'ok' })
  assert.equal(seen?.body, form)
  assert.equal((seen?.headers as Record<string, string>)['Content-Type'], undefined)
})

test('401 回來時別的請求已經換好 token：用新 token 重送，不把 401 丟給呼叫端', async () => {
  const t = new HttpTransport()
  let releaseSlow: () => void = () => {}
  const slowGate = new Promise<void>((r) => {
    releaseSlow = r
  })
  const res = (status: number, body: unknown) =>
    ({ ok: status < 300, status, statusText: String(status), text: async () => JSON.stringify(body) }) as unknown as Response
  globalThis.fetch = (async (input: string, init?: RequestInit) => {
    const url = String(input)
    const token = ((init?.headers ?? {}) as Record<string, string>)['X-AM-Token']
    if (url === '/api/session') return res(200, { token: 'good' })
    if (token === 'good') return res(200, { ok: true })
    if (url === '/api/slow') await slowGate
    return res(401, { error: 'missing or bad X-AM-Token' })
  }) as unknown as typeof fetch
  const slow = t.request('GET', '/slow')
  assert.deepEqual(await t.request('GET', '/fast'), { ok: true })
  releaseSlow()
  assert.deepEqual(await slow, { ok: true })
})

function fakeClockTimers(start = 1000) {
  let now = start
  let next = 1
  const live = new Map<number, { due: number; fn: () => void }>()
  return {
    now: () => now,
    setTimeout: (fn: () => void, ms: number) => {
      const id = next++
      live.set(id, { due: now + ms, fn })
      return id
    },
    clearTimeout: (id: unknown) => void live.delete(id as number),
    advance: (ms: number) => {
      now += ms
      for (const [id, entry] of [...live]) {
        if (entry.due <= now) {
          live.delete(id)
          entry.fn()
        }
      }
    },
    pending: () => live.size,
  }
}

function fakeVisibility(initialHidden = false): VisibilitySource & { setHidden: (v: boolean) => void } {
  let hidden = initialHidden
  const listeners = new Set<() => void>()
  return {
    isHidden: () => hidden,
    onChange: (fn) => {
      listeners.add(fn)
      return () => listeners.delete(fn)
    },
    setHidden: (v) => {
      if (hidden === v) return
      hidden = v
      for (const fn of [...listeners]) fn()
    },
  }
}

test('hidden during GET pauses timeout and retries once with fresh 30s on return', async () => {
  const timers = fakeClockTimers()
  const vis = fakeVisibility(false)
  const t = new HttpTransport({ timers, visibility: vis, getTimeoutMs: 30_000 })
  const aborts: boolean[] = []
  let resolveSecond: (r: Response) => void = () => {}
  let calls = 0
  globalThis.fetch = ((_: string, init?: RequestInit) => {
    calls += 1
    const idx = calls - 1
    aborts.push(false)
    if (idx === 0) {
      return new Promise<Response>((_res, rej) => {
        init?.signal?.addEventListener('abort', () => {
          aborts[0] = true
          rej(new DOMException('aborted', 'AbortError'))
        })
      })
    }
    return new Promise<Response>((res, rej) => {
      resolveSecond = res
      init?.signal?.addEventListener('abort', () => {
        aborts[1] = true
        rej(new DOMException('aborted', 'AbortError'))
      })
    })
  }) as unknown as typeof fetch

  const pending = t.request('GET', '/state')
  timers.advance(5_000)
  vis.setHidden(true)
  timers.advance(60_000)
  assert.equal(aborts[0], false)
  vis.setHidden(false)
  await settle()
  assert.equal(aborts[0], true)
  assert.equal(calls, 2)
  timers.advance(29_000)
  assert.equal(aborts[1], false)
  resolveSecond(jsonRes(200, { ok: true }))
  assert.deepEqual(await pending, { ok: true })
  assert.equal(timers.pending(), 0)
})

test('GET resume retry also timing out rejects with RequestTimeoutError after fresh 30s', async () => {
  const timers = fakeClockTimers()
  const vis = fakeVisibility(false)
  const t = new HttpTransport({ timers, visibility: vis, getTimeoutMs: 30_000 })
  let calls = 0
  globalThis.fetch = ((_: string, init?: RequestInit) => {
    calls += 1
    return new Promise<Response>((_res, rej) => {
      init?.signal?.addEventListener('abort', () => rej(new DOMException('aborted', 'AbortError')))
    })
  }) as unknown as typeof fetch

  const pending = t.request('GET', '/bots/b1/messages?limit=200')
  timers.advance(10_000)
  vis.setHidden(true)
  timers.advance(45_000)
  vis.setHidden(false)
  await settle()
  assert.equal(calls, 2)
  timers.advance(30_000)
  const out = await outcomeAfterTick(pending)
  assert.ok(out instanceof RequestTimeoutError)
  assert.equal(calls, 2)
  assert.equal(timers.pending(), 0)
})

test('caller abort during hidden GET stays AbortError and does not retry', async () => {
  const timers = fakeClockTimers()
  const vis = fakeVisibility(false)
  const t = new HttpTransport({ timers, visibility: vis, getTimeoutMs: 30_000 })
  let calls = 0
  globalThis.fetch = ((_: string, init?: RequestInit) => {
    calls += 1
    return new Promise<Response>((_res, rej) => {
      init?.signal?.addEventListener('abort', () => rej(new DOMException('aborted', 'AbortError')))
    })
  }) as unknown as typeof fetch

  const ctl = new AbortController()
  const pending = t.request('GET', '/state', undefined, ctl.signal)
  vis.setHidden(true)
  ctl.abort()
  vis.setHidden(false)
  const out = await outcomeAfterTick(pending)
  assert.ok(out instanceof Error && out.name === 'AbortError')
  assert.equal(calls, 1)
  assert.equal(timers.pending(), 0)
})

test('POST/PUT/DELETE are never retried when page goes hidden and returns', async () => {
  for (const method of ['POST', 'PUT', 'DELETE'] as const) {
    const timers = fakeClockTimers()
    const vis = fakeVisibility(false)
    const t = new HttpTransport({ timers, visibility: vis, getTimeoutMs: 30_000 })
    let calls = 0
    let finish: (r: Response) => void = () => {}
    globalThis.fetch = (() => {
      calls += 1
      return new Promise<Response>((res) => {
        finish = res
      })
    }) as unknown as typeof fetch

    const pending = t.request(method, '/bots/b1/prompt', { text: 'hi' })
    vis.setHidden(true)
    timers.advance(60_000)
    vis.setHidden(false)
    await settle()
    assert.equal(calls, 1)
    finish(jsonRes(200, { ok: true }))
    assert.deepEqual(await pending, { ok: true })
  }
})

test('blobUrl hidden during GET retries once on return and succeeds', async () => {
  const timers = fakeClockTimers()
  const vis = fakeVisibility(false)
  const t = new HttpTransport({ timers, visibility: vis, getTimeoutMs: 30_000 })
  let calls = 0
  globalThis.fetch = ((_: string, init?: RequestInit) => {
    calls += 1
    if (calls === 1) {
      return new Promise<Response>((_res, rej) => {
        init?.signal?.addEventListener('abort', () => rej(new DOMException('aborted', 'AbortError')))
      })
    }
    return Promise.resolve({
      ok: true,
      status: 200,
      statusText: '200',
      blob: async () => new Blob(['ok']),
    } as unknown as Response)
  }) as unknown as typeof fetch
  const realCreate = URL.createObjectURL
  URL.createObjectURL = () => 'blob:resumed-ok'
  try {
    const pending = t.blobUrl('/attachments/a1')
    vis.setHidden(true)
    timers.advance(60_000)
    vis.setHidden(false)
    assert.equal(await pending, 'blob:resumed-ok')
    assert.equal(calls, 2)
    assert.equal(timers.pending(), 0)
  } finally {
    URL.createObjectURL = realCreate
  }
})
