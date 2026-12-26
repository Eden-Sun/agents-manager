import assert from 'node:assert/strict'
import { deepStrictEqual, equal } from 'node:assert/strict'
import { after, before, test } from 'node:test'
import { mount, setupDom, teardownDom } from './domHarness'

before(setupDom)
after(teardownDom)

function failureOf(run: () => void): { message: string; actual: unknown; expected: unknown } {
  const started = performance.now()
  try {
    run()
  } catch (error) {
    const elapsed = performance.now() - started
    const { message, actual, expected } = error as assert.AssertionError
    assert.ok(elapsed < 1000, `took ${Math.round(elapsed)}ms`)
    assert.ok(message.length < 400, `message is ${message.length} characters`)
    return { message, actual, expected }
  }
  return assert.fail('the assertion passed')
}

test('a failing assert on a mounted React node throws quickly with a short description', async () => {
  const host = await mount(
    <ul>
      <li className="x" id="first">{'long '.repeat(40)}</li>
      <li className="x">two</li>
    </ul>,
  )
  const first = host.querySelector('.x')
  const all = host.querySelectorAll('.x')
  const short = `<li id="first" class="x"> "${'long '.repeat(16)}…"`

  const one = failureOf(() => assert.equal(first, null))
  assert.equal(one.message, `equal: actual ${short}, expected null`)
  assert.equal(one.actual, short)
  assert.equal(one.expected, 'null')

  assert.equal(failureOf(() => equal(null, first, 'gone')).message, `gone (equal: actual null, expected ${short})`)
  for (const run of [
    () => assert.strictEqual(first, undefined),
    () => assert.notEqual(first, first),
    () => assert.notStrictEqual(first, first),
    () => assert.deepEqual(all, []),
    () => assert.deepStrictEqual([first], [null]),
  ]) failureOf(run)

  assert.equal(
    failureOf(() => deepStrictEqual({ row: first, n: 1 }, null)).message,
    `deepStrictEqual: actual { row: ${short}, n: 1 }, expected null`,
  )
  assert.equal(failureOf(() => assert.strictEqual(first, null)).message, `strictEqual: actual ${short}, expected null`)
  failureOf(() => assert.deepEqual({ rows: [{ el: first }] }, { rows: [] }))
  failureOf(() => assert.equal({ current: first }, null))

  assert.equal(first, first)
  assert.deepEqual({ current: first }, { current: first })
  assert.notEqual(first, null)
  assert.deepEqual([first], [host.querySelector('.x')])
})

test('messages for values that are not DOM nodes are unchanged', () => {
  assert.throws(() => assert.equal(1, 2), { message: /Expected values to be strictly equal/, actual: 1, expected: 2 })
})
