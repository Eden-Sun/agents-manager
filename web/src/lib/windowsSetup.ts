import type { HerdrVersion } from '../api/types'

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

export function herdrTooOldForWindows(herdr: HerdrVersion): boolean {
  const version = herdr.server_version ?? herdr.cli_version
  return version !== null && older(version, HERDR_MIN_WINDOWS)
}
