import { useT } from '../lib/i18n'
import { fmtWorthUsd, worthTimes, type QuotaBarWorth } from '../lib/quotaBarWorth'
import './quotaWorthText.css'

export function QuotaWorthText({ worth }: { worth: QuotaBarWorth | null | undefined }) {
  const t = useT()
  if (!worth) return null
  const usd = fmtWorthUsd(worth.usdPerFull)
  const times = worthTimes(worth)
  const title = worth.derived
    ? t('整條額度的約略價值：依 Claude Ultra 的比例推估，不是實測（Ultra 於 {measured} 量測）', { measured: worth.measuredOn })
    : worth.nextChange
    ? t('整條額度的約略價值：依 {measured} 實測用量以牌價估算，預計 {next} 調降', { measured: worth.measuredOn, next: worth.nextChange })
    : worth.bothHosts
    ? t('整條額度的約略價值：依 {measured} 兩台主機合計的實測用量以牌價估算', { measured: worth.measuredOn })
    : t('整條額度的約略價值：依 {measured} 實測用量以牌價粗估', { measured: worth.measuredOn })
  return (
    <span className="quota-worth" title={title}>
      {times === null ? t('約 {usd} 美元', { usd }) : t('約 {usd} 美元（{times} 倍）', { usd, times })}
    </span>
  )
}
