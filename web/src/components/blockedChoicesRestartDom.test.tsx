import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { act, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import type { Run, TerminalSnapshot } from '../api/types.ts'
import { ApiError } from '../api/types.ts'
import { parseChoiceMenu } from '../lib/tuiChoices.ts'
import { BlockedChoices } from './BlockedChoices.tsx'
import { BlockedDraft } from './BlockedDraft.tsx'

const { resetStoreForTest, useStore } = await import('../store/store.ts')

before(setupDom)
afterEach(unmountAll)
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const SCREEN = readFileSync(new URL('../lib/__fixtures__/claude-askq-preview-213x55.txt', import.meta.url), 'utf8')
const SURVEY_FIRST = [
  '─'.repeat(60),
  '←  ☐ 編輯方式  ☐ 功能  ✔ Submit  →',
  '',
  '文章是誰寫、怎麼上稿？',
  '',
  '❯ 1. [ ] 非工程師要能自己發',
  '  2. [ ] 工程師改 Markdown',
  '',
  'Enter to select · Tab/Arrow keys to navigate · Esc to cancel',
].join('\n')
const SURVEY_SECOND = SURVEY_FIRST.replace('文章是誰寫、怎麼上稿？', '除了看文章，還需要哪些功能？').replace(
  '非工程師要能自己發',
  '站內搜尋、分類、標籤',
).replace('工程師改 Markdown', '訂閱電子報')

const mismatch = () => new ApiError(409, { error: 'conflict', reason: 'run mismatch', run_id: 'r2' }, 'conflict')

test('選單作答：run 已換，這一下不重送、不再送任何鍵，畫面說 bot 重啟過', async () => {
  resetStoreForTest()
  const menu = parseChoiceMenu(SCREEN)
  assert.ok(menu)
  const pins: (string | null | undefined)[] = []
  await act(() =>
    useStore.setState({
      runs: { b1: { id: 'r1' } as Run },
      notices: [],
      readTerminal: async () => ({ text: SCREEN, run_id: 'r1' }) as TerminalSnapshot,
      sendKeys: async (_botId: string, _keys: string[], pin?: string | null) => {
        pins.push(pin)
        throw mismatch()
      },
    } as never),
  )
  const root = await mount(<BlockedChoices botId="b1" menu={menu} />)
  await act(() => root.querySelector<HTMLButtonElement>('.bc-item')!.click())
  await until(() => root.querySelector('[role="status"]')?.textContent?.includes('重啟過') === true, '重啟提示出現')
  assert.deepEqual(pins, ['r1'], '按鍵帶著看到的 run 送一次，沒有重送到新 run')
})

test('問卷作答：分頁已預載後 run 換了，第一顆作答鍵就停，後面的步驟都不送', async () => {
  resetStoreForTest()
  const menu = parseChoiceMenu(SURVEY_FIRST)
  assert.ok(menu)
  let tab = 0
  const pins: (string | null | undefined)[] = []
  let sends = 0
  const sent: string[][] = []
  let refused = -1
  await act(() =>
    useStore.setState({
      runs: { b1: { id: 'r1' } as Run },
      notices: [],
      readTerminal: async () => ({ text: tab === 0 ? SURVEY_FIRST : SURVEY_SECOND, run_id: 'r1' }) as TerminalSnapshot,
      sendKeys: async (_botId: string, keys: string[], pin?: string | null) => {
        pins.push(pin)
        sent.push(keys)
        if (sends++ < 2) {
          tab = keys[0] === 'right' ? 1 : 0
          return
        }
        if (refused < 0) refused = sent.length - 1
        throw mismatch()
      },
    } as never),
  )
  const root = await mount(<BlockedDraft botId="b1" menu={menu} />)
  await until(() => root.querySelector<HTMLButtonElement>('.bc-submit') !== null, '問卷預載完成')
  assert.equal(sends, 2, '預載只送出左右導覽鍵')
  await act(() => root.querySelectorAll<HTMLButtonElement>('.bc-item')[0]!.click())
  await act(() => root.querySelector<HTMLButtonElement>('.bc-submit')!.click())
  await until(() => root.querySelector('[role="status"]')?.textContent?.includes('重啟過') === true, '重啟提示出現')
  assert.ok(refused >= 2, '作答的第一顆鍵被拒')
  assert.equal(
    sent.slice(refused + 1).some((keys) => keys.includes('enter')),
    false,
    '被拒之後不再送出作答的 Enter',
  )
  assert.ok(pins.every((p) => p === 'r1'), '每一顆鍵都帶著看到的 run')
})

test('舊的 run 快照：快照是 r0、現在的 run 是 r1，第一下就拒絕、不送任何鍵，並重新整理 run', async () => {
  resetStoreForTest()
  const menu = parseChoiceMenu(SCREEN)
  assert.ok(menu)
  const pins: (string | null | undefined)[] = []
  let refreshed = 0
  await act(() =>
    useStore.setState({
      runs: { b1: { id: 'r1' } as Run },
      notices: [],
      readTerminal: async () => ({ text: SCREEN, run_id: 'r1' }) as TerminalSnapshot,
      refreshState: async () => void refreshed++,
      sendKeys: async (_botId: string, _keys: string[], pin?: string | null) => {
        pins.push(pin)
      },
    } as never),
  )
  const root = await mount(<BlockedChoices botId="b1" menu={menu} runId="r0" />)
  await act(() => root.querySelector<HTMLButtonElement>('.bc-item')!.click())
  await until(() => root.querySelector('[role="status"]')?.textContent?.includes('重啟過') === true, '重啟提示出現')
  assert.deepEqual(pins, [], '舊快照的答案不送到新 run')
  assert.equal(refreshed, 1, '換了 run 就重新整理')
})

test('store 的 run 過期：第一下被拒並顯示重啟提示、重新整理；第二下送到新的 run', async () => {
  resetStoreForTest()
  const menu = parseChoiceMenu(SCREEN)
  assert.ok(menu)
  const pins: (string | null | undefined)[] = []
  let refreshed = 0
  await act(() =>
    useStore.setState({
      runs: { b1: { id: 'r0' } as Run },
      notices: [],
      readTerminal: async () => ({ text: SCREEN, run_id: 'r1' }) as TerminalSnapshot,
      refreshState: async () => {
        refreshed++
        useStore.setState({ runs: { b1: { id: 'r1' } as Run } } as never)
      },
      sendKeys: async (_botId: string, _keys: string[], pin?: string | null) => {
        pins.push(pin)
      },
    } as never),
  )
  const root = await mount(<BlockedChoices botId="b1" menu={menu} />)
  await act(() => root.querySelector<HTMLButtonElement>('.bc-item')!.click())
  await until(() => root.querySelector('[role="status"]')?.textContent?.includes('重啟過') === true, '第一下的重啟提示出現')
  assert.deepEqual(pins, [], '第一下沒有送出任何鍵')
  assert.equal(refreshed, 1)
  await act(() => root.querySelector<HTMLButtonElement>('.bc-item')!.click())
  await until(() => pins.length > 0, '第二下送出')
  assert.equal(pins[0], 'r1', '第二下送到新的 run')
})
