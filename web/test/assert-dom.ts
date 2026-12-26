import assert, { AssertionError } from 'node:assert'
import strict from 'node:assert/strict'
import { isDeepStrictEqual } from 'node:util'
import { mock } from 'bun:test'

type DomNode = { nodeType: number; nodeName: string; id?: unknown; getAttribute?: (name: string) => string | null; textContent?: string | null }
type Assertion = (...args: unknown[]) => void

const isNode = (v: unknown): v is DomNode =>
  typeof v === 'object' && v !== null && typeof (v as DomNode).nodeType === 'number' && typeof (v as DomNode).nodeName === 'string'

const MAX_DEPTH = 4

const listOf = (v: unknown): unknown[] | null => {
  if (Array.isArray(v)) return v
  return typeof v === 'object' && v !== null && typeof (v as { item?: unknown }).item === 'function' ? Array.from(v as ArrayLike<unknown>) : null
}

const entriesOf = (v: unknown): [string, unknown][] | null => {
  if (typeof v !== 'object' || v === null) return null
  const proto: unknown = Object.getPrototypeOf(v)
  return proto === Object.prototype || proto === null ? Object.entries(v) : null
}

const holdsNode = (v: unknown, depth = 0): boolean => {
  if (isNode(v)) return true
  if (depth >= MAX_DEPTH) return false
  const children = listOf(v) ?? entriesOf(v)?.map(([, child]) => child)
  return children?.some((child) => holdsNode(child, depth + 1)) ?? false
}

const cut = (s: string) => (s.length > 80 ? `${s.slice(0, 80)}…` : s)

const describeNode = (n: DomNode) => {
  const id = n.getAttribute?.('id')
  const cls = n.getAttribute?.('class')
  const text = (n.textContent ?? '').trim()
  return `<${cut(n.nodeName.toLowerCase())}${id ? ` id="${cut(id)}"` : ''}${cls ? ` class="${cut(cls)}"` : ''}>${text ? ` ${JSON.stringify(cut(text))}` : ''}`
}

const describe = (v: unknown, depth = 0): string => {
  if (isNode(v)) return describeNode(v)
  if (typeof v === 'string') return JSON.stringify(cut(v))
  if (typeof v !== 'object' || v === null) return cut(String(v))
  const list = listOf(v)
  if (list) {
    if (depth >= MAX_DEPTH) return `Array(${list.length})`
    return `[${list.length}: ${list.slice(0, 3).map((x) => describe(x, depth + 1)).join(', ')}${list.length > 3 ? ', …' : ''}]`
  }
  const entries = depth < MAX_DEPTH ? entriesOf(v) : null
  if (!entries) return 'Object'
  const shown = entries.slice(0, 3).map(([key, x]) => `${cut(key)}: ${describe(x, depth + 1)}`)
  return `{ ${shown.join(', ')}${entries.length > 3 ? ', …' : ''} }`
}

const passes: Record<string, (a: unknown, b: unknown, strictMode: boolean) => boolean> = {
  equal: (a, b, s) => (s ? Object.is(a, b) : a == b),
  strictEqual: (a, b) => Object.is(a, b),
  notEqual: (a, b, s) => (s ? !Object.is(a, b) : a != b),
  notStrictEqual: (a, b) => !Object.is(a, b),
  deepEqual: (a, b, s) => (s ? isDeepStrictEqual(a, b) : Bun.deepEquals(a, b)),
  deepStrictEqual: (a, b) => isDeepStrictEqual(a, b),
}

const guard = (name: string, original: Assertion, strictMode: boolean): Assertion => {
  const guarded: Assertion = (...args) => {
    const [actual, expected, message] = args
    const same = Object.is(actual, expected) && !name.startsWith('not')
    if (args.length < 2 || same || (!holdsNode(actual) && !holdsNode(expected))) return original(...args)
    if (passes[name](actual, expected, strictMode)) return
    if (message instanceof Error) throw message
    const summary = `actual ${describe(actual)}, expected ${describe(expected)}`
    const text = message === undefined ? `${name}: ${summary}` : `${String(message)} (${name}: ${summary})`
    const error = new AssertionError({
      message: text,
      actual: describe(actual),
      expected: describe(expected),
      operator: name,
      stackStartFn: guarded,
    })
    error.message = text
    throw error
  }
  return guarded
}

for (const [target, strictMode] of [[assert, false], [strict, true]] as const) {
  const t = target as unknown as Record<string, Assertion>
  for (const name of Object.keys(passes)) t[name] = guard(name, t[name], strictMode)
}

for (const [specifier, target] of [['node:assert', assert], ['node:assert/strict', strict]] as const) {
  mock.module(specifier, () => ({ ...target, default: target }))
}
