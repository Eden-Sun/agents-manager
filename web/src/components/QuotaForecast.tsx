import { useState } from 'react'
import type { QuotaForecast, QuotaPoolForecast, QuotaWindow } from '../api/types'
import './quotaForecast.css'

const initial = new URLSearchParams(window.location.search).get('fc')
export const forecastVariant = (): 'a' | 'b' | 'c' | null => (initial === 'a' || initial === 'b' || initial === 'c' ? initial : null)

export const forecastMock = initial !== null

export type PoolInput = { pool?: QuotaPoolForecast; w?: QuotaWindow | null; name: string }

type State = 'ample' | 'watch' | 'short' | 'hit' | 'unknown'
const WORD: Record<State, string> = { ample: '充足', watch: '注意', short: '不足', hit: '已撞限', unknown: '不明' }
const GLYPH: Record<State, string> = { ample: '✓', watch: '!', short: '✕', hit: '⊘', unknown: '?' }

const stateOf = (p: QuotaPoolForecast): State => (p.limit_hit ? 'hit' : p.verdict)

const hours = (h: number | undefined) => (h === undefined ? '' : h >= 48 ? `約 ${Math.round(h / 24)} 天` : `約 ${Math.max(1, Math.round(h))} 小時`)

function why(f: QuotaForecast | undefined): string {
  if (f?.reason === 'stale' || f?.reason === 'old_reading') return '讀數過舊'
  if (f?.reason === 'too_little_history' || f?.reason === 'no_samples') return '歷史不足'
  if (f?.reason === 'history_loading') return '歷史讀取中'
  return '無法估算'
}

function detail(state: State, f: QuotaForecast | undefined, name: string): string {
  const reset = f?.hours_to_reset === undefined ? '' : `${hours(f.hours_to_reset)}後重置`
  if (state === 'hit') return `${name}${reset ? ` ${reset}` : ''}`
  if (state === 'unknown') return `${name} ${why(f)}`
  if (state === 'short') return `${name} 照目前速度${hours(f?.runout_hours)}後用完${reset ? `（${reset}）` : ''}`
  const need = f?.need_pct === undefined ? '' : `，預估再用 ${Math.round(f.need_pct)}%`
  return `${name} 剩 ${Math.round(f?.left_pct ?? 0)}%，${reset}${need}`
}

function Line({ pool, w, name, className = '' }: PoolInput & { pool: QuotaPoolForecast; className?: string }) {
  const state = stateOf(pool)
  return (
    <div className={`quota-pop-line fc-line ${className}`}>
      <span className="fc-text">
        <b className={`fc-word ${state}`}>
          {GLYPH[state]} {WORD[state]}
        </b>
        {' · '}
        {detail(state, w?.forecast, name)}
        {pool.provisional ? '（暫估）' : ''}
      </span>
    </div>
  )
}

export function PoolForecastLine({ pool, w, name }: PoolInput) {
  const v = forecastVariant()
  if (!pool || (v !== 'a' && v !== 'c')) return null
  if (v === 'c' && (pool.verdict === 'ample' || pool.verdict === 'watch') && !pool.limit_hit) return null
  return <Line pool={pool} w={w} name={name} />
}

export function ForecastSlot({ pool, w, name, win }: PoolInput & { win: string }) {
  const [open, setOpen] = useState(false)
  const v = forecastVariant()
  if (v !== 'b' && v !== 'c') return null
  if (!pool || pool.window !== win) return <span className="fc-slot" />
  const state = stateOf(pool)
  const label = `${WORD[state]}${pool.provisional ? '*' : ''}`
  const badge = (
    <>
      <span aria-hidden="true">{GLYPH[state]}</span>
      {label}
    </>
  )
  if (v === 'c') return <span className={`fc-slot fc-word ${state}`}>{badge}</span>
  return (
    <>
      <span className="fc-slot">
        <button type="button" className={`fc-badge ${state}`} aria-expanded={open} title={detail(state, w?.forecast, name)} onClick={() => setOpen(!open)}>
          {badge}
        </button>
      </span>
      {open ? <Line pool={pool} w={w} name={name} className="fc-open" /> : null}
    </>
  )
}
