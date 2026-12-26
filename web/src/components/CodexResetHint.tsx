import { fmtDateTime } from '../lib/userTime'
import { useLang, useT } from '../lib/i18n'
import { resetCountdown, useCodexReset } from '../store/codexReset'
import { PHONE_QUERY, useMediaQuery } from '../hooks/useMediaQuery'
import './codexResetHint.css'

export function CodexResetHint({ now, detail = false, short = false }: { now: number; detail?: boolean; short?: boolean }) {
  const t = useT()
  const lang = useLang()
  const phone = useMediaQuery(PHONE_QUERY)
  const info = useCodexReset((s) => s.info)
  if (!info) return null
  const stale = now - Date.parse(info.checked_at) > 70 * 60_000
  const upcoming = info.upcoming && !stale
  if (!detail && !upcoming) return null
  const last = info.last_reset_at ? fmtDateTime(new Date(info.last_reset_at), { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hour12: false }) : t('尚無紀錄')
  const countdown = upcoming ? resetCountdown(info.upcoming_window, now) : null
  const announcement = countdown ? `${t('即將重置')} · ${countdown.detail}` : t('即將重置')
  const target = countdown && info.upcoming_window ? fmtDateTime(Date.parse(info.upcoming_window.target_at), { dateStyle: 'medium', timeStyle: 'long' }) : ''
  const badgeLong = countdown?.badge ?? t('官方即將重置')
  const badgeText = !detail && (short || phone || lang === 'en') ? (countdown?.badgeShort ?? badgeLong) : badgeLong
  const title = `${badgeText !== badgeLong ? `${badgeLong}\n` : ''}${stale ? t('資料過期') : upcoming ? t('即將重置（公告預告，尚未確認生效）') : t('Codex 重置紀錄')}${countdown ? `\n${countdown.detail} · ${target}` : ''}\n${t('個人額度仍以 /status 為準。')}\n${t('最近全域重置：{last}', { last })}\n${info.latest?.text ?? ''}\n${t('每 30 分鐘刷新；最後成功讀取：{time}', { time: fmtDateTime(new Date(info.checked_at)) })}\n${t('資料：codex-reset.com（第三方追蹤）')}`
  return <a className={`codex-reset-${detail ? 'detail' : 'badge'}${upcoming ? ' upcoming' : ''}${stale ? ' stale' : ''}`} href={info.source} target="_blank" rel="noopener noreferrer" title={title} aria-label={title}>
    {detail ? <>
      {stale ? <span>{t('資料過期 · ')}</span> : null}
      <span className="codex-reset-record">{t('最近全域重置：{last}', { last })}</span>
      {upcoming ? <span className="codex-reset-announcement">{announcement}</span> : null}
      {' '}<span className="codex-reset-source">codex-reset.com ↗</span>
    </> : badgeText}
  </a>
}
