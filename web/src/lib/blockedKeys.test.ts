import test from 'node:test'
import assert from 'node:assert/strict'
import { blockedKeyAction, passthroughLive, type BlockedKeyContext } from './blockedKeys.ts'
import { isDangerousRmScreen } from './dangerousRm.ts'
import { readFileSync } from 'node:fs'
import { join } from 'node:path'

const ctx = (over: Partial<BlockedKeyContext> = {}): BlockedKeyContext => ({
  passthrough: false,
  dangerous: false,
  inside: false,
  tag: 'body',
  key: '1',
  defaultPrevented: false,
  ...over,
})

test('直通關著時打字不會送進 pane，Esc 用來關視窗', () => {
  assert.equal(blockedKeyAction(ctx({ key: '1' })), 'browser')
  assert.equal(blockedKeyAction(ctx({ key: 'y' })), 'browser')
  assert.equal(blockedKeyAction(ctx({ key: 'Enter' })), 'browser')
  assert.equal(blockedKeyAction(ctx({ key: 'Escape' })), 'close')
  assert.equal(blockedKeyAction(ctx({ key: 'Escape', defaultPrevented: true })), 'browser')
})

test('直通打開才送進 pane；Esc 也送進去（所以關閉只剩 ✕）', () => {
  assert.equal(blockedKeyAction(ctx({ passthrough: true, key: '1' })), 'pane')
  assert.equal(blockedKeyAction(ctx({ passthrough: true, key: 'Escape' })), 'pane')
})

test('防誤刪框：就算直通打開也一律不送進 pane（#423：只有使用者本人能核准）', () => {
  assert.equal(passthroughLive(true, true), false)
  assert.equal(blockedKeyAction(ctx({ passthrough: true, dangerous: true, key: '1' })), 'browser')
  assert.equal(blockedKeyAction(ctx({ passthrough: true, dangerous: true, key: 'Enter' })), 'browser')
  assert.equal(blockedKeyAction(ctx({ passthrough: true, dangerous: true, key: 'Escape' })), 'close')
})

test('視窗裡的輸入框與按鈕照舊留住鍵盤，不被直通吃掉', () => {
  for (const tag of ['input', 'textarea', 'select']) {
    assert.equal(blockedKeyAction(ctx({ passthrough: true, inside: true, tag, key: 'a' })), 'browser', tag)
  }
  assert.equal(blockedKeyAction(ctx({ passthrough: true, inside: true, tag: 'button', key: 'Enter' })), 'browser')
  assert.equal(blockedKeyAction(ctx({ passthrough: true, inside: true, tag: 'button', key: ' ' })), 'browser')
  assert.equal(blockedKeyAction(ctx({ passthrough: true, key: 'Tab' })), 'browser')
  assert.equal(blockedKeyAction(ctx({ passthrough: true, inside: true, tag: 'button', key: '1' })), 'pane')
})

const fixture = (name: string) =>
  readFileSync(join(import.meta.dirname, '__fixtures__', name), 'utf8')

test('#423 的真畫面認得出來；一般畫面與引用原文不算', () => {
  assert.equal(isDangerousRmScreen(fixture('claude-2.1.281-dangerous-rm.txt')), true)
  assert.equal(isDangerousRmScreen(fixture('claude-2.1.281-dangerous-rm-one-row.txt')), true)
  assert.equal(isDangerousRmScreen(fixture('claude-2.1.281-dangerous-rm-auto-denied.txt')), false)
  assert.equal(isDangerousRmScreen(fixture('claude-2.1.358-unverified-rm.txt')), true)
  assert.equal(isDangerousRmScreen(fixture('claude-2.1.358-rmdir.txt')), true)
  assert.equal(isDangerousRmScreen(fixture('claude-2.1.358-shell-c-unchecked.txt')), true)
  assert.equal(isDangerousRmScreen(fixture('claude-2.1.358-shell-c-denied.txt')), false)
  for (const cols of ['', '-50cols', '-40cols', '-34cols']) {
    assert.equal(isDangerousRmScreen(fixture(`claude-2.1.358-rm-long-warning${cols}.txt`)), true, cols)
  }
  const denied = fixture('claude-2.1.358-shell-c-denied.txt')
  assert.equal(isDangerousRmScreen(denied.replace(' Bash command\n', '⏺ Dangerous rm operation on critical path: /\n Bash command\n')), false)
  const notRuledOut = fixture('claude-2.1.358-rm-not-ruled-out.txt')
  assert.equal(isDangerousRmScreen(notRuledOut), true)
  for (const text of [
    'Dangerous rm operation not ruled out — checking the command took too long',
    'Checking this command took too long, and it may remove files. This requires explicit approval.',
    'This command could not be\n │ checked for dangerous rm operations: the shell may read it differently than it was parsed.',
  ]) {
    const shown = notRuledOut.replace(/Dangerous rm operation not ruled out .*/, text)
    assert.ok(shown.includes(text))
    assert.equal(isDangerousRmScreen(shown), true, text)
  }
  assert.equal(isDangerousRmScreen(null), false)
  assert.equal(isDangerousRmScreen(''), false)
  assert.equal(isDangerousRmScreen('Do you want to proceed?\n❯ 1. Yes\n  2. No\n'), false)
  assert.equal(isDangerousRmScreen('│ Dangerous rm operation on target: x\nsomething else\n'), false)
})

test('桌機非模態：焦點在視窗外時按鍵一律留給瀏覽器，焦點在裡面照舊', () => {
  for (const key of ['1', 'Escape', 'Enter']) {
    assert.equal(blockedKeyAction(ctx({ floating: true, passthrough: true, key })), 'browser', key)
    assert.equal(blockedKeyAction(ctx({ floating: true, key })), 'browser', key)
  }
  assert.equal(blockedKeyAction(ctx({ floating: true, inside: true, tag: 'pre', passthrough: true, key: '1' })), 'pane')
  assert.equal(blockedKeyAction(ctx({ floating: true, inside: true, tag: 'pre', key: 'Escape' })), 'close')
})
