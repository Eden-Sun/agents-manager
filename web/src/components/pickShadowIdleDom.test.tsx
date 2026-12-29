import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { fakeApi, mount, settle, setupDom, teardownDom, unmountAll, type FakeRequest } from '../testing/domHarness'
import { PickShadow } from './PickShadow'

afterEach(unmountAll)
before(setupDom)
after(teardownDom)

const candidate = (bot_id: string, name: string, state: string) => ({ bot_id, name, key: 'claude', pool: 'main', state, class: 'normal', drop: '' })

function shadowWithRuleState(ruleState: string) {
  return {
    rows: [{
      id: 1, at: '2026-12-29T10:00:00Z', project_id: 'p1', target: 'bot:auto:cheap',
      actual_bot_id: 'b-idle', rule_bot_id: 'b-rule', idle_alternative_bot_id: 'b-idle',
      candidates: [candidate('b-rule', 'rule-pick', ruleState), candidate('b-idle', 'idle-one', 'idle')],
    }],
    summary: { total: 1, agree: 0, marked: 0, rule_right: 0, actual_right: 0, neither_right: 0 },
  }
}

async function alternativeText(payload: unknown): Promise<string> {
  fakeApi((req: FakeRequest) => (req.path.endsWith('/executor-rules/shadow') ? payload : undefined))
  await mount(<PickShadow />)
  await settle(0)
  const alt = document.querySelector<HTMLElement>('[data-testid="pick-idle-alt"]')
  assert.ok(alt, 'the idle alternative is shown')
  return alt.textContent ?? ''
}

test('the idle alternative names the idle member whether the rule choice was busy or stopped', async () => {
  for (const ruleState of ['busy', 'stopped']) {
    const text = await alternativeText(shadowWithRuleState(ruleState))
    assert.match(text, /不閒置|not idle/, ruleState)
    assert.match(text, /idle-one/, ruleState)
    assert.doesNotMatch(text, /rule-pick/, ruleState)
    await unmountAll()
  }
})

test('a shadow row shows the order it was ranked with, and an old row shows none', async () => {
  const withOrder = shadowWithRuleState('busy')
  withOrder.rows[0] = { ...withOrder.rows[0], order: ['queue', 'use'] } as never
  fakeApi((req: FakeRequest) => (req.path.endsWith('/executor-rules/shadow') ? withOrder : undefined))
  await mount(<PickShadow />)
  await settle(0)
  const used = document.querySelector<HTMLElement>('.pick-order-used')
  assert.ok(used, 'the order used is shown')
  assert.match(used.textContent ?? '', /queue › use/)
  await unmountAll()
  fakeApi((req: FakeRequest) => (req.path.endsWith('/executor-rules/shadow') ? shadowWithRuleState('busy') : undefined))
  await mount(<PickShadow />)
  await settle(0)
  assert.equal(document.querySelector('.pick-order-used'), null)
})
