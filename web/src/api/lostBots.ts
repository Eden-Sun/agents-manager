import { rawTransport } from './index'
import { arr, isRec, optStr, pick, str } from './normalize'

export interface LostBot {
  bot_id: string
  name: string
  project_id: string
  project_label: string
  kind: string
  role: string | null
  run_id: string
  ended_at: string
}

export interface LostHost {
  host: string
  connected: boolean
  lost_at: string
  bots: LostBot[]
}

export async function fetchLostBots(): Promise<LostHost[]> {
  const raw = await rawTransport.request('GET', '/hosts/lost-bots')
  if (!isRec(raw) || !Array.isArray(raw.hosts)) throw new Error('unexpected lost-bots response')
  return raw.hosts.filter(isRec).map((h) => ({
    host: str(pick(h, 'host')),
    connected: h.connected === true,
    lost_at: str(pick(h, 'lost_at')),
    bots: arr(h.bots).filter(isRec).map((b) => ({
      bot_id: str(pick(b, 'bot_id')),
      name: str(pick(b, 'name')),
      project_id: str(pick(b, 'project_id')),
      project_label: str(pick(b, 'project_label')),
      kind: str(pick(b, 'kind')),
      role: optStr(pick(b, 'role')),
      run_id: str(pick(b, 'run_id')),
      ended_at: str(pick(b, 'ended_at')),
    })),
  }))
}

export async function resumeBot(botId: string): Promise<void> {
  await rawTransport.request('POST', `/bots/${encodeURIComponent(botId)}/start?resume=native`)
}
