import type { HerdrVersion } from '../api/types'
import { t } from './i18n'

export const HERDR_MIN_WINDOWS = '0.9.5'

export const WINDOWS_INSTALL = {
  herdr: { command: 'winget install --id Herdr.Herdr -e', link: 'https://herdr.dev/docs/windows-beta/' },
  claude: { command: 'winget install --id Anthropic.ClaudeCode -e', link: 'https://code.claude.com/docs/en/setup' },
  codex: { command: 'winget install --id OpenAI.Codex -e', link: 'https://github.com/openai/codex' },
  agy: { command: 'winget install --id Google.AntigravityCLI -e', link: 'https://antigravity.google/' },
  grok: { command: 'winget install --id xAI.GrokBuild -e', link: 'https://x.ai/cli' },
}

function older(version: string, min: string): boolean {
  const a = version.split(/[.+-]/).map(Number)
  const b = min.split('.').map(Number)
  for (let i = 0; i < b.length; i++) {
    if (!Number.isFinite(a[i])) return false
    if (a[i] !== b[i]) return a[i] < b[i]
  }
  return false
}

export function windowsHerdrProblem(connected: boolean, herdr: HerdrVersion): { text: string; install: boolean } | null {
  const version = herdr.server_version ?? herdr.cli_version
  if (version && older(version, HERDR_MIN_WINDOWS))
    return { text: t('herdr {version} 太舊，需要 {min} 以上；主要功能可能不能用', { version, min: HERDR_MIN_WINDOWS }), install: true }
  if (connected) return null
  if (!herdr.cli_version) return { text: t('找不到 herdr：啟動 bot、對話、終端都不能用。裝好後開新的 PowerShell 視窗重新啟動 AG Man'), install: true }
  return { text: t('herdr {version} 已安裝，但 named pipe 連不上；啟動 bot、對話、終端都不能用', { version: herdr.cli_version }), install: false }
}
