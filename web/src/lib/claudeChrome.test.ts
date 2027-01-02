import test from 'node:test'
import assert from 'node:assert/strict'
import { chromeAllowed, chromeOn, withChrome } from './claudeChrome.ts'

test('the switch adds and removes only --chrome', () => {
  assert.deepEqual(withChrome(['-x', '--no-chrome'], true), ['--chrome', '-x'])
  assert.deepEqual(withChrome(['--chrome', '-x'], false), ['-x'])
  assert.equal(chromeOn(['--chrome', '-x']), true)
  assert.equal(chromeOn(['--chrome', '--no-chrome']), false)
  assert.equal(chromeOn(['--chrome', '--chrome=false']), false)
  assert.equal(chromeOn([]), false)
})

test('only a user-managed, unshared claude bot shows the switch', () => {
  const bot = { kind: 'claude', managed_by: 'user', share_profile: null } as const
  assert.equal(chromeAllowed(bot), true)
  assert.equal(chromeAllowed({ ...bot, kind: 'muse-claude' }), false)
  assert.equal(chromeAllowed({ ...bot, managed_by: 'child' }), false)
  assert.equal(chromeAllowed({ ...bot, share_profile: 'trusted' }), false)
})
