import assert from 'node:assert/strict'
import test, { after, before } from 'node:test'
import { rawTransport } from '../api'
import { ApiError } from '../api/types'
import { setLangPref } from '../lib/i18n'
import { resetStoreForTest, useStore } from '../store/store'
import { act, click, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { OutboxFiles } from './OutboxFiles'
import { PhoneOutboxTray } from './PhoneOutboxTray'

const target = { name: 'report.md', modified: 1, size: 21, remaining_secs: 650 }
const keep = { name: 'sample.png', modified: 2, size: 18, remaining_secs: 850 }
const transport = rawTransport
const ownerId = '01M8VGXE7BDARWAZCKPR9EQE10'
const request = transport.request
let matchMedia: typeof window.matchMedia

before(async () => {
  await setupDom()
  matchMedia = window.matchMedia
  window.matchMedia = ((media: string) => ({ matches: true, media, addEventListener() {}, removeEventListener() {} })) as unknown as typeof matchMedia
  setLangPref('zh-TW')
})

after(async () => {
  transport.request = request
  window.matchMedia = matchMedia
  resetStoreForTest()
  await teardownDom()
})

function button(label: string): HTMLButtonElement {
  const found = [...document.querySelectorAll<HTMLButtonElement>('button')].find((b) =>
    b.getAttribute('aria-label') === label || b.textContent?.trim() === label,
  )
  assert.ok(found, label)
  return found
}

for (const phone of [false, true]) {
  test(`${phone ? 'phone' : 'desktop'} supports row confirmation, cancel, failure and removal when already gone`, async () => {
    let isGone = false
    const paths: string[] = []
    let finish: (() => void) | undefined
    const bots = [{ id: 'alpha', name: 'Alpha' }, { id: ownerId, name: 'Owner' }]
    useStore.setState({
      bots,
      selectedBotId: 'alpha',
      messages: { alpha: phone ? [] : [{ role: 'assistant', content: `outbox/${ownerId}/report.md` }] },
    } as never)
    const relay = !phone
    transport.request = async (method, path) => {
      if (method === 'GET') {
        if (path === '/bots/alpha/outbox') return { kept: true, files: relay || isGone ? [keep] : [target, keep] }
        if (path === `/bots/${ownerId}/outbox`) return { kept: true, files: isGone ? [] : [target] }
      }
      if (method === 'DELETE') {
        paths.push(path)
        if (paths.length === 1) {
          await new Promise<void>((resolve) => { finish = resolve })
          throw new ApiError(409, { reason: 'outbox_remote_unreachable' }, '')
        }
        isGone = true
        if (phone) throw new ApiError(404, { reason: 'outbox_file_gone' }, '')
        return undefined
      }
      return request.call(transport, method, path)
    }

    try {
      await mount(phone ? <PhoneOutboxTray /> : <OutboxFiles />)
      if (phone) {
        await until(() => document.querySelector('.phone-outbox-bar') !== null, 'phone tray loaded')
        await click(document.querySelector<HTMLButtonElement>('.phone-outbox-bar')!)
      }
      const selector = '[aria-label="刪除 report.md"]'
      await until(() => document.querySelector(selector) !== null, 'file loaded')
      await click(button('刪除 report.md'))
      const confirmation = document.querySelector('.outbox-delete-confirm')!
      assert.match(confirmation.textContent ?? '', /分享頁面移除/)
      if (relay) assert.match(confirmation.textContent ?? '', /Owner 的檔案/)
      await click(button('取消'))
      assert.equal(paths.length, 0)
      assert.equal(document.querySelector('.outbox-delete-confirm'), null)

      await click(button('刪除 report.md'))
      await click(button('刪除'))
      assert.equal(button('刪除中…').disabled, true)
      assert.equal(button('取消').disabled, true)
      assert.deepEqual(paths, [`/bots/${relay ? ownerId : 'alpha'}/outbox/file?path=report.md`])
      await act(async () => { finish?.() })
      assert.match(document.querySelector('[role=alert]')?.textContent ?? '', /遠端主機無法連線/)
      assert.ok(document.querySelector(selector))

      await click(button('刪除'))
      await until(() => document.querySelector(selector) === null, 'file removed')
      assert.ok(button('刪除 sample.png'))
      assert.equal(paths.length, 2)
    } finally {
      await unmountAll()
    }
  })
}

for (const phone of [false, true]) {
  test(`${phone ? 'phone' : 'desktop'} merges copies into one row and retries only the failed copy`, async () => {
    const own = { ...target, name: 'final/report.md' }
    const relay = { ...target, name: 'render/report.md', remaining_secs: 3_500 }
    const paths: string[] = []
    let ownExists = true
    let relayExists = true
    let relayUnavailable = false
    const count: number[] = []
    useStore.setState({
      bots: [{ id: 'alpha', name: 'Alpha' }, { id: ownerId, name: 'Owner' }],
      selectedBotId: 'alpha',
      messages: { alpha: [{ role: 'assistant', content: `outbox/${ownerId}/${relay.name}` }] },
    } as never)
    transport.request = async (method, path) => {
      if (method === 'GET') {
        if (path === '/bots/alpha/outbox') return { files: ownExists ? [own] : [] }
        if (path === `/bots/${ownerId}/outbox`) {
          if (relayUnavailable) return { reason: 'outbox_remote_unreachable', files: [] }
          return { files: relayExists ? [relay] : [] }
        }
      }
      if (method === 'DELETE') {
        paths.push(path)
        if (path.includes('/bots/alpha/')) ownExists = false
        else if (paths.length === 2) throw new ApiError(409, { reason: 'outbox_remote_unreachable' }, '')
        else relayExists = false
        return undefined
      }
      return request.call(transport, method, path)
    }

    try {
      await mount(phone ? <PhoneOutboxTray /> : <OutboxFiles onCount={(n) => count.push(n)} />)
      if (phone) {
        await until(() => document.querySelector('.phone-outbox-bar') !== null, 'tray loaded')
        assert.match(document.querySelector('.phone-outbox-title')?.textContent ?? '', /（1）/)
        const bar = document.querySelector<HTMLButtonElement>('.phone-outbox-bar')!
        if (bar.getAttribute('aria-expanded') === 'false') await click(bar)
      }
      const rowSelector = phone ? '.phone-outbox-item' : '.outbox-item'
      await until(() => document.querySelectorAll(rowSelector).length === 1, 'merged row loaded')
      const row = document.querySelector(rowSelector)
      assert.doesNotMatch(row?.textContent ?? '', /來自 Owner/)
      if (!phone) assert.equal(count.at(-1), 1)
      await click(button('刪除 final/report.md'))
      assert.match(document.querySelector('.outbox-delete-confirm')?.textContent ?? '', /一併刪除.*Owner.*render\/report\.md/)
      await click(button('刪除'))
      await until(() => document.querySelector('[role=alert]') !== null, 'partial failure shown')
      assert.equal(document.querySelector(rowSelector), row)
      assert.match(document.querySelector('[role=alert]')?.textContent ?? '', /Owner.*render\/report\.md.*遠端主機無法連線/)
      assert.equal(document.querySelectorAll(rowSelector).length, 1)
      if (!phone) {
        relayUnavailable = true
        const refresh = button('重新讀取 bot 給你的檔案')
        await click(refresh)
        await until(() => !refresh.disabled, 'refresh finished while relay is unavailable')
        assert.equal(document.querySelector(rowSelector), row)
        assert.match(document.querySelector('[role=alert]')?.textContent ?? '', /Owner.*render\/report\.md.*遠端主機無法連線/)
      }
      await click(button('刪除'))
      await until(() => document.querySelector(rowSelector) === null, 'all copies removed')
      assert.deepEqual(paths, [
        '/bots/alpha/outbox/file?path=final%2Freport.md',
        `/bots/${ownerId}/outbox/file?path=render%2Freport.md`,
        `/bots/${ownerId}/outbox/file?path=render%2Freport.md`,
      ])
      if (!phone) assert.equal(count.at(-1), 0)
    } finally {
      await unmountAll()
    }
  })
}

test('phone image thumbnail delete confirmation renders full-width below thumbs strip, switches cleanly, and deletes', async () => {
  const imgA = { name: 'shot-a.png', modified: 10, size: 100, remaining_secs: 900 }
  const imgB = { name: 'shot-b.png', modified: 11, size: 120, remaining_secs: 900 }
  let current = [imgA, imgB]
  const deleted: string[] = []
  useStore.setState({
    bots: [{ id: 'alpha', name: 'Alpha' }],
    selectedBotId: 'alpha',
    messages: { alpha: [] },
  } as never)
  transport.request = async (method, path) => {
    if (method === 'GET' && path === '/bots/alpha/outbox') return { files: current }
    if (method === 'DELETE') {
      deleted.push(path)
      current = current.filter((f) => !path.endsWith(encodeURIComponent(f.name)))
      return undefined
    }
    return request.call(transport, method, path)
  }

  try {
    await mount(<PhoneOutboxTray />)
    await until(() => document.querySelector('.phone-outbox-bar') !== null, 'phone tray loaded')
    const bar = document.querySelector<HTMLButtonElement>('.phone-outbox-bar')!
    if (bar.getAttribute('aria-expanded') === 'false') await click(bar)
    await until(() => document.querySelectorAll('.phone-outbox-image-item').length === 2, 'two thumbs rendered')

    await click(button('刪除 shot-a.png'))
    const confirmA = document.querySelector('.outbox-delete-confirm')!
    assert.ok(confirmA, 'confirm panel rendered')
    assert.equal(document.querySelector('.phone-outbox-thumbs .outbox-delete-confirm'), null, 'confirm panel is outside horizontal thumbs strip')
    assert.match(confirmA.textContent ?? '', /shot-a\.png/)
    assert.ok(document.querySelector('.phone-outbox-thumb.confirming'))

    await click(button('取消'))
    assert.equal(document.querySelector('.outbox-delete-confirm'), null, 'cancel closes the confirm panel')
    await until(() => document.activeElement === button('刪除 shot-a.png'), 'cancel returns focus to the thumbnail delete button')

    await click(button('刪除 shot-b.png'))
    assert.equal(document.querySelectorAll('.outbox-delete-confirm').length, 1, 'only one confirm panel open')
    assert.match(document.querySelector('.outbox-delete-confirm')?.textContent ?? '', /shot-b\.png/)

    await click(button('刪除'))
    await until(() => document.querySelectorAll('.phone-outbox-image-item').length === 1, 'shot-b removed')
    assert.equal(document.querySelector('.outbox-delete-confirm'), null, 'confirm closes after deletion')
    assert.deepEqual(deleted, ['/bots/alpha/outbox/file?path=shot-b.png'])
  } finally {
    await unmountAll()
  }
})
