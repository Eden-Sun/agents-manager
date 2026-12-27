import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { installManualTimers } from '../testing/manualTimers'
import { useHoldToConfirm } from './useHoldToConfirm'

before(setupDom)
afterEach(async () => {
  await unmountAll()
})
after(teardownDom)

const tick = () => new Promise<void>((resolve) => setImmediate(resolve))

const ptr = (type: string, x = 10, y = 10, pointerId = 1) =>
  new PointerEvent(type, { bubbles: true, clientX: x, clientY: y, pointerType: 'touch', button: 0, pointerId })

function Probe({ onConfirm }: { onConfirm: () => void }) {
  const hold = useHoldToConfirm(onConfirm)
  return (
    <button type="button" data-holding={hold.holding} {...hold.bind}>
      {hold.showHint ? 'HINT' : 'HOLD'}
    </button>
  )
}

async function mountProbe() {
  let confirms = 0
  await mount(<Probe onConfirm={() => { confirms += 1 }} />)
  const btn = document.querySelector<HTMLButtonElement>('button')!
  return { btn, confirms: () => confirms }
}

async function withTimers(body: (clock: ReturnType<typeof installManualTimers>['clock'], btn: HTMLButtonElement, confirms: () => number) => Promise<void>) {
  const { btn, confirms } = await mountProbe()
  const timers = installManualTimers()
  try {
    await body(timers.clock, btn, confirms)
  } finally {
    await act(async () => timers.clock.advance(5000))
    timers.restore()
  }
}

test('按滿 1 秒才掛斷，之後的 pointerup 與 click 不重複觸發', async () => {
  await withTimers(async (clock, btn, confirms) => {
    await act(async () => {
      btn.dispatchEvent(ptr('pointerdown'))
      await clock.advance(400)
    })
    assert.equal(confirms(), 0, '400ms 還沒掛斷')
    assert.equal(btn.dataset.holding, 'true')
    await act(async () => {
      await clock.advance(600)
    })
    assert.equal(confirms(), 1, '滿 1 秒掛斷一次')
    assert.equal(btn.dataset.holding, 'false')
    await act(async () => {
      btn.dispatchEvent(ptr('pointerup'))
      btn.dispatchEvent(new MouseEvent('click', { bubbles: true, detail: 1 }))
      await tick()
    })
    assert.equal(confirms(), 1, '放開與後續 click 不再掛斷')
  })
})

test('提早放開不掛斷，顯示按住提示 1.5 秒後消失', async () => {
  await withTimers(async (clock, btn, confirms) => {
    await act(async () => {
      btn.dispatchEvent(ptr('pointerdown'))
      await clock.advance(400)
      btn.dispatchEvent(ptr('pointerup'))
    })
    assert.equal(confirms(), 0)
    assert.equal(btn.textContent, 'HINT', '短按顯示提示')
    assert.equal(btn.dataset.holding, 'false')
    await act(async () => {
      await clock.advance(1500)
    })
    assert.equal(btn.textContent, 'HOLD', '提示 1.5 秒後消失')
    assert.equal(confirms(), 0)
  })
})

test('按住中移動超過 24px 取消，不掛斷也不顯示提示；24px 內仍按住中', async () => {
  await withTimers(async (clock, btn, confirms) => {
    await act(async () => {
      btn.dispatchEvent(ptr('pointerdown', 10, 10))
      await clock.advance(300)
      btn.dispatchEvent(ptr('pointermove', 30, 10))
    })
    assert.equal(btn.dataset.holding, 'true', '移動 20px 仍在按住中（拇指滾動）')
    await act(async () => {
      btn.dispatchEvent(ptr('pointermove', 40, 10))
      await clock.advance(1000)
    })
    assert.equal(confirms(), 0)
    assert.equal(btn.textContent, 'HOLD')
    assert.equal(btn.dataset.holding, 'false')
  })
})

test('pointercancel 與頁面隱藏都取消按住', async () => {
  await withTimers(async (clock, btn, confirms) => {
    await act(async () => {
      btn.dispatchEvent(ptr('pointerdown'))
      await clock.advance(300)
      btn.dispatchEvent(ptr('pointercancel'))
      await clock.advance(1000)
    })
    assert.equal(confirms(), 0)
    assert.equal(btn.textContent, 'HOLD')

    const hiddenDesc = Object.getOwnPropertyDescriptor(document, 'hidden')
    Object.defineProperty(document, 'hidden', { value: true, configurable: true })
    try {
      await act(async () => {
        btn.dispatchEvent(ptr('pointerdown'))
        await clock.advance(300)
        document.dispatchEvent(new Event('visibilitychange'))
        await clock.advance(1000)
      })
    } finally {
      if (hiddenDesc) Object.defineProperty(document, 'hidden', hiddenDesc)
      else delete (document as { hidden?: boolean }).hidden
    }
    assert.equal(confirms(), 0, '頁面隱藏時取消，不掛斷')
    assert.equal(btn.dataset.holding, 'false')
  })
})

test('鍵盤與合成 click（detail 0）直接掛斷；指標按壓後的 click 不算', async () => {
  await withTimers(async (_clock, btn, confirms) => {
    await act(async () => {
      btn.dispatchEvent(ptr('pointerdown'))
      btn.dispatchEvent(ptr('pointerup'))
      btn.dispatchEvent(new MouseEvent('click', { bubbles: true, detail: 0 }))
      await tick()
    })
    assert.equal(confirms(), 0, '指標按壓後的合成 click 不掛斷')
    assert.equal(btn.textContent, 'HINT')
    await act(async () => {
      btn.dispatchEvent(new MouseEvent('click', { bubbles: true, detail: 1 }))
      await tick()
    })
    assert.equal(confirms(), 0, 'detail 1 的 click 不直接掛斷')
    await act(async () => {
      btn.dispatchEvent(new MouseEvent('click', { bubbles: true, detail: 0 }))
      await tick()
    })
    assert.equal(confirms(), 1, '無指標前置的 detail 0 click（鍵盤 Enter/Space）掛斷')
  })
})

test('第二根手指不干擾第一根的按住', async () => {
  await withTimers(async (clock, btn, confirms) => {
    await act(async () => {
      btn.dispatchEvent(ptr('pointerdown', 10, 10, 1))
      btn.dispatchEvent(ptr('pointerdown', 50, 50, 2))
      await clock.advance(300)
      btn.dispatchEvent(ptr('pointerup', 50, 50, 2))
    })
    assert.equal(btn.dataset.holding, 'true', '第二根手指放開不結束第一根')
    assert.equal(btn.textContent, 'HOLD')
    await act(async () => {
      await clock.advance(700)
    })
    assert.equal(confirms(), 1, '第一根按滿 1 秒掛斷')
  })
})

test('按住中卸載不掛斷', async () => {
  const { btn, confirms } = await mountProbe()
  const timers = installManualTimers()
  await act(async () => {
    btn.dispatchEvent(ptr('pointerdown'))
    await timers.clock.advance(400)
  })
  timers.restore()
  await unmountAll()
  await act(async () => {
    await timers.clock.advance(2000)
  })
  assert.equal(confirms(), 0, '卸載後計時器清除，不掛斷')
})
