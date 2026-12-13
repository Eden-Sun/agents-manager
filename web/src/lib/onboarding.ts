import type { BotKind, HerdrVersion, IdentityStatusMap, ToolMap } from '../api/types'
import { msg } from './i18n'
import { BOT_KINDS } from '../api/types'
import { herdrTooOldForWindows } from './windowsSetup'

export type OnbKindState = 'missing' | 'out' | 'ok' | 'unknown'
export type HerdrState = 'ok' | 'checking' | 'missing' | 'old' | 'down'

export interface OnbKindRow {
  kind: BotKind
  state: OnbKindState
  version: string | null
  account: string | null
}

export interface OnbInput {
  tools: ToolMap
  identities: IdentityStatusMap
  herdr: HerdrState
  projectCount: number
  skipKinds?: string[]
}

export interface OnbModel {
  herdr: HerdrState
  rows: OnbKindRow[]
  optional: OnbKindRow[]
  anyReady: boolean
  needed: boolean
  next: 'herdr' | 'cli' | 'project' | 'bot' | 'done'
  pending: number
}

export function herdrState(i: { platform: string; connected: boolean; herdr: HerdrVersion; tools: ToolMap }): HerdrState {
  if (i.platform !== 'windows') return i.connected ? 'ok' : 'down'
  if (herdrTooOldForWindows(i.herdr)) return 'old'
  if (i.connected) return 'ok'
  if (i.herdr.cli_version) return 'down'
  const detected = BOT_KINDS.some((k) => !i.tools[k]?.installed || i.tools[k]?.path !== null)
  return detected ? 'missing' : 'checking'
}

export function herdrDropBannerHidden(i: { platform: string; state: HerdrState; everConnected: boolean; projectCount: number }): boolean {
  return i.platform === 'windows' && !i.everConnected && (i.state === 'missing' || i.state === 'checking' || i.projectCount === 0)
}

export function kindRow(kind: BotKind, tools: ToolMap, identities: IdentityStatusMap): OnbKindRow {
  const t = tools[kind]
  if (!t?.installed) return { kind, state: 'missing', version: null, account: null }
  const idLoggedIn = Object.values(identities).find((i) => i.kind === kind && i.logged_in === true)
  if (t.logged_in === true || idLoggedIn) return { kind, state: 'ok', version: t.version ?? null, account: idLoggedIn?.account ?? null }
  if (t.logged_in === false) return { kind, state: 'out', version: t.version ?? null, account: null }
  return { kind, state: 'unknown', version: t.version ?? null, account: null }
}

export function onboardingModel(i: OnbInput): OnbModel {
  const all = BOT_KINDS.filter((k) => k !== 'muse-claude' && !(i.skipKinds ?? []).includes(k)).map((k) => kindRow(k, i.tools, i.identities))
  const anyReady = all.some((r) => r.state === 'ok' || r.state === 'unknown')
  const herdrReady = i.herdr === 'ok'
  const needed = !herdrReady || !anyReady || i.projectCount === 0
  const next = !herdrReady ? 'herdr' : !anyReady ? 'cli' : i.projectCount === 0 ? 'project' : 'bot'
  return {
    herdr: i.herdr,
    rows: anyReady ? all.filter((r) => r.state !== 'missing') : all,
    optional: anyReady ? all.filter((r) => r.state === 'missing') : [],
    anyReady,
    needed,
    next: needed ? next : 'done',
    pending: (herdrReady ? 0 : 1) + (anyReady ? 0 : 1),
  }
}

export const KIND_STATE_LABEL: Record<OnbKindState, string> = {
  missing: msg('未安裝'),
  out: msg('已安裝・未登入'),
  ok: msg('已登入'),
  unknown: msg('已安裝・登入狀態問不到'),
}

export const ADD_PROJECT_EVENT = 'am:add-project'
