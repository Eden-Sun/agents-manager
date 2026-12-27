import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { registerSettingsLeaveGuard } from '../lib/settingsLeaveGuard'
import { dialogOpen } from '../lib/dialogOpen'

before(setupDom)
after(teardownDom)
afterEach(unmountAll)

const { useBotSwitchKeys } = await import('./useBotSwitchKeys')
const { usePrimaryJumpKeys } = await import('./usePrimaryJumpKeys')

function Keys() {
  useBotSwitchKeys()
  usePrimaryJumpKeys()
  return null
}

function setup() {
  const calls: string[] = []
  useStore.setState({
    selectAdjacentBot: ((dir: number) => calls.push(`bot:${dir}`)) as never,
    selectBot: ((id: string) => calls.push(`select:${id}`)) as never,
  })
  const grid = document.createElement('div')
  grid.className = 'unread-pin-grid'
  grid.innerHTML =
    '<button class="unread-chip" data-bot-id="b1"></button><button class="unread-chip" data-bot-id="b2"></button><button class="unread-chip pin-more"></button>'
  document.body.appendChild(grid)
  return calls
}

afterEach(() => document.querySelector('.unread-pin-grid')?.remove())
afterEach(() => resetStoreForTest())

async function press(init: KeyboardEventInit & { keyCode?: number }, target: EventTarget = document.body) {
  const ev = new KeyboardEvent('keydown', { bubbles: true, cancelable: true, ...init })
  if (init.keyCode !== undefined) Object.defineProperty(ev, 'keyCode', { value: init.keyCode })
  await act(async () => {
    target.dispatchEvent(ev)
  })
  return ev
}

const alt = (key: string, extra: KeyboardEventInit = {}) => ({ key, altKey: true, ...extra })
const opt = (n: number, extra: KeyboardEventInit = {}) => ({ key: '¡', code: `Digit${n}`, altKey: true, ...extra })
const opt1 = (extra: KeyboardEventInit = {}) => opt(1, extra)

test('⌥↓ 換 bot；⌥⇧↓（在輸入框裡是「選取到段落尾」）不能順手換 bot', async () => {
  const calls = setup()
  await mount(<Keys />)
  await press(alt('ArrowDown'))
  assert.deepEqual(calls, ['bot:1'])
  await press(alt('ArrowDown', { shiftKey: true }))
  await press(alt('ArrowUp', { shiftKey: true }))
  assert.deepEqual(calls, ['bot:1'], 'Shift 組合是別的意思')
})

test('輸入法選字中（isComposing，或 WebKit 在 compositionend 之後送的 keyCode 229）的方向鍵與數字鍵不觸發快捷鍵', async () => {
  const calls = setup()
  await mount(<Keys />)
  await press(alt('ArrowDown', { isComposing: true }))
  await press(alt('ArrowDown', { keyCode: 229 }))
  await press(opt1({ keyCode: 229 }))
  await press(opt1({ isComposing: true }))
  assert.deepEqual(calls, [])
})

test('對話框開著時快捷鍵不穿透：確認框、一般 modal、圖片燈箱（.lightbox 不是 .modal-backdrop）、其他 aria-modal', async () => {
  const calls = setup()
  await mount(<Keys />)
  for (const html of [
    '<div class="confirm-backdrop"></div>',
    '<div class="modal-backdrop"></div>',
    '<div class="lightbox" role="dialog" aria-modal="true"></div>',
    '<div role="dialog" aria-modal="true"></div>',
  ]) {
    const el = document.createElement('div')
    el.innerHTML = html
    document.body.appendChild(el)
    await press(alt('ArrowDown'))
    await press(opt1())
    el.remove()
  }
  assert.deepEqual(calls, [], '燈箱等疊層開著，背後的 bot／專案不能被換掉')
  await press(alt('ArrowDown'))
  assert.deepEqual(calls, ['bot:1'], '關掉之後恢復')
})

test('手機側邊欄抽屜本身（aside.sidebar 的 aria-modal）不算「有對話框」：抽屜開著 ⌥1 照樣能跳', async () => {
  const calls = setup()
  await mount(<Keys />)
  const aside = document.createElement('aside')
  aside.className = 'sidebar open'
  aside.setAttribute('aria-modal', 'true')
  document.body.appendChild(aside)
  await press(alt('ArrowDown'))
  await press(opt1())
  assert.deepEqual(calls, ['bot:1', 'select:b1'])
  aside.remove()
})

