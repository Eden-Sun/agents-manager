import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import type { Message } from '../api/types'
import { Bubble } from './ChatPanel'
import { isBotReport, reportTurnIds } from '../lib/botReport'
import { CHILD_ALERT_MARK, RESULT_NOTICE_MARK } from '../lib/childNotice'

before(setupDom)
afterEach(async () => {
  await unmountAll()
})
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const LONG = '【回報 lead】工作 D4 完成：三項都修了\n\n## 細節\n\n- **第一項**：改了 a\n- 第二項：改了 b'

const reply = (over: Partial<Message> = {}): Message =>
  ({
    id: 'a1',
    conversation_id: 'c1',
    turn_id: 't1',
    bot_id: 'bot-1',
    role: 'assistant',
    content: LONG,
    source: 'hook',
    incomplete: false,
    group_id: null,
    attachments: [],
    relay_from: null,
    terminal_snapshot: null,
    created_at: '2026-12-23T01:54:00Z',
    rewound_at: null,
    sent_via: null,
    seq: 2,
    ...over,
  }) as Message

const setup = () =>
  useStore.setState({
    bots: [{ id: 'bot-1', name: 'agent', project_id: 'p1', kind: 'claude', identity: null, model: null, status: 'idle' }] as never,
  })

const toggle = (el: HTMLElement) => el.querySelector<HTMLButtonElement>('.relay-fold')

test('a report to another bot shows one plain line with the same disclosure as a relayed prompt', async () => {
  setup()
  const el = await mount(<Bubble msg={reply()} report />)
  const bubble = el.querySelector<HTMLElement>('.bubble')!
  assert.equal(bubble.querySelector('.report-fold')?.textContent, '【回報 lead】工作 D4 完成：三項都修了')
  assert.equal(bubble.querySelector('h2'), null)
  assert.equal(bubble.classList.contains('folded'), false)
  const btn = toggle(el)!
  assert.equal(btn.getAttribute('aria-expanded'), 'false')
  assert.match(btn.textContent ?? '', /展開全文/)
  assert.match(btn.textContent ?? '', new RegExp(`${[...LONG].length} 字`))
  assert.ok(btn.closest('.bubble .msg-footer-start'))
  assert.equal(btn.closest('.msg-footer-end'), null)
  assert.ok(bubble.querySelector('.msg-footer-end .msg-time'))
  assert.equal(bubble.querySelector('.msg-footer .msg-action'), null)
})

test('expanding renders the full markdown, restores actions, and can be collapsed again', async () => {
  setup()
  const el = await mount(<Bubble msg={reply()} report />)
  await click(toggle(el)!)
  assert.equal(el.querySelector('.report-fold'), null)
  await until(() => el.querySelector('.bubble h2') !== null, 'markdown renders')
  assert.equal(el.querySelector('.bubble h2')?.textContent, '細節')
  assert.equal(el.querySelector('.bubble li strong')?.textContent, '第一項')
  assert.equal(toggle(el)!.getAttribute('aria-expanded'), 'true')
  assert.match(toggle(el)!.textContent ?? '', /收合/)
  assert.ok(toggle(el)!.closest('.bubble .msg-footer-start'))
  assert.equal(toggle(el)!.closest('.msg-footer-end'), null)
  assert.ok(el.querySelector('.bubble .msg-footer .msg-action'))
  await click(toggle(el)!)
  assert.ok(el.querySelector('.report-fold'))
  assert.equal(el.querySelector('.bubble .msg-footer .msg-action'), null)
})

test('an answer to the user, a short report and the expand-relays setting all stay unfolded', async () => {
  setup()
  for (const [name, node] of [
    ['answer to the user', <Bubble key="1" msg={reply()} />],
    ['short report', <Bubble key="2" msg={reply({ content: 'D4 完成' })} report />],
    ['expand setting', <Bubble key="3" msg={reply()} report expandRelay />],
  ] as const) {
    const el = await mount(node)
    assert.equal(el.querySelector('.report-fold'), null, name)
    assert.equal(toggle(el), null, name)
    await unmountAll()
  }
})

test('a report flag on a user message changes nothing', async () => {
  setup()
  const el = await mount(<Bubble msg={reply({ id: 'u1', role: 'user', source: 'web' })} report />)
  assert.equal(toggle(el), null)
  assert.equal(el.querySelector('.report-fold'), null)
})

test('tapping a folded report copies the whole report, and the disclosure does not copy', async () => {
  setup()
  const copied: string[] = []
  const real = document.execCommand
  document.execCommand = (() => {
    copied.push(document.querySelector<HTMLTextAreaElement>('body > textarea')?.value ?? '')
    return true
  }) as typeof document.execCommand
  try {
    const el = await mount(<Bubble msg={reply()} report />)
    const tap = async (target: Element) => {
      const ptr = (type: string) => new PointerEvent(type, { bubbles: true, clientX: 10, clientY: 10, pointerType: 'touch', isPrimary: true, button: 0, pointerId: 1 })
      await act(async () => {
        target.dispatchEvent(ptr('pointerdown'))
        target.dispatchEvent(ptr('pointerup'))
        target.dispatchEvent(new MouseEvent('click', { bubbles: true }))
        await new Promise((r) => setTimeout(r, 0))
      })
    }
    await tap(el.querySelector('.report-fold')!)
    assert.deepEqual(copied, [LONG])
    await tap(toggle(el)!)
    assert.deepEqual(copied, [LONG])
    assert.equal(toggle(el)!.getAttribute('aria-expanded'), 'true')
  } finally {
    document.execCommand = real
  }
})

test('the answer to a daemon notification stays whole, a dispatch report folds, the in-flight turn does not', async () => {
  setup()
  const ask = (turn: string, content: string) => reply({ id: `u-${turn}`, turn_id: turn, role: 'user', source: 'web', content, relay_from: 'bot-2', seq: 1 })
  const list = [
    ask('result', `${RESULT_NOTICE_MARK}，不是新請求] request_id=r1\n做完了`),
    reply({ id: 'a-result', turn_id: 'result' }),
    ask('alert', `${CHILD_ALERT_MARK}子 agent x 已完成一個回合。`),
    reply({ id: 'a-alert', turn_id: 'alert' }),
    ask('dispatch', '把 D4 修掉'),
    reply({ id: 'a-dispatch', turn_id: 'dispatch' }),
    ask('live', '再修 D5'),
    reply({ id: 'a-live', turn_id: 'live' }),
  ]
  const turns = reportTurnIds(list, 'live', { expertMember: true, parentId: null })
  for (const [id, folded] of [['a-result', false], ['a-alert', false], ['a-dispatch', true], ['a-live', false]] as const) {
    const msg = list.find((x) => x.id === id)!
    const el = await mount(<Bubble msg={msg} report={isBotReport(msg, turns)} />)
    assert.equal(el.querySelector('.report-fold') !== null, folded, id)
    assert.equal(toggle(el) !== null, folded, id)
    await unmountAll()
  }
})
