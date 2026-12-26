import type { ReactNode, RefObject } from 'react'
import './phoneComposerCard.css'

export interface PhoneComposerCardProps {
  boxRef: RefObject<HTMLDivElement | null>
  layout: 'one' | 'two'
  resting: boolean
  field: ReactNode
  acts: ReactNode
  tools: ReactNode
  slot: ReactNode
}

export function PhoneComposerCard({ boxRef, layout, resting, field, acts, tools, slot }: PhoneComposerCardProps) {
  return (
    <div ref={boxRef} className="composer-box phone-card" data-layout={layout} data-resting={resting ? '1' : undefined}>
      <div className="pc-main">
        {field}
        <div className="pc-acts">{acts}</div>
      </div>
      <div className="pc-side">
        <div className="pc-tools">{tools}</div>
        {slot}
      </div>
    </div>
  )
}
