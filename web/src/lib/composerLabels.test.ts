import test from 'node:test'
import assert from 'node:assert/strict'
import { ATTACHMENT_FAILED_NOTICE, composerPlaceholder, sendButtonLabel, sendButtonTitle } from './composerLabels.ts'

const idle = { disabled: false, reason: '', queued: false }
const running = { disabled: false, reason: '這回合還在跑，送出會排到結束後', queued: true }
const stopped = { disabled: false, reason: 'Bot 沒在跑：送出會先啟動它，起來後自動送出', queued: true, autoStart: true }
const starting = { disabled: false, reason: '啟動中，起來後自動送出', queued: true }

test('沒在跑的 bot（autoStart）：不說「這回合還在跑」、送出鍵說會先啟動', () => {
  assert.doesNotMatch(composerPlaceholder(stopped, { phone: false, starting: false }), /還在跑/)
  assert.match(composerPlaceholder(stopped, { phone: false, starting: false }), /啟動/)
  assert.equal(sendButtonLabel(stopped, { phone: false, sending: false, uploading: false }), '啟動並送出')
  assert.equal(sendButtonLabel(stopped, { phone: true, sending: false, uploading: false }), '啟動送出')
  assert.doesNotMatch(sendButtonTitle(stopped, false) ?? '', /這回合結束/)
  assert.match(sendButtonTitle(stopped, false) ?? '', /啟動/)
})

test('回合中排隊、在等 bot 起來的排隊、閒著：字跟原本一樣', () => {
  assert.match(composerPlaceholder(running, { phone: false, starting: false }), /這回合還在跑/)
  assert.match(composerPlaceholder(starting, { phone: false, starting: true }), /bot 起來/)
  assert.equal(composerPlaceholder(running, { phone: true, starting: false }), '下一則訊息…')
  assert.equal(sendButtonLabel(running, { phone: false, sending: false, uploading: false }), '排隊送出')
  assert.equal(sendButtonLabel(running, { phone: true, sending: false, uploading: false }), '排隊')
  assert.equal(sendButtonLabel(idle, { phone: false, sending: false, uploading: false }), '送出')
  assert.equal(sendButtonTitle(running, false), '這回合結束後自動送出')
  assert.equal(sendButtonTitle(idle, false), undefined)
})

test('送出中／上傳中優先於其他字；鎖住時輸入框講原因', () => {
  assert.equal(sendButtonLabel(stopped, { phone: false, sending: true, uploading: false }), '送出中…')
  assert.equal(sendButtonLabel(running, { phone: false, sending: false, uploading: true }), '上傳中…')
  assert.equal(sendButtonTitle(stopped, true), '附件上傳中…')
  const locked = { disabled: true, reason: 'Run 狀態為 starting，尚無法送出訊息', queued: false }
  assert.match(composerPlaceholder(locked, { phone: false, starting: false }), /Run 狀態為 starting.*可以先打/)
})

test('#917 有附件上傳失敗：送出鍵說有附件失敗；送出中／上傳中優先，沒失敗時不變', () => {
  assert.equal(sendButtonLabel(idle, { phone: false, sending: false, uploading: false, failed: true }), '有附件上傳失敗')
  assert.equal(sendButtonLabel(running, { phone: true, sending: false, uploading: false, failed: true }), '有附件上傳失敗', '排隊字樣讓位給失敗')
  assert.equal(sendButtonLabel(idle, { phone: false, sending: true, uploading: false, failed: true }), '送出中…')
  assert.equal(sendButtonLabel(idle, { phone: false, sending: false, uploading: true, failed: true }), '上傳中…')
  assert.equal(sendButtonLabel(idle, { phone: false, sending: false, uploading: false, failed: false }), '送出')
  assert.equal(sendButtonTitle(idle, false, true), ATTACHMENT_FAILED_NOTICE)
  assert.match(ATTACHMENT_FAILED_NOTICE, /重試.*移除/)
  assert.equal(sendButtonTitle(idle, true, true), '附件上傳中…')
  assert.equal(sendButtonTitle(running, false, false), '這回合結束後自動送出')
})

test('noFiles 不提示拖放檔案', () => {
  assert.equal(composerPlaceholder(idle, { phone: false, starting: false, noFiles: true }), composerPlaceholder(idle, { phone: true, starting: false }))
})

test('agy 可插話：說補充，不說排隊；收不了才說排隊', () => {
  const open = { disabled: false, reason: '', queued: true, supplement: true }
  for (const phone of [true, false]) {
    assert.equal(composerPlaceholder(open, { phone, starting: false }), '補充這一回合…')
    const label = sendButtonLabel(open, { phone, sending: false, uploading: false })
    assert.equal(label, phone ? '補充' : '送出補充')
    assert.match(sendButtonLabel({ ...open, supplement: false }, { phone, sending: false, uploading: false }), /排隊/)
  }
  assert.doesNotMatch(sendButtonTitle(open, false) ?? '', /排隊|結束後/)
})

test('送出中且正在自動重試：送出鍵寫「重試中…」，不再寫「送出中…」', () => {
  assert.equal(sendButtonLabel(idle, { phone: false, sending: true, uploading: false, retrying: true }), '重試中…')
  assert.equal(sendButtonLabel(idle, { phone: false, sending: true, uploading: false }), '送出中…')
})

test('冷快取的提示字只取代閒置時的那一句', () => {
  const cold = '快取已冷，送出約耗 5h 9%'
  assert.equal(composerPlaceholder(idle, { phone: false, starting: false, cold }), cold)
  assert.equal(composerPlaceholder(idle, { phone: true, starting: false, cold }), cold)
  for (const state of [running, stopped, starting, { ...idle, disabled: true, reason: 'x' }, { ...running, supplement: true }])
    assert.equal(composerPlaceholder(state, { phone: false, starting: false, cold }), composerPlaceholder(state, { phone: false, starting: false }))
  assert.equal(composerPlaceholder(idle, { phone: true, starting: true, cold }), composerPlaceholder(idle, { phone: true, starting: true }))
})
