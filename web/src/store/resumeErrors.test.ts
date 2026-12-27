import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { reset, routeDaemon } from './storeEnv.harness.ts'
import { RequestTimeoutError } from '../api/transport.ts'

const { useStore, reloadLoadedConversations } = await import('./store.ts')

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status })
const emptyPage = () => json({ messages: [], turns: [], has_more: false })

function captureWarns<T>(fn: () => Promise<T>): Promise<{ result: T; warns: string[] }> {
  const orig = console.warn
  const warns: string[] = []
  console.warn = (...args: unknown[]) => {
    warns.push(args.map(String).join(' '))
  }
  return fn()
    .then((result) => ({ result, warns }))
    .finally(() => {
      console.warn = orig
    })
}

test('three loaded bots timing out on background reload produce no red boxes, set messagesStale (not stateStale), and clear per bot on success', async () => {
  reset()
  useStore.setState({
    ready: true,
    loadedBots: { b1: true, b2: true, b3: true },
    messages: { b1: [], b2: [], b3: [] },
    selectedBotId: 'b2',
    notices: [],
    stateStale: false,
    messagesStale: {},
  })
  routeDaemon((r) => {
    if (r.path.includes('/messages')) throw new RequestTimeoutError('GET', r.path, 30_000)
    return json({})
  })

  const { warns } = await captureWarns(() => reloadLoadedConversations(useStore.getState))
  assert.equal(useStore.getState().notices.filter((n) => n.kind === 'error').length, 0)
  assert.equal(useStore.getState().stateStale, false)
  assert.deepEqual(useStore.getState().messagesStale, { b1: true, b2: true, b3: true })
  assert.equal(warns.length, 3)

  const order: string[] = []
  const liveBots = ['b1', 'b2', 'b3'].map((id) => ({ id, name: id, project_id: 'p1', kind: 'claude', identity: null, parent_bot_id: null, managed_by: 'user' }))
  routeDaemon((r) => {
    if (r.path.endsWith('/state')) return json({ projects: [{ id: 'p1', label: 'p1', path: '/p1', host: 'local', bots: liveBots }], bots: liveBots, runs: [], turns: [], daemon_seq: 1 })
    const m = /\/bots\/([^/]+)\/messages/.exec(r.path)
    if (m) {
      order.push(m[1])
      return emptyPage()
    }
    return json({})
  })
  await useStore.getState().refreshState()
  assert.equal(useStore.getState().stateStale, false)
  assert.deepEqual(useStore.getState().messagesStale, { b1: true, b2: true, b3: true })

  await useStore.getState().retryStaleMessages()
  assert.equal(order[0], 'b2')
  assert.deepEqual(useStore.getState().messagesStale, {})
})

test('messages succeeding while stateStale is true keeps stateStale true', async () => {
  reset()
  useStore.setState({
    ready: true,
    loadedBots: { b1: true },
    messages: { b1: [] },
    stateStale: true,
    messagesStale: { b1: true },
  })
  routeDaemon((r) => (r.path.includes('/messages') ? emptyPage() : json({})))

  await useStore.getState().loadMessages('b1')
  assert.deepEqual(useStore.getState().messagesStale, {})
  assert.equal(useStore.getState().stateStale, true)
})

test('retryStaleMessages does not start a second loadMessages while a slow load is still under way', async () => {
  reset()
  useStore.setState({
    ready: true,
    loadedBots: { b1: true },
    messages: { b1: [] },
    messagesStale: { b1: true },
  })
  let calls = 0
  let finishSlow: (r: Response) => void = () => {}
  routeDaemon((r) => {
    if (r.path.includes('/bots/b1/messages')) {
      calls += 1
      return new Promise<Response>((resolve) => {
        finishSlow = resolve
      })
    }
    return json({})
  })

  const slow = useStore.getState().loadMessages('b1')
  await useStore.getState().retryStaleMessages()
  assert.equal(calls, 1)
  finishSlow(json({ messages: [{ id: 'm1', bot_id: 'b1', role: 'assistant', content: 'arrived', ts: 1 }], turns: [], has_more: false }))
  await slow
  assert.equal(useStore.getState().messages.b1?.length, 1)
  assert.deepEqual(useStore.getState().messagesStale, {})
})

