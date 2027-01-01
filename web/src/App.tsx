import { createPortal } from 'react-dom'
import { createNoticeHost, mountNoticeHost, useNoticeSlot } from './lib/noticeSlot'
import { AgmDeleteConfirm } from './components/AgmDeleteConfirm'
import { SidebarMenuButton } from './components/SidebarMenuButton'
import { ResetCreditOffer } from './components/ResetCreditOffer'
import { useCallback, useEffect, useRef, useState, useLayoutEffect } from 'react'
import { MOCK_MODE } from './api'
import { useDialogFocus } from './hooks/useDialogFocus'
import { useViewportPin } from './hooks/useViewportPin'
import { useWakeLockHolder } from './hooks/useWakeLock'
import { useFileDropGuard } from './hooks/useFileDropGuard'
import { DRAWER_QUERY, useMediaQuery } from './hooks/useMediaQuery'
import { usePrimaryJumpKeys } from './hooks/usePrimaryJumpKeys'
import { useBotSwitchKeys } from './hooks/useBotSwitchKeys'
import { dialogOpen } from './lib/dialogOpen'
import { ChatPanel } from './components/ChatPanel'
import { HostOfflineBanner } from './components/HostOffline'
import { HostBackBanner } from './components/HostBackBanner'
import { LoginPromptBanner } from './components/LoginPromptBanner'
import { CodexLoginReplaceDialog } from './components/CodexLoginReplaceDialog'
import { ApiModelConflictDialog } from './components/ApiModelConflictDialog'
import { OnboardingBanner } from './components/OnboardingChecklist'
import { herdrDropBannerHidden } from './lib/onboarding'
import { useOnboarding } from './lib/useOnboarding'
import { lazy, Suspense } from 'react'

const PreviewKeyboard = lazy(() => import('./components/PreviewKeyboard'))
const ProjectSettingsPanel = lazy(() => import('./components/ProjectSettingsPanel').then((m) => ({ default: m.ProjectSettingsPanel })))
import { HostShellPanelDeferred } from './components/deferred'
import { ImageShelf } from './components/ImageShelf'
import { previewKeyboardFrame } from './store/mobilePreview'
import { MobilePreview } from './components/MobilePreview'
import { MobileScreenshot } from './components/MobileScreenshot'
import { PreviewColumn } from './components/PreviewColumn'
import { Sidebar } from './components/Sidebar'
import { TurboGlobal } from './components/TurboMarks'
import { VoiceCallBarSlot } from './components/VoiceCallBarSlot'
import { VoiceCallOverlay } from './components/VoiceCallOverlay'
import { MeetingOverlay } from './meeting/MeetingOverlay'
import { screenTitle, useDrawerRoute } from './store/routeSync'
import { useStore } from './store/store'
import { useBlockedPrefetch } from './hooks/useBlockedPrefetch'
import { titleUnread } from './store/unread'
import './components/relayedMessage.css'
import { useT } from './lib/i18n'
import { installPhoneUseReporter } from './lib/phoneUse'
import { installPresenceReporter, installPushClickBridge, parseResetOfferUrl, takeBotFromColdStart } from './lib/pushNotify'
import { isStandalone, pageTitle } from './lib/pageTitle'
import { reopenResetCreditOffer } from './store/resetCreditOffer'
import { drawerShouldClose } from './lib/drawerNav'
import { StaleBundleBanner } from './components/StaleBundleBanner'
import { ChunkLoadNotice } from './components/ChunkLoadNotice'
import { ChunkBoundary } from './lib/ChunkBoundary'

const BASE_TITLE = (typeof document === 'undefined' ? 'Agents Manager' : document.title)
  .replace(/^\(\d+\+?\)\s*/, '')
  .split(' · ')
  .slice(-1)[0]

const COLD_START_BOT = typeof window === 'undefined' ? null : takeBotFromColdStart(window.location, window.history)

function usePushClickBridge() {
  useEffect(() => installPushClickBridge(), [])
  useEffect(() => {
    let unsubReady: (() => void) | null = null
    if (COLD_START_BOT) {
      let done = false
      const pick = () => {
        if (done || !useStore.getState().ready) return
        done = true
        unsubReady?.()
        useStore.getState().selectBot(COLD_START_BOT)
      }
      unsubReady = useStore.subscribe(pick)
      pick()
    }
    const onOpen = (ev: Event) => useStore.getState().selectBot((ev as CustomEvent<{ botId: string }>).detail.botId)
    window.addEventListener('agm:open-bot', onOpen)
    const onOffer = (ev: Event) => reopenResetCreditOffer((ev as CustomEvent<{ key: string }>).detail.key)
    window.addEventListener('agm:open-reset-offer', onOffer)
    const initial = parseResetOfferUrl(window.location.href)
    if (initial) {
      reopenResetCreditOffer(initial)
      try {
        window.history.replaceState(window.history.state, '', window.location.pathname)
      } catch {
      }
    }
    const stop = installPresenceReporter(() => useStore.getState().selectedBotId)
    const stopPhoneUse = installPhoneUseReporter()
    return () => {
      unsubReady?.()
      window.removeEventListener('agm:open-bot', onOpen)
      window.removeEventListener('agm:open-reset-offer', onOffer)
      stop()
      stopPhoneUse()
    }
  }, [])
}

