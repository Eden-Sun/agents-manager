import type { PickOrderName } from '../api/executorRules'
import { useT } from '../lib/i18n'

export function useOrderMeanings(): Record<PickOrderName, string> {
  const t = useT()
  return {
    use: t('先用標成優先的帳號，再一般，最後省著用'),
    state: t('先挑閒置的，再未啟動，最後忙碌的'),
    quota_pace: t('距離重置每小時剩最多額度的優先'),
    prefer_model: t('這個帳號偏好的模型優先'),
    near_reset: t('快重置而且還有額度的帳號優先'),
    queue: t('排隊較少的優先'),
  }
}
