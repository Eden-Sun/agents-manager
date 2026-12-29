import { useState } from 'react'
import type { Message } from '../api/types'
import { useLocalDay } from '../hooks/useLocalDay'
import { callTalkMs, type CallTalk } from '../lib/callTalk'
import { useT } from '../lib/i18n'
import { msgTimeLabel, msgTimeTitle } from '../lib/msgTime'
import { useStore } from '../store/store'
import { CallTalkLines, CallTalkParas } from './CallTalkLines'
import { RewoundTag } from './RewindButton'
import { callSpeaker, formatCallClock } from './voiceCallCopy'
import './callTalk.css'

export function CallTalkCard({ msg, talk }: { msg: Message; talk: CallTalk }) {
  const t = useT()
  const today = useLocalDay()
  const live = talk.endedAt === null
  const [chosen, setChosen] = useState<{ live: boolean; open: boolean } | null>(null)
  const open = chosen?.live === live ? chosen.open : live
  const late = useStore((s) => talk.open && !!msg.bot_id && s.runs[msg.bot_id]?.agent_status === 'working')
  const last = talk.lines[talk.lines.length - 1]
  const clock = formatCallClock(callTalkMs(talk))
  const length = live ? t('進行中') : talk.interrupted ? t('中斷，約 {clock}', { clock }) : clock
  return (
    <article className={`msg call-talk${live ? ' live' : ''}${msg.rewound_at ? ' rewound' : ''}`} data-msg-id={msg.id} aria-label={t('語音通話')}>
      <div className="bubble call-card">
        <button type="button" className="call-head" aria-expanded={open} onClick={() => setChosen({ live, open: !open })}>
          <span className="call-icon" aria-hidden="true">☎</span>
          <span className="call-title">{t('語音通話')}</span>
          <span className="call-when">
            <time dateTime={talk.startedAt} title={msgTimeTitle(talk.startedAt)}>{msgTimeLabel(talk.startedAt, today)}</time>
            <span className="call-length">{length}</span>
          </span>
          <span className="call-chev" aria-hidden="true">{open ? '▼' : '▶'}</span>
        </button>
        <div className="call-note">
          <span className="src-tag" title={t('Claude 把通話聲音轉成的文字；不是你打的字，也不會當成指令送出')}>{t('語音辨識，可能聽錯')}</span>
          {msg.rewound_at ? <RewoundTag at={msg.rewound_at} /> : null}
        </div>
        {last === undefined ? (
          <p className="call-empty">{live ? t('還沒有說話內容') : t('沒有說話內容')}</p>
        ) : open ? (
          <CallTalkLines lines={talk.lines} />
        ) : (
          <p className={`call-line call-last ${last.who}`}>
            <span className="call-who">{callSpeaker(last, t)}</span>
            <span className="call-text"><CallTalkParas text={last.text} /></span>
          </p>
        )}
        {late ? <p className="call-empty">{t('Claude 正在做事，這段時間說的話會晚一點才出現。')}</p> : null}
      </div>
    </article>
  )
}
