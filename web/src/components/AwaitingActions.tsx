import { useT } from '../lib/i18n'
export function AwaitingActions({
  busy,
  onDone,
  onNotSure,
  doneLabel,
  notSureLabel,
  groupLabel,
}: {
  busy: boolean
  onDone: () => void
  onNotSure: () => void
  doneLabel?: string
  notSureLabel?: string
  groupLabel?: string
}) {
  const t = useT()
  return (
    <div className="ledger-awaiting">
      <div className="ledger-awaiting-btns" role={groupLabel ? 'group' : undefined} aria-label={groupLabel}>
        <button type="button" className="ledger-awaiting-done" disabled={busy} onClick={onDone}>
          {doneLabel ?? t('完成')}
        </button>
        <button type="button" className="ledger-awaiting-notsure" disabled={busy} onClick={onNotSure}>
          {notSureLabel ?? t('不知道')}
        </button>
      </div>
    </div>
  )
}
