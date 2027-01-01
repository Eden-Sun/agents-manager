import { useState, type ReactNode } from 'react'
import { SidebarMenuButton } from './SidebarMenuButton'
import { ADD_PROJECT_EVENT, KIND_STATE_LABEL, type OnbKindRow, type OnbModel } from '../lib/onboarding'
import { useOnboarding } from '../lib/useOnboarding'
import { installBusyKey, installKindOnHost } from '../lib/onboardingActions'
import { AGY_LOGIN_GUIDE, CODEX_LOGIN_GUIDE, MUSE_LOGIN_GUIDE, cliLoginCommand } from '../lib/quotaLogin'
import { useStore } from '../store/store'
import { WINDOWS_INSTALL } from '../lib/windowsSetup'
import { AgyInstallButton } from './AgyInstall'
import { CopyChip } from './CopyChip'
import { HerdrSetup, RecheckButton } from './HerdrSetup'
import { useT } from '../lib/i18n'
import { KindTag } from './KindTag'
import { KIND_LABEL } from './kindMeta'
import { QuotaLoginShell } from './QuotaLoginShell'
import './onboarding.css'

function WindowsInstall({ tool }: { tool: string }) {
  const t = useT()
  if (!(tool in WINDOWS_INSTALL)) return null
  const { command, link } = WINDOWS_INSTALL[tool as keyof typeof WINDOWS_INSTALL]
  return (
    <div className="onb-win">
      <CopyChip label="PowerShell" value={command} title={t('在 PowerShell 執行這行安裝')} />
      <a href={link} target="_blank" rel="noreferrer">
        {t('官方說明')}
      </a>
    </div>
  )
}

function KindRowView({ row }: { row: OnbKindRow }) {
  const t = useT()
  const installBusy = useStore((s) => s.busy[installBusyKey('local', row.kind)] === true)
  const windows = useStore((s) => s.platform === 'windows')
  const label = KIND_LABEL[row.kind]
  return (
    <li className={`onb-row is-${row.state}`} data-kind={row.kind} data-state={row.state}>
      <span className="onb-mark" aria-hidden="true">
        {row.state === 'ok' ? '✓' : row.state === 'unknown' ? '?' : row.state === 'out' ? '!' : '○'}
      </span>
      <KindTag kind={row.kind} />
      <span className="onb-name">{label}</span>
      <span className="onb-state">
        {t.tr(KIND_STATE_LABEL[row.state])}
        {row.state !== 'missing' && row.version ? ` ${row.version}` : ''}
        {row.account ? t('（{account}）', { account: row.account }) : ''}
      </span>
      {row.state === 'missing' ? (
        windows ? (
          <WindowsInstall tool={row.kind} />
        ) : row.kind === 'agy' ? (
          <div className="onb-act">
            <AgyInstallButton host="local" />
          </div>
        ) : (
          <button
            type="button"
            className="btn primary onb-act"
            disabled={installBusy}
            title={t('在本機開 shell 執行 {kind} 的官方安裝指令', { kind: label })}
            onClick={() => void installKindOnHost('local', row.kind)}
          >
            {installBusy ? t('安裝中…') : t('安裝')}
          </button>
        )
      ) : row.state === 'out' ? (
        <div className="onb-act">
          <QuotaLoginShell host="local" hostLabel={t('本機')} kind={row.kind} command={cliLoginCommand(row.kind, 'local', windows ? 'windows' : '')} guide={row.kind === 'agy' ? t.tr(AGY_LOGIN_GUIDE) : row.kind === 'codex' ? t.tr(CODEX_LOGIN_GUIDE) : row.kind === 'muse' ? t.tr(MUSE_LOGIN_GUIDE) : undefined} />
        </div>
      ) : null}
    </li>
  )
}

type StepState = 'done' | 'now' | 'todo'

function Step({ id, n, state, title, note, children }: { id: string; n: number; state: StepState; title: string; note?: string; children?: ReactNode }) {
  return (
    <li className={`onb-step is-${state}`} data-step={id} data-state={state} aria-current={state === 'now' ? 'step' : undefined}>
      <span className="onb-num" aria-hidden="true">
        {state === 'done' ? '✓' : n}
      </span>
      <div className="onb-step-main">
        <div className="onb-step-title">
          <span>{title}</span>
          {note ? <span className="onb-state">{note}</span> : null}
        </div>
        {children}
      </div>
    </li>
  )
}

