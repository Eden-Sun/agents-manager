import assert from 'node:assert/strict'
import test from 'node:test'
import { agyKickstartPrefsFrame, identityPrefsFrame, kindPrefsFrame, withKey } from './prefsFrames'
import { identityPrefKey, kindPrefKey } from '../api'

test('withKey：加入不重複、已在清單回同一個陣列、移除只拿掉那一個', () => {
  const list = ['a']
  assert.equal(withKey(list, 'a', true), list)
  assert.deepEqual(withKey(list, 'b', true), ['a', 'b'])
  assert.deepEqual(withKey(['a', 'b'], 'a', false), ['b'])
})

test('kind_prefs_changed：disabled 決定加入或移除，不是物件就不動', () => {
  const key = kindPrefKey('local', 'codex')
  assert.deepEqual(kindPrefsFrame({ host: 'local', kind: 'codex', disabled: true })?.([]), [key])
  assert.deepEqual(kindPrefsFrame({ host: 'local', kind: 'codex', disabled: false })?.([key, 'x']), ['x'])
  assert.deepEqual(kindPrefsFrame({ host: 'local', kind: 'codex' })?.([key]), [])
  assert.equal(kindPrefsFrame(null), null)
})

test('agy_kickstart_prefs_changed：清單記的是關掉的，enabled 缺省視為開', () => {
  const key = identityPrefKey('m4p', 'agy', 'ag1')
  assert.deepEqual(agyKickstartPrefsFrame({ host: 'm4p', identity: 'ag1', enabled: false })?.([]), [key])
  assert.deepEqual(agyKickstartPrefsFrame({ host: 'm4p', identity: 'ag1', enabled: true })?.([key]), [])
  assert.deepEqual(agyKickstartPrefsFrame({ host: 'm4p', identity: 'ag1' })?.([key]), [])
  assert.equal(agyKickstartPrefsFrame('x'), null)
})

test('identity_prefs_changed：以 host＋kind＋identity 為鍵', () => {
  const key = identityPrefKey('local', 'claude', 'cc1')
  assert.deepEqual(identityPrefsFrame({ host: 'local', kind: 'claude', identity: 'cc1', disabled: true })?.(['y']), ['y', key])
  assert.deepEqual(identityPrefsFrame({ host: 'local', kind: 'claude', identity: 'cc1', disabled: false })?.(['y', key]), ['y'])
  assert.equal(identityPrefsFrame(undefined), null)
})
