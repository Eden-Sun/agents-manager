import { useEffect, useRef, useState } from 'react'
import { fetchPreview, type Candidate, type RulePreview } from '../api/executorRules'
import { PHONE_QUERY, useMediaQuery } from '../hooks/useMediaQuery'
import { useT } from '../lib/i18n'
import { fmtLeftLong } from '../lib/quotaReset'
import { useDismiss } from '../lib/useDismiss'
import { useStore } from '../store/store'
import { dropText, USE_LABELS } from './pickRulesModel'
import './recommendChip.css'

const SHORT_MODELS: ReadonlyArray<readonly [RegExp, string]> = [
  [/sonnet/i, 'Sonnet'],
  [/opus/i, 'Opus'],
  [/haiku/i, 'Haiku'],
  [/fable/i, 'Fable'],
  [/neon/i, 'Neon'],
  [/argon/i, 'Argon'],
  [/carbon/i, 'Carbon'],
  [/helium/i, 'Helium'],
  [/hydrogen/i, 'Hydrogen'],
  [/flash/i, 'Flash'],
  [/\bsol\b|codex-sol/i, 'Sol'],
  [/\bluna\b|codex-luna/i, 'Luna'],
  [/\bterra\b/i, 'Terra'],
  [/\bastra\b/i, 'Astra'],
]

function shortModel(model?: string): string {
  const m = model?.trim() ?? ''
  if (!m) return ''
  for (const [re, label] of SHORT_MODELS) {
    if (re.test(m)) return label
  }
  return m
}

function accountOf(key?: string): string {
  const k = key?.trim() ?? ''
  if (!k) return ''
  const idx = k.lastIndexOf(':')
  return idx >= 0 ? k.slice(idx + 1) : k
}

function stateLabel(state: string | undefined, t: ReturnType<typeof useT>): string {
  if (state === 'idle') return t('閒置')
  if (state === 'busy') return t('忙碌中')
  if (state === 'stopped') return t('已停止')
  return ''
}

function classLabel(cls: string | undefined, t: ReturnType<typeof useT>): string {
  const key = (cls || 'normal') as keyof typeof USE_LABELS
  return t.tr(USE_LABELS[key] ?? USE_LABELS.normal)
}

function metaParen(c: Candidate, t: ReturnType<typeof useT>): string {
  const parts = [shortModel(c.model), accountOf(c.key)].filter(Boolean)
  return parts.length > 0 ? t('（{meta}）', { meta: parts.join(' · ') }) : ''
}

function winnerBullets(c: Candidate, t: ReturnType<typeof useT>): string[] {
  const bullets: string[] = []
  if (c.state === 'idle') bullets.push(t('現在閒置，可以馬上接'))
  else if (c.state === 'busy') bullets.push(t('目前忙碌中'))
  else if (c.state === 'stopped') bullets.push(t('目前已停止'))

  const acc = accountOf(c.key)
  if (c.near_reset && acc) {
    bullets.push(t('帳號 {acc} 快重置，優先用', { acc }))
  } else if (c.near_reset) {
    bullets.push(t('快重置，優先'))
  } else if (acc) {
    bullets.push(t('帳號 {acc} 設為「{cls}」', { acc, cls: classLabel(c.class, t) }))
  }

  if (c.left_pct != null) {
    const pct = Math.round(c.left_pct)
    if (c.hours_to_reset != null) {
      bullets.push(t('7 天額度還剩 {pct}%，{left}後重置', { pct, left: fmtLeftLong(c.hours_to_reset * 3_600_000) }))
    } else {
      bullets.push(t('7 天額度還剩 {pct}%', { pct }))
    }
  }
  return bullets
}

function otherReason(c: Candidate, winner: Candidate, t: ReturnType<typeof useT>): string {
  if (c.state === 'busy' && c.key && c.key === winner.key && winner.state === 'idle') {
    return t('忙碌中，同帳號有閒置的先用')
  }
  const parts: string[] = []
  const st = stateLabel(c.state, t)
  if (st) parts.push(st)
  if (c.near_reset) {
    parts.push(t('快重置，優先'))
  } else {
    parts.push(t('帳號設為「{cls}」', { cls: classLabel(c.class, t) }))
  }
  return parts.join(t('；'))
}

