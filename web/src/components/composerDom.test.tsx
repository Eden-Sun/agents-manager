import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, imeEnter, keydown, mockApi, mount, settle, setupDom, teardownDom, typeInto, unmountAll, until } from '../testing/domHarness'
import type { FakeRequest } from '../testing/domHarness'
import { flush } from '../testing/flush'
import { advanceMockTime, sharedMock, virtualMockTime } from '../testing/sharedMock'
import { manualMockClock } from '../api/mockClock'
import { resetStoreForTest, useStore } from '../store/store'
import { ApiError } from '../api/types'
import { ATTACHMENT_FAILED_NOTICE } from '../lib/composerLabels'
import { ChatPanel } from './ChatPanel'
import { ComposerDraftBar } from './ComposerDraftBar'

virtualMockTime()
afterEach(async () => {
  await unmountAll()
  await advanceMockTime(10_000)
})
before(async () => {
  await setupDom()
  await advanceMockTime(10_000)
})
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const textarea = () => document.querySelector<HTMLTextAreaElement>('.composer textarea')!
const prompts = (requests: FakeRequest[]) => requests.filter((r) => r.method === 'POST' && /\/bots\/[^/]+\/prompt/.test(r.path))
const queuedBar = () => document.querySelector('.composer-queued-idle')

const mock = sharedMock

async function openChat(name: string) {
  const requests = mockApi(mock)
  await useStore.getState().refreshState()
  const bot = useStore.getState().bots.find((b) => b.name === name)!
  assert.ok(bot, `mock 要有 ${name}`)
  if (useStore.getState().runs[bot.id]?.state !== 'running') {
    await mock.request('POST', `/bots/${bot.id}/start`)
    await until(async () => {
      await useStore.getState().refreshState()
      return useStore.getState().runs[bot.id]?.state === 'running'
    }, `${name} running`)
  }
  useStore.getState().selectBot(bot.id)
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  await flush()
  return { requests, bot }
}

async function makeBusy(botId: string) {
  await mock.request('POST', `/bots/${botId}/prompt`, { text: 'slow job', client_request_id: `busy-${botId}-${Date.now()}` }).catch(() => {})
  await useStore.getState().loadMessages(botId)
  await flush()
}

test('IME 組字中的 Enter 不送出；組字結束後的 Enter 才送', { timeout: 30_000 }, async () => {
  const { requests } = await openChat('am-claude')
  await typeInto(textarea(), 'こんにちは')
  const composing = await imeEnter(textarea(), 'composing')
  assert.equal(composing.defaultPrevented, false, '組字中的 Enter 要留給輸入法')
  const webkit = await imeEnter(textarea(), 'keycode229')
  assert.equal(webkit.defaultPrevented, false, 'WebKit 在 compositionend 之後才送的 keyCode 229 也一樣')
  await flush()
  assert.equal(prompts(requests).length, 0, '沒送出任何 prompt')
  assert.equal(textarea().value, 'こんにちは', '字還在輸入框')

  const plain = await keydown(textarea(), 'Enter')
  assert.equal(plain.defaultPrevented, true)
  await flush()
  assert.equal(prompts(requests).length, 1)
  assert.equal((prompts(requests)[0].body as { text: string }).text, 'こんにちは')
})

test('#733 回合中按 Enter：請 daemon 排隊（queue_if_busy）、輸入框清空、出現「已排隊」；撤回放回輸入框', { timeout: 30_000 }, async () => {
  const { requests, bot } = await openChat('am-claude-2')
  await makeBusy(bot.id)
  await typeInto(textarea(), 'next question')
  await keydown(textarea(), 'Enter')
  await until(() => /next question/.test(queuedBar()?.textContent ?? ''), '已排隊的那一條（含 daemon 回讀的原文）')
  const body = prompts(requests).at(-1)!.body as { text: string; queue_if_busy?: boolean }
  assert.equal(body.text, 'next question')
  assert.equal(body.queue_if_busy, true, 'Enter 一律帶 queue_if_busy，是否排隊由 daemon 依忙碌與否決定')
  assert.match(queuedBar()!.textContent ?? '', /next question/)
  assert.equal(textarea().value, '', '送出後輸入框清空')

  const withdraw = [...queuedBar()!.querySelectorAll('button')].find((b) => b.textContent?.includes('撤回'))!
  await click(withdraw)
  await until(() => queuedBar() === null, '排隊條消失')
  assert.equal(textarea().value, 'next question', '撤回把字放回輸入框')
  assert.ok(requests.some((r) => r.method === 'POST' && /\/turns\/[^/]+\/withdraw/.test(r.path)), '真的打了 withdraw')
})

