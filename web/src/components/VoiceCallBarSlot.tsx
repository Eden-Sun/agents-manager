import { useLayoutEffect, useRef } from 'react'
import { isVoiceCallLive, useVoiceCallStore } from '../store/voiceCall'
import { registerVoiceCallBarSlot, type VoiceCallBarPlace } from '../store/voiceCallBarSlot'
import { useMeetingStore } from '../meeting/store'
import { isMeetingLive } from '../meeting/types'

export function VoiceCallBarSlot({ place }: { place: VoiceCallBarPlace }) {
  const callLive = useVoiceCallStore((s) => isVoiceCallLive(s.phase))
  const meetingLive = useMeetingStore((s) => isMeetingLive(s.meeting?.state))
  const live = callLive || meetingLive
  const ref = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    if (live && ref.current) return registerVoiceCallBarSlot(ref.current, place)
  }, [live, place])
  return live ? <div ref={ref} className={`vc-slot vc-slot-${place}`} /> : null
}
