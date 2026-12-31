import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

const css = readFileSync(new URL('./meeting.css', import.meta.url), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '')

test('the meeting list sheet starts at 8px below the visual viewport top (--vvt), so iOS offsetTop>0 keeps the header and close button visible', () => {
  const start = css.indexOf('.meeting-float .upcoming-meetings.is-pop.is-sheet {')
  assert.ok(start >= 0, 'meeting.css must have the is-sheet rule')
  const body = css.slice(start, css.indexOf('}', start))
  assert.match(body, /inset:\s*calc\(8px \+ var\(--vvt, 0px\)\) 8px auto;/)
  assert.match(body, /max-height:\s*calc\(var\(--vvh, 100dvh\) - 16px\);/)
})
