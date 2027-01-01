import { useEffect, useState, type KeyboardEvent } from 'react'
import { kindDisabled, useStore } from '../store/store'
import {
  ENV_TABS,
  getRememberedTab,
  rememberTab,
  resolveInitialEnvTab,
  type EnvTabBadges,
  type EnvTabId,
} from '../lib/envTabs'
import { buildHostCheck, updatableCount } from '../store/updateCheck'
import { fetchIntegrationUpdates, type IntegrationHost } from '../api/integrationUpdates'
import { herdrHostBlocked } from '../store/herdrUpdate'
import { useT } from '../lib/i18n'

import { OnboardingChecklist } from './OnboardingChecklist'
import { useOnboarding } from '../lib/useOnboarding'
import { HostsPanel } from './HostsPanel'
import { ExternalAccessSettings } from './ExternalAccessSettings'
import { WindowsBackgroundSettings } from './WindowsBackgroundSettings'
import { UpdateCheckPanel } from './UpdateCheckPanel'
import { IdentitiesPanel } from './IdentitiesPanel'
import { JudgePanel } from './JudgePanel'
import { ClaudeApiPanel } from './ClaudeApiPanel'
import { PickRulesPanel } from './PickRulesPanel'
import { VoiceAndTranslatePanel } from './VoiceAndTranslatePanel'
import { OpenAiApiPanel } from './OpenAiApiPanel'
import { GeminiApiSettings } from './GeminiApiSettings'
import { MuseApiSettings } from './MuseApiSettings'
import { KindDisplayToggle } from './KindTag'
import { KeepAwakeToggle } from './KeepAwakeToggle'
import { LanguageToggle } from './LanguageToggle'
import { PushSettings } from './PushSettings'
import { TimeZoneSettings } from './TimeZoneSettings'
import { TurboModeSettings } from './TurboModeSettings'
import { DangerousRmSettings } from './DangerousRmSettings'
import { useTurboOn } from '../store/turboMode'
import './envShell.css'

