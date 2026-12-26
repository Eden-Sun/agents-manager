import { useT } from '../lib/i18n'
import { useEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { commit, pageNeedsCommit, preload, typeToPaste, wantOf, type Draft, type Io } from '../lib/choiceDraft'
import { acquirePreload, restartPreload } from '../lib/draftPreload'
import { runPin, type RunPin } from '../lib/runPin'
import { isTypeSomething, parseChoiceMenu, typedAnswerHere, type TuiChoiceMenu } from '../lib/tuiChoices'
import { isRunMismatch, useStore } from '../store/store'
import { BlockedChoices } from './BlockedChoices'
import { useMenuTranslation } from './useMenuTranslation'
import { TypeAnswerField } from './TypeAnswerField'
import './blockedChoices.css'

type Phase = 'loading' | 'ready' | 'sending' | 'live'

export function BlockedDraft({

  botId,
  menu,
  onAnswered,
  runId,
  trHost,
}: {
  botId: string
  menu: TuiChoiceMenu
  onAnswered?: () => void
  runId?: string | null
  trHost?: HTMLElement | null
}) {
  const t = useT()
  const readTerminal = useStore((s) => s.readTerminal)
  const sendKeys = useStore((s) => s.sendKeys)
  const sendText = useStore((s) => s.sendText)
  const [phase, setPhase] = useState<Phase>('loading')
  const [draft, setDraft] = useState<Draft | null>(null)
  const [want, setWant] = useState<boolean[][]>([])
  const [custom, setCustom] = useState<string[]>([])
  const [step, setStep] = useState({ done: 0, total: 0 })
  const [err, setErr] = useState<string | null>(null)
  const [stale, setStale] = useState<string | null>(null)
  const [open, setOpen] = useState<string[]>([])
  const [round, setRound] = useState(0)
  const listRef = useRef<HTMLDivElement>(null)
  const retryRef = useRef(false)

  const ident = menu.tabs.map((t) => t.label).join('')
  const identRef = useRef(ident)

  const newPin = () => runPin(
    () => readTerminal(botId, 'visible', 60),
    () => useStore.getState().runs[botId]?.id,
    { from: runId, onStale: () => void useStore.getState().refreshState() },
  )
  const pinnedIo = (pin: RunPin): Io => ({
    read: async () => {
      const raw = await pin.read()
      return raw === null ? null : parseChoiceMenu(raw)
    },
    send: (keys) => sendKeys(botId, keys, pin.id()),
    wait: (ms) => new Promise((r) => setTimeout(r, ms)),
    paste: async (text) => {
      await sendText(botId, text, false, false, pin.id())
    },
  })
  const pinRef = useRef({ newPin, pinnedIo })
  pinRef.current = { newPin, pinnedIo }

  useEffect(() => {
    if (identRef.current !== ident) {
      identRef.current = ident
      setPhase('loading')
      setDraft(null)
      setRound((n) => n + 1)
    }
  }, [ident])

  useEffect(() => {
    let alive = true
    setErr(null)
    setStep({ done: 0, total: menu.tabs.length })
    const key = `${botId}:${ident}`
    const onProgress = (done: number, total: number) => {
      if (alive) setStep({ done, total })
    }
    const pin = pinRef.current.newPin()
    const start = (progress: (done: number, total: number) => void, signal: AbortSignal) => preload(pinRef.current.pinnedIo(pin), menu, progress, signal)
    const retry = retryRef.current
    retryRef.current = false
    const handle = retry ? restartPreload(key, start, onProgress) : acquirePreload(key, start, onProgress)
    void handle.job.then((d) => {
      if (!alive) return
      if (!d) {
        setPhase('live')
        return
      }
      setDraft(d)
      setWant(d.pages.map((p) => wantOf(p)))
      setCustom(d.pages.map(() => ''))
      setPhase('ready')
    }).catch(() => {
      if (alive) setPhase('live')
    })
    return () => {
      alive = false
      handle.release()
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [round])

  const pagesToTranslate = (phase === 'ready' || phase === 'sending') && draft ? draft.pages.filter((p) => !p.isSubmit) : []
  const tr = useMenuTranslation(
    pagesToTranslate.map((p) => ({ header: p.label, question: p.question, multi: p.multi, choices: p.choices.map((c) => ({ title: c.title, detail: c.detail })) })),
  )

  if (phase === 'live')
    return (
      <>
        {stale ? (
          <p className="bc-hint bc-stale" role="status">
            {stale}
          </p>
        ) : null}
        <BlockedChoices botId={botId} menu={menu} onAnswered={onAnswered} runId={runId} />
      </>
    )

  if (phase === 'loading' || !draft) {
    return (
      <div className="blocked-choices">
        <p className="bc-question">{t("正在讀這份問卷的每一題…")}</p>
        <p className="bc-hint">
          {t("讀取中 {done}/{total}——這段只會在分頁之間移動，不會動到任何答案。讀完就可以一次勾完再送出。", { done: step.done, total: step.total || menu.tabs.length })}
        </p>
      </div>
    )
  }

  const dirty = draft.pages.some((p, i) => pageNeedsCommit(p, want[i]))
  const dispOf = (tab: number) => {
    const k = pagesToTranslate.findIndex((p) => p.tab === tab)
    return k < 0 ? null : tr.page(k)
  }
  const busy = phase === 'sending'

  const pick = (page: number, idx: number) => {
    const p = draft.pages[page]
    if (p.multi && p.choices[idx]?.checked === null) return
    setWant((v) =>
      v.map((row, i) => {
        if (i !== page) return row
        if (p.multi) return row.map((b, j) => (j === idx ? !b : b))
        return row.map((_, j) => j === idx)
      }),
    )
  }

  const send = async () => {
    setPhase('sending')
    setErr(null)
    setStale(null)
    setStep({ done: 0, total: 0 })
    const typedEmpty = draft.pages.some((p, i) => {
      const idx = p.multi ? typeToPaste(p, want[i]) : (want[i] ?? []).findIndex(Boolean)
      return idx >= 0 && typedAnswerHere(p, p.choices[idx] ?? { title: '' }) && !(custom[p.tab] ?? '').trim()
    })
    if (typedEmpty) {
      setErr(t('選了「Type something.」的題請先打字，或改選別項。'))
      setPhase('ready')
      return
    }
    const byTab = draft.pages.map((p) => custom[p.tab] ?? '')
    let res: Awaited<ReturnType<typeof commit>>
    let mismatch = false
    const pin = pinRef.current.newPin()
    try {
      res = await commit(pinRef.current.pinnedIo(pin), draft, want, (done, total) => setStep({ done, total }), byTab)
    } catch (e) {
      mismatch = isRunMismatch(e)
      res = { ok: false, error: t('送出途中出錯：{msg}。終端停在哪一步請看終端原文。', { msg: e instanceof Error ? e.message : String(e) }) }
    }
    onAnswered?.()
    setPhase('ready')
    if (mismatch || (pin.changed() && !res.ok)) {
      retryRef.current = true
      setRound((n) => n + 1)
      setStale(t('bot 重啟過了，這個答案沒有送出（之後的步驟也停了）；已重新讀取目前的問題，請再答一次。'))
      return
    }
    if (res.ok) return
    setErr(res.error ?? t('送出失敗。'))
  }

  const answerOf = (page: number) => {
    const p = draft.pages[page]
    const idx = (want[page] ?? []).findIndex(Boolean)
    if (idx < 0) return ''
    if (!p.multi && typedAnswerHere(p, p.choices[idx] ?? { title: '' })) return (custom[p.tab] ?? '').trim()
    const d = dispOf(p.tab)
    return p.choices
      .map((c, j) => ({ c, j }))
      .filter(({ j }) => Boolean(want[page]?.[j]))
      .map(({ c, j }) => (isTypeSomething(c) && !c.checked ? (custom[p.tab] ?? '').trim() || c.title : (d?.titles[j] ?? c.title)))
      .join(t('、'))
  }

  const jump = (tab: number) =>
    listRef.current?.querySelector<HTMLElement>(`[data-tab="${tab}"]`)?.scrollIntoView({ block: 'nearest' })

  return (
    <div className="blocked-choices">
      <div className="bc-top">
        <div className="bc-tabs" role="group" aria-label={t("這份問卷的各題")}>
          {draft.pages.map((p) => (
            <button
              key={p.tab}
              type="button"
              className={`bc-tab${!p.isSubmit && (want[p.tab] ?? []).some(Boolean) ? ' bc-tab-done' : ''}`}
              disabled={busy}
              title={t('跳到「{label}」', { label: p.label })}
              onClick={() => jump(p.tab)}
            >
              <span aria-hidden="true">{p.isSubmit ? '✔' : (want[p.tab] ?? []).some(Boolean) ? '☑' : '☐'}</span>
              {dispOf(p.tab)?.header ?? p.label}
            </button>
          ))}
        </div>
        <p className="bc-question">
          {t('這份問卷有 {n} 題，選好之後一次送出', { n: draft.pages.filter((p) => !p.isSubmit).length })}
        </p>
      </div>

      {tr.button ? (trHost ? createPortal(<div className="bc-tr">{tr.button}</div>, trHost) : <div className="bc-tr">{tr.button}</div>) : null}
      <div ref={listRef} className="bc-pages">
        {draft.pages.map((page, i) =>
          page.isSubmit ? (
            <section key={page.tab} className="bc-page" data-tab={page.tab}>
              <h4 className="bc-page-q">{t("你的答案")}</h4>
              <ul className="bc-review">
                {draft.pages
                  .filter((p) => !p.isSubmit)
                  .map((p) => (
                    <li key={p.tab}>
                      <button type="button" className="bc-rev" disabled={busy} onClick={() => jump(p.tab)}>
                        <span className="bc-rev-q">{dispOf(p.tab)?.question ?? p.question ?? dispOf(p.tab)?.header ?? p.label}</span>
                        <span className="bc-rev-a">{answerOf(p.tab) || t('（還沒選）')}</span>
                      </button>
                    </li>
                  ))}
              </ul>
            </section>
          ) : (
            <section key={page.tab} className="bc-page" data-tab={page.tab}>
              <h4 className="bc-page-q">{dispOf(page.tab)?.question ?? page.question ?? dispOf(page.tab)?.header ?? page.label}</h4>
              <ol
                className={`bc-list${page.multi ? ' bc-list-multi' : ' bc-list-radio'}`}
                role={page.multi ? 'group' : 'radiogroup'}
                aria-label={page.question ?? page.label}
              >
                {page.choices.map((c, j) => {
                  const key = `${page.tab}:${j}`
                  const shown = open.includes(key)
                  const action = page.multi && c.checked === null
                  const picked = Boolean(want[i]?.[j])
                  const typeRow = typedAnswerHere(page, c) && !(page.multi && c.checked)
                  return (
                    <li key={key} className={`bc-row${c.detail ? ' bc-row-more' : ''}`}>
                      <button
                        type="button"
                        role={page.multi ? undefined : 'radio'}
                        className={`bc-item${picked ? ' bc-checked' : ''}${shown ? ' bc-open' : ''}`}
                        disabled={busy || action}
                        aria-checked={page.multi ? undefined : picked}
                        aria-pressed={page.multi && !action ? picked : undefined}
                        title={
                          action
                            ? t('這一列是動作不是勾選，要用它請先關掉這個畫面回終端')
                            : page.multi
                              ? picked
                                ? t('取消勾選（只改這裡，還沒送出）')
                                : t('勾選（只改這裡，還沒送出）')
                              : picked
                                ? t('已選（再點其他項會改選）')
                                : t('選這一項（只改這裡，還沒送出）')
                        }
                        onClick={() => pick(i, j)}
                      >
                        <span className="bc-num" aria-hidden="true">
                          {c.number}
                        </span>
                        <span className="bc-box" aria-hidden="true">
                          {action ? '' : page.multi ? (picked ? '☑' : '☐') : picked ? '●' : '○'}
                        </span>
                        <span className="bc-title">{dispOf(page.tab)?.titles[j] ?? c.title}</span>
                        <span className="bc-mark" />
                        {shown && c.detail ? <span className="bc-detail">{dispOf(page.tab)?.details[j] ?? c.detail}</span> : null}
                      </button>
                      <button
                        type="button"
                        className="bc-chev"
                        aria-expanded={shown}
                        aria-label={shown ? t('收起說明') : t('看這一項的說明')}
                        onClick={() => setOpen((v) => (v.includes(key) ? v.filter((k) => k !== key) : [...v, key]))}
                      >
                        <span aria-hidden="true">{shown ? '▾' : '▸'}</span>
                      </button>
                      {typeRow && picked ? (
                        <TypeAnswerField
                          value={custom[page.tab] ?? ''}
                          disabled={busy}
                          onChange={(text) =>
                            setCustom((v) => {
                              const next = v.slice()
                              while (next.length <= page.tab) next.push('')
                              next[page.tab] = text
                              return next
                            })
                          }
                        />
                      ) : null}
                    </li>
                  )
                })}
              </ol>
            </section>
          ),
        )}
      </div>

      <button type="button" className="bc-submit" disabled={busy} onClick={() => void send()}>
        {busy ? t('送出中… {done}/{total}', { done: step.done, total: step.total }) : dirty ? t('送出全部答案') : t('直接送出（沒有改動）')}
      </button>

      {stale ? (
        <p className="bc-hint bc-stale" role="status">
          {stale}
        </p>
      ) : null}

      {err ? (
        <p className="bc-hint bc-stale" role="status">
          {err}
          <button
            type="button"
            className="mini-btn bc-again"
            onClick={() => {
              retryRef.current = true
              setRound((n) => n + 1)
            }}
          >
            {t('重新讀取')}
          </button>
        </p>
      ) : null}
    </div>
  )
}
