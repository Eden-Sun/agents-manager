import { useState } from 'react'
import { saveMuseApiSettings } from '../api/museApi'
import { useT } from '../lib/i18n'
import { publishMuseApiSettings } from '../lib/museChip'
import { useStore } from '../store/store'
import { ConfirmDialog } from './ConfirmDialog'
import { KindGlyph } from './KindTag'

export function MuseGoPaidChip({ amount, title, variant = 'chip' }: { amount: string; title: string; variant?: 'chip' | 'row' }) {
  const t = useT()
  const [open, setOpen] = useState(false)
  const [busy, setBusy] = useState(false)
  const notify = useStore((s) => s.notify)

  const goPaid = () => {
    setOpen(false)
    setBusy(true)
    void saveMuseApiSettings({ auto_stop: false, reset_count: true })
      .then((r) => {
        if (r.ok) {
          publishMuseApiSettings(r.settings)
          notify('info', t('Muse (Claude) 已改成付費，現在可以啟動 bot。'))
        } else {
          notify('error', t('儲存失敗：{message}', { message: r.message }))
        }
      })
      .finally(() => setBusy(false))
  }

  return (
    <>
      {variant === 'row' ? (
        <button type="button" className="quota-pop-balance" data-k="muse-claude-row" title={title} aria-label={title} disabled={busy} onClick={() => setOpen(true)}>
          <KindGlyph kind="muse-claude" label="Muse (Claude)" />
          <span className="quota-pop-balance-k">Muse</span>
          <span className="quota-pop-balance-v">{`${t('已用')} · ${amount}`}</span>
          <span className="gopaid-tag">{t('改成付費')}</span>
        </button>
      ) : (
        <button type="button" className="quota-balance estimate muse-gopaid" data-k="muse-claude-balance" title={title} aria-label={title} disabled={busy} onClick={() => setOpen(true)}>
          <KindGlyph kind="muse-claude" label="Muse (Claude)" />
          <span className="quota-balance-v">{amount}</span>
        </button>
      )}
      <ConfirmDialog
        open={open}
        title={t('Muse (Claude) 改成付費')}
        width={420}
        confirmLabel={t('改成付費')}
        onCancel={() => setOpen(false)}
        onConfirm={goPaid}
        body={
          <>
            <p>{t('免費期已結束。確認後，所有 Muse (Claude) bot 的用量都由 Meta 計費，而且不會再自動停止。')}</p>
            <p>{t('金額從現在重新計算。bot 不會自動啟動；停用期間留下的排隊訊息，啟動後可能會送出並計費。')}</p>
          </>
        }
      />
    </>
  )
}
