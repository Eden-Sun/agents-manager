import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { mount, act, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { rawTransport } from '../api'
import {
  clearApiBotEntriesForTest,
  getApiBotCache,
  refreshApiBotUsage,
  useApiBotCache,
  useApiBotCacheSub,
} from './useApiTurnCosts'

before(setupDom)
afterEach(async () => {
  clearApiBotEntriesForTest()
  await unmountAll()
})
after(teardownDom)

test('useApiBotCacheSub：多顆 bot 共用一份輪詢，同 bot 複數訂閱只打一次 API', async () => {
  const calls: string[] = []
  const orig = rawTransport.request.bind(rawTransport)
  rawTransport.request = (async (method: string, path: string, body?: unknown) => {
    if (path.includes('/api-usage')) {
      calls.push(path)
      return {
        attempts: { total: 1, recorded: 1, reserved: 0, unknown: 0, failed: 0 },
        cost_microusd: { recorded: 100, reserved: 0, unknown: 0 },
        tokens: { input: 10, output: 10, cache_read: 0, cache_creation: 0 },
        cache_hit_rate: null,
        turns: [],
        context: { tokens: 10, compact_at: null },
        cache: { last_request_at: '2026-11-15T04:00:00Z', ttl_secs: 300, expires_at: '2026-11-15T04:05:00Z', working: false },
        last: null,
      }
    }
    return orig(method as any, path, body)
  }) as typeof rawTransport.request

  function Consumer({ botIds }: { botIds: string[] }) {
    useApiBotCacheSub(botIds)
    return <div data-testid="consumer" />
  }

  function SingleConsumer({ botId }: { botId: string }) {
    const cache = useApiBotCache(botId)
    return <div data-testid="single">{cache?.ttl_secs ?? 0}</div>
  }

  try {
    await mount(
      <>
        <Consumer botIds={['bot-a', 'bot-b']} />
        <SingleConsumer botId="bot-a" />
      </>,
    )

    await act(async () => {
      await new Promise((r) => setTimeout(r, 50))
    })

    assert.equal(calls.filter((c) => c.includes('bot-a')).length, 1)
    assert.equal(calls.filter((c) => c.includes('bot-b')).length, 1)

    const cachedA = getApiBotCache('bot-a')
    assert.equal(cachedA?.ttl_secs, 300)
    assert.equal(cachedA?.expires_at, '2026-11-15T04:05:00Z')

    await act(async () => {
      refreshApiBotUsage('bot-a')
      await new Promise((r) => setTimeout(r, 50))
    })
    assert.equal(calls.filter((c) => c.includes('bot-a')).length, 2)
  } finally {
    rawTransport.request = orig
  }
})

test('load 進行中再 refresh 不開第二條鏈', async () => {
  const calls: string[] = []
  const orig = rawTransport.request.bind(rawTransport)
  let release: ((v: unknown) => void) | null = null
  rawTransport.request = (async (method: string, path: string) => {
    if (path.includes('/api-usage')) {
      calls.push(path)
      return await new Promise((resolve) => {
        release = resolve
      })
    }
    return orig(method as never, path as never)
  }) as typeof rawTransport.request

  const usage = {
    attempts: { total: 0, recorded: 0, reserved: 0, unknown: 0, failed: 0 },
    cost_microusd: { recorded: 0, reserved: 0, unknown: 0 },
    tokens: { input: 0, output: 0, cache_read: 0, cache_creation: 0 },
    cache_hit_rate: null,
    turns: [],
    context: { tokens: 0, compact_at: null },
    cache: null,
    last: null,
  }

  function Consumer({ botIds }: { botIds: string[] }) {
    useApiBotCacheSub(botIds)
    return <div data-testid="consumer" />
  }

  try {
    await mount(<Consumer botIds={['bot-a']} />)
    await act(async () => {
      await new Promise((r) => setTimeout(r, 30))
    })
    assert.equal(calls.length, 1)

    await act(async () => {
      refreshApiBotUsage('bot-a')
      refreshApiBotUsage('bot-a')
      await new Promise((r) => setTimeout(r, 30))
    })
    assert.equal(calls.length, 1, '進行中的 load 不應被 refresh 開出第二條鏈')

    await act(async () => {
      release?.(usage)
      await new Promise((r) => setTimeout(r, 30))
    })
    assert.equal(calls.length, 1)
  } finally {
    rawTransport.request = orig
  }
})
