import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { startAppServices } from './boot.ts'
import { installMockTransport } from './api'
import { prepareLang } from './lib/i18n'
import App from './App.tsx'
import './components/imageViewer.css'
import './components/translateRetro.css'
import './components/claudeApiBotLimits.css'
import './components/runtimeSettings.css'
import './components/identitiesPanel.css'
import './components/envShell.css'
import './components/hostShellPanel.css'
import './components/dirPicker.css'
import './components/hostsPanel.css'
import './components/externalAccess.css'
import './components/updateCheck.css'
import './components/judgePanel.css'
import './components/claudeApiPanel.css'
import './components/attachButton.css'
import './components/addIdentityDialog.css'
import './components/envSubTabs.css'
import { announceStaleBundle } from './lib/staleBundle'
import { installChunkReload } from './lib/chunkReload'
import { reloadLosesWork } from './store/reloadLosesWork'
import './styles.css'
import './components/mobileBotHead.css'
import './components/desktopBotHead.css'

installChunkReload({ page: () => '/index.html', blocked: reloadLosesWork, onStale: announceStaleBundle })

async function mount(): Promise<void> {
  if (import.meta.env.VITE_MOCK === '1' || import.meta.env.VITE_MOCK === 'true') installMockTransport(new (await import('./api/mock')).MockTransport())
  await prepareLang()
  startAppServices()
  createRoot(document.getElementById('root')!).render(
    <StrictMode>
      <App />
    </StrictMode>,
  )
}

void mount()


