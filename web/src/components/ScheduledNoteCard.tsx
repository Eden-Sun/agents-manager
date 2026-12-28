import { useState } from 'react'
import type { Message } from '../api/types'
import { useLocalDay } from '../hooks/useLocalDay'
import { useT } from '../lib/i18n'
import { msgTimeLabel, msgTimeTitle } from '../lib/msgTime'
import type { ScheduledNote } from '../lib/scheduledNote'
import './scheduledNote.css'

export function ScheduledNoteCard({ msg, note }: { msg: Message; note: ScheduledNote }) {
  const t = useT()
  const today = useLocalDay()
  const [open, setOpen] = useState(false)
  const when = note.at ?? msg.created_at
  return (
    <article className="msg scheduled-note" data-msg-id={msg.id}>
      <button type="button" className="scheduled-note-head" aria-expanded={open} onClick={() => setOpen((v) => !v)}>
        <span className="scheduled-note-title">{t('定時提醒（這顆 Bot 自己設的）')}</span>
        <time dateTime={when} title={msgTimeTitle(when)}>
          {msgTimeLabel(when, today)}
        </time>
        <span className="scheduled-note-chev" aria-hidden="true">
          {open ? '▼' : '▶'}
        </span>
      </button>
      {open ? <p className="scheduled-note-text">{note.text}</p> : null}
    </article>
  )
}
