import { test } from 'node:test'
import assert from 'node:assert/strict'
import { installMockTransport } from './index'
import { fetchJudgeSettings, fetchJudgeShadow, judgeApiMissing } from './judge'
import { MockTransport } from './mock'
import { useManualMockClock } from './mockClock'
import { HttpTransport } from './transport'
import { ApiError } from './types'

test('judgeApiMissing：只有 404／405 算舊 daemon', () => {
  assert.equal(judgeApiMissing(new ApiError(404, {}, 'x')), true)
  assert.equal(judgeApiMissing(new ApiError(405, {}, 'x')), true)
})

test('judgeApiMissing：daemon 自己出錯／認證失敗／閘道錯誤都不是「舊 daemon」', () => {
  for (const status of [400, 403, 409, 500, 502, 504]) {
    assert.equal(judgeApiMissing(new ApiError(status, {}, 'x')), false, `status=${status} 不該被當成舊 daemon`)
  }
})

test('judgeApiMissing：連線層的錯誤（不是 ApiError）也不是「舊 daemon」，要往外丟給呼叫端顯示', () => {
  assert.equal(judgeApiMissing(new TypeError('Failed to fetch')), false)
  assert.equal(judgeApiMissing(new Error('boom')), false)
  assert.equal(judgeApiMissing(null), false)
  assert.equal(judgeApiMissing('nope'), false)
})

test('mock judge settings default to jev-1.14.0', async () => {
  installMockTransport(new MockTransport())
  try {
    assert.equal((await fetchJudgeSettings())?.model, 'jev-1.14.0')
  } finally {
    installMockTransport(new HttpTransport())
  }
})

test('mock judge shadow defaults to jev-1.14.0', async () => {
  installMockTransport(new MockTransport())
  try {
    assert.equal((await fetchJudgeShadow())?.model, 'jev-1.14.0')
  } finally {
    installMockTransport(new HttpTransport())
  }
})

test('mock pending-question suggestions use jev-1.14.0', async () => {
  const clock = useManualMockClock(true)
  try {
    const mock = new MockTransport()
    const botId = mock.enterTinyAsk()
    assert.ok(botId)
    await clock.advance(2500)
    const result = await mock.request('GET', `/bots/${encodeURIComponent(botId)}/pending-question`) as { jev_options?: { model?: string } }
    assert.equal(result.jev_options?.model, 'jev-1.14.0')
  } finally {
    useManualMockClock(false)
  }
})