export function RecommendChip() {
  const t = useT()
  const projectId = useStore((s) => s.selectedProjectId ?? s.bots.find((b) => b.id === s.selectedBotId)?.project_id ?? undefined)
  const quota = useStore((s) => s.quota)
  const phone = useMediaQuery(PHONE_QUERY)
  const [preview, setPreview] = useState<RulePreview | null>(null)
  const [open, setOpen] = useState(false)
  const [popTop, setPopTop] = useState<number | null>(null)
  const wrapRef = useRef<HTMLDivElement>(null)

  useDismiss(open, wrapRef, () => setOpen(false))

  useEffect(() => {
    if (!projectId) {
      setPreview(null)
      setOpen(false)
      return
    }
    let cancelled = false
    fetchPreview(projectId)
      .then((res) => {
        if (cancelled) return
        if (!res || typeof res !== 'object' || res.has_rules !== true || !Array.isArray(res.small)) {
          setPreview(null)
          setOpen(false)
          return
        }
        setPreview(res)
      })
      .catch(() => {
        if (!cancelled) {
          setPreview(null)
          setOpen(false)
        }
      })
    return () => {
      cancelled = true
    }
  }, [projectId, quota])

  if (!preview || preview.has_rules !== true) return null
  const small = Array.isArray(preview.small) ? preview.small : []
  const winner = small.find((c) => !c.drop && c.rank === 1) ?? null
  if (!winner) return null
  const others = small.filter((c) => !c.drop && c !== winner)
  const dropped = small.filter((c) => Boolean(c.drop))

  const winnerName = winner.name || winner.bot_id
  const winnerState = stateLabel(winner.state, t)
  const bullets = winnerBullets(winner, t)

  const toggle = () => {
    if (open) {
      setOpen(false)
      return
    }
    const r = wrapRef.current?.getBoundingClientRect()
    setPopTop(phone && r ? Math.round(r.bottom + 6) : null)
    setOpen(true)
  }

  return (
    <div className="recommend-wrap" ref={wrapRef}>
      <button
        type="button"
        className="recommend-chip"
        data-k="recommend-chip"
        aria-expanded={open}
        aria-haspopup="dialog"
        onClick={toggle}
      >
        <span className="recommend-star" aria-hidden="true">★</span>
        <span className="recommend-label">{t('推薦：')}</span>
        <span className="recommend-name">{winnerName}</span>
        {winnerState ? <span className="recommend-state">{winnerState}</span> : null}
        <span className="recommend-chev" aria-hidden="true">{open ? '▴' : '▾'}</span>
      </button>
      {open ? (
        <div
          className="recommend-pop"
          data-k="recommend-pop"
          role="dialog"
          aria-label={t('現在推薦：{name}', { name: winnerName })}
          style={phone && popTop !== null ? { top: popTop } : undefined}
        >
          <div className="recommend-pop-head">
            <span className="recommend-star" aria-hidden="true">★</span>
            <span>{t('現在推薦：{name}{meta}', { name: winnerName, meta: metaParen(winner, t) })}</span>
          </div>

          <div className="recommend-sec">
            <div className="recommend-sec-title">{t('為什麼是它')}</div>
            <ul className="recommend-bullets">
              {bullets.map((line) => (
                <li key={line}>{line}</li>
              ))}
            </ul>
          </div>

          {others.length > 0 ? (
            <div className="recommend-sec">
              <div className="recommend-sec-title">{t('其他候選')}</div>
              <ol className="recommend-others" start={2}>
                {others.map((c, idx) => (
                  <li key={c.bot_id} className="recommend-other-row">
                    <span className="recommend-other-num">{c.rank ?? idx + 2}</span>
                    <div className="recommend-other-body">
                      <div className="recommend-other-name">
                        {c.name || c.bot_id}
                        {metaParen(c, t)}
                      </div>
                      <div className="recommend-other-why">{otherReason(c, winner, t)}</div>
                    </div>
                  </li>
                ))}
              </ol>
            </div>
          ) : null}

          {dropped.length > 0 ? (
            <div className="recommend-sec">
              <div className="recommend-sec-title">{t('沒列入')}</div>
              <ul className="recommend-dropped">
                {dropped.map((c) => (
                  <li key={c.bot_id}>
                    {t('{name}：{reason}', { name: c.name || c.bot_id, reason: dropText(c.drop!) })}
                  </li>
                ))}
              </ul>
            </div>
          ) : null}

          <p className="recommend-foot">{t('試跑中：這只是規則的建議，實際派給誰不受影響。')}</p>
        </div>
      ) : null}
    </div>
  )
}
