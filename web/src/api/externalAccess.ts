import { rawTransport } from './index'

export interface ExternalAccessSettings {
  enabled: boolean
  available: boolean
  urls: string[]
}

export async function fetchExternalAccess(): Promise<ExternalAccessSettings> {
  return await rawTransport.request('GET', '/settings/external-access') as ExternalAccessSettings
}

export async function setExternalAccess(enabled: boolean): Promise<ExternalAccessSettings> {
  return await rawTransport.request('PUT', '/settings/external-access', { enabled }) as ExternalAccessSettings
}
