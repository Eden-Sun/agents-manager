import { useState } from 'react'
import type { HerdrState } from '../lib/onboarding'
import { recheckEnvironment } from '../lib/onboardingActions'
import { copyText } from '../lib/copyText'
import { HERDR_MIN_WINDOWS, WINDOWS_INSTALL } from '../lib/windowsSetup'
import { useT } from '../lib/i18n'
import { useStore } from '../store/store'

export function RecheckButton({ primary }: { primary?: boolean }) {
  const t = useT()
  const busy = useStore((s) => s.busy['tools:local'] === true)
  return (
    <button type="button" className={`btn onb-recheck${primary ? ' primary' : ''}`} disabled={busy} title={t('重新檢查 herdr 與本機的 CLI')} onClick={() => void recheckEnvironment()}>
      {busy ? t('檢查中…') : t('重新檢查')}
    </button>
  )
}

function CopyCommand({ command, primary }: { command: string; primary?: boolean }) {
  const t = useT()
  const [result, setResult] = useState<'ok' | 'fail' | null>(null)
  const copy = () =>
    void copyText(command).then((ok) => {
      setResult(ok ? 'ok' : 'fail')
      if (ok) setTimeout(() => setResult(null), 2000)
    })
  return (
    <div className="onb-cmd">
      <code>{command}</code>
      <button type="button" className={`btn${primary ? ' primary' : ''}`} aria-label={t('複製指令：{command}', { command })} onClick={copy}>
        {result === 'ok' ? t('已複製') : result === 'fail' ? t('複製失敗，長按選取') : t('複製指令')}
      </button>
    </div>
  )
}

export function HerdrSetup({ state }: { state: HerdrState }) {
  const t = useT()
  const windows = useStore((s) => s.platform === 'windows')
  const herdr = useStore((s) => s.localHerdr)
  const connected = useStore((s) => s.connected)
  const attach = useStore((s) => s.attachCommand)
  const { command, link } = WINDOWS_INSTALL.herdr
  const docs = (
    <a href={link} target="_blank" rel="noreferrer">
      {t('官方說明')}
    </a>
  )
  if (state === 'checking') return <p>{t('正在檢查這台電腦裝了什麼…')}</p>
  if (!windows)
    return (
      <>
        <p>{t('連不上——請確認 herdr 已安裝並在背景執行')}</p>
        <RecheckButton primary />
      </>
    )
  if (state === 'down')
    return (
      <>
        <p>{t('herdr {version} 已安裝，但還沒連上；啟動 Bot、對話、終端都要靠它。', { version: herdr.cli_version ?? '' })}</p>
        <ol className="onb-do">
          <li>
            <span>{t('按「重新檢查」，AG Man 會自己啟動 herdr。')}</span>
            <RecheckButton primary />
          </li>
          <li>
            <span>{t('還是連不上：在 PowerShell 執行這行，視窗不要關，再按一次「重新檢查」。')}</span>
            <CopyCommand command={`${attach} server`} />
          </li>
        </ol>
        {docs}
      </>
    )
  return (
    <>
      <p>
        {state === 'old'
          ? t('herdr {version} 太舊，需要 {min} 以上；主要功能可能不能用', { version: herdr.server_version ?? herdr.cli_version ?? '', min: HERDR_MIN_WINDOWS })
          : t('啟動 Bot、對話、終端都要靠 herdr，這台電腦還沒有安裝。')}
      </p>
      <ol className="onb-do">
        {state === 'old' && connected ? (
          <li>
            <span>{t('先停掉執行中的舊版（執行中的 Bot 會一起停止）：')}</span>
            <CopyCommand command={`${attach} server stop`} />
          </li>
        ) : null}
        <li>
          <span>{t('複製這行指令，貼到 PowerShell 按 Enter 執行：')}</span>
          <CopyCommand command={command} primary />
        </li>
        <li>
          <span>{t('裝好後回到這裡按「重新檢查」，不必重開 AG Man。')}</span>
          <RecheckButton />
        </li>
      </ol>
      {docs}
    </>
  )
}
