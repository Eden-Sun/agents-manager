import { useCallback, useEffect, useState } from 'react'
import { updateTurboSettings } from '../api/turboMode'
import { loadTurboMode, publishTurboMode, useTurboMode } from '../store/turboMode'
import { ApiError, LOCAL_HOST } from '../api/types'
import { useT } from '../lib/i18n'
import { quotaBaseKey, sharesBareQuotaKey } from '../store/quotaLookup'
import { useStore } from '../store/store'
import './turboMode.css'

const DEFAULT_ACCOUNT = 'default'

export function TurboModeSettings() {
  const t = useT()
  const identities = useStore((s) => s.identities)
  const quota = useStore((s) => s.quota)
  const refreshState = useStore((s) => s.refreshState)
  const botIdentities = useStore((s) =>
    s.bots.flatMap((b) => (b.kind === 'claude' && b.identity ? [b.identity] : [])).join('\n'),
  )
  const settings = useTurboMode((s) => s.settings)
  const [unsupported, setUnsupported] = useState(false)
  const [busy, setBusy] = useState(false)
  const [msg, setMsg] = useState<string | null>(null)
  const [loadErr, setLoadErr] = useState<string | null>(null)

  const load = useCallback(() => {
    setLoadErr(null)
    loadTurboMode().catch((e: unknown) => {
      if (e instanceof ApiError && e.status === 404) setUnsupported(true)
      else setLoadErr(e instanceof Error ? e.message : String(e))
    })
  }, [])

  useEffect(load, [load])

  const save = async (partial: { enabled?: boolean; skip_identities?: string[] }) => {
    const before = settings
    if (!before) return
    publishTurboMode({ ...before, ...partial })
    setBusy(true)
    setMsg(null)
    try {
      publishTurboMode(await updateTurboSettings(partial))
      void refreshState()
    } catch (e) {
      publishTurboMode(before)
      setMsg(e instanceof Error ? e.message : t('操作失敗'))
    } finally {
      setBusy(false)
    }
  }

  if (unsupported) return null

  const skipped = settings?.skip_identities ?? []
  const all = [
    ...new Set([
      ...identities.filter((i) => i.kind === 'claude').map((i) => i.name),
      ...botIdentities.split('\n'),
      ...skipped,
    ]),
  ].filter((name) => name && name !== DEFAULT_ACCOUNT)
  const shared = all.filter(
    (name) =>
      quotaBaseKey(quota, LOCAL_HOST, 'claude', name, identities) === 'claude' ||
      identities.some((i) => i.name === name && i.kind === 'claude' && sharesBareQuotaKey(i)),
  )
  const names = all.filter((name) => !shared.includes(name))
  const inDefault = (name: string) => name === DEFAULT_ACCOUNT || shared.includes(name)
  const counts = settings?.counts ?? null
  const skip = (name: string, on: boolean) =>
    void save({ skip_identities: on ? [...skipped, name] : skipped.filter((x) => x !== name) })
  const skipDefault = (on: boolean) => {
    const rest = skipped.filter((x) => !inDefault(x))
    void save({ skip_identities: on ? [...rest, DEFAULT_ACCOUNT] : rest })
  }

  return (
    <section className="turbo-settings" aria-label={t('極速模式')}>
      <h4 className="turbo-settings-title">{t('極速模式')}</h4>
      <p className="turbo-settings-note">
        {t('開啟後，Claude bot 改用 Fable 執行，思考強度不變；關閉後每顆 bot 自動換回自己的模型。閒置的 bot 會重啟並接續原本的對話，忙碌的等回合結束。')}
      </p>
      <p className="turbo-settings-note">{t('其他 kind 的 bot、子 agent 與 AGM 不會改。')}</p>
      <label className="turbo-settings-check turbo-settings-main">
        <input
          type="checkbox"
          checked={settings?.enabled ?? false}
          disabled={busy || !settings}
          onChange={(e) => void save({ enabled: e.target.checked })}
        />
        <span>{t('開啟極速模式')}</span>
      </label>
      <fieldset className="turbo-settings-skip" disabled={busy || !settings}>
        <legend>{t('不套用的帳號')}</legend>
        <label className="turbo-settings-check">
          <input type="checkbox" checked={skipped.some(inDefault)} onChange={(e) => skipDefault(e.target.checked)} />
          <span>{shared.length > 0 ? t('預設帳號（含 {names}）', { names: shared.join(t('、')) }) : t('預設帳號')}</span>
        </label>
        {names.map((name) => (
          <label key={name} className="turbo-settings-check">
            <input type="checkbox" checked={skipped.includes(name)} onChange={(e) => skip(name, e.target.checked)} />
            <span>{name}</span>
          </label>
        ))}
      </fieldset>
      {settings && counts ? (
        <p className="turbo-settings-counts" role="status">
          {settings.enabled
            ? t('執行中的 bot：已切換 {switched} 顆、等待中 {waiting} 顆、不受影響 {excluded} 顆', counts)
            : counts.waiting > 0
              ? t('還有 {n} 顆等著換回原本的模型', { n: counts.waiting })
              : t('所有執行中的 bot 都用自己的模型')}
        </p>
      ) : null}
      {loadErr ? (
        <p className="turbo-settings-error" role="alert">
          {t('讀取極速模式設定失敗：{reason}', { reason: loadErr })}{' '}
          <button type="button" className="btn btn-sm" onClick={load}>{t('重試')}</button>
        </p>
      ) : null}
      {msg ? <p className="turbo-settings-error" role="alert">{msg}</p> : null}
    </section>
  )
}