export function EnvShell() {
  const t = useT()
  const hosts = useStore((s) => s.hosts)
  const localTools = useStore((s) => s.localTools)
  const localHerdr = useStore((s) => s.localHerdr)
  const upstream = useStore((s) => s.upstreamUpdates)
  const disabledKinds = useStore((s) => s.disabledKinds)
  void disabledKinds

  const onboarding = useOnboarding()
  const windows = useStore((s) => s.platform === 'windows')
  const turboOn = useTurboOn()

  const [integrationSnap, setIntegrationSnap] = useState<IntegrationHost[] | null>(null)

  const hostsDown = hosts.filter((h) => !h.connected).length

  useEffect(() => {
    let live = true
    fetchIntegrationUpdates()
      .then((hosts) => {
        if (live) setIntegrationSnap(hosts)
      })
      .catch(() => {
      })
    return () => {
      live = false
    }
  }, [])

  let updatesCount = 0
  if (upstream) {
    const shared = new Set(hosts.filter((h) => h.shared_session).map((h) => h.name))
    const localCheck = buildHostCheck({
      host: 'local',
      tools: localTools,
      herdr: localHerdr,
      upstream,
      integration: integrationSnap?.find((h) => h.host === 'local') ?? null,
      herdrBlocked: herdrHostBlocked('local', shared),
    })
    const visible = (host: string, rows: typeof localCheck.rows) => {
      const st = useStore.getState()
      return rows.filter((r) => {
        if (r.action?.kind === 'cli') return !kindDisabled(st, host, r.action.cliKind)
        if (r.action?.kind === 'agy') return !kindDisabled(st, host, 'agy')
        return true
      })
    }
    updatesCount += updatableCount(visible('local', localCheck.rows))
    for (const h of hosts) {
      const hc = buildHostCheck({
        host: h.name,
        tools: h.tools,
        herdr: h.herdr,
        upstream,
        integration: integrationSnap?.find((item) => item.host === h.name) ?? null,
        herdrBlocked: herdrHostBlocked(h.name, shared),
      })
      updatesCount += updatableCount(visible(h.name, hc.rows))
    }
  }

  const badges: EnvTabBadges = {
    setup: onboarding.needed && onboarding.pending > 0 ? { text: t('{n} 待處理', { n: onboarding.pending }), tone: 'warn' } : null,
    hosts: hostsDown > 0 ? { text: t('{n} 未連線', { n: hostsDown }), tone: 'bad' } : null,
    updates: updatesCount > 0 ? { text: t('{n} 可更新', { n: updatesCount }), tone: 'warn' } : null,
    identities: turboOn ? { text: t('極速'), tone: 'turbo' } : null,
  }

  const [activeTab, setActiveTab] = useState<EnvTabId>(() => resolveInitialEnvTab(badges, getRememberedTab()))
  const [guideDismissed, setGuideDismissed] = useState(() => {
    try {
      return localStorage.getItem('am:env-guide-dismissed') === '1'
    } catch {
      return false
    }
  })

  const dismissGuide = () => {
    setGuideDismissed(true)
    try {
      localStorage.setItem('am:env-guide-dismissed', '1')
    } catch {
    }
  }

  const selectTab = (id: EnvTabId) => {
    setActiveTab(id)
    rememberTab(id)
  }

  const handleKeyDown = (e: KeyboardEvent<HTMLButtonElement>, currentIndex: number) => {
    let nextIndex = currentIndex
    if (e.key === 'ArrowDown' || e.key === 'ArrowRight') {
      e.preventDefault()
      nextIndex = (currentIndex + 1) % ENV_TABS.length
    } else if (e.key === 'ArrowUp' || e.key === 'ArrowLeft') {
      e.preventDefault()
      nextIndex = (currentIndex - 1 + ENV_TABS.length) % ENV_TABS.length
    } else if (e.key === 'Home') {
      e.preventDefault()
      nextIndex = 0
    } else if (e.key === 'End') {
      e.preventDefault()
      nextIndex = ENV_TABS.length - 1
    }

    if (nextIndex !== currentIndex) {
      const target = ENV_TABS[nextIndex]
      if (target) {
        selectTab(target.id)
        const btn = document.getElementById(`env-tab-${target.id}`)
        btn?.focus()
      }
    }
  }

  return (
    <div className="env-shell env-panel">
      <div className="env-nav" role="tablist" aria-label={t('環境設定分類')}>
        {ENV_TABS.map((tab, idx) => {
          const isSelected = activeTab === tab.id
          const badge = badges[tab.id]
          return (
            <button
              type="button"
              key={tab.id}
              role="tab"
              id={`env-tab-${tab.id}`}
              className="env-nav-btn"
              aria-controls={`env-panel-${tab.id}`}
              aria-selected={isSelected}
              onClick={() => selectTab(tab.id)}
              onKeyDown={(e) => handleKeyDown(e, idx)}
            >
              <span className="env-nav-label">{t.tr(tab.label)}</span>
              {badge ? (
                <span className={`env-nav-meta${badge.tone ? ` ${badge.tone}` : ''}`}>{badge.text}</span>
              ) : null}
            </button>
          )
        })}
      </div>

      <div className="env-main">
        {!guideDismissed ? (
          <div className="env-guide-banner" role="status">
            <span className="env-guide-text">{t('點選分頁可切換環境準備、主機、更新檢查、身份與各項服務設定。')}</span>
            <button type="button" className="btn btn-sm" onClick={dismissGuide}>
              {t('我知道了')}
            </button>
          </div>
        ) : null}
        <section
          role="tabpanel"
          id="env-panel-setup"
          aria-labelledby="env-tab-setup"
          className="env-tabpanel"
          hidden={activeTab !== 'setup'}
        >
          <h2 className="page-title">{t('環境準備')}</h2>
          <OnboardingChecklist />
          {activeTab === 'setup' && windows && <WindowsBackgroundSettings />}
        </section>

        <section
          role="tabpanel"
          id="env-panel-hosts"
          aria-labelledby="env-tab-hosts"
          className="env-tabpanel"
          hidden={activeTab !== 'hosts'}
        >
          <h2 className="page-title">{t('主機')}</h2>
          {activeTab === 'hosts' && <ExternalAccessSettings />}
          <HostsPanel />
        </section>

        <section
          role="tabpanel"
          id="env-panel-updates"
          aria-labelledby="env-tab-updates"
          className="env-tabpanel"
          hidden={activeTab !== 'updates'}
        >
          <h2 className="page-title">{t('更新檢查')}</h2>
          <UpdateCheckPanel />
        </section>

        <section
          role="tabpanel"
          id="env-panel-identities"
          aria-labelledby="env-tab-identities"
          className="env-tabpanel"
          hidden={activeTab !== 'identities'}
        >
          <h2 className="page-title">{t('身份')}</h2>
          {activeTab === 'identities' && <TurboModeSettings />}
          {activeTab === 'identities' && <DangerousRmSettings />}
          <IdentitiesPanel />
        </section>

        <section
          role="tabpanel"
          id="env-panel-pick"
          aria-labelledby="env-tab-pick"
          className="env-tabpanel"
          hidden={activeTab !== 'pick'}
        >
          <h2 className="page-title">{t('挑人規則')}</h2>
          {activeTab === 'pick' && <PickRulesPanel />}
        </section>

        <section
          role="tabpanel"
          id="env-panel-judge"
          aria-labelledby="env-tab-judge"
          className="env-tabpanel"
          hidden={activeTab !== 'judge'}
        >
          <h2 className="page-title">{t('Jev 建議')}</h2>
          <JudgePanel />
        </section>

        <section
          role="tabpanel"
          id="env-panel-ai-features"
          aria-labelledby="env-tab-ai-features"
          className="env-tabpanel"
          hidden={activeTab !== 'ai-features'}
        >
          <h2 className="page-title">{t('語音與翻譯')}</h2>
          <VoiceAndTranslatePanel onJump={selectTab} />
        </section>

        <section
          role="tabpanel"
          id="env-panel-claude-api"
          aria-labelledby="env-tab-claude-api"
          className="env-tabpanel"
          hidden={activeTab !== 'claude-api'}
        >
          <h2 className="page-title">Claude API</h2>
          <ClaudeApiPanel onOpenOpenAi={() => selectTab('openai-api')} onOpenGemini={() => selectTab('gemini-api')} onOpenFeatures={() => selectTab('ai-features')} />
        </section>

        <section
          role="tabpanel"
          id="env-panel-openai-api"
          aria-labelledby="env-tab-openai-api"
          className="env-tabpanel"
          hidden={activeTab !== 'openai-api'}
        >
          <h2 className="page-title">OpenAI API</h2>
          <OpenAiApiPanel />
        </section>

        <section
          role="tabpanel"
          id="env-panel-gemini-api"
          aria-labelledby="env-tab-gemini-api"
          className="env-tabpanel"
          hidden={activeTab !== 'gemini-api'}
        >
          <h2 className="page-title">Gemini API</h2>
          <GeminiApiSettings />
        </section>

        <section
          role="tabpanel"
          id="env-panel-muse-api"
          aria-labelledby="env-tab-muse-api"
          className="env-tabpanel"
          hidden={activeTab !== 'muse-api'}
        >
          <h2 className="page-title">Meta API</h2>
          <MuseApiSettings />
        </section>

        <section
          role="tabpanel"
          id="env-panel-display"
          aria-labelledby="env-tab-display"
          className="env-tabpanel"
          hidden={activeTab !== 'display'}
        >
          <h2 className="page-title">{t('顯示')}</h2>
          <LanguageToggle />
          <KindDisplayToggle />
          <KeepAwakeToggle />
          <TimeZoneSettings />
          <PushSettings />
        </section>
      </div>
    </div>
  )
}
