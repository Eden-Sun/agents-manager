import { identityPrefKey, kindPrefKey } from '../api'
import { bool, isRec, pick, str } from '../api/normalize'

export type KeyListPatch = (list: string[]) => string[]

export function withKey(list: string[], key: string, on: boolean): string[] {
  if (on) return list.includes(key) ? list : [...list, key]
  return list.filter((k) => k !== key)
}

export function kindPrefsFrame(data: unknown): KeyListPatch | null {
  if (!isRec(data)) return null
  const key = kindPrefKey(str(pick(data, 'host')), str(pick(data, 'kind')))
  const on = bool(pick(data, 'disabled'), false)
  return (disabledKinds) => withKey(disabledKinds, key, on)
}

export function agyKickstartPrefsFrame(data: unknown): KeyListPatch | null {
  if (!isRec(data)) return null
  const key = identityPrefKey(str(pick(data, 'host')), 'agy', str(pick(data, 'identity')))
  const on = bool(pick(data, 'enabled'), true)
  return (agyKickstartOff) => withKey(agyKickstartOff, key, !on)
}

export function identityPrefsFrame(data: unknown): KeyListPatch | null {
  if (!isRec(data)) return null
  const key = identityPrefKey(str(pick(data, 'host')), str(pick(data, 'kind')), str(pick(data, 'identity')))
  const on = bool(pick(data, 'disabled'), false)
  return (disabledIdentities) => withKey(disabledIdentities, key, on)
}
