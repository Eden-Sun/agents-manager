import assert from 'node:assert/strict'
import test, { after, before } from 'node:test'
import { rawTransport } from '../api'
import { act, click, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { setLangPref } from '../lib/i18n'
import { ExternalAccessSettings } from './ExternalAccessSettings'

before(setupDom)
after(teardownDom)

test('saved external access can be disabled before the network is ready', async () => {
  const request = rawTransport.request
  const writes: unknown[] = []
  let enabled = true
  rawTransport.request = async (method, _path, body) => {
    if (method === 'PUT') {
      writes.push(body)
      enabled = false
    }
    return { enabled, available: false, urls: [] }
  }
  try {
    setLangPref('zh-TW')
    const root = await mount(<ExternalAccessSettings />)
    const toggle = root.querySelector<HTMLInputElement>('[role=switch]')!
    assert.equal(toggle.checked, true)
    assert.match(root.textContent ?? '', /已啟用，等待網路/)
    await click(toggle)
    assert.deepEqual(writes, [{ enabled: false }])
    assert.equal(toggle.checked, false)
  } finally {
    await unmountAll()
    setLangPref('system')
    rawTransport.request = request
  }
})

test('the open settings page updates when the external network recovers', async () => {
  const request = rawTransport.request
  let available = false
  rawTransport.request = async () => ({
    enabled: true,
    available,
    urls: available ? ['http://192.0.2.2:7788'] : [],
  })
  try {
    const root = await mount(<ExternalAccessSettings />)
    available = true
    await act(async () => { await new Promise(resolve => setTimeout(resolve, 2300)) })
    assert.match(root.textContent ?? '', /http:\/\/192\.0\.2\.2:7788/)
  } finally {
    await unmountAll()
    rawTransport.request = request
  }
})
