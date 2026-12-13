import type { KeyboardEvent } from 'react'
import type { BotKind } from '../api/types'
import { useStore } from '../store/store'
import './kindTag.css'

import { KIND_LABEL, KIND_DESC } from './kindMeta'
import { t, useT } from '../lib/i18n'

function OpenAiPath() {
  return (
    <path
      fill="currentColor"
      d="M22.282 9.821a5.985 5.985 0 0 0-.516-4.911 6.046 6.046 0 0 0-6.51-2.9A6.065 6.065 0 0 0 4.981 4.182a5.985 5.985 0 0 0-3.998 2.9 6.046 6.046 0 0 0 .743 7.097 5.98 5.98 0 0 0 .511 4.911 6.051 6.051 0 0 0 6.515 2.9A5.985 5.985 0 0 0 13.26 24a6.056 6.056 0 0 0 5.772-4.206 5.99 5.99 0 0 0 3.998-2.9 6.056 6.056 0 0 0-.748-7.073Zm-9.022 12.608a4.476 4.476 0 0 1-2.877-1.04l.142-.081 4.778-2.758a.795.795 0 0 0 .393-.681v-6.737l2.02 1.169a.071.071 0 0 1 .038.052v5.583a4.504 4.504 0 0 1-4.494 4.493ZM3.6 18.304a4.471 4.471 0 0 1-.535-3.014l.142.085 4.783 2.758a.771.771 0 0 0 .781 0l5.843-3.368v2.332a.08.08 0 0 1-.034.062L9.74 19.95a4.499 4.499 0 0 1-6.14-1.646ZM2.341 7.896a4.485 4.485 0 0 1 2.366-1.973v5.677a.766.766 0 0 0 .388.677l5.815 3.354-2.02 1.168a.076.076 0 0 1-.071 0l-4.83-2.786a4.504 4.504 0 0 1-1.648-6.117Zm16.597 3.855-5.833-3.387 2.015-1.164a.076.076 0 0 1 .071 0l4.83 2.791a4.494 4.494 0 0 1-.676 8.105v-5.678a.79.79 0 0 0-.407-.667Zm2.01-3.023-.141-.085-4.774-2.782a.776.776 0 0 0-.785 0L9.409 9.23V6.897a.066.066 0 0 1 .028-.061l4.83-2.787a4.499 4.499 0 0 1 6.681 4.66ZM8.307 12.863l-2.02-1.164a.08.08 0 0 1-.038-.057V6.074a4.499 4.499 0 0 1 7.376-3.454l-.142.081-4.778 2.758a.795.795 0 0 0-.393.681Zm1.098-2.365 2.602-1.5 2.607 1.5v2.999l-2.598 1.5-2.607-1.5Z"
    />
  )
}

export function ApiBadge() {
  return (
    <g className="api-badge">
      <rect x="17.5" y="2" width="18" height="12" rx="2.5" fill="currentColor" />
      <text
        x="26.5"
        y="8"
        textAnchor="middle"
        dominantBaseline="central"
        fontSize="10"
        fontWeight="800"
        letterSpacing="0.3"
        fill="#ffffff"
        fontFamily="system-ui, -apple-system, sans-serif"
      >
        API
      </text>
    </g>
  )
}

export function KindGlyph({ kind, label }: { kind: BotKind; label: string }) {
  return (
    <span className={`kind-glyph ${kind}`} role="img" aria-label={label} title={label}>
      <KindIcon kind={kind} />
    </span>
  )
}

function OpenAiMark() {
  return (
    <svg viewBox="0 0 24 24" width="1em" height="1em" aria-hidden="true">
      <OpenAiPath />
    </svg>
  )
}

