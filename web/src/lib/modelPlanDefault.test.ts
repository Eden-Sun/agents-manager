import test from 'node:test'
import assert from 'node:assert/strict'
import type { ModelInfo } from '../api/types.ts'
import { blockedDefaultModel, createModelSubmitValue, usableDefaultModel } from './modelSeries.ts'

const model = (id: string, over: Partial<ModelInfo> = {}): ModelInfo => ({
  id,
  display_name: id,
  description: '',
  is_default: false,
  default_effort: null,
  efforts: [],
  service_tiers: [],
  ...over,
})

const blockedDefault = [
  model('muse-ember-1.1'),
  model('muse-wonder-1.0', { is_default: true, plan_blocked: 'Some Plan' }),
]

test('usableDefaultModel skips a plan-blocked default', () => {
  assert.equal(usableDefaultModel(blockedDefault)?.id, 'muse-ember-1.1')
  assert.equal(blockedDefaultModel(blockedDefault)?.id, 'muse-wonder-1.0')
})

test('createModelSubmitValue submits the shown allowed model only when the real default is blocked', () => {
  assert.equal(createModelSubmitValue(blockedDefault, null), 'muse-ember-1.1')
  assert.equal(createModelSubmitValue(blockedDefault, 'muse-ember-1.1'), 'muse-ember-1.1')
  assert.equal(createModelSubmitValue([model('muse-ember-1.1', { is_default: true })], null), null)
  assert.equal(createModelSubmitValue([model('muse-wonder-1.0', { is_default: true, plan_blocked: 'Some Plan' })], null), null)
  assert.equal(createModelSubmitValue([], null), null)
})
