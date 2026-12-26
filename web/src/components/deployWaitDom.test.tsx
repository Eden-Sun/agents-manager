import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { act, click, keydown, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { rawTransport } from '../api/index'
import { toDeployWait } from '../api/deployWait'
import { resetStoreForTest, useStore } from '../store/store'
import { applyDeployWaitSnapshot, deployWaitNotice, onDeployWaitFrame, setDeployWait, useDeployWait } from '../store/deployWait'
import { DeployWaitChip } from './DeployWaitChip'

afterEach(async () => {
  await unmountAll()
  resetStoreForTest()
  setDeployWait(null)
})
before(setupDom)
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const wait = (over: Record<string, unknown> = {}) => ({
  id: 'w1',
  commit: 'abcdef1234567',
  since: new Date(Date.now() - 4.5 * 60_000).toISOString(),
  waited_secs: 240,
  blockers: [{ bot_id: 'b1', name: 'alpha', why: 'working' }],
  escalates_at: new Date(Date.now() + 26 * 60_000).toISOString(),
  user_escalated: false,
  dismissed: false,
  phase: 'waiting',
  rev: 1,
  summary: '部署 abcdef12 等換版窗口 4 分鐘了，被 alpha（working）擋住',
  ...over,
})

const btn = (label: string) => [...document.querySelectorAll('button')].find((b) => b.textContent?.trim() === label)!

test('WS：第一次通知跳一則，擋的人換了只更新，換好再跳一則', () => {
  const notice = onDeployWaitFrame({ wait: wait(), first: true })
  assert.equal(notice?.topCenter, true)
  assert.match(notice?.text ?? '', /abcdef12.*alpha.*UTC\+8.*26 分鐘後/)
  assert.equal(onDeployWaitFrame({ wait: wait({ rev: 2, blockers: [{ bot_id: 'b2', name: 'bravo', why: 'working' }] }), first: false }), null, '換人擋不洗版')
  assert.equal(useDeployWait.getState().wait?.blockers[0].name, 'bravo', '但 header 跟著更新')
  assert.deepEqual(onDeployWaitFrame({ wait: wait({ rev: 3, phase: 'done' }), first: false }), { kind: 'info', text: '已更新到 abcdef12' }, '用自己的句子，不用 daemon 的 summary')
  applyDeployWaitSnapshot(undefined)
  assert.ok(useDeployWait.getState().wait, '舊 daemon 沒這欄：不動')
  applyDeployWaitSnapshot(null)
  assert.equal(useDeployWait.getState().wait, null, 'daemon 說沒有就收掉')
})

test('部署通知使用 UTC+8 時分與剩餘分鐘，無效或已過時間不虛構倒數', () => {
  const now = Date.parse('2026-10-31T11:30:00Z')
  const w = toDeployWait(wait({ since: '2026-10-31T11:27:00Z', escalates_at: '2026-10-31T11:42:17Z' }))!
  assert.match(deployWaitNotice(w, now), /19:42（UTC\+8，13 分鐘後）/)
  assert.doesNotMatch(deployWaitNotice(w, now), /2026-10-31T/)
  assert.doesNotMatch(deployWaitNotice({ ...w, escalates_at: 'invalid' }, now), /分鐘後|UTC\+8/)
  assert.match(deployWaitNotice(w, Date.parse('2026-10-31T11:43:00Z')), /19:42（UTC\+8）起，工作中的 bot 已不再擋住更新/)
})

test('header：在等才出現；「現在換版」「先等」打對的端點；點擋住的 bot 跳過去', async () => {
  const calls: [string, string, unknown][] = []
  const orig = rawTransport.request.bind(rawTransport)
  rawTransport.request = (async (m: string, p: string, b?: unknown) => {
    calls.push([m, p, b])
    return { ...wait(), ...(p.endsWith('escalate') ? { user_escalated: true } : { dismissed: true }) }
  }) as typeof rawTransport.request
  const selected: (string | null)[] = []
  try {
    await act(async () => useStore.setState({ notify: () => {}, selectBot: (id: string | null) => void selected.push(id) } as never))
    await act(async () => setDeployWait(toDeployWait(wait({ phase: 'swapping' }))))
    await mount(<DeployWaitChip />)
    assert.equal(document.querySelector('.deploy-wait-chip'), null, '換版中不顯示')
    await act(async () => applyDeployWaitSnapshot(wait()))
    const chip = document.querySelector('.deploy-wait-chip')!
    assert.match(chip.textContent!, /部署等 4 分/)
    await click(chip)
    assert.match(document.querySelector('.deploy-wait-pop')!.textContent!, /abcdef12.*alpha（工作中）.*起，工作中的 bot 就不再擋住更新/s)
    await click(btn('alpha'))
    assert.deepEqual(selected, ['b1'], '點名字跳到那顆 bot')
    await click(chip)
    await click(btn('現在換版'))
    assert.deepEqual(calls.at(-1), ['POST', '/deploy/wait/escalate', { id: 'w1' }])
    assert.equal(useDeployWait.getState().wait?.user_escalated, true)
    await click(document.querySelector('.deploy-wait-chip')!)
    await click(btn('先等'))
    assert.deepEqual(calls.at(-1), ['POST', '/deploy/wait/dismiss', { id: 'w1' }])
    assert.equal(document.querySelector('.deploy-wait-chip'), null, '先等＝收起來')
  } finally {
    rawTransport.request = orig
  }
})

test('有通話在擋：「現在換版」先問，答「仍要換版」才帶旗標，「等掛斷再換」不帶', async () => {
  const sent: unknown[] = []
  const said: string[] = []
  const orig = rawTransport.request.bind(rawTransport)
  const call = { blockers: [{ bot_id: 'b1', name: 'alpha', why: 'call' }], escalates_at: null }
  rawTransport.request = (async (_m: string, _p: string, b?: { interrupt_call?: boolean }) => {
    sent.push(b)
    return wait({ ...call, user_escalated: true, interrupt_call: b?.interrupt_call === true })
  }) as typeof rawTransport.request
  const chip = () => document.querySelector('.deploy-wait-chip')!
  const asks = () => document.body.textContent!.includes('「alpha」正在通話，現在換版會中斷通話。')
  try {
    await act(async () => useStore.setState({ notify: (_kind: string, text: string) => void said.push(text) } as never))
    await act(async () => setDeployWait(toDeployWait(wait(call))))
    await mount(<DeployWaitChip />)
    await click(chip())
    assert.match(document.querySelector('.deploy-wait-pop')!.textContent!, /alpha（通話中）/)
    await click(btn('現在換版'))
    assert.ok(asks())
    assert.deepEqual(sent, [], '還沒回答就什麼都不送')
    const closes: [string, () => Promise<unknown>][] = [
      ['Esc', () => keydown(btn('等掛斷再換'), 'Escape')],
      ['點框外', () => act(async () => void document.querySelector('.confirm-backdrop')!.dispatchEvent(new MouseEvent('mousedown', { bubbles: true, cancelable: true })))],
    ]
    for (const [how, dismiss] of closes) {
      await dismiss()
      assert.ok(!asks(), `${how}：確認框關掉`)
      assert.deepEqual(sent, [], `${how}：什麼都不送`)
      assert.equal(useDeployWait.getState().wait?.user_escalated, false, `${how}：沒有放寬`)
      assert.ok(document.querySelector('.deploy-wait-pop'), `${how}：回到原本的調度框`)
      await click(btn('現在換版'))
      assert.ok(asks())
    }
    await click(btn('等掛斷再換'))
    assert.deepEqual(sent, [{ id: 'w1' }], '只放寬 working，通話照擋')

    await click(chip())
    await click(btn('現在換版'))
    await act(async () => setDeployWait(toDeployWait(wait({ user_escalated: true }))))
    assert.ok(!asks(), '通話自己結束就不用再問')
    await act(async () => setDeployWait(toDeployWait(wait({ ...call, user_escalated: true }))))
    assert.ok(!asks(), '下一通電話不會自己跳出上次的問題')

    await click(btn('現在換版'))
    await new Promise((r) => setTimeout(r, 850))
    await click(btn('仍要換版'))
    assert.deepEqual(sent.at(-1), { id: 'w1', interrupt_call: true })
    await click(chip())
    assert.equal((btn('現在換版') as HTMLButtonElement).disabled, true, '已經答應中斷，不用再按')
    assert.deepEqual(said, ['通話結束後就更新', '會中斷通話並盡快更新'])
  } finally {
    rawTransport.request = orig
  }
})

test('調度框、提示與通知只用白話，不露出內部用語', async () => {
  const internals = /working|窗口|放寬|讀不到|調度|header|summary/i
  const blockers = ['working', 'delivering', 'call', 'unreadable', 'lease'].map((why, i) => ({ bot_id: `b${i}`, name: `n${i}`, why }))
  await mount(<DeployWaitChip />)
  for (const over of [{}, { escalates_at: null }, { user_escalated: true }, { user_escalated: true, interrupt_call: true }]) {
    const w = toDeployWait(wait({ blockers, ...over }))!
    await act(async () => setDeployWait(w))
    const chip = document.querySelector<HTMLElement>('.deploy-wait-chip')!
    if (!document.querySelector('.deploy-wait-pop')) await click(chip)
    const pop = document.querySelector('.deploy-wait-pop')!
    assert.match(pop.textContent!, /n0（工作中）、n1（正在送訊息）、n2（通話中）、n3（暫時確認不了狀態）、n4（另一個更新正在進行）/)
    for (const text of [pop.textContent!, pop.getAttribute('aria-label')!, chip.title, chip.getAttribute('aria-label')!, deployWaitNotice(w)]) assert.doesNotMatch(text, internals)
  }
  for (const phase of ['swapping', 'done', 'abandoned']) {
    setDeployWait(toDeployWait(wait()))
    assert.doesNotMatch(onDeployWaitFrame({ wait: wait({ phase }) })!.text, internals)
  }
})

test('手機版 .deploy-wait-pop 以 fixed 貼齊左右邊距，避免被螢幕右邊界裁切', () => {
  const css = readFileSync(new URL('./deployWait.css', import.meta.url), 'utf8')
  const m = css.match(/@media\s*\(width\s*<=\s*640px\)\s*\{([\s\S]*)\}/)
  assert.ok(m)
  assert.match(m[1], /\.deploy-wait-pop\s*\{[^}]*position:\s*fixed/)
  assert.match(m[1], /\.deploy-wait-pop\s*\{[^}]*left:\s*12px/)
  assert.match(m[1], /\.deploy-wait-pop\s*\{[^}]*right:\s*12px/)
  assert.match(m[1], /\.deploy-wait-pop\s*\{[^}]*width:\s*auto/)
})