test('abort error without content sets messageLoadFailed so retry button is shown', async () => {
  reset()
  useStore.setState({ ready: true, loadedBots: {}, messageLoadFailed: {}, notices: [] })
  routeDaemon(() => {
    throw new DOMException('aborted', 'AbortError')
  })

  await captureWarns(() => useStore.getState().loadMessages('b1'))
  assert.equal(useStore.getState().messageLoadFailed.b1, true)
  assert.equal(useStore.getState().notices.filter((n) => n.kind === 'error').length, 0)
})

test('background refreshState network timeout when ready sets stateStale with no red box', async () => {
  reset()
  useStore.setState({ ready: true, notices: [], stateStale: false })
  routeDaemon(() => {
    throw new RequestTimeoutError('GET', '/state', 30_000)
  })

  const { warns } = await captureWarns(() => useStore.getState().refreshState())
  assert.equal(useStore.getState().stateStale, true)
  assert.equal(useStore.getState().notices.filter((n) => n.kind === 'error').length, 0)
  assert.ok(warns.some((w) => w.includes('GET /state')))
})

test('no content yet: timeout sets messageLoadFailed without a red box on top', async () => {
  reset()
  useStore.setState({ ready: true, loadedBots: {}, messageLoadFailed: {}, notices: [], stateStale: false })
  routeDaemon(() => {
    throw new RequestTimeoutError('GET', '/bots/b1/messages?limit=200', 30_000)
  })

  await captureWarns(() => useStore.getState().loadMessages('b1'))
  assert.equal(useStore.getState().messageLoadFailed.b1, true)
  assert.equal(useStore.getState().notices.filter((n) => n.kind === 'error').length, 0)
})

test('500 from server on three bots shows one red box without raw method, path or bot id', async () => {
  reset()
  useStore.setState({
    ready: true,
    loadedBots: { b1: true, b2: true, b3: true },
    messages: { b1: [], b2: [], b3: [] },
    selectedBotId: 'b1',
    notices: [],
  })
  routeDaemon((r) => (r.path.includes('/messages') ? json({}, 500) : json({})))

  await captureWarns(() => reloadLoadedConversations(useStore.getState))
  const errors = useStore.getState().notices.filter((n) => n.kind === 'error')
  assert.equal(errors.length, 1)
  assert.doesNotMatch(errors[0].text, /GET |\/bots\/|b1|b2|b3/)
})

test('500 from server on refreshState still shows one red box without raw path', async () => {
  reset()
  useStore.setState({ ready: true, notices: [], stateStale: false })
  routeDaemon(() => json({}, 500))

  await captureWarns(() => useStore.getState().refreshState())
  const errors = useStore.getState().notices.filter((n) => n.kind === 'error')
  assert.equal(errors.length, 1)
  assert.doesNotMatch(errors[0].text, /GET |\/state/)
})

test('user action failing (startBot) keeps its own error box', async () => {
  reset()
  useStore.setState({
    ready: true,
    bots: [{ id: 'b1', name: 'alpha', project_id: 'p1', kind: 'claude', identity: null, parent_bot_id: null, managed_by: 'user' }] as never,
    notices: [],
  })
  routeDaemon(() => json({ error: 'boom' }, 500))

  await useStore.getState().startBot('b1')
  const errors = useStore.getState().notices.filter((n) => n.kind === 'error')
  assert.equal(errors.length, 1)
})

test('icon-tip hover tooltip is suppressed on coarse pointers', () => {
  const css = readFileSync(new URL('../styles.css', import.meta.url), 'utf8')
  assert.match(css, /@media \(hover: hover\) and \(pointer: fine\)\s*\{\s*\.icon-tip\[data-tip\]:hover::after/)
  assert.match(css, /@media \(pointer: coarse\)\s*\{\s*\.icon-tip\[data-tip\]:hover::after\s*\{\s*opacity:\s*0;/)
})