test('#733 撤回把附件卡片一起放回輸入框', { timeout: 30_000 }, async () => {
  const { requests, bot } = await openChat('am-codex')
  await makeBusy(bot.id)
  const input = document.querySelector<HTMLInputElement>('input[type=file]')!
  const file = new File([new Uint8Array([137, 80, 78, 71])], 'shot.png', { type: 'image/png' })
  Object.defineProperty(input, 'files', { value: [file], configurable: true })
  await act(async () => {
    input.dispatchEvent(new Event('change', { bubbles: true }))
  })
  await until(() => requests.some((r) => (r.body as { upload?: boolean } | undefined)?.upload) && document.querySelectorAll('.attach-thumb:not(.uploading)').length === 1, '附件上傳完（卡片不再是上傳中）')
  await typeInto(textarea(), 'see attached')
  await keydown(textarea(), 'Enter')
  await until(() => /附 1 個檔案/.test(queuedBar()?.textContent ?? ''), '已排隊（附 1 個檔案）')
  assert.equal(document.querySelectorAll('.attach-thumb').length, 0, '送出後附件卡片清掉')

  await click([...queuedBar()!.querySelectorAll('button')].find((b) => b.textContent?.includes('撤回'))!)
  await until(() => queuedBar() === null, '排隊條消失')
  assert.equal(textarea().value, 'see attached')
  await until(() => document.querySelectorAll('.attach-thumb').length === 1, '附件卡片放回輸入框')
})

test('#733 排隊的那一則落在 daemon：全新的 store（另一個分頁）讀回來看到同一則', { timeout: 30_000 }, async () => {
  const { bot } = await openChat('am-claude-2')
  await makeBusy(bot.id)
  await typeInto(textarea(), 'visible everywhere')
  await keydown(textarea(), 'Enter')
  await until(() => /visible everywhere/.test(queuedBar()?.textContent ?? ''), '已排隊')

  await unmountAll()
  useStore.setState({ messages: {}, turns: {}, loadedBots: {}, drafts: {} } as never)
  await useStore.getState().refreshState()
  useStore.getState().selectBot(bot.id)
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  await until(() => /visible everywhere/.test(queuedBar()?.textContent ?? ''), '另一個分頁也看到排隊中的那一則')
  assert.match(queuedBar()!.textContent ?? '', /visible everywhere/)
})

function failNextUpload(): () => void {
  const original = mock.upload.bind(mock)
  let armed = true
  mock.upload = (async (path: string, file: Blob, opts?: Parameters<typeof original>[2]) => {
    if (armed) {
      armed = false
      throw new ApiError(502, { error: 'upstream', message: 'mock: 寫入附件失敗' }, 'POST attachments failed (502)')
    }
    return original(path, file, opts)
  }) as typeof mock.upload
  return () => {
    mock.upload = original as typeof mock.upload
  }
}

async function dropFile(name: string) {
  const input = document.querySelector<HTMLInputElement>('input[type=file]')!
  const file = new File([new Uint8Array([137, 80, 78, 71])], name, { type: 'image/png' })
  Object.defineProperty(input, 'files', { value: [file], configurable: true })
  await act(async () => {
    input.dispatchEvent(new Event('change', { bubbles: true }))
  })
}

