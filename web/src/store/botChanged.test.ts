import test from 'node:test'
import assert from 'node:assert/strict'
import { dispatchFrameForTest, useStore } from './store.ts'
import { requests, reset, routeDaemon } from './storeEnv.harness.ts'
import type { Bot, Project } from '../api/types.ts'

const json = (body: unknown) => new Response(JSON.stringify(body), { status: 200 })

const mkProject = (deputy: Project['deputy'] = null): Project =>
  ({
    id: 'p1',
    label: 'proj',
    path: '/p1',
    host: 'local',
    mode: 'expert',
    workspace_id: null,
    github: null,
    deputy,
    created_at: '2026-01-01T00:00:00Z',
  }) as unknown as Project

const mkBot = (id: string, role: Bot['role'], over: Partial<Bot> = {}): Bot =>
  ({
    id,
    project_id: 'p1',
    name: id,
    kind: 'claude',
    role,
    track: null,
    cluster: null,
    role_pending: false,
    policy_pending: false,
    daemon_url_pending: false,
    manager_use: true,
    model: 'claude-sonnet-4-6',
    effort: 'medium',
    fast: false,
    persona: null,
    args: [],
    autostart: false,
    inject_hooks: true,
    auto_approve: true,
    identity: null,
    env: {},
    herdr_session: null,
    managed_by: 'user',
    parent_bot_id: null,
    primary: false,
    primary_position: 0,
    needs_restart: false,
    share_profile: null,
    share_enabled: false,
    cwd: null,
    created_at: '2026-01-01T00:00:00Z',
    ...over,
  }) as unknown as Bot

test('bot_changed 帶增量 patch 與 project_clusters：不重拉 /api/state 即時切換角色、清 track、更新群集與防舊快照閃回', async () => {
  reset()
  useStore.setState({
    socket: 'open',
    projects: [mkProject({ bot_id: 'b-spec', after_sec: 120 })],
    bots: [
      mkBot('b-spec', 'specialist', { track: 'infra', cluster: null }),
      mkBot('b-exec', 'executor', { track: null, cluster: null }),
    ],
  })

  let staleResolve: (r: Response) => void = () => {}
  routeDaemon((req) => {
    if (req.path.endsWith('/state')) {
      if (requests.length > 1) return json({ daemon_seq: 41, projects: [], bots: [], runs: [], turns: [] })
      return new Promise<Response>((resolve) => {
        staleResolve = resolve
      })
    }
    return json({})
  })

  const inflightRefresh = useStore.getState().refreshState()

  dispatchFrameForTest({
    type: 'bot_changed',
    seq: 42,
    data: {
      bot_id: 'b-spec',
      project_id: 'p1',
      patch: {
        role: 'executor',
        track: null,
        role_pending: true,
        policy_pending: true,
        cluster: 'sonnet',
      },
      project_clusters: {
        'b-spec': 'sonnet',
        'b-exec': 'sonnet',
      },
      project_deputy: null,
    },
  })

  assert.equal(requests.length, 1, '不該因為帶 patch 的 bot_changed 多發一次 /api/state')
  const afterToExec = useStore.getState()
  const specAsExec = afterToExec.bots.find((b) => b.id === 'b-spec')!
  const execPeer = afterToExec.bots.find((b) => b.id === 'b-exec')!
  assert.equal(specAsExec.role, 'executor')
  assert.equal(specAsExec.track, null)
  assert.equal(specAsExec.cluster, 'sonnet')
  assert.equal(specAsExec.role_pending, true)
  assert.equal(execPeer.cluster, 'sonnet')
  assert.equal(afterToExec.projects[0].deputy, null)

  staleResolve(
    json({
      daemon_seq: 41,
      projects: [
        {
          id: 'p1',
          path: '/p1',
          label: 'proj',
          host: 'local',
          mode: 'expert',
          deputy: { bot_id: 'b-spec', after_sec: 120 },
          bots: [
            { id: 'b-spec', name: 'b-spec', kind: 'claude', role: 'specialist', track: 'infra', cluster: null },
            { id: 'b-exec', name: 'b-exec', kind: 'claude', role: 'executor', track: null, cluster: null },
          ],
        },
      ],
      runs: [],
      turns: [],
    }),
  )
  await inflightRefresh
  assert.equal(useStore.getState().bots.find((b) => b.id === 'b-spec')?.role, 'executor', '較舊的 /api/state 不能把分類閃回舊角色')

  dispatchFrameForTest({
    type: 'bot_changed',
    seq: 43,
    data: {
      bot_id: 'b-spec',
      project_id: 'p1',
      patch: {
        role: 'specialist',
        track: 'ui',
        role_pending: false,
        policy_pending: false,
        cluster: null,
      },
      project_clusters: {},
      project_deputy: null,
    },
  })

  const backToSpec = useStore.getState()
  assert.equal(backToSpec.bots.find((b) => b.id === 'b-spec')?.role, 'specialist')
  assert.equal(backToSpec.bots.find((b) => b.id === 'b-spec')?.track, 'ui')
  assert.equal(backToSpec.bots.find((b) => b.id === 'b-spec')?.cluster, null)
  assert.equal(backToSpec.bots.find((b) => b.id === 'b-exec')?.cluster, null)
  assert.equal(requests.length, 2, 'only the stale snapshot should cause a retry')
})

test('舊版 bot_changed 只帶 bot_id 時仍照常呼叫 /api/state', async () => {
  reset()
  useStore.setState({
    socket: 'open',
    projects: [mkProject()],
    bots: [mkBot('b1', 'specialist', { track: 'infra' })],
  })
  routeDaemon((req) =>
    req.path.endsWith('/state')
      ? json({
          daemon_seq: 10,
          projects: [{ id: 'p1', path: '/p1', label: 'proj', host: 'local', mode: 'expert', bots: [{ id: 'b1', name: 'b1', kind: 'claude', role: 'executor', track: null }] }],
          runs: [],
          turns: [],
        })
      : json({}),
  )
  dispatchFrameForTest({ type: 'bot_changed', seq: 11, data: { bot_id: 'b1' } })
  assert.ok(requests.some((r) => r.method === 'GET' && r.path.endsWith('/state')))
})

test('patchBot 在連線狀態下立即更新 role 與清除 track，不阻塞在 /api/state', async () => {
  reset()
  useStore.setState({
    socket: 'open',
    projects: [mkProject()],
    bots: [mkBot('b1', 'specialist', { track: 'infra' })],
    busy: {},
  })
  routeDaemon((req) => {
    if (req.method === 'PATCH' && req.path.endsWith('/bots/b1')) {
      return json({ needs_restart: false })
    }
    throw new Error(`unexpected ${req.method} ${req.path}`)
  })
  const out = await useStore.getState().patchBot('b1', { role: 'executor' })
  assert.deepEqual(out, { needsRestart: false, deferred: false, remappedModel: null })
  const b1 = useStore.getState().bots.find((b) => b.id === 'b1')!
  assert.equal(b1.role, 'executor')
  assert.equal(b1.track, null)
  assert.equal(requests.filter((r) => r.path.endsWith('/state')).length, 0)
})