function CliRows({ m }: { m: OnbModel }) {
  const t = useT()
  return (
    <>
      <ul className="onb-list">
        {m.rows.map((r) => (
          <KindRowView key={r.kind} row={r} />
        ))}
      </ul>
      {m.optional.length > 0 ? (
        <details className="onb-more">
          <summary>{t('其他 CLI（選用）')}</summary>
          <ul className="onb-list">
            {m.optional.map((r) => (
              <KindRowView key={r.kind} row={r} />
            ))}
          </ul>
        </details>
      ) : null}
    </>
  )
}

export function OnboardingChecklist() {
  const t = useT()
  const m = useOnboarding()
  const projects = useStore((s) => s.projects)
  const requestOpenBotSheet = useStore((s) => s.requestOpenBotSheet)
  const windows = useStore((s) => s.platform === 'windows')
  const version = useStore((s) => s.localHerdr.server_version)
  const herdrReady = m.herdr === 'ok'
  const ready = herdrReady && m.anyReady
  const hasProject = projects.length > 0
  return (
    <div className="onb" role="group" aria-label={t('環境準備')}>
      <ol className="onb-steps">
        <Step id="herdr" n={1} state={herdrReady ? 'done' : 'now'} title="herdr" note={herdrReady ? `${t('已連線')}${version ? ` ${version}` : ''}` : undefined}>
          {herdrReady ? null : <HerdrSetup state={m.herdr} />}
        </Step>
        <Step id="cli" n={2} state={m.anyReady ? 'done' : herdrReady ? 'now' : 'todo'} title={t('安裝並登入至少一種 CLI')}>
          <CliRows m={m} />
        </Step>
        {m.needed ? (
          <>
            <Step id="project" n={3} state={hasProject ? 'done' : ready ? 'now' : 'todo'} title={t('新增 Project')}>
              {ready && !hasProject ? (
                <button type="button" className="btn primary" onClick={() => window.dispatchEvent(new Event(ADD_PROJECT_EVENT))}>
                  {t('新增 Project')}
                </button>
              ) : null}
            </Step>
            <Step id="bot" n={4} state={ready && hasProject ? 'now' : 'todo'} title={t('新增 Bot')}>
              {ready && hasProject ? (
                <button type="button" className="btn primary" onClick={() => requestOpenBotSheet(projects[0].id)}>
                  {t('新增 Bot')}
                </button>
              ) : null}
            </Step>
          </>
        ) : null}
      </ol>
      {herdrReady ? (
        <div className="onb-foot">
          {m.needed ? null : <span>{t('環境已就緒。')}</span>}
          <RecheckButton />
        </div>
      ) : null}
      {windows ? <p className="onb-all hint">{t('Windows 尚不支援：預覽、SSH 遠端主機、一鍵更新、分享資料夾。')}</p> : null}
    </div>
  )
}

function useHeadline(m: OnbModel): string {
  const t = useT()
  if (m.herdr === 'checking') return t('正在檢查環境…')
  if (m.herdr === 'missing') return m.anyReady ? t('還差一步：安裝 herdr') : t('第一步：安裝 herdr')
  if (m.herdr === 'old') return t('還差一步：更新 herdr')
  if (m.herdr === 'down') return t('herdr 還沒連上')
  if (m.next === 'cli') return t('還沒有可用的 agent CLI：先安裝並登入一種')
  return t('已有可用的 CLI，接著新增 Project')
}

export function OnboardingBanner({ compact, onOpenSidebar }: { compact: boolean; onOpenSidebar?: () => void }) {
  const t = useT()
  const m = useOnboarding()
  const headline = useHeadline(m)
  const [open, setOpen] = useState(false)
  if (!m.needed) return null
  const expanded = !compact || open
  return (
    <section className={`onb-banner${compact ? ' is-compact' : ''}`} aria-label={t('環境準備')}>
      <div className="onb-inner">
        <header className="onb-head">
          {compact ? null : (
            <SidebarMenuButton className="btn icon-btn menu-btn onb-menu" onClick={onOpenSidebar} />
          )}
          <div className="onb-title">
            <span className="onb-sub">{t('環境準備')}</span>
            <h2>{headline}</h2>
          </div>
          {compact ? (
            <button type="button" className="btn" aria-expanded={open} onClick={() => setOpen(!open)}>
              {open ? t('收合') : t('展開')}
            </button>
          ) : null}
        </header>
        {expanded ? <OnboardingChecklist /> : null}
      </div>
    </section>
  )
}