function useUnread() {
  const total = useStore(titleUnread)
  const screen = useStore(screenTitle)
  const markCurrentRead = useStore((s) => s.markCurrentRead)
  useEffect(() => {
    document.title = pageTitle({ base: BASE_TITLE, total, screen, standalone: isStandalone() })
  }, [total, screen])
  useEffect(() => {
    const seen = () => markCurrentRead()
    window.addEventListener('focus', seen)
    document.addEventListener('visibilitychange', seen)
    return () => {
      window.removeEventListener('focus', seen)
      document.removeEventListener('visibilitychange', seen)
    }
  }, [markCurrentRead])
}

import { collectClaudeExpiryAlerts, formatExpiryTime } from './lib/claudeLoginExpiry'
export function Notices() {
  const t = useT()
  const notices = useStore((s) => s.notices)
  const dismiss = useStore((s) => s.dismiss)
  const holdNotices = useStore((s) => s.holdNotices)
  const releaseNotices = useStore((s) => s.releaseNotices)
  const localClaudeLoginExpiresAt = useStore((s) => s.localClaudeLoginExpiresAt)
  const hosts = useStore((s) => s.hosts)
  const dismissedLoginExpiry = useStore((s) => s.dismissedLoginExpiry)
  const dismissLoginExpiry = useStore((s) => s.dismissLoginExpiry)
  const loginIdentity = useStore((s) => s.loginIdentity)
  const slot = useNoticeSlot()
  const home = useRef<HTMLDivElement>(null)
  const [host] = useState(createNoticeHost)
  useLayoutEffect(() => mountNoticeHost(host, home.current), [host])
  useLayoutEffect(() => () => {
    if (!host.querySelector('.notices')?.contains(document.activeElement)) releaseNotices()
  }, [slot, host, releaseNotices])
  const expiryAlerts = collectClaudeExpiryAlerts({
    localExpiry: localClaudeLoginExpiresAt,
    hosts,
    nowMs: Date.now(),
  }).filter((a) => dismissedLoginExpiry[`${a.host}:${a.account}`] !== a.stage)
  const stack = (
    <div
      className="notices"
      role="status"
      aria-live="polite"
      onPointerEnter={(e) => {
        if (e.pointerType !== 'touch') holdNotices()
      }}
      onPointerLeave={(e) => {
        if (e.pointerType !== 'touch' && !e.currentTarget.contains(document.activeElement)) releaseNotices()
      }}
      onFocus={holdNotices}
      onBlur={(e) => {
        if (!e.currentTarget.contains(e.relatedTarget as Node | null) && !e.currentTarget.matches(':hover')) releaseNotices()
      }}
    >
      {expiryAlerts.map((a) => {
        const key = `${a.host}:${a.account}`
        const hostName = a.host === 'local' ? t('本機') : a.host
        const noticeText =
          a.stage === 'expired'
            ? t('{account}（{host}）的 Claude 登入已過期', { account: a.account, host: hostName })
            : t('{account}（{host}）的 Claude 登入將於 {time} 到期', {
                account: a.account,
                host: hostName,
                time: formatExpiryTime(a.expiresAtMs),
              })
        return (
          <div
            key={`expiry:${key}`}
            className={`notice ${a.stage === 'expired' ? 'error' : 'warn'}`}
            role={a.stage === 'expired' ? 'alert' : undefined}
          >
            <span style={{ flex: 1 }}>{noticeText}</span>
            <button
              type="button"
              className="notice-action"
              onClick={() => {
                void loginIdentity(a.host, a.account)
              }}
            >
              {t('重新登入')}
            </button>
            <button type="button" onClick={() => dismissLoginExpiry(key, a.stage)} aria-label={t('關閉')}>
              ✕
            </button>
          </div>
        )
      })}
      {notices.map((n) => {
        const lightInfo = n.kind === 'info' && !n.action
        return (
          <div
            key={n.id}
            className={`notice ${n.kind}${n.topCenter ? ' notice-top-center' : ''}${n.leaving ? ' leaving' : ''}`}
            role={n.kind === 'error' ? 'alert' : undefined}
            onClick={lightInfo ? () => dismiss(n.id) : undefined}
          >
            <span className={n.action?.clampText ? 'notice-text-clamped' : undefined} style={{ flex: 1 }}>{n.text}</span>
            {n.action ? (
              <button
                type="button"
                className="notice-action"
                onClick={(e) => {
                  e.stopPropagation()
                  void n.action?.run()
                  dismiss(n.id)
                }}
              >
                {n.action.label}
              </button>
            ) : null}
            <button
              type="button"
              onClick={(e) => {
                e.stopPropagation()
                dismiss(n.id)
              }}
              aria-label={t('關閉')}
            >
              ✕
            </button>
          </div>
        )
      })}
    </div>
  )
  return (
    <>
      <div className="notices-host" ref={home} />
      {createPortal(
        <>
          {stack}
          <StaleBundleBanner />
        </>,
        host,
      )}
    </>
  )
}

