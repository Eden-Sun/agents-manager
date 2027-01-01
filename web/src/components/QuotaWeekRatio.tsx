import { useState } from 'react'
import type { KindQuota, QuotaWeekRatio as WeekRatio } from '../api/types'
import { useT } from '../lib/i18n'

export function QuotaRowFoot({ quota, pools, ageText, staleTitle }: { quota: KindQuota | null; pools: boolean; ageText: string; staleTitle?: string }) {
  const t = useT()
  const [open, setOpen] = useState(false)
  const ratios: { mark: string; ratio: WeekRatio }[] = []
  if (quota?.week_ratio) ratios.push({ mark: pools ? 'G' : '', ratio: quota.week_ratio })
  if (pools && quota?.claude_gpt_week_ratio) ratios.push({ mark: 'C', ratio: quota.claude_gpt_week_ratio })
  const ageNode = (
    <span className="quota-row-age">
      {ageText}
      {staleTitle ? (
        <span className="quota-stale-badge" title={staleTitle}>
          {t('舊讀數')}
        </span>
      ) : null}
    </span>
  )
  if (ratios.length === 0) return ageNode
  const ranges = ratios.map(({ mark, ratio }) =>
    `${mark ? `${mark} ` : ''}${t('一份 7d 額度約 {low}–{high} 條 5h', { low: ratio.low.toFixed(1), high: ratio.high.toFixed(1) })}`,
  )
  const detail = [...ranges, t('依實際用量推算，每 10 分鐘更新')]
  return (
    <>
      <span className="quota-row-foot">
        <button type="button" className="quota-week-ratio" title={detail.join('\n')} aria-expanded={open} onClick={() => setOpen(!open)}>
          {ratios.map(({ mark, ratio }) => (
            <span key={mark}>
              {mark ? <b>{mark} </b> : null}
              {t('7d ≈ {n} 條 5h', { n: ratio.value.toFixed(1) })}
            </span>
          ))}
        </button>
        {ageNode}
      </span>
      {open ? (
        <p className="quota-pop-note quota-week-ratio-note">
          {detail.map((line) => (
            <span key={line}>{line}</span>
          ))}
        </p>
      ) : null}
    </>
  )
}
