import { useEffect, useMemo, useState, type RefObject } from 'react'
import { computeDailyMarks, type QuotaHistorySample } from '../lib/quotaDailyMarks'

export function QuotaDailyMarks({
  wrapRef,
  samples,
  currentLeftPct,
  resetsAt,
  now,
  factor = 1,
  compact = false,
}: {
  wrapRef: RefObject<HTMLSpanElement | null>
  samples: QuotaHistorySample[]
  currentLeftPct: number
  resetsAt: string | null | undefined
  now: number
  factor?: number
  compact?: boolean
}) {
  const [barWidth, setBarWidth] = useState(148)

  useEffect(() => {
    const el = wrapRef.current
    if (!el) return
    const measure = () => {
      const w = el.getBoundingClientRect().width
      if (w > 0) setBarWidth(w)
    }
    measure()
    if (typeof ResizeObserver === 'undefined') return
    const ro = new ResizeObserver(measure)
    ro.observe(el)
    return () => ro.disconnect()
  }, [wrapRef])

  const layout = useMemo(
    () =>
      computeDailyMarks({
        samples,
        currentLeftPct,
        resetsAt,
        now,
        factor,
        barWidthPx: barWidth,
        compact,
      }),
    [samples, currentLeftPct, resetsAt, now, factor, barWidth, compact],
  )

  if (layout.ticks.length === 0 && layout.gaps.length === 0) return null

  return (
    <>
      {layout.ticks.map((tick) => (
        <i
          key={`t-${tick.day}`}
          className="quota-bar-daily-tick"
          data-daily-tick={tick.day}
          aria-hidden="true"
          style={{ left: `${tick.posPct}%` }}
        />
      ))}
      {layout.gaps.map((gap) =>
        gap.showLabel ? (
          <span
            key={`l-${gap.day}`}
            className="quota-bar-daily-top"
            data-daily-label={gap.label}
            aria-hidden="true"
            style={{ left: `${gap.centerPct}%` }}
          >
            {gap.label}
          </span>
        ) : null,
      )}
      {layout.gaps.map((gap) =>
        gap.showDelta ? (
          <span
            key={`d-${gap.day}`}
            className="quota-bar-daily-bot"
            data-daily-delta={gap.deltaText}
            aria-hidden="true"
            style={{ left: `${gap.centerPct}%` }}
          >
            {gap.deltaText}
          </span>
        ) : null,
      )}
    </>
  )
}