function ConnBanner({ setupShown }: { setupShown: boolean }) {
  const t = useT()
  const connected = useStore((s) => s.connected)
  const platform = useStore((s) => s.platform)
  const projectCount = useStore((s) => s.projects.length)
  const { herdr } = useOnboarding()
  const [everConnected, setEverConnected] = useState(connected)
  if (connected && !everConnected) setEverConnected(true)
  const socket = useStore((s) => s.socket)
  const stateStale = useStore((s) => s.stateStale)
  const hasMessagesStale = useStore((s) => Object.keys(s.messagesStale).length > 0)
  const anyStale = stateStale || hasMessagesStale
  const refreshState = useStore((s) => s.refreshState)
  const retryStaleMessages = useStore((s) => s.retryStaleMessages)
  const herdrDown = socket === 'open' && !connected
  const shouldRetry = herdrDown || anyStale
  const retryNow = useCallback(() => {
    if (herdrDown || stateStale) void refreshState()
    if (hasMessagesStale) void retryStaleMessages()
  }, [herdrDown, stateStale, hasMessagesStale, refreshState, retryStaleMessages])
  useEffect(() => {
    if (!shouldRetry) return
    const id = setInterval(retryNow, 3_000)
    window.addEventListener('focus', retryNow)
    return () => {
      clearInterval(id)
      window.removeEventListener('focus', retryNow)
    }
  }, [retryNow, shouldRetry])
  if (socket === 'open' && connected && !anyStale) return null
  if (herdrDown && !anyStale && herdrDropBannerHidden({ platform, state: herdr, everConnected, projectCount })) return null
  const label =
    socket !== 'open'
      ? socket === 'connecting'
        ? t('正在重新連線 daemon…')
        : t('與 daemon 的連線中斷，正在重試…')
      : anyStale
        ? t('狀態同步失敗，正在重試…')
      : t('daemon 與 herdr 連線中斷，暫時無法送出訊息')
  return (
    <div className="conn-banner" role="status">
      <span className={`conn-dot ${socket === 'open' && !connected ? 'closed' : socket}`} />
      <span>{label}</span>
      {setupShown && herdrDown && !anyStale ? null : (
        <button type="button" className="btn conn-retry" onClick={retryNow}>
          {t('立即重試')}
        </button>
      )}
    </div>
  )
}

function ProjectSettingsLoadFailed({ onOpenSidebar }: { onOpenSidebar: () => void }) {
  const t = useT()
  return (
    <>
      <div className="main-head">
        <SidebarMenuButton onClick={onOpenSidebar} />
        <div className="main-title">{t('專案設定')}</div>
      </div>
      <ChunkLoadNotice />
    </>
  )
}

