import test from 'node:test'
import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'

const css = await readFile(new URL('./codexResetHint.css', import.meta.url), 'utf8')

test('Codex reset text leaves account names measurable at every width and keeps the source together', () => {
  assert.doesNotMatch(css, /container-type:|@container|\.codex-reset-dot/)
  assert.match(css, /\.codex-reset-badge\s*\{[^}]*flex:\s*none;/)
  assert.match(css, /\.codex-reset-source\s*\{[^}]*white-space:\s*nowrap;/)
})