export function KindIcon({ kind }: { kind: BotKind }) {
  switch (kind) {
    case 'claude':
      return (
        <svg viewBox="0 0 16 16" width="1em" height="1em" aria-hidden="true">
          <path d="M8 1.5v13M1.5 8h13M3.4 3.4l9.2 9.2M12.6 3.4l-9.2 9.2" stroke="currentColor" strokeWidth="2" strokeLinecap="round" fill="none" />
        </svg>
      )
    case 'claude-api':
      return (
        <svg viewBox="0 0 36 16" width="2.25em" height="1em" aria-hidden="true">
          <path d="M8 1.5v13M1.5 8h13M3.4 3.4l9.2 9.2M12.6 3.4l-9.2 9.2" stroke="currentColor" strokeWidth="2" strokeLinecap="round" fill="none" />
          <ApiBadge />
        </svg>
      )
    case 'codex':
      return <OpenAiMark />
    case 'openai-api':
      return (
        <svg viewBox="0 0 36 16" width="2.25em" height="1em" aria-hidden="true">
          <g transform="translate(0.8, 0.8) scale(0.6)">
            <OpenAiPath />
          </g>
          <ApiBadge />
        </svg>
      )
    case 'grok':
      return (
        <svg viewBox="0 0 24 24" width="1em" height="1em" aria-hidden="true" fill="none" stroke="currentColor" strokeWidth="4.6" strokeLinecap="butt">
          <path d="M2.8 2.5 21.2 21.5" />
          <path d="M21.2 2.5 15 8.9" />
          <path d="M9 15.1 2.8 21.5" />
        </svg>
      )
    case 'agy':
      return (
        <svg viewBox="11 12 90 90" width="1em" height="1em" aria-hidden="true">
          <path
            fill="currentColor"
            d="M89.6992 93.695C94.3659 97.195 101.366 94.8617 94.9492 88.445C75.6992 69.7783 79.7825 18.445 55.8659 18.445C31.9492 18.445 36.0325 69.7783 16.7825 88.445C9.78251 95.445 17.3658 97.195 22.0325 93.695C40.1159 81.445 38.9492 59.8617 55.8659 59.8617C72.7825 59.8617 71.6159 81.445 89.6992 93.695Z"
          />
        </svg>
      )
    case 'muse':
      return (
        <svg viewBox="0 0 24 24" width="1em" height="1em" aria-hidden="true" fill="none" stroke="currentColor" strokeWidth="2.3" strokeLinecap="round" strokeLinejoin="round">
          <path d="M18.178 8c5.096 0 5.096 8 0 8-5.095 0-7.133-8-12.739-8-4.585 0-4.585 8 0 8 5.606 0 7.644-8 12.74-8Z" />
        </svg>
      )
    case 'muse-claude':
      return (
        <svg viewBox="0 0 24 24" width="1em" height="1em" aria-hidden="true" fill="none" stroke="currentColor" strokeWidth="2.1" strokeLinecap="round" strokeLinejoin="round">
          <g transform="translate(-1.2 2.4) scale(0.78)">
            <path d="M18.178 8c5.096 0 5.096 8 0 8-5.095 0-7.133-8-12.739-8-4.585 0-4.585 8 0 8 5.606 0 7.644-8 12.74-8Z" />
          </g>
          <path d="M19.6 2.2v4.6M17.3 4.5h4.6M18 2.9l3.2 3.2M21.2 2.9l-3.2 3.2" strokeWidth="1.7" />
        </svg>
      )
  }
}

export function FastBolt() {
  return (
    <span className="kind-fast" aria-hidden="true">
      <svg viewBox="0 0 10 14" width="1em" height="1em">
        <path d="M6.2.6 1 8h3.2L3.4 13.4 9 5.6H5.6L6.2.6Z" />
      </svg>
    </span>
  )
}

export function KindTag({
  kind,
  title,
  className,
  fast = false,
}: {
  kind: BotKind
  title?: string
  className?: string
  fast?: boolean
}) {
  const t = useT()
  const mode = useStore((s) => s.kindDisplay)
  return (
    <span
      className={`kind-tag ${kind}${mode === 'icon' ? ' icon' : ''}${fast ? ' fast' : ''}${className ? ` ${className}` : ''}`}
      title={fast ? t('{title}\nfast 開著（priority tier）：回得快，額度也燒得快', { title: title ?? t.tr(KIND_DESC[kind]) }) : (title ?? t.tr(KIND_DESC[kind]))}
      aria-label={fast ? t('{kind}（fast）', { kind: KIND_LABEL[kind] }) : KIND_LABEL[kind]}
      role="img"
    >
      {mode === 'icon' ? <KindIcon kind={kind} /> : KIND_LABEL[kind]}
      {fast ? <FastBolt /> : null}
    </span>
  )
}

export function KindDisplayToggle() {
  useT()
  const mode = useStore((s) => s.kindDisplay)
  const setKindDisplay = useStore((s) => s.setKindDisplay)
  const onKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    if (!['ArrowLeft', 'ArrowRight', 'ArrowUp', 'ArrowDown'].includes(e.key)) return
    e.preventDefault()
    const next = mode === 'icon' ? 'text' : 'icon'
    setKindDisplay(next)
    e.currentTarget.querySelector<HTMLElement>(`[data-mode="${next}"]`)?.focus()
  }
  return (
    <div className="kind-display" role="radiogroup" aria-label={t('kind 標示方式')} onKeyDown={onKeyDown}>
      <span className="kind-display-label">{t('kind 標示')}</span>
      <div className="tabs small">
        <button type="button" className="tab" role="radio" data-mode="icon" aria-checked={mode === 'icon'} tabIndex={mode === 'icon' ? 0 : -1} onClick={() => setKindDisplay('icon')} title={t('以圖示顯示 claude / codex / grok / agy')}>
          {t('圖示')}
        </button>
        <button type="button" className="tab" role="radio" data-mode="text" aria-checked={mode === 'text'} tabIndex={mode === 'text' ? 0 : -1} onClick={() => setKindDisplay('text')} title={t('以文字顯示 claude / codex / grok / agy')}>
          {t('文字')}
        </button>
      </div>
    </div>
  )
}
