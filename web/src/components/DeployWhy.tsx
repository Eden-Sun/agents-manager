import { autoDecisionWhy, type DeployStatus } from '../lib/deployNow'
import { useT } from '../lib/i18n'

export function DeployWhy({ status, waiting, fmtWhen }: { status: DeployStatus; waiting: boolean | 'phone'; fmtWhen: (ms: number) => string }) {
  const t = useT()
  const why = autoDecisionWhy(status, waiting, fmtWhen)
  if (!why) {
    return <p className="deploy-why-none">{t('還沒有自動部署的檢查紀錄（kick 還沒寫過決定檔，或是舊版 kick）。')}</p>
  }
  return (
    <section className={`deploy-why${why.stale ? ' stale' : ''}`} aria-label={t('為什麼還沒自動部署')}>
      <p className="deploy-why-head">{t('為什麼還沒自動部署')}</p>
      <p className="deploy-why-text">{why.text}</p>
      {why.stale ? <p className="deploy-why-stale">{t('自動部署 5 分鐘沒有回報，可能沒在跑')}</p> : null}
    </section>
  )
}
