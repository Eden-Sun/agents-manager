import test from 'node:test'
import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'

const css = await readFile(new URL('./composerPhoneCard.css', import.meta.url), 'utf8')

const overrideSelector =
  ":root:not([data-kb-open='1']) body:not(:has(.sidebar.open)):not(:has(.modal-backdrop)) .app:has(> .shelf.has-items):not(:has(.chat > .blocked)) .chat-dock > .bot-composer"

function occurrences(needle: string): number[] {
  const at: number[] = []
  let i = css.indexOf(needle)
  while (i >= 0) {
    at.push(i)
    i = css.indexOf(needle, i + needle.length)
  }
  return at
}

function bodyAt(i: number): string {
  return css.slice(i, css.indexOf('}', i))
}

test('shelf displayed below the composer: plain bottom padding, safe area only from the shelf', () => {
  const overrides = occurrences(overrideSelector)
  assert.equal(overrides.length, 2, 'portrait block and landscape block each carry the override')
  assert.match(bodyAt(overrides[0]), /padding-bottom:\s*6px;/)
  assert.match(bodyAt(overrides[1]), /padding-bottom:\s*4px;/)
})

test('the overrides stay scoped to the states where the shelf is actually displayed', () => {
  assert.match(overrideSelector, /:root:not\(\[data-kb-open='1'\]\)/, 'keyboard open hides the shelf')
  assert.match(overrideSelector, /body:not\(:has\(\.sidebar\.open\)\)/, 'sidebar open hides the shelf')
  assert.match(overrideSelector, /:not\(:has\(\.modal-backdrop\)\)/, 'a modal hides the shelf')
  assert.match(overrideSelector, /:not\(:has\(\.chat > \.blocked\)\)/, 'the blocked screen hides the shelf')
  assert.match(overrideSelector, /\.app:has\(> \.shelf\.has-items\)/, 'an empty shelf is display:none on phones')
})

test('each override comes after the safe-area padding it replaces', () => {
  const overrides = occurrences(overrideSelector)
  const base6 = css.indexOf('padding: 6px 8px max(6px, env(safe-area-inset-bottom))')
  const base4 = css.indexOf('padding: 4px 8px max(4px, env(safe-area-inset-bottom))')
  assert.ok(base6 >= 0 && base4 >= 0, 'base rules keep the safe-area padding for the no-shelf case')
  assert.ok(overrides[0] > base6, 'portrait override after the 6px base rule')
  assert.ok(overrides[1] > base4, 'landscape override after the 4px base rule')
})