test('#917 附件上傳失敗後 Enter／送出鈕不送出、出現通知、失敗卡片與重試還在；重試成功後才帶該 id 送出', { timeout: 30_000 }, async () => {
  const restore = failNextUpload()
  try {
    const { requests } = await openChat('am-grok')
    await dropFile('shot.png')
    await until(() => document.querySelectorAll('.attach-thumb.failed').length === 1, '上傳失敗的卡片')
    const retryBtn = () => [...document.querySelectorAll('.attach-thumb button')].find((b) => b.textContent?.includes('重試'))
    assert.ok(retryBtn(), '失敗卡片有「重試」')

    await typeInto(textarea(), 'with a file')
    const sendBtn = document.querySelector<HTMLButtonElement>('.send-btn')!
    assert.equal(sendBtn.disabled, true, '有附件失敗時送出鈕 disabled')
    assert.match(sendBtn.title, /附件上傳失敗/)
    assert.match(sendBtn.textContent ?? '', /附件上傳失敗/)

    await keydown(textarea(), 'Enter')
    await flush()
    assert.equal(prompts(requests).length, 0, 'Enter 沒有送出 prompt')
    assert.equal(textarea().value, 'with a file', '字還在輸入框')
    assert.equal(document.querySelectorAll('.attach-thumb.failed').length, 1, '失敗卡片還在')
    assert.ok(retryBtn(), '「重試」還在')
    assert.ok(useStore.getState().notices.some((n) => n.kind === 'error' && n.text === ATTACHMENT_FAILED_NOTICE), '出現錯誤通知')

    await click(retryBtn()!)
    await until(() => document.querySelectorAll('.attach-thumb:not(.uploading):not(.failed)').length === 1, '重試成功')
    assert.equal(document.querySelector<HTMLButtonElement>('.send-btn')!.disabled, false)
    await keydown(textarea(), 'Enter')
    await until(() => prompts(requests).length === 1, '重試成功後送出')
    const body = prompts(requests)[0].body as { text: string; attachments?: string[] }
    assert.equal(body.text, 'with a file')
    assert.equal(body.attachments?.length, 1, 'prompt 帶了該附件 id')
  } finally {
    restore()
  }
})

test('插隊：附件還在上傳時不送、卡片還在；傳完才能插隊', { timeout: 30_000 }, async () => {
  let releaseUpload!: () => void
  const gate = new Promise<void>((resolve) => {
    releaseUpload = resolve
  })
  const original = mock.upload.bind(mock)
  mock.upload = (async (path: string, file: Blob, opts?: Parameters<typeof original>[2]) => {
    await gate
    return original(path, file, opts)
  }) as typeof mock.upload

  try {
    await useStore.getState().refreshState()
    const pid = useStore.getState().projects[0]?.id
    assert.ok(pid, '要有 project')
    await mock.request('POST', `/projects/${pid}/bots`, { name: 'am-claude-3', kind: 'claude' }).catch(() => {})
    const { requests, bot } = await openChat('am-claude-3')
    await makeBusy(bot.id)
    await typeInto(textarea(), 'urgent')
    await dropFile('big.png')
    await until(() => document.querySelectorAll('.attach-thumb.uploading').length === 1, '出現上傳中的卡片')
    const findSendNow = () => [...document.querySelectorAll<HTMLButtonElement>('.mini-btn')].find((b) => b.textContent?.includes('插隊'))
    assert.ok(findSendNow(), '找到插隊鈕')
    assert.equal(findSendNow()!.disabled, true, '附件上傳中插隊鈕 disabled')
    assert.equal(findSendNow()!.title, '附件上傳中…')

    releaseUpload()
    await until(() => document.querySelectorAll('.attach-thumb:not(.uploading):not(.failed)').length === 1, '上傳完成')
    assert.equal(findSendNow()!.disabled, false, '上傳完成後插隊鈕可按')

    await click(findSendNow()!)
    await until(() => prompts(requests).length > 0 && Boolean((prompts(requests).at(-1)!.body as { send_now?: boolean })?.send_now), '送出插隊請求')
    const lastPrompt = prompts(requests).at(-1)!.body as { text: string; send_now?: boolean; attachments?: string[] }
    assert.equal(lastPrompt.send_now, true)
    assert.equal(lastPrompt.attachments?.length, 1)
  } finally {
    releaseUpload?.()
    mock.upload = original as typeof mock.upload
  }
})

