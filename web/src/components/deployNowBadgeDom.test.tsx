import test, { after, afterEach, before, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, mount, settle, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { DeployNowBadge } from './DeployNowBadge'
import { setLangOverride, type Lang } from '../lib/i18n'
import { resetStoreForTest } from '../store/store'
import { rawTransport } from '../api/index'
import { toDeployWait } from '../api/deployWait'
import { setDeployStatus, setDeployWait } from '../store/deployWait'
import type { DeployWhatsNew } from '../api/whatsNew'
import type { DeployStatus } from '../lib/deployNow'

before(async () => {
  await setupDom()
})

after(async () => {
  setLangOverride(null)
  resetStoreForTest()
  await teardownDom()
})

beforeEach(() => {
  setLangOverride(null)
  resetStoreForTest()
})

afterEach(async () => {
  await unmountAll()
  await settle()
  setLangOverride(null)
  setDeployStatus(null)
})

function makeStatus(overrides: Partial<DeployStatus> = {}): DeployStatus {
  return {
    live_sha: 'aaaa11112',
    target_sha: '9f3c2a1d0b7e4c5f8a6d2e1f0c9b8a7d6e5f4c3b',
    target_short: '9f3c2a1d',
    behind: 4,
    code_commits: 2,
    code_changed: true,
    commits: [
      { sha: '9f3c2a1', subject: 'feat(web): simplify deploy dialog' },
      { sha: '5e8d7c6', subject: 'fix(daemon): keep queued prompts' },
      { sha: '2b4a6c8', subject: 'perf(web): faster scrollback' },
      { sha: '1a3b5c7', subject: 'refactor(web): share whats-new hook' },
    ],
    commits_truncated: false,
    running: null,
    working: [{ bot_id: 'b1', name: 'worker-1' }],
    log_path: '/tmp/daemon-update.log',
    kick_ready: true,
    error: null,
    last_attempt: null,
    auto_decision: null,
    ...overrides,
  }
}

test('summary is fetched before the dialog opens; opening shows it at once without a second fetch', async () => {
  const status = makeStatus()
  const calls: Array<{ from: string | null; to?: string | null; lang: Lang; retry?: boolean }> = []
  await mount(
    <DeployNowBadge
      fetchStatus={async () => ({ status, offline: false })}
      fetchWhatsNew={async (from, lang, opts) => {
        calls.push({ from, to: opts?.to, lang, retry: opts?.retry })
        return {
          from: 'aaaa11112',
          to: '9f3c2a1d0',
          lang,
          source: 'summary',
          items: ['簡化立即部署確認框', '修正重新連線提示', '改善清單捲動效能', '調整窄螢幕版面'],
          total: 4,
          more: 0,
        }
      }}
    />,
  )
  await settle()
  assert.equal(calls.length, 1, 'summary is prefetched while the dialog is still closed')
  assert.deepEqual(calls[0], { from: status.live_sha, to: status.target_sha, lang: 'zh-TW', retry: undefined })

  const badge = document.querySelector<HTMLButtonElement>('.deploy-badge')!
  assert.ok(badge)
  await click(badge)
  await settle()

  assert.equal(calls.length, 1, 'opening the dialog does not fetch again')
  assert.equal(document.querySelector('.deploy-whats-new-loading'), null)

  const dialog = document.querySelector('.deploy-confirm')!
  assert.ok(dialog)
  assert.match(dialog.textContent ?? '', /簡化立即部署確認框/)
  assert.ok(!dialog.textContent?.includes('為什麼還沒自動部署'))
  assert.ok(!dialog.textContent?.includes('不等排程'))
  assert.ok(!dialog.textContent?.includes('working'))
  assert.ok(!dialog.textContent?.includes('線上'))
  assert.equal(dialog.querySelector('.deploy-ci-line'), null)
  assert.equal(dialog.querySelector('.deploy-last'), null)
  assert.equal(dialog.querySelector('.deploy-working'), null)

  const expand = dialog.querySelector<HTMLButtonElement>('.deploy-wn-expand')!
  assert.ok(expand)
  assert.equal(expand.textContent, '還有 1 項')
  await click(expand)
  await settle()
  assert.match(dialog.textContent ?? '', /調整窄螢幕版面/)
})

test('fallback shows translate button with retry=1 and transitions to summary', async () => {
  const status = makeStatus()
  let reply: DeployWhatsNew = {
    from: 'aaaa11112',
    to: '9f3c2a1d0',
    lang: 'zh-TW',
    source: 'fallback',
    items: ['simplify deploy dialog', 'keep queued prompts'],
    total: 2,
    more: 0,
  }
  const retries: boolean[] = []
  await mount(
    <DeployNowBadge
      fetchStatus={async () => ({ status, offline: false })}
      autoRetryDelayMs={60_000}
      fetchWhatsNew={async (_from, lang, opts) => {
        if (opts?.retry) {
          retries.push(true)
          reply = {
            from: 'aaaa11112',
            to: '9f3c2a1d0',
            lang,
            source: 'summary',
            items: ['簡化部署視窗', '保留排隊訊息'],
            total: 2,
            more: 0,
          }
        }
        return reply
      }}
    />,
  )
  await settle()
  await click(document.querySelector<HTMLButtonElement>('.deploy-badge')!)
  await settle()

  const translateBtn = document.querySelector<HTMLButtonElement>('.deploy-wn-translate')!
  assert.equal(translateBtn.textContent, '翻譯')
  await click(translateBtn)
  await settle()
  assert.deepEqual(retries, [true])
  assert.match(document.querySelector('.deploy-confirm')?.textContent ?? '', /簡化部署視窗/)
  assert.equal(document.querySelector('.deploy-wn-translate'), null)
})

test('request failure falls back to cleaned status.commits (max 5 + more)', async () => {
  const status = makeStatus({
    behind: 7,
    commits_truncated: false,
    commits: [
      { sha: '1', subject: 'feat(web): first item' },
      { sha: '2', subject: 'fix(daemon): second item' },
      { sha: '3', subject: 'perf: third item' },
      { sha: '4', subject: 'fix(web)!: fourth item' },
      { sha: '5', subject: 'feat(api): fifth item' },
      { sha: '6', subject: 'fix(web): sixth item' },
      { sha: '7', subject: 'feat(web): seventh item' },
    ],
  })
  await mount(
    <DeployNowBadge
      fetchStatus={async () => ({ status, offline: false })}
      fetchWhatsNew={async () => null}
    />,
  )
  await settle()
  await click(document.querySelector<HTMLButtonElement>('.deploy-badge')!)
  await settle()

  const items = [...document.querySelectorAll('.deploy-wn-list li')]
  assert.equal(items.length, 6, '5 cleaned items + 1 more line')
  assert.equal(items[0].textContent, 'first item')
  assert.equal(items[3].textContent, 'fourth item')
  assert.equal(items[5].textContent, '還有 2 項')
})

test('warnings and non-passed CI tag appear only when they apply; English mode requests en without translate button', async () => {
  const status = makeStatus({
    kick_ready: false,
    last_attempt: {
      sha: '9f3c2a1d0b7e4c5f8a6d2e1f0c9b8a7d6e5f4c3b',
      started_at: '2026-12-28T02:00:00.000Z',
      finished_at: '2026-12-28T02:02:00.000Z',
      outcome: 'rolled_back',
      stage: 'verify',
      reason: 'health check failed',
      detail: null,
    },
    auto_decision: {
      checked_at: '2026-12-28T02:05:00.000Z',
      next_check_at: null,
      outcome: 'waiting_ci',
      stage: null,
      detail: null,
      message: null,
      head_sha: '9f3c2a1d0b7e4c5f8a6d2e1f0c9b8a7d6e5f4c3b',
      live_sha: 'aaaa11112',
      target_sha: null,
      candidates: [{ sha: '9f3c2a1d0b7e4c5f8a6d2e1f0c9b8a7d6e5f4c3b', state: 'pending' }],
      stale: false,
    },
  })
  await act(async () => {
    setLangOverride('en')
  })
  const langs: Lang[] = []
  await mount(
    <DeployNowBadge
      fetchStatus={async () => ({ status, offline: false })}
      autoRetryDelayMs={60_000}
      fetchWhatsNew={async (_from, lang) => {
        langs.push(lang)
        return {
          from: 'aaaa11112',
          to: '9f3c2a1d0',
          lang,
          source: 'fallback',
          items: ['simplify deploy dialog'],
          total: 1,
          more: 0,
        }
      }}
    />,
  )
  await settle()
  await click(document.querySelector<HTMLButtonElement>('.deploy-badge')!)
  await settle()

  assert.deepEqual(langs, ['en'])
  const dialog = document.querySelector('.deploy-confirm')!
  assert.equal(dialog.querySelector('.deploy-wn-translate'), null, 'no translate button in English mode')
  assert.match(dialog.querySelector('.deploy-ci-line')?.textContent ?? '', /Running/)
  assert.match(dialog.querySelector('.deploy-last')?.textContent ?? '', /rolled back/)
  const warns = [...dialog.querySelectorAll('.deploy-working')].map((el) => el.textContent ?? '')
  assert.equal(warns.length, 2, 'sameTarget + kick_ready warnings both shown')
  assert.ok(warns.some((w) => w.includes('same commit')))
  assert.ok(warns.some((w) => w.includes('daemon-update-kick.sh')))
  const confirmBtn = [...document.querySelectorAll<HTMLButtonElement>('button')].find((b) => b.textContent === 'Deploy now')
  assert.equal(confirmBtn?.disabled, true, 'confirm stays disabled when kick_ready=false')
})

test('a new target_sha triggers exactly one new fetch', async () => {
  let cur = makeStatus()
  const calls: Array<{ from: string | null; to?: string | null }> = []
  await mount(
    <DeployNowBadge
      fetchStatus={async () => ({ status: cur, offline: false })}
      fetchWhatsNew={async (from, lang, opts) => {
        calls.push({ from, to: opts?.to })
        return {
          from: 'aaaa11112',
          to: opts?.to ?? '',
          lang,
          source: 'summary',
          items: [`summary for ${opts?.to}`],
          total: 1,
          more: 0,
        }
      }}
    />,
  )
  await settle()
  assert.equal(calls.length, 1)

  cur = makeStatus({ target_sha: 'bbbb22223d6e5f8a6d2e1f0c9b8a7d6e5f4c3b2', target_short: 'bbbb2222' })
  await click(document.querySelector<HTMLButtonElement>('.deploy-badge')!)
  await settle()

  assert.equal(calls.length, 2, 'one new fetch for the new target')
  assert.equal(calls[1].to, 'bbbb22223d6e5f8a6d2e1f0c9b8a7d6e5f4c3b2')
  assert.match(document.querySelector('.deploy-confirm')?.textContent ?? '', /summary for bbbb2222/)
})

test('no fetch while a deploy is running', async () => {
  const calls: unknown[] = []
  await mount(
    <DeployNowBadge
      fetchStatus={async () => ({ status: makeStatus({ running: { kind: 'requested', sha: '9f3c2a1d' } }), offline: false })}
      fetchWhatsNew={async (...args: unknown[]) => {
        calls.push(args)
        return null
      }}
    />,
  )
  await settle()
  assert.ok(document.querySelector('.deploy-badge'))
  assert.equal(calls.length, 0)
})

test('手機擋著更新時，立即部署確認框裡有「先等」可解除手機保留', async () => {
  const calls: [string, string, unknown][] = []
  const orig = rawTransport.request
  rawTransport.request = (async (m: string, p: string, b?: unknown) => {
    calls.push([m, p, b])
    return {
      id: 'w1',
      commit: 'abcdef1234567',
      since: new Date().toISOString(),
      waited_secs: 0,
      blockers: [],
      escalates_at: null,
      user_escalated: false,
      interrupt_call: false,
      dismissed: true,
      notified: true,
      phase: 'waiting',
      rev: 2,
      summary: '',
    }
  }) as typeof rawTransport.request
  try {
    await act(async () =>
      setDeployWait(
        toDeployWait({
          id: 'w1',
          commit: 'abcdef1234567',
          since: new Date().toISOString(),
          waited_secs: 0,
          blockers: [{ bot_id: null, name: '手機', why: 'phone' }],
          escalates_at: null,
          user_escalated: false,
          dismissed: false,
          notified: true,
          phase: 'waiting',
          rev: 1,
          summary: '',
        }),
      ),
    )
    await mount(
      <DeployNowBadge
        fetchStatus={async () => ({ status: makeStatus(), offline: false })}
        fetchWhatsNew={async (_from, lang) => ({ from: '', to: '', lang, source: 'summary', items: [], total: 0, more: 0 })}
      />,
    )
    await settle()
    await click(document.querySelector<HTMLButtonElement>('.deploy-badge')!)
    await settle()
    const dismissBtn = [...document.querySelectorAll<HTMLButtonElement>('.deploy-confirm button')].find((b) => b.textContent?.trim() === '先等')
    assert.ok(dismissBtn, '確認框裡有「先等」')
    await click(dismissBtn!)
    await settle()
    assert.deepEqual(calls, [['POST', '/deploy/wait/dismiss', { id: 'w1' }]])
    assert.equal(document.querySelector('.deploy-confirm'), null, '對話框關掉')
  } finally {
    rawTransport.request = orig
    setDeployWait(null)
    setDeployStatus(null)
  }
})

const heldWait = (blockers: Array<{ bot_id: string | null; name: string; why: string }>) =>
  toDeployWait({
    id: 'w1',
    commit: 'abcdef1234567',
    since: new Date().toISOString(),
    waited_secs: 0,
    blockers,
    escalates_at: null,
    user_escalated: false,
    dismissed: false,
    notified: true,
    phase: 'waiting',
    rev: 1,
    summary: '',
  })

const escalateReply = (b?: { interrupt_call?: boolean }) => ({
  id: 'w1',
  commit: 'abcdef1234567',
  since: new Date().toISOString(),
  waited_secs: 0,
  blockers: [],
  escalates_at: null,
  user_escalated: true,
  interrupt_call: b?.interrupt_call === true,
  dismissed: false,
  notified: true,
  phase: 'waiting',
  rev: 2,
  summary: '',
})

const findBtn = (label: string) => [...document.querySelectorAll<HTMLButtonElement>('button')].find((b) => b.textContent?.trim() === label)

const mountBadge = async () => {
  await mount(
    <DeployNowBadge
      fetchStatus={async () => ({ status: makeStatus(), offline: false })}
      fetchWhatsNew={async (_from, lang) => ({ from: '', to: '', lang, source: 'summary', items: [], total: 0, more: 0 })}
    />,
  )
  await settle()
  await click(document.querySelector<HTMLButtonElement>('.deploy-badge')!)
  await settle()
}

test('手機保留時，確認框裡的「現在換版」在通話中先問，答「仍要換版」才帶中斷旗標', async () => {
  const calls: [string, string, unknown][] = []
  const orig = rawTransport.request
  rawTransport.request = (async (m: string, p: string, b?: { interrupt_call?: boolean }) => {
    calls.push([m, p, b])
    return escalateReply(b)
  }) as typeof rawTransport.request
  try {
    await act(async () =>
      setDeployWait(
        heldWait([
          { bot_id: null, name: '手機', why: 'phone' },
          { bot_id: 'b1', name: 'alpha', why: 'call' },
        ]),
      ),
    )
    await mountBadge()
    const swapBtn = [...document.querySelectorAll<HTMLButtonElement>('.deploy-confirm button')].find((b) => b.textContent?.trim() === '現在換版')
    assert.ok(swapBtn, '確認框裡有「現在換版」')
    await click(swapBtn!)
    await settle()
    assert.ok(document.body.textContent!.includes('「alpha」正在通話，現在換版會中斷通話。'), '先問會不會中斷通話')
    assert.deepEqual(calls, [], '還沒回答就什麼都不送')
    await click(findBtn('仍要換版')!)
    await settle()
    assert.deepEqual(calls, [['POST', '/deploy/wait/escalate', { id: 'w1', interrupt_call: true }]])
    assert.equal(document.querySelector('.deploy-confirm'), null, '對話框關掉')
  } finally {
    rawTransport.request = orig
    setDeployWait(null)
    setDeployStatus(null)
  }
})

test('手機保留時，確認框裡的「現在換版」答「等掛斷再換」只送不帶旗標的放寬', async () => {
  const calls: [string, string, unknown][] = []
  const orig = rawTransport.request
  rawTransport.request = (async (m: string, p: string, b?: { interrupt_call?: boolean }) => {
    calls.push([m, p, b])
    return escalateReply(b)
  }) as typeof rawTransport.request
  try {
    await act(async () =>
      setDeployWait(
        heldWait([
          { bot_id: null, name: '手機', why: 'phone' },
          { bot_id: 'b1', name: 'alpha', why: 'call' },
        ]),
      ),
    )
    await mountBadge()
    const swapBtn = [...document.querySelectorAll<HTMLButtonElement>('.deploy-confirm button')].find((b) => b.textContent?.trim() === '現在換版')
    assert.ok(swapBtn, '確認框裡有「現在換版」')
    await click(swapBtn!)
    await settle()
    await click(findBtn('等掛斷再換')!)
    await settle()
    assert.deepEqual(calls, [['POST', '/deploy/wait/escalate', { id: 'w1' }]])
  } finally {
    rawTransport.request = orig
    setDeployWait(null)
    setDeployStatus(null)
  }
})

test('只有手機在擋時，確認框裡的「現在換版」直接送出放寬', async () => {
  const calls: [string, string, unknown][] = []
  const orig = rawTransport.request
  rawTransport.request = (async (m: string, p: string, b?: { interrupt_call?: boolean }) => {
    calls.push([m, p, b])
    return escalateReply(b)
  }) as typeof rawTransport.request
  try {
    await act(async () => setDeployWait(heldWait([{ bot_id: null, name: '手機', why: 'phone' }])))
    await mountBadge()
    const swapBtn = [...document.querySelectorAll<HTMLButtonElement>('.deploy-confirm button')].find((b) => b.textContent?.trim() === '現在換版')
    assert.ok(swapBtn, '確認框裡有「現在換版」')
    await click(swapBtn!)
    await settle()
    assert.ok(!document.body.textContent!.includes('正在通話'), '沒有通話就不問')
    assert.deepEqual(calls, [['POST', '/deploy/wait/escalate', { id: 'w1' }]])
  } finally {
    rawTransport.request = orig
    setDeployWait(null)
    setDeployStatus(null)
  }
})

test('no fetch when the badge is hidden', async () => {
  const calls: unknown[] = []
  await mount(
    <DeployNowBadge
      fetchStatus={async () => ({ status: makeStatus({ behind: 0, code_commits: 0, code_changed: false }), offline: false })}
      fetchWhatsNew={async (...args: unknown[]) => {
        calls.push(args)
        return null
      }}
    />,
  )
  await settle()
  assert.equal(document.querySelector('.deploy-badge'), null)
  assert.equal(calls.length, 0)
})

const emptyReply = async (_from: string | null, lang: Lang): Promise<DeployWhatsNew> => ({
  from: 'aaaa11112',
  to: '9f3c2a1d0',
  lang,
  source: 'empty',
  items: [],
  total: 0,
  more: 0,
})

const openDialog = async () => {
  await click(document.querySelector<HTMLButtonElement>('.deploy-badge')!)
  await settle()
  return document.querySelector<HTMLElement>('.deploy-confirm')!
}

const confirmButton = () => document.querySelector<HTMLButtonElement>('.confirm-actions .btn.primary')!

test('a successful reply with no items shows the commit list instead of an empty dialog', async () => {
  await mount(<DeployNowBadge fetchStatus={async () => ({ status: makeStatus(), offline: false })} fetchWhatsNew={emptyReply} />)
  await settle()
  const dialog = await openDialog()
  assert.deepEqual(
    [...dialog.querySelectorAll('.deploy-wn-list li')].map((li) => li.textContent),
    ['simplify deploy dialog', 'keep queued prompts', 'faster scrollback', 'share whats-new hook'],
  )
})

test('no items and no commits still says what will be deployed', async () => {
  await mount(
    <DeployNowBadge fetchStatus={async () => ({ status: makeStatus({ commits: [] }), offline: false })} fetchWhatsNew={emptyReply} />,
  )
  await settle()
  const dialog = await openDialog()
  assert.equal(dialog.querySelector('.deploy-wn-list'), null)
  const text = dialog.textContent ?? ''
  assert.match(text, /9f3c2a1d/)
  assert.match(text, /4 個 commit/)
  assert.match(text, /2 個動到程式碼/)
})

test('losing the daemon while opening keeps the summary, says why confirm is off, and recovers', async () => {
  let offline = false
  let fetches = 0
  await mount(
    <DeployNowBadge
      fetchStatus={async () => (offline ? { status: null, offline: true } : { status: makeStatus(), offline: false })}
      fetchWhatsNew={async (_from, lang) => {
        fetches += 1
        return { from: '', to: '', lang, source: 'summary', items: ['修正收合規則'], total: 1, more: 0 }
      }}
      offlineRetryMs={20}
    />,
  )
  await settle()
  offline = true
  const dialog = await openDialog()
  assert.match(dialog.textContent ?? '', /修正收合規則/)
  assert.match(dialog.textContent ?? '', /連不上 daemon/)
  assert.equal(confirmButton().disabled, true)

  offline = false
  await act(async () => {
    await new Promise((r) => setTimeout(r, 80))
  })
  assert.doesNotMatch(dialog.textContent ?? '', /連不上 daemon/)
  assert.equal(confirmButton().disabled, false)
  assert.equal(fetches, 1)
})

const wait = (ms: number) =>
  act(async () => {
    await new Promise((r) => setTimeout(r, ms))
  })

test('a summary lost together with the network is fetched again after reconnecting', async () => {
  let offline = false
  let fetches = 0
  await mount(
    <DeployNowBadge
      fetchStatus={async () => (offline ? { status: null, offline: true } : { status: makeStatus(), offline: false })}
      fetchWhatsNew={async (_from, lang) => {
        fetches += 1
        if (fetches === 1) return null
        return { from: '', to: '', lang, source: 'summary', items: ['修正收合規則'], total: 1, more: 0 }
      }}
      offlineRetryMs={20}
    />,
  )
  await settle()
  offline = true
  const dialog = await openDialog()
  assert.match(dialog.textContent ?? '', /simplify deploy dialog/)
  offline = false
  await wait(80)
  assert.match(dialog.textContent ?? '', /修正收合規則/)
  assert.equal(fetches, 2)
})

test('a late failed status read does not override a newer good one', async () => {
  const good = { status: makeStatus(), offline: false }
  const bad = { status: null, offline: true }
  const pending: ((snap: { status: DeployStatus | null; offline: boolean }) => void)[] = []
  let reads = 0
  await mount(
    <DeployNowBadge
      fetchStatus={() => {
        reads += 1
        if (reads === 1) return Promise.resolve(good)
        if (reads === 2) return Promise.resolve(bad)
        return new Promise((resolve) => pending.push(resolve))
      }}
      fetchWhatsNew={emptyReply}
      offlineRetryMs={20}
    />,
  )
  await settle()
  const dialog = await openDialog()
  await wait(80)
  assert.ok(pending.length >= 2)
  await act(async () => pending[1](good))
  assert.equal(confirmButton().disabled, false)
  await act(async () => pending[0](bad))
  assert.equal(confirmButton().disabled, false)
  assert.doesNotMatch(dialog.textContent ?? '', /連不上 daemon/)
})

test('the fast offline poll stops when the dialog closes', async () => {
  let offline = false
  let reads = 0
  await mount(
    <DeployNowBadge
      fetchStatus={async () => {
        reads += 1
        return offline ? { status: null, offline: true } : { status: makeStatus(), offline: false }
      }}
      fetchWhatsNew={emptyReply}
      offlineRetryMs={20}
    />,
  )
  await settle()
  offline = true
  await openDialog()
  await click(document.querySelector<HTMLButtonElement>('.confirm-actions .btn')!)
  await settle()
  const before = reads
  await wait(80)
  assert.equal(reads, before)
})

test('a dialog closed by the badge hiding does not reopen on a later commit', async () => {
  let status = makeStatus()
  await mount(
    <DeployNowBadge
      fetchStatus={async () => ({ status, offline: false })}
      fetchWhatsNew={emptyReply}
    />,
  )
  await settle()
  await openDialog()
  const poll = async () => {
    await act(async () => {
      document.dispatchEvent(new Event('visibilitychange'))
    })
    await settle()
  }
  status = makeStatus({ behind: 0, code_changed: false })
  await poll()
  assert.equal(document.querySelector('.deploy-badge'), null)
  status = makeStatus()
  await poll()
  assert.ok(document.querySelector('.deploy-badge'))
  assert.equal(document.querySelector('.deploy-confirm'), null)
})

test('the automatic re-ask for a summary waits until the daemon is back', async () => {
  let offline = false
  const asked: boolean[] = []
  await mount(
    <DeployNowBadge
      fetchStatus={async () => (offline ? { status: null, offline: true } : { status: makeStatus(), offline: false })}
      fetchWhatsNew={async (_from, lang) => {
        asked.push(offline)
        if (offline) return null
        const first = asked.length === 1
        return { from: '', to: '', lang, source: first ? 'fallback' : 'summary', items: [first ? 'fold reports' : '修正收合規則'], total: 1, more: 0 }
      }}
      autoRetryDelayMs={60}
      offlineRetryMs={150}
    />,
  )
  await settle()
  offline = true
  const dialog = await openDialog()
  await wait(100)
  assert.deepEqual(asked, [false])
  offline = false
  await wait(200)
  await wait(120)
  assert.deepEqual(asked, [false, false])
  assert.match(dialog.textContent ?? '', /修正收合規則/)
})

test('a deploy starting elsewhere closes the dialog for good', async () => {
  let status = makeStatus()
  await mount(<DeployNowBadge fetchStatus={async () => ({ status, offline: false })} fetchWhatsNew={emptyReply} />)
  await settle()
  await openDialog()
  const poll = async () => {
    await act(async () => {
      document.dispatchEvent(new Event('visibilitychange'))
    })
    await settle()
  }
  status = makeStatus({ running: { kind: 'requested', sha: '9f3c2a1d' } })
  await poll()
  status = makeStatus()
  await poll()
  assert.ok(document.querySelector('.deploy-badge'))
  assert.equal(document.querySelector('.deploy-confirm'), null)
})
