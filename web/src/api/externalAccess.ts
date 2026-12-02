import { rawTransport } from './index'
import { msg } from '../lib/i18n'

export const INSECURE_CONNECTION = msg('這個連線沒有加密，同網路的人可能攔到密碼，並拿去登入 HTTPS。請勿重複使用密碼。')

export interface ExternalAccessSettings {
  enabled: boolean
  available: boolean
  urls: string[]
  require_password: boolean
  password_set: boolean
  can_manage_password: boolean
  supports_password: boolean
}

export interface ExternalAccessChange {
  enabled?: boolean
  require_password?: boolean
  password?: string
}

export interface ExternalDevice {
  id: string
  origin: string
  expires_at: number
}

const path = '/settings/external-access'

export function decodeExternalAccessSettings(raw: unknown): ExternalAccessSettings {
  const settings = raw as Partial<ExternalAccessSettings> | null
  return {
    enabled: settings?.enabled === true,
    available: typeof settings?.available === 'boolean' ? settings.available : settings?.enabled === true,
    urls: Array.isArray(settings?.urls) ? settings.urls.filter((url) => typeof url === 'string') : [],
    require_password: settings?.require_password === true,
    password_set: settings?.password_set === true,
    can_manage_password: settings?.can_manage_password === true,
    supports_password: typeof settings?.password_set === 'boolean' && typeof settings.require_password === 'boolean',
  }
}

export async function fetchExternalAccess(): Promise<ExternalAccessSettings> {
  return decodeExternalAccessSettings(await rawTransport.request('GET', path))
}

export async function setExternalAccess(change: ExternalAccessChange): Promise<ExternalAccessSettings> {
  return decodeExternalAccessSettings(await rawTransport.request('PUT', path, change))
}

export async function fetchExternalDevices(): Promise<ExternalDevice[]> {
  return await rawTransport.request('GET', `${path}/devices`) as ExternalDevice[]
}

export async function revokeExternalDevice(id: string): Promise<void> {
  await rawTransport.request('DELETE', `${path}/devices/${encodeURIComponent(id)}`)
}

export async function revokeAllExternalDevices(): Promise<void> {
  await rawTransport.request('POST', `${path}/revoke-all`)
}