test('側邊欄裡開的對話框（新增 Project／Bot、環境設定的 .modal-backdrop）算「有對話框」：⌥↓／⌥1 不穿透；關掉後恢復（#935）', async () => {
  const calls = setup()
  await mount(<Keys />)
  const aside = document.createElement('aside')
  aside.className = 'sidebar open'
  aside.setAttribute('aria-modal', 'true')
  aside.innerHTML = '<div class="modal-backdrop"><div class="modal" role="dialog" aria-modal="true"></div></div>'
  document.body.appendChild(aside)
  await press(alt('ArrowDown'))
  await press(opt1())
  assert.deepEqual(calls, [], '抽屜裡的對話框開著，背後的 bot／專案不能被換掉')
  aside.querySelector('.modal-backdrop')!.remove()
  await press(alt('ArrowDown'))
  assert.deepEqual(calls, ['bot:1'], '對話框關掉、只剩抽屜本身：恢復')
  aside.remove()
})

test('抽屜開＋側欄內 modal 開時 Esc 只關 modal、抽屜留著；modal 關了之後 Esc 才關抽屜（#935；抽屜 Esc 條件照 App.tsx）', async () => {
  let drawerClosed = 0
  let modalClosed = 0
  const drawerEsc = (e: KeyboardEvent) => {
    if (e.key !== 'Escape' || e.defaultPrevented) return
    if (dialogOpen()) return
    e.preventDefault()
    drawerClosed++
  }
  window.addEventListener('keydown', drawerEsc)
  try {
    const { Modal } = await import('../components/Modal')
    const tree = (open: boolean) => (
      <aside className="sidebar open" aria-modal="true">
        <Modal open={open} title="新增 Bot" onClose={() => modalClosed++}>
          <input />
        </Modal>
      </aside>
    )
    await mount(tree(true))
    const dialog = document.querySelector('.modal')!
    assert.equal(dialogOpen(), true)
    await press({ key: 'Escape' }, dialog)
    assert.deepEqual([modalClosed, drawerClosed], [1, 0], 'Esc 只關最上層的 modal，抽屜留著')
    await unmountAll()
    await mount(tree(false))
    assert.equal(dialogOpen(), false)
    await press({ key: 'Escape' }, document.querySelector('aside.sidebar')!)
    assert.deepEqual([modalClosed, drawerClosed], [1, 1], 'modal 關了之後 Esc 輪到抽屜')
  } finally {
    window.removeEventListener('keydown', drawerEsc)
  }
})

test('桌機設定卡有未儲存變更（守門回 true）：⌥↓ 與 ⌥1 都不換 bot，事件仍 preventDefault；解除後恢復（#925）', async () => {
  const calls = setup()
  await mount(<Keys />)
  let asked = 0
  const off = registerSettingsLeaveGuard(() => {
    asked++
    return true
  })
  const down = await press(alt('ArrowDown'))
  const jump = await press(opt1())
  assert.deepEqual(calls, [], '守門擋下：沒換 bot')
  assert.equal(down.defaultPrevented, true)
  assert.equal(jump.defaultPrevented, true)
  assert.equal(asked, 2, '兩個快捷鍵都問過守門')
  off()
  await press(alt('ArrowDown'))
  assert.deepEqual(calls, ['bot:1'], '解除後恢復')
})

test('守門回 false（沒有未儲存變更）：快捷鍵照常能用', async () => {
  const calls = setup()
  await mount(<Keys />)
  const off = registerSettingsLeaveGuard(() => false)
  await press(alt('ArrowDown'))
  assert.deepEqual(calls, ['bot:1'])
  off()
})


test('⌥n 選主力晶片列畫出來的第 n 顆（認 event.code，macOS ⌥數字打出的 ¡™ 照樣算）並 preventDefault；沒有第 n 顆、帶 Shift／Ctrl／⌘ 都不動也不攔', async () => {
  const calls = setup()
  await mount(<Keys />)
  const second = await press(opt(2, { key: '™' }))
  assert.deepEqual(calls, ['select:b2'])
  assert.equal(second.defaultPrevented, true)
  const third = await press(opt(3))
  const shifted = await press(opt(1, { shiftKey: true }))
  const withCtrl = await press(opt(1, { ctrlKey: true }))
  const withMeta = await press(opt(1, { metaKey: true }))
  assert.deepEqual(calls, ['select:b2'], '「+N」不是主力晶片，不算第 3 顆')
  assert.deepEqual([third, shifted, withCtrl, withMeta].map((e) => e.defaultPrevented), [false, false, false, false])
})

test('Ctrl+1…9 已退役：什麼都不做、不攔事件', async () => {
  const calls = setup()
  await mount(<Keys />)
  const ev = await press({ key: '1', code: 'Digit1', ctrlKey: true })
  assert.deepEqual(calls, [])
  assert.equal(ev.defaultPrevented, false)
})
