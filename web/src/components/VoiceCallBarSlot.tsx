import { useLayoutEffect, useRef } from 'react'
import { isVoiceCallLive, useVoiceCallStore } from '../store/voiceCall'
import { registerVoiceCallBarSlot, type VoiceCallBarPlace } from '../store/voiceCallBarSlot'
import { useMeetingStore } from '../meeting/store'
import { isMeetingLive, openWishesCount } from '../meeting/types'

export function VoiceCallBarSlot({ place }: { place: VoiceCallBarPlace }) {
  const callLive = useVoiceCallStore((s) => isVoiceCallLive(s.phase))
  const meetingBar = useMeetingStore((s) => isMeetingLive(s.meeting?.state) || openWishesCount(s.meeting) > 0)
  const live = callLive || meetingBar
  const ref = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    if (live && ref.current) return registerVoiceCallBarSlot(ref.current, place)
  }, [live, place])
  return live ? <div ref={ref} className={`vc-slot vc-slot-${place}`} /> : null
}
