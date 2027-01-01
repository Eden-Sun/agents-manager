import { rawTransport } from './index'

export interface WindowsBackground {
  mode: 'console' | 'background'
  autostart: 'off' | 'on' | 'stale'
  autostart_path: string
  autostart_path_exists: boolean
}

export async function fetchWindowsBackground(): Promise<WindowsBackground> {
  return await rawTransport.request('GET', '/windows/background') as WindowsBackground
}

export async function setWindowsAutostart(enabled: boolean): Promise<WindowsBackground> {
  return await rawTransport.request('PUT', '/windows/background/autostart', { enabled }) as WindowsBackground
}

export async function stopWindowsDaemon(): Promise<void> {
  await rawTransport.request('POST', '/windows/background/stop', {})
}
