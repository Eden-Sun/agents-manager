import test from 'node:test'
import assert from 'node:assert/strict'
import { isChunkLoadError } from './chunkLoadError.ts'

test('各瀏覽器的動態載入失敗都認得', () => {
  for (const message of [
    'Failed to fetch dynamically imported module: http://h/assets/SafeMarkdownContent-OLD.js',
    'Importing a module script failed.',
    'error loading dynamically imported module: http://h/assets/x.js',
    'Unable to preload CSS for /assets/x.css',
    'Loading chunk 12 failed.',
    "'text/html' is not a valid JavaScript MIME type.",
  ]) assert.equal(isChunkLoadError(new TypeError(message)), true, message)
  assert.equal(isChunkLoadError(Object.assign(new Error('x'), { name: 'ChunkLoadError' })), true)
})

test('一般錯誤不誤判', () => {
  for (const e of [new RangeError('Maximum call stack size exceeded'), new TypeError('Failed to fetch'), new Error('renderer failed'), null, undefined, 'Failed', {}]) {
    assert.equal(isChunkLoadError(e), false, String(e))
  }
})