test('Office 類貼上文字不變成附件；只有 Files 的貼上仍收附件', { timeout: 30_000 }, async () => {
  const { requests } = await openChat('am-claude')
  const image = new File([new Uint8Array([1])], 'image.png', { type: 'image/png' })
  const paste = async (clipboardData: { files: File[]; types: string[]; getData(type: string): string }) => {
    const ev = new Event('paste', { bubbles: true, cancelable: true })
    Object.defineProperty(ev, 'clipboardData', { value: clipboardData })
    await act(async () => { textarea().dispatchEvent(ev) })
    return ev
  }

  const office = await paste({ files: [image], types: ['text/plain', 'text/html', 'text/rtf', 'Files'], getData: (type) => type === 'text/plain' ? 'A\tB' : '' })
  assert.equal(office.defaultPrevented, false)
  assert.equal(document.querySelector('.attach-tray'), null)
  assert.equal(requests.some((r) => r.method === 'POST' && /\/attachments/.test(r.path)), false)

  const filePaste = await paste({ files: [image], types: ['Files'], getData: () => '' })
  assert.equal(filePaste.defaultPrevented, true)
  assert.equal(document.querySelectorAll('.attach-tray .attach-thumb').length, 1)
})

async function untilCleared(botId: string, sendResult: () => unknown) {
  try {
    await until(() => textarea().value === '', '送出後輸入框清空', 2000)
  } catch (e) {
    const s = useStore.getState()
    throw new Error(
      `${(e as Error).message}；sendPrompt 回傳值=${JSON.stringify(sendResult())}；` +
        `草稿=${JSON.stringify(s.drafts[`bot:${botId}`] ?? null)}；回合狀態=${JSON.stringify(s.turns[botId] ?? null).slice(0, 400)}；` +
        `pending timer=${manualMockClock.pending}`,
    )
  }
}

test('送出期間加進來的附件留在托盤給下一則', { timeout: 30_000 }, async () => {
  mockApi(mock)
  await useStore.getState().refreshState()
  const pid = useStore.getState().bots.find((b) => b.name === 'am-claude-2')!.project_id
  await mock.request('POST', `/projects/${pid}/bots`, { name: 'am-claude-solo', kind: 'claude', model: 'opus', identity: 'cc0' })
  await useStore.getState().refreshState()
  const { requests, bot } = await openChat('am-claude-solo')
  const realSend = useStore.getState().sendPrompt
  let sendResult: unknown = '尚未呼叫'
  useStore.setState({
    sendPrompt: async (...args: Parameters<typeof realSend>) => {
      const ok = await realSend(...args)
      sendResult = ok
      return ok
    },
  } as never)
  const originalFetch = globalThis.fetch
  let releasePrompt!: () => void
  const promptGate = new Promise<void>((resolve) => { releasePrompt = resolve })
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method === 'POST' && /\/bots\/[^/]+\/prompt/.test(String(input))) await promptGate
    return originalFetch(input, init)
  }) as typeof fetch
  try {
    await typeInto(textarea(), 'hi')
    await keydown(textarea(), 'Enter')
    await until(() => textarea().disabled, '送出中的輸入框鎖住')
    await dropFile('late.png')
    await until(() => document.querySelector('.attach-thumb:not(.uploading)') !== null, '送出期間加入的附件上傳完成')
    releasePrompt()
    await until(() => prompts(requests).length === 1, '第一則 prompt 完成')
    await settle()
    await untilCleared(bot.id, () => sendResult)
    assert.equal(textarea().value, '')
    assert.equal(document.querySelectorAll('.attach-tray .attach-thumb').length, 1)
    const first = prompts(requests)[0].body as { attachments?: string[] }
    assert.equal(first.attachments, undefined, '送出期間才加入的檔案不會帶進第一則')

    await typeInto(textarea(), 'next')
    await keydown(textarea(), 'Enter')
    await until(() => prompts(requests).length === 2, '第二則 prompt 完成')
    const second = prompts(requests)[1].body as { attachments?: string[] }
    assert.equal(second.attachments?.length, 1)
    assert.ok(second.attachments?.[0])
  } finally {
    releasePrompt()
    globalThis.fetch = originalFetch
    useStore.setState({ sendPrompt: realSend } as never)
  }
})