export default function App() {
  const t = useT()
  const ready = useStore((s) => s.ready)
  const bootError = useStore((s) => s.bootError)
  const bootstrap = useStore((s) => s.bootstrap)
  const groupProjectId = useStore((s) => s.selectedProjectId)
  const shellView = useStore((s) => s.shellView)
  const botId = useStore((s) => s.selectedBotId)
  const settingsBotId = useStore((s) => s.settingsBotId)
  const [drawer, setDrawer] = useState(false)
  const isMobile = useMediaQuery(DRAWER_QUERY)
  const setupNeeded = useOnboarding().needed
  const setupShown = setupNeeded && !botId && !groupProjectId && !shellView
  const previewFrame = previewKeyboardFrame()
  const setKeyboardHeight = useViewportPin()
  useWakeLockHolder()
  useFileDropGuard()
  const sidebarRef = useRef<HTMLElement>(null)
  const drawerOpen = isMobile && drawer

  useEffect(() => {
    void bootstrap()
  }, [bootstrap])

  useBotSwitchKeys()
  usePrimaryJumpKeys()
  useUnread()
  usePushClickBridge()
  useBlockedPrefetch()
  useDrawerRoute(drawerOpen, () => setDrawer(false))

  const selection = `${botId ?? ''}|${groupProjectId ?? ''}|${shellView ? `${shellView.host}:${shellView.paneId}` : ''}|${settingsBotId ?? ''}`
  const [lastNav, setLastNav] = useState({ selection, isMobile })
  if (lastNav.selection !== selection || lastNav.isMobile !== isMobile) {
    setLastNav({ selection, isMobile })
    if (drawer) setDrawer(false)
  }

  useEffect(() => {
    if (!drawerOpen) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || e.defaultPrevented) return
      if (dialogOpen()) return
      e.preventDefault()
      setDrawer(false)
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [drawerOpen])

  useDialogFocus(drawerOpen, sidebarRef)

  if (!ready) {
    return (
      <div className="boot">
        <div className="boot-card">
          <h1>{bootError ? t('無法連上 daemon') : t('連線中…')}</h1>
          {bootError ? (
            <>
              <p style={{ color: 'var(--danger)' }}>{bootError}</p>
              <p style={{ color: 'var(--text-dim)', fontSize: 13 }}>
                {t.x('請確認 {serve} 正在 {addr} 執行，或改用 {mock} 以假資料開發。', {
                  serve: <code>agents-managerd serve</code>,
                  addr: <code>127.0.0.1:7788</code>,
                  mock: <code>VITE_MOCK=1 npm run dev</code>,
                })}
              </p>
              <button type="button" className="btn primary" onClick={() => void bootstrap()}>
                {t('重試')}
              </button>
            </>
          ) : (
            <p style={{ color: 'var(--text-dim)' }}>
              {t.x('正在取得 {code} 的 token…', { code: <code>GET /api/session</code> })}
              {MOCK_MODE ? t('（MOCK 模式）') : ''}
            </p>
          )}
        </div>
      </div>
    )
  }

  return (
    <div className="app">
      <TurboGlobal />
      <aside
        ref={sidebarRef}
        className={`sidebar${drawer ? ' open' : ''}`}
        inert={isMobile && !drawer}
        {...(drawerOpen ? { role: 'dialog' as const, 'aria-modal': true, 'aria-label': t('側邊欄') } : {})}
        onClickCapture={(e) => {
          if (!drawerOpen || !drawerShouldClose(e.target)) return
          setDrawer(false)
        }}
      >
        <Sidebar />
        {drawerOpen ? <VoiceCallBarSlot place="drawer" /> : null}
      </aside>
      {drawerOpen ? (
        <button type="button" className="scrim" aria-label={t('關閉側邊欄')} onClick={() => setDrawer(false)} />
      ) : null}
      <main className="main">
        <ConnBanner setupShown={setupShown} />
        <HostOfflineBanner />
        <HostBackBanner />
        <LoginPromptBanner />
        <CodexLoginReplaceDialog />
        <ApiModelConflictDialog />
        <OnboardingBanner compact={!setupShown} onOpenSidebar={() => setDrawer(true)} />
        {}
        {setupShown ? null : shellView && (groupProjectId || !botId) ? (
          <HostShellPanelDeferred
            key={`${shellView.host}:${shellView.paneId}`}
            host={shellView.host}
            paneId={shellView.paneId}
            cwd={shellView.cwd}
            onOpenSidebar={() => setDrawer(true)}
          />
        ) : groupProjectId ? (
          <ChunkBoundary fallback={<ProjectSettingsLoadFailed onOpenSidebar={() => setDrawer(true)} />}>
            <Suspense fallback={null}>
              <ProjectSettingsPanel key={groupProjectId} projectId={groupProjectId} onOpenSidebar={() => setDrawer(true)} />
            </Suspense>
          </ChunkBoundary>
        ) : (
          <ChatPanel key={botId ?? 'none'} onOpenSidebar={() => setDrawer(true)} />
        )}
        <VoiceCallBarSlot place="page" />
      </main>
      {}
      <ImageShelf />
      <MobilePreview />
      {previewFrame && (
        <Suspense fallback={null}>
          <PreviewKeyboard frame={previewFrame} onHeight={setKeyboardHeight} />
        </Suspense>
      )}
      <MobileScreenshot />
      <PreviewColumn />
      <Notices />
      <AgmDeleteConfirm />
      <ResetCreditOffer />
      <VoiceCallOverlay />
      <MeetingOverlay />
    </div>
  )
}
