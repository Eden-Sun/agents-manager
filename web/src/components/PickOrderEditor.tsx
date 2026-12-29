import { useRef, useState } from 'react'
import { saveOrder, type PickOrderName } from '../api/executorRules'
import { useT } from '../lib/i18n'

export function PickOrderEditor({ order, names, onSaved }: { order: string[]; names: string[]; onSaved: () => Promise<void> }) {
  const t = useT()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const inFlight = useRef(false)
  const meaning: Record<PickOrderName, string> = {
    use: t('先用標成優先的帳號，再一般，最後省著用'),
    state: t('先挑閒置的，再未啟動，最後忙碌的'),
    quota_pace: t('距離重置每小時剩最多額度的優先'),
    prefer_model: t('這個帳號偏好的模型優先'),
    near_reset: t('快重置而且還有額度的帳號優先'),
    queue: t('排隊較少的優先'),
  }
  const save = async (next: string[]) => {
    if (inFlight.current) return
    inFlight.current = true
    setBusy(true)
    try {
      await saveOrder(next)
      await onSaved()
      setError(null)
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      inFlight.current = false
      setBusy(false)
    }
  }
  const move = (i: number, by: number) => {
    const j = i + by
    if (j < 0 || j >= order.length) return
    const next = [...order]
    ;[next[i], next[j]] = [next[j], next[i]]
    void save(next)
  }
  const addable = names.filter((n) => !order.includes(n))
  return (
    <section className="pick-order" aria-label={t('規則的排序')}>
      <h3>{t('規則的排序')}</h3>
      <p className="hint">{t('由上到下比較，前面的條件先算。沒有加入 near_reset 時，快重置的帳號會直接當成「優先」；加入後只在它的位置比較。queue 加入後才會比較。')}</p>
      {error && <p className="pick-error" role="alert">{error}</p>}
      <ol className="pick-order-list">
        {order.map((name, i) => (
          <li key={name} data-testid={`pick-order-${name}`}>
            <div className="pick-order-row">
              <code>{name}</code>
              <span className="pick-order-meaning">{meaning[name as PickOrderName]}</span>
              <span className="pick-order-actions">
                <button type="button" className="btn btn-sm" data-testid={`pick-order-up-${name}`} aria-label={`${t('上移')} ${name}`} disabled={busy || i === 0} onClick={() => move(i, -1)}>{t('上移')}</button>
                <button type="button" className="btn btn-sm" data-testid={`pick-order-down-${name}`} aria-label={`${t('下移')} ${name}`} disabled={busy || i === order.length - 1} onClick={() => move(i, 1)}>{t('下移')}</button>
                {(name === 'near_reset' || name === 'queue') && (
                  <button type="button" className="btn btn-sm" data-testid={`pick-order-remove-${name}`} aria-label={`${t('移除')} ${name}`} disabled={busy} onClick={() => void save(order.filter((n) => n !== name))}>{t('移除')}</button>
                )}
              </span>
            </div>
          </li>
        ))}
      </ol>
      {addable.length > 0 && (
        <label className="pick-order-add">
          <span className="sr-only">{t('加入排序項目')}</span>
          <select data-testid="pick-order-add" aria-label={t('加入排序項目')} value="" disabled={busy} onChange={(e) => e.target.value && void save([...order, e.target.value])}>
            <option value="">{t('選一項加入…')}</option>
            {addable.map((n) => <option key={n} value={n}>{`${n}：${meaning[n as PickOrderName]}`}</option>)}
          </select>
        </label>
      )}
      <button type="button" className="btn btn-sm" data-testid="pick-order-reset" disabled={busy} onClick={() => void save([])}>{t('回到預設')}</button>
      {busy && <span className="hint" role="status"> {t('儲存中…')}</span>}
    </section>
  )
}
