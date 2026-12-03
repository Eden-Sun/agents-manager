import { useVoiceJob } from '../components/voiceJob'
import { unsavedGuardActive } from '../hooks/useUnsavedGuard'
import { hasTypedText } from '../lib/chunkReload'
import { dialogOpen } from '../lib/dialogOpen'
import { hasAttachmentDrafts } from './composerAttachmentDrafts'
import { draftSync } from './store'

const LIVE_WORK = '.voice-btn[aria-pressed="true"], .attach-thumb, .bc-checked, textarea[data-draft-key]:disabled'

export function reloadLosesWork(): boolean {
  return (
    draftSync.hasUnsaved() ||
    hasAttachmentDrafts() ||
    useVoiceJob.getState().job !== null ||
    unsavedGuardActive() ||
    dialogOpen() ||
    hasTypedText(document) ||
    document.querySelector(LIVE_WORK) !== null ||
    Boolean(document.activeElement?.closest('.shell-term, .shell-xterm'))
  )
}
