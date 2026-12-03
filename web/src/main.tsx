import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import './boot.ts'
import App from './App.tsx'
import { announceStaleBundle } from './lib/staleBundle'
import { installChunkReload } from './lib/chunkReload'
import { reloadLosesWork } from './store/reloadLosesWork'
import './styles.css'
import './components/mobileBotHead.css'
import './components/desktopBotHead.css'

installChunkReload({ page: () => '/index.html', blocked: reloadLosesWork, onStale: announceStaleBundle })

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <App />
  </StrictMode>,
)


