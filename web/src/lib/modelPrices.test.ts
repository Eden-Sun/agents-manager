import test from 'node:test'
import assert from 'node:assert/strict'
import { compareModelPrices, formatModelPrice, modelPrice, sortByPrice } from './modelPrices.ts'

test('modelPrice: claude aliases and full ids', () => {
  assert.deepEqual(modelPrice('haiku'), { in: 0.1, out: 0.5 })
  assert.deepEqual(modelPrice('Sonnet'), { in: 2, out: 10 })
  assert.deepEqual(modelPrice('opus'), { in: 4, out: 20 })
  assert.deepEqual(modelPrice('fable'), { in: 8, out: 40 })
  assert.deepEqual(modelPrice('claude-opus-5-5'), { in: 4, out: 20 })
  assert.deepEqual(modelPrice('claude-fable-5-2'), { in: 8, out: 40 })
  assert.deepEqual(modelPrice('claude-sonnet-5-5-high'), { in: 2, out: 10 })
})

test('modelPrice: agy ids with effort suffix, helium and orchestrator', () => {
  assert.deepEqual(modelPrice('gemini-3.8-flash-medium'), { in: 0.75, out: 3.75 })
  assert.deepEqual(modelPrice('gemini-4-hydrogen-xhigh'), { in: 1.5, out: 7.5 })
  assert.deepEqual(modelPrice('gemini-helium-low'), { in: 1.5, out: 7.5 })
  assert.deepEqual(modelPrice('GEMINI-4-NEON-HIGH'), { in: 3, out: 15 })
  assert.deepEqual(modelPrice('gemini-4-carbon-medium'), { in: 4, out: 20 })
  assert.deepEqual(modelPrice('gemini-4-argon'), { in: 4, out: 20 })
  assert.equal(modelPrice('gemini-pro-orchestrator-neon'), null)
  assert.equal(modelPrice('gemini-pro-orchestrator-g1-pro'), null)
})

test('modelPrice: codex families incl. gpt-6.x; unmatched ids have no price', () => {
  assert.deepEqual(modelPrice('gpt-6-luna'), { in: 0.1, out: 0.5 })
  assert.deepEqual(modelPrice('gpt-6.2-sol'), { in: 2, out: 10 })
  assert.deepEqual(modelPrice('gpt-6.2-astra'), { in: 8, out: 40 })
  assert.deepEqual(modelPrice('gpt-6.3-astra'), { in: 8, out: 40 })
  assert.deepEqual(modelPrice('gpt-6.1-terra'), { in: 1, out: 5 })
  for (const id of ['grok-4.7', 'muse-ember-1.1-api', 'muse-wonder-1.0', 'gemini-4-custom-high', 'unknown', '', null, 'sol', 'flash']) {
    assert.equal(modelPrice(id), null, String(id))
  }
})

test('formatModelPrice: whole dollars stay bare, cents get two digits', () => {
  assert.equal(formatModelPrice({ in: 3, out: 15 }), '$3 / $15')
  assert.equal(formatModelPrice({ in: 0.1, out: 0.5 }), '$0.10 / $0.50')
  assert.equal(formatModelPrice({ in: 1.5, out: 7.5 }), '$1.50 / $7.50')
})

test('sortByPrice: ascending by output then input, ties and unpriced keep their order', () => {
  const ids = [
    'grok-4.7',
    'gemini-4-carbon-low',
    'gemini-4-argon-low',
    'gemini-4-neon-xhigh',
    'gemini-4-neon-low',
    'gemini-pro-orchestrator-neon',
    'gemini-helium-high',
    'gemini-4-hydrogen-low',
    'gemini-3.8-flash-low',
    'gemini-3.8-flash-high',
  ]
  assert.deepEqual(sortByPrice(ids, (x) => x), [
    'gemini-3.8-flash-low',
    'gemini-3.8-flash-high',
    'gemini-helium-high',
    'gemini-4-hydrogen-low',
    'gemini-4-neon-xhigh',
    'gemini-4-neon-low',
    'gemini-4-carbon-low',
    'gemini-4-argon-low',
    'grok-4.7',
    'gemini-pro-orchestrator-neon',
  ])
  assert.deepEqual(sortByPrice(['fable', 'claude-opus-5-5', 'sonnet', 'haiku'], (x) => x), ['haiku', 'sonnet', 'claude-opus-5-5', 'fable'])
  assert.deepEqual(sortByPrice(['gpt-6-astra', 'gpt-6-sol', 'gpt-6-luna'], (x) => x), ['gpt-6-luna', 'gpt-6-sol', 'gpt-6-astra'])
  assert.ok(compareModelPrices('gemini-4-hydrogen-low', 'gemini-helium-low') === 0)
})
