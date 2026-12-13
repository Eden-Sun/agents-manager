import { useEffect, useMemo, useRef, useState } from 'react'
import { isBuiltinDefaultIdentity } from '../lib/defaultIdentity'
import type { BotKind, IdentityStatus } from '../api/types'
import { enabledIdentities, identitiesOfHost, identityStatusOfHost, useStore } from '../store/store'
import { envDisplayText } from './identityEnv'
import { msg, t, useT } from '../lib/i18n'
import './botSettings.css'

export function PersonaField({ value, onChange, collapsible }: { value: string; onChange: (v: string) => void; collapsible?: boolean }) {
  useT()
  const [open, setOpen] = useState(!collapsible || Boolean(value))
  const ref = useRef<HTMLTextAreaElement>(null)
  useEffect(() => {
    const el = ref.current
    if (!el) return
    el.style.height = 'auto'
    el.style.height = `${Math.min(240, Math.max(56, el.scrollHeight))}px`
  }, [value, open])
  if (collapsible && !open) {
    return (
      <button type="button" className="disclosure sub persona-toggle" aria-expanded={false} onClick={() => setOpen(true)}>
        <span className="chev">▶</span> {t('人設（選填）')}
      </button>
    )
  }
  return (
    <label className="field persona-field">
      <span>
        {t('人設')}{collapsible ? t('（選填）') : ''}
        <span className="field-note">{t('啟動時作為 system prompt 前置文字')}</span>
      </span>
      <textarea
        ref={ref}
        value={value}
        rows={2}
        placeholder={t('你是這個專案的 PM，回覆用繁體中文、先給結論')}
        onChange={(e) => onChange(e.target.value)}
      />
    </label>
  )
}

export function PersonaMark({ persona }: { persona: string | null }) {
  useT()
  if (!persona) return null
  const chars = Array.from(persona)
  const short = chars.length > 80 ? `${chars.slice(0, 80).join('')}…` : persona
  return (
    <span className="persona-mark" role="img" aria-label={t('有人設')} title={t('人設：{short}', { short })}>
      <svg viewBox="0 0 16 16" width="1em" height="1em" aria-hidden="true">
        <path d="M2.5 3.5h11v7h-6l-3 2.5v-2.5h-2z" fill="none" stroke="currentColor" strokeWidth="1.4" strokeLinejoin="round" />
        <path d="M5 6.5h6M5 8.5h4" stroke="currentColor" strokeWidth="1.3" strokeLinecap="round" />
      </svg>
    </span>
  )
}

function identityWarning(st: IdentityStatus | undefined, hostLabel: string): { mark: string; title: string } | null {
  if (!st) {
    return {
      mark: msg('未知'),
      title: t('還沒有 {host} 上這個身份的 auth status 結果。不要把它當成已登入，先按「重新偵測」或「登入」。', { host: hostLabel }),
    }
  }
  if (st.logged_in === false) {
    return {
      mark: msg('未登入'),
      title: t('這個身份在 {host} 上沒有登入：bot 起來會停在登入畫面，不會開始工作。先在 {host} 用這個身份的設定登入，再回來按「重新偵測」。', { host: hostLabel }),
    }
  }
  if (st.logged_in === null) {
    return {
      mark: msg('未知'),
      title: t('無法確認這個身份在 {host} 的登入狀態：{reason}。不要把它當成已登入，先修正原因或重新偵測。', { host: hostLabel, reason: st.reason ?? t('auth status 沒有可解析的結果') }),
    }
  }
  return null
}

function identityTitle(env: Record<string, string>, st: IdentityStatus | undefined, hostLabel: string): string {
  const envText = envDisplayText(env).split('\n').join(' ')
  const parts = [envText]
  if (st?.logged_in === true) {
    parts.push(t('{host}：已登入{account}{plan}', { host: hostLabel, account: st.account ? t(' — {account}', { account: st.account }) : '', plan: st.plan ? t('（{plan}）', { plan: st.plan }) : '' }))
  } else if (st?.logged_in === false) {
    parts.push(t('{host}：未登入', { host: hostLabel }))
  } else {
    parts.push(t('{host}：登入狀態未知{reason}', { host: hostLabel, reason: st?.reason ? ` — ${st.reason}` : '' }))
  }
  if (st?.source === 'shell') {
    parts.push(t('來自 {host} 的 shell alias（ccN），不是 config.toml', { host: hostLabel }))
  }
  return parts.filter(Boolean).join('\n')
}

