import test from 'node:test'
import assert from 'node:assert/strict'
import { ApiError } from '../api/types'
import { formatElapsed, voiceErrorView, micFailure, pickVoiceMime, spliceDraft, voiceFileName, voiceRetryFor, voiceSupport } from './voiceInput'

test('非安全環境一律回 insecure，不看 API 是否存在', () => {
  assert.equal(voiceSupport({ secure: false, getUserMedia: true, mediaRecorder: true }), 'insecure')
  assert.equal(voiceSupport({ secure: true, getUserMedia: true, mediaRecorder: false }), 'unsupported')
  assert.equal(voiceSupport({ secure: true, getUserMedia: true, mediaRecorder: true }), 'ok')
})

test('格式探測依序 WebM/Opus → MP4 → Ogg；都不支援回空字串讓瀏覽器自選', () => {
  assert.equal(pickVoiceMime(() => true), 'audio/webm;codecs=opus')
  assert.equal(pickVoiceMime((m) => m === 'audio/mp4'), 'audio/mp4')
  assert.equal(pickVoiceMime((m) => m.startsWith('audio/ogg')), 'audio/ogg;codecs=opus')
  assert.equal(pickVoiceMime(() => { throw new Error('x') }), '')
  assert.equal(voiceFileName('audio/mp4;codecs=mp4a.40.2'), 'voice.m4a')
  assert.equal(voiceFileName('audio/ogg;codecs=opus'), 'voice.ogg')
  assert.equal(voiceFileName(''), 'voice.webm')
})

test('麥克風錯誤分類', () => {
  assert.equal(micFailure({ name: 'NotAllowedError' }), 'denied')
  assert.equal(micFailure({ name: 'NotFoundError' }), 'no-device')
  assert.equal(micFailure({ name: 'NotReadableError' }), 'busy')
  assert.equal(micFailure(new Error('?')), 'other')
})

test('插入草稿：取代選取區、夾住越界位置', () => {
  assert.deepEqual(spliceDraft('abcd', 1, 3, 'X'), { text: 'aXd', cursor: 2 })
  assert.deepEqual(spliceDraft('ab', 9, 9, 'X'), { text: 'abX', cursor: 3 })
  assert.deepEqual(spliceDraft('ab', 2, 0, 'X'), { text: 'abX', cursor: 3 })
  assert.equal(formatElapsed(61_900), '1:01')
})

test('重試種類：連線中斷同 ID、上游錯誤新 ID、錄音不合格不重試', () => {
  assert.equal(voiceRetryFor(new TypeError('Failed to fetch')), 'same')
  assert.equal(voiceRetryFor(new ApiError(504, {}, 'x')), 'new')
  assert.equal(voiceRetryFor(new ApiError(429, {}, 'x')), 'new')
  assert.equal(voiceRetryFor(new ApiError(422, {}, 'x')), null)
  assert.equal(voiceRetryFor(Object.assign(new Error('a'), { name: 'AbortError' })), null)
})

test('錯誤分類：404 路由或沒 reason＝daemon 太舊；有 reason 交給對照表；其餘帶原始欄位', () => {
  assert.deepEqual(voiceErrorView(new ApiError(404, { error: 'not_found', what: 'route' }, 'x')), { kind: 'daemon-too-old' })
  assert.deepEqual(voiceErrorView(new ApiError(404, {}, 'x')), { kind: 'daemon-too-old' })
  assert.deepEqual(voiceErrorView(new ApiError(404, { error: 'not_found', reason: 'bot_not_found' }, 'x')), { kind: 'reason', code: 'bot_not_found', status: 404 })
  assert.deepEqual(voiceErrorView(new ApiError(500, { error: 'boom' }, 'x')), { kind: 'unknown', raw: 'boom', status: 500 })
  assert.deepEqual(voiceErrorView(new TypeError('Failed to fetch')), { kind: 'network' })
  assert.equal(voiceRetryFor(new ApiError(404, { what: 'route' }, 'x')), null)
  assert.equal(voiceRetryFor(new ApiError(503, { reason: 'voice_disabled' }, 'x')), null)
})