test('清掉再送我這則：附件上傳中／失敗時 disabled', { timeout: 30_000 }, async () => {
  useStore.setState({
    composerDrafts: {
      b1: { draft: 'stuck', token: 't', truncated: false, actions: ['submit', 'clear'] },
    },
  })

  await mount(<ComposerDraftBar botId="b1" text="mine" attachments={[]} attachmentsBlocked="uploading" onSent={() => {}} onEdit={() => {}} />)
  let clearBtn = [...document.querySelectorAll<HTMLButtonElement>('button')].find((b) => b.textContent?.includes('清掉再送'))!
  let submitBtn = [...document.querySelectorAll<HTMLButtonElement>('button')].find((b) => b.textContent?.includes('送出框裡那段'))!
  assert.equal(clearBtn.disabled, true)
  assert.match(clearBtn.title, /上傳/)
  assert.equal(submitBtn.disabled, false)

  await unmountAll()
  await mount(<ComposerDraftBar botId="b1" text="mine" attachments={[]} attachmentsBlocked="failed" onSent={() => {}} onEdit={() => {}} />)
  clearBtn = [...document.querySelectorAll<HTMLButtonElement>('button')].find((b) => b.textContent?.includes('清掉再送'))!
  submitBtn = [...document.querySelectorAll<HTMLButtonElement>('button')].find((b) => b.textContent?.includes('送出框裡那段'))!
  assert.equal(clearBtn.disabled, true)
  assert.match(clearBtn.title, /失敗/)
  assert.equal(submitBtn.disabled, false)

  await unmountAll()
  await mount(<ComposerDraftBar botId="b1" text="mine" attachments={[]} attachmentsBlocked={null} onSent={() => {}} onEdit={() => {}} />)
  clearBtn = [...document.querySelectorAll<HTMLButtonElement>('button')].find((b) => b.textContent?.includes('清掉再送'))!
  submitBtn = [...document.querySelectorAll<HTMLButtonElement>('button')].find((b) => b.textContent?.includes('送出框裡那段'))!
  assert.equal(clearBtn.disabled, false)
  assert.equal(submitBtn.disabled, false)
})

test('沒有進行中回合但狀態卡住時也顯示「解除卡對話」', { timeout: 30_000 }, async () => {
  const { bot } = await openChat('am-claude')
  const unlockBtn = () =>
    [...document.querySelectorAll<HTMLButtonElement>('button')].find((b) => b.textContent?.trim() === '解除卡對話')
  assert.equal(unlockBtn(), undefined)
  for (const status of ['blocked', 'unknown', 'working'] as const) {
    await act(async () => {
      const run = useStore.getState().runs[bot.id]
      assert.ok(run)
      useStore.setState({ runs: { ...useStore.getState().runs, [bot.id]: { ...run, agent_status: status } } })
    })
    await until(() => Boolean(unlockBtn()), `狀態 ${status} 時出現解除卡對話`)
    assert.equal(unlockBtn()?.disabled, false)
  }
  await act(async () => {
    const run = useStore.getState().runs[bot.id]
    assert.ok(run)
    useStore.setState({ runs: { ...useStore.getState().runs, [bot.id]: { ...run, agent_status: 'idle' } } })
  })
  await until(() => !unlockBtn(), '狀態回 idle 後解除卡對話消失')
})

