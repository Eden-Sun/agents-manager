import { useState } from 'react'
import { saveMuseApiSettings } from '../api/museApi'
import { useT } from '../lib/i18n'
import { publishMuseApiSettings } from '../lib/museChip'
import { useStore } from '../store/store'
import { ConfirmDialog } from './ConfirmDialog'
import { KindGlyph } from './KindTag'

export function MuseGoPaidChip() {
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

  const title = t('Muse (Claude) 免費期已結束，bot 已停止。點一下改成付費後繼續使用。')
  return (
    <>
      <button type="button" className="quota-balance estimate muse-chip" data-k="muse-claude-balance" title={title} aria-label={title} disabled={busy} onClick={() => setOpen(true)}>
        <KindGlyph kind="muse-claude" label="Muse (Claude)" />
        <span className="quota-balance-v muse-chip-lines">
          <span>{t('已到期')}</span>
          <span className="muse-go-paid">{t('改付費')}</span>
        </span>
      </button>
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