export function IdentityOptions({
  kind,
  host,
  value,
  onChange,
}: {
  kind: BotKind
  host: string
  value: string
  onChange: (v: string) => void
}) {
  const t = useT()
  const all = useStore((s) => s.identities)
  const status = useStore((s) => identityStatusOfHost(s, host))
  const refreshTools = useStore((s) => s.refreshTools)
  const busy = useStore((s) => s.busy[`tools:${host || 'local'}`] === true)
  const disabledList = useStore((s) => s.disabledIdentities)
  const identities = useMemo(() => {
    const ofKind = identitiesOfHost(all, status, host).filter((i) => i.kind === kind)
    const live = enabledIdentities(disabledList, host, ofKind)
    return ofKind.filter((i) => i.name === value || live.some((l) => l.name === i.name))
  }, [all, status, kind, disabledList, host, value])
  if (kind === 'muse-claude' || identities.length === 0) return null
  const hostLabel = !host || host === 'local' ? t('本機') : host
  const selectedStatus = value ? status[value] : undefined
  const selectedWarning = value ? identityWarning(selectedStatus, hostLabel) : null
  return (
    <div className="field identity-field">
      <span>
        {t('身份')}
        <button
          type="button"
          className="identity-recheck"
          disabled={busy}
          title={t('重新問 {host} 上的 CLI 每個身份是否已登入', { host: hostLabel })}
          onClick={() => void refreshTools(host)}
        >
          {busy ? t('偵測中…') : t('重新偵測')}
        </button>
      </span>
      <div className="opt-group" role="radiogroup" aria-label={t('身份')}>
        <button type="button" role="radio" aria-checked={value === '' || isBuiltinDefaultIdentity(kind, value)} className={`opt${value === '' || isBuiltinDefaultIdentity(kind, value) ? ' on' : ''}`} onClick={() => onChange('')}>
          {kind === 'agy'
            ? t('ag0（{account}）', { account: !host || host === 'local' ? t('本機預設') : t('{host} 的預設帳號', { host }) })
            : t('不指定身份（{account}）', { account: !host || host === 'local' ? t('本機預設') : t('{host} 的預設帳號', { host }) })}
        </button>
        {identities.map((i) => {
          const st = status[i.name]
          const warn = identityWarning(st, hostLabel)
          return (
            <span key={i.name} className="opt-wrap">
              <button
                type="button"
                role="radio"
                aria-checked={value === i.name}
                aria-label={warn ? t('{name}（{status}）', { name: i.name, status: t.tr(warn.mark) }) : undefined}
                className={`opt${value === i.name ? ' on' : ''}`}
                title={identityTitle(i.env, st, hostLabel)}
                onClick={() => onChange(i.name)}
              >
                {i.name}
              </button>
              {warn ? (
                <span aria-hidden="true" className={`identity-logged-out${warn.mark === msg('未知') ? ' is-unknown' : ''}`} title={warn.title}>
                  {t.tr(warn.mark)}
                </span>
              ) : null}
            </span>
          )
        })}
      </div>
      {identities.some((i) => status[i.name]?.logged_in !== true) ? (
        <span className="hint">
          {t('標「未登入」的身份在 {host} 上沒有帳號，選了它 bot 會停在登入畫面；標「未知」的身份則尚未確認，請先看提示原因。', { host: hostLabel })}
        </span>
      ) : null}
      {selectedWarning ? (
        <span className={`hint identity-selection-warning${selectedWarning.mark === msg('未知') ? ' is-unknown' : ''}`}>
          {t('已選「{identity}」：{status}', { identity: value, status: selectedWarning.mark === msg('未登入') ? t('未登入，bot 會停在登入畫面。') : t('登入狀態未知（{reason}）。', { reason: selectedStatus?.reason ?? t('尚未取得 auth status 結果') }) })}
        </span>
      ) : null}
    </div>
  )
}
