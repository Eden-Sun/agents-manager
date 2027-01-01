import { useEffect, useId, useState } from 'react'
import type { BotKind } from '../api/types'
import { keepWarmRoundsSupported } from '../lib/keepWarm'
import { KEEP_WARM_ROUNDS_DEFAULT, KEEP_WARM_ROUNDS_MAX, KEEP_WARM_ROUNDS_MIN } from '../lib/runtimePolicy'
import { useT } from '../lib/i18n'

export function KeepWarmRoundsField({
  value,
  onChange,
  kind,
  primary,
  left,
  max,
  disabled,
}: {
  value: number | null
  onChange: (next: number | null) => void
  kind: BotKind
  primary: boolean
  left: number | null
  max: number | null
  disabled?: boolean
}) {
  const t = useT()
  const uid = useId()
  const supported = keepWarmRoundsSupported(kind)
  const locked = disabled === true || !supported
  const [text, setText] = useState(value == null ? '' : String(value))
  useEffect(() => {
    setText((prev) => (value == null ? (prev === '' ? prev : '') : Object.is(Number(prev), value) ? prev : String(value)))
  }, [value])
  const bad = value != null && !(Number.isInteger(value) && value >= KEEP_WARM_ROUNDS_MIN && value <= KEEP_WARM_ROUNDS_MAX)

  return (
    <div className="field kw-rounds">
      <span id={`${uid}-label`}>{t('自動保溫')}</span>
      <label className="bs-persona-toggle">
        <input
          type="checkbox"
          aria-labelledby={`${uid}-label`}
          checked={value != null}
          disabled={locked}
          onChange={(e) => onChange(e.target.checked ? KEEP_WARM_ROUNDS_DEFAULT : null)}
        />
        {t('閒置時自動保溫')}
      </label>
      {value != null ? (
        <label className="kw-rounds-count">
          <span>{t('次數（1–12 次）')}</span>
          <input
            type="number"
            inputMode="numeric"
            min={KEEP_WARM_ROUNDS_MIN}
            max={KEEP_WARM_ROUNDS_MAX}
            step={1}
            disabled={locked}
            aria-invalid={bad || undefined}
            value={text}
            onChange={(e) => {
              setText(e.target.value)
              onChange(Number(e.target.value.trim()))
            }}
          />
        </label>
      ) : null}
      {!supported ? <span className="hint">{t('目前只支援 claude 與 codex（其他種類不支援 cache 保溫）')}</span> : null}
      {supported ? <span className="hint">{t('閒置後最多保溫這麼多輪，用完就回到原本的排程；有新的實際活動會重新計算。每一輪都會重讀整份 context，context 越大，每輪越貴。')}</span> : null}
      {supported && primary && value != null ? <span className="hint">{t('這顆是主力：設定次數會取代主力預設的保溫排程，不會疊加。')}</span> : null}
      {bad ? <span className="hint rp-err">{t('次數請填 {min} 到 {max} 的整數', { min: KEEP_WARM_ROUNDS_MIN, max: KEEP_WARM_ROUNDS_MAX })}</span> : null}
      {left != null && max != null ? <span className="hint">{t('目前剩餘 {left}/{max} 次', { left, max })}</span> : null}
    </div>
  )
}
