import { useLayoutEffect, useRef } from 'react'
import { isVoiceCallLive, useVoiceCallStore } from '../store/voiceCall'
import { registerVoiceCallBarSlot, type VoiceCallBarPlace } from '../store/voiceCallBarSlot'

export function VoiceCallBarSlot({ place }: { place: VoiceCallBarPlace }) {
  const live = useVoiceCallStore((s) => isVoiceCallLive(s.phase))
  const ref = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    if (live && ref.current) return registerVoiceCallBarSlot(ref.current, place)
  }, [live, place])
  return live ? <div ref={ref} className={`vc-slot vc-slot-${place}`} /> : null
}
