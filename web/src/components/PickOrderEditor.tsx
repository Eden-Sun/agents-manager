import { useEffect, useRef, useState } from 'react'
import { proposeOrder, saveOrder, type OrderProposal, type PickOrderName } from '../api/executorRules'
import { useT } from '../lib/i18n'
import { ApiError } from '../api/types'
import { useOrderMeanings } from './pickOrderNames'

type Answer = { result: OrderProposal }

export function PickOrderEditor({ order, names, sentenceOn, onSaved }: { order: string[]; names: string[]; sentenceOn: boolean; onSaved: () => Promise<void> }) {
  const t = useT()
  const meaning = useOrderMeanings()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const inFlight = useRef(false)
  const alive = useRef(true)
  useEffect(() => {
    alive.current = true
    return () => { alive.current = false }
  }, [])

  const [sentence, setSentence] = useState('')
  const [converting, setConverting] = useState(false)
  const [answer, setAnswer] = useState<Answer | null>(null)
  const [failure, setFailure] = useState<string | null>(null)
  const [noRoute, setNoRoute] = useState(false)
  const seq = useRef(0)
  const converter = useRef(false)

  const save = async (next: string[]): Promise<boolean> => {
    if (inFlight.current) return false
    inFlight.current = true
    setBusy(true)
    try {
      await saveOrder(next)
      await onSaved()
      setError(null)
      return true
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
      return false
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

  const invalidate = () => {
    seq.current++
    setAnswer(null)
    setFailure(null)
  }
  const changeSentence = (value: string) => {
    setSentence(value)
    invalidate()
  }
  const convert = async () => {
    const text = sentence.trim()
    if (!text || converter.current) return
    converter.current = true
    setConverting(true)
    invalidate()
    const mine = seq.current
    try {
      const result = await proposeOrder(text)
      if (alive.current && mine === seq.current) setAnswer({ result })
    } catch (e) {
      if (!alive.current || mine !== seq.current) return
      if (e instanceof ApiError && (e.status === 404 || e.status === 405)) setNoRoute(true)
      else setFailure(e instanceof Error ? e.message : String(e))
    } finally {
      converter.current = false
      if (alive.current) setConverting(false)
    }
  }
  const apply = async () => {
    if (!answer || answer.result.error) return
    const ok = await save(answer.result.order)
    if (ok && alive.current) {
      setAnswer(null)
      setSentence('')
    }
  }
  const cancel = () => {
    seq.current++
    setAnswer(null)
    setFailure(null)
  }

  const addable = names.filter((n) => !order.includes(n))
  const answerError = answer?.result.error ?? ''
  const notMapped = answerError === 'not_mapped'
  const proposal = answer?.result
  const proposed = new Set(proposal?.order ?? [])
  const dropped = order.filter((n) => (n === 'near_reset' || n === 'queue') && !proposed.has(n))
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

      <div className="pick-order-sentence">
        {noRoute ? (
          <p className="hint" data-testid="pick-order-no-route">{t('伺服器還不能用一句話轉換順序（需要更新）。')}</p>
        ) : (
          <>
            <label className="pick-order-sentence-input">
              <span>{t('用一句話描述順序')}</span>
              <input type="text" maxLength={500} value={sentence} placeholder={t('快重置的先用，再挑閒置的')} disabled={!sentenceOn} onChange={(e) => changeSentence(e.target.value)} />
            </label>
            <button type="button" className="btn" data-testid="pick-order-convert" disabled={!sentenceOn || converting || sentence.trim() === ''} onClick={() => void convert()}>
              {converting ? t('轉換中…') : t('轉成順序')}
            </button>
            {!sentenceOn && <p className="pick-warn">{t('文字轉順序目前沒有開（Claude API 的「挑人規則轉換」用途）。清單仍可直接調整。')}</p>}
            {failure && <p className="pick-error" role="alert">{t('轉換失敗（{error}），清單沒有變。', { error: failure })}</p>}
            {answer && notMapped && <p className="pick-error" role="alert">{t('這句話對不上任何已知的順序條件，請換個說法或直接調整清單')}</p>}
            {answer && answerError === 'disabled' && <p className="pick-warn">{t('文字轉順序目前沒有開（Claude API 的「挑人規則轉換」用途）。清單仍可直接調整。')}</p>}
            {answer && answerError !== '' && answerError !== 'not_mapped' && answerError !== 'disabled' && (
              <p className="pick-error" role="alert">{t('轉換失敗（{error}），清單沒有變。', { error: answerError })}</p>
            )}
            {answer && answer.result.not_understood.length > 0 && (
              <div className="pick-order-unread">
                <h4>{t('看不懂的部分')}</h4>
                <ul>{answer.result.not_understood.map((part) => <li key={part}>{part}</li>)}</ul>
              </div>
            )}
            {proposal && answerError === '' && (
              <div className="pick-order-proposal" data-testid="pick-order-proposal">
                <h4>{t('建議的順序')}</h4>
                <ol>
                  {proposal.order_effective.map((name) => (
                    <li key={name}>
                      <code>{name}</code> <span>{meaning[name as PickOrderName]}</span>
                      {!proposed.has(name) && <span className="pick-order-added"> {t('沒提到，照預設接在後面')}</span>}
                    </li>
                  ))}
                </ol>
                {dropped.length > 0 && <p className="pick-warn">{t('套用後會移除：{names}', { names: dropped.join('、') })}</p>}
                <div className="pick-order-decide">
                  <button type="button" className="btn" data-testid="pick-order-apply" disabled={busy} onClick={() => void apply()}>{t('套用')}</button>
                  <button type="button" className="btn" data-testid="pick-order-cancel" disabled={busy} onClick={cancel}>{t('取消')}</button>
                </div>
              </div>
            )}
          </>
        )}
      </div>
    </section>
  )
}
