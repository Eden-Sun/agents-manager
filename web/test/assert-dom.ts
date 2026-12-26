import assert, { AssertionError } from 'node:assert'
import strict from 'node:assert/strict'
import { isDeepStrictEqual } from 'node:util'
import { mock } from 'bun:test'

type DomNode = { nodeType: number; nodeName: string; id?: unknown; getAttribute?: (name: string) => string | null; textContent?: string | null }
type Assertion = (...args: unknown[]) => void

const isNode = (v: unknown): v is DomNode =>
  typeof v === 'object' && v !== null && typeof (v as DomNode).nodeType === 'number' && typeof (v as DomNode).nodeName === 'string'

const nodesOf = (v: unknown): unknown[] | null => {
  if (typeof v !== 'object' || v === null) return null
  const list = Array.isArray(v) ? v : typeof (v as { item?: unknown }).item === 'function' ? Array.from(v as ArrayLike<unknown>) : null
  return list?.some(isNode) ? list : null
}

const isDom = (v: unknown) => isNode(v) || nodesOf(v) !== null

const cut = (s: string) => (s.length > 80 ? `${s.slice(0, 80)}…` : s)

const describeNode = (n: DomNode) => {
  const id = n.getAttribute?.('id')
  const cls = n.getAttribute?.('class')
  const text = (n.textContent ?? '').trim()
  return `<${cut(n.nodeName.toLowerCase())}${id ? ` id="${cut(id)}"` : ''}${cls ? ` class="${cut(cls)}"` : ''}>${text ? ` ${JSON.stringify(cut(text))}` : ''}`
}

const describe = (v: unknown): string => {
  if (isNode(v)) return describeNode(v)
  const list = nodesOf(v)
  if (list) return `[${list.length}: ${list.slice(0, 3).map(describe).join(', ')}${list.length > 3 ? ', …' : ''}]`
  if (typeof v === 'string') return JSON.stringify(cut(v))
  if (typeof v === 'object' && v !== null) return Array.isArray(v) ? `Array(${v.length})` : 'Object'
  return cut(String(v))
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
    if (args.length < 2 || (!isDom(actual) && !isDom(expected))) return original(...args)
    if (passes[name](actual, expected, strictMode)) return
    if (message instanceof Error) throw message
    const summary = `actual ${describe(actual)}, expected ${describe(expected)}`
    throw new AssertionError({
      message: message === undefined ? `${name}: ${summary}` : `${String(message)} (${name}: ${summary})`,
      actual: describe(actual),
      expected: describe(expected),
      operator: name,
      stackStartFn: guarded,
    })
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
