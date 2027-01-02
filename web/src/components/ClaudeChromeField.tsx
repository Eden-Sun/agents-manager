import { useStore } from '../store/store'
import { useT } from '../lib/i18n'
import { chromeAllowed, chromeOn } from '../lib/claudeChrome'
import './claudeChromeField.css'

export function ClaudeChromeField({ botId, onSaved }: { botId: string; onSaved: (needsRestart: boolean) => void }) {
  const t = useT()
  const bot = useStore((s) => s.bots.find((b) => b.id === botId) ?? null)
  const busy = useStore((s) => Boolean(s.busy[`chrome:${botId}`]))
  const setClaudeChrome = useStore((s) => s.setClaudeChrome)
  if (!bot || !chromeAllowed(bot)) return null
  const hintId = `bs-chrome-hint-${botId}`
  return (
    <div className="bs-chrome">
      <label className="bs-chrome-toggle">
        <input
          type="checkbox"
          role="switch"
          checked={chromeOn(bot.args)}
          aria-disabled={busy || undefined}
          aria-describedby={hintId}
          onChange={(e) => void setClaudeChrome(botId, e.target.checked).then((needsRestart) => {
            if (needsRestart !== null) onSaved(needsRestart)
          })}
        />
        {t('Claude in Chrome')}
      </label>
      <p id={hintId} className="bs-chrome-warn">
        {t('用的是那台機器上你自己登入的 Chrome；這顆 bot 可以操作你已登入的每一個網站。重啟 Bot 後生效。')}
      </p>
    </div>
  )
}
