import { execFileSync } from 'node:child_process'

export async function abPage(url) {
  const session = process.env.AGENT_BROWSER_SESSION || process.env.AM_AGENT_NAME
  if (!session) {
    throw new Error('set AGENT_BROWSER_SESSION (or run as an AG Man bot, which has AM_AGENT_NAME): this script drives your agent-browser session and never starts a browser of its own')
  }
  const ab = (...args) => execFileSync('agent-browser', ['--session', session, ...args], { encoding: 'utf8' }).trim()
  ab('open', url)
  const root = ab('get', 'cdp-url').split('\n').pop()
  const pages = await (await fetch(`http://${new URL(root).host}/json/list`)).json()
  const page = pages.find((t) => t.type === 'page' && t.url.startsWith(url))
  if (!page) throw new Error(`agent-browser session ${session} has no page at ${url}`)
  const ws = new WebSocket(page.webSocketDebuggerUrl)
  let id = 0
  const pending = new Map()
  ws.onmessage = (e) => {
    const m = JSON.parse(e.data)
    if (!m.id || !pending.has(m.id)) return
    const p = pending.get(m.id)
    pending.delete(m.id)
    if (m.error) p.reject(new Error(JSON.stringify(m.error)))
    else p.resolve(m.result)
  }
  await new Promise((resolve, reject) => {
    ws.onopen = resolve
    ws.onerror = () => reject(new Error(`cannot reach the CDP endpoint of agent-browser session ${session}`))
  })
  const send = (method, params = {}) => {
    const i = ++id
    ws.send(JSON.stringify({ id: i, method, params }))
    return new Promise((resolve, reject) => pending.set(i, { resolve, reject }))
  }
  const close = () => {
    ws.close()
    ab('close')
  }
  return { send, close }
}
