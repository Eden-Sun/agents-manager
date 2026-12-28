import { useEffect, useRef, useState } from 'react'
import { pollGateOpen, usePollWhileVisible } from '../hooks/usePollWhileVisible'
import { balanceView, fetchClaudeApiBalance, type ClaudeApiBalance } from '../api/claudeApiBalance'
import { balanceTooltipLines } from './balanceTooltip'
import { useT } from '../lib/i18n'
import './apiBotUsageBar.css'
import { useUserTimeZone } from '../lib/userTime'

export function ApiBalanceInline() {
  const t = useT()
  const [balance, setBalance] = useState<ClaudeApiBalance | null>(null)
  const aliveRef = useRef(true)
  useEffect(() => {
    aliveRef.current = true
    return () => {
      aliveRef.current = false
    }
  }, [])
  const load = () =>
    fetchClaudeApiBalance()
      .then((b) => {
        if (aliveRef.current) setBalance(b)
      })
      .catch(() => {})
  useEffect(() => {
    if (pollGateOpen(true)) void load()
  }, [])
  usePollWhileVisible(load, 60_000, { onlineOnly: true, inFlightGuard: true })
  const tz = useUserTimeZone()
  const bal = balanceView(balance, new Date(), tz)
  if (bal.usd === undefined && !bal.loggedOut) return null
  const title = bal.source === 'console' || bal.loggedOut ? balanceTooltipLines(balance, bal, t).join('\n') : t('Anthropic 預付餘額（估計）')
  return (
    <span className={`mobile-bot-balance${bal.expiringSoon || bal.loggedOut ? ' warn' : ''}`} title={title}>
      {bal.usd === undefined ? '—' : `${bal.source === 'console' ? '' : '≈ '}$${bal.usd.toFixed(2)}`}
      {bal.loggedOut ? ' ⚠' : ''}
    </span>
  )
}
