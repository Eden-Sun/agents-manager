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

test('three loaded bots timing out on background reload produce no red boxes, set stateStale, and clear on first success', async () => {
  reset()
  useStore.setState({
    ready: true,
    loadedBots: { b1: true, b2: true, b3: true },
    messages: { b1: [], b2: [], b3: [] },
    selectedBotId: 'b1',
    notices: [],
    stateStale: false,
  })
  routeDaemon((r) => {
    if (r.path.includes('/messages')) throw new RequestTimeoutError('GET', r.path, 30_000)
    return json({})
  })

  const { warns } = await captureWarns(() => reloadLoadedConversations(useStore.getState))
  assert.equal(useStore.getState().notices.filter((n) => n.kind === 'error').length, 0)
  assert.equal(useStore.getState().stateStale, true)
  assert.equal(warns.length, 3)

  routeDaemon((r) => (r.path.includes('/messages') ? emptyPage() : json({})))
  await useStore.getState().loadMessages('b1')
  assert.equal(useStore.getState().stateStale, false)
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
