import { execFileSync } from 'node:child_process'
import { writeFileSync } from 'node:fs'
import react from '@vitejs/plugin-react'
import { defineConfig, type Plugin, type ProxyOptions } from 'vite'
import { DEV_ALLOWED_HOSTS, devHostAllowed } from './src/lib/devHosts.ts'

function resolveBuildSha(): string {
  const fromEnv = (process.env.VITE_BUILD_SHA ?? '').trim()
  if (/^[0-9a-f]{7,40}$/i.test(fromEnv)) return fromEnv
  try {
    const sha = execFileSync('git', ['rev-parse', 'HEAD'], { encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'] }).trim()
    return /^[0-9a-f]{7,40}$/i.test(sha) ? sha : ''
  } catch {
    return ''
  }
}

function buildShaPlugin(): Plugin {
  return {
    name: 'am-build-sha',
    apply: 'build',
    transformIndexHtml() {
      const sha = resolveBuildSha()
      if (!sha) return []
      return [{ tag: 'meta', attrs: { name: 'am-build-sha', content: sha }, injectTo: 'head' }]
    },
  }
}

function bundleListPlugin(): Plugin {
  return {
    name: 'am-bundle-list',
    apply: 'build',
    generateBundle(_, bundle) {
      const out = process.env.AM_BUNDLE_LIST
      if (!out) return
      const dirs = new Set<string>()
      const files = new Set<string>()
      for (const id of Object.values(bundle).flatMap(c => (c.type === 'chunk' ? c.moduleIds : []))) {
        const dir = /^[^\0?]*node_modules[\\/](?:@[^\\/]+[\\/])?[^\\/]+/.exec(id)?.[0]
        if (dir) {
          dirs.add(dir)
          files.add(id.split('?')[0])
        }
        else if (id.startsWith('\0vite/')) dirs.add('node_modules/vite')
        else if (id.startsWith('\0rolldown/')) dirs.add('node_modules/rolldown')
      }
      writeFileSync(out, JSON.stringify({ dirs: [...dirs].sort(), files: [...files].sort() }))
    },
  }
}

const DAEMON = process.env.VITE_DAEMON ?? 'http://127.0.0.1:7788'
const DAEMON_WS = DAEMON.replace(/^http/, 'ws')

const proxyBypass: ProxyOptions['bypass'] = req => {
  const host = req.headers.host?.trim() ?? ''
  if (!devHostAllowed(host, DEV_ALLOWED_HOSTS)) return false
  const loopbackHost = /^(localhost|127\.0\.0\.1|\[::1\])(?::\d+)?$/i.test(host)
  const peer = req.socket.remoteAddress ?? ''
  const loopbackPeer = peer === '::1' || /^(?:::ffff:)?127\./i.test(peer)
  if (loopbackHost && !loopbackPeer) return false
}

export default defineConfig({
  plugins: [react(), buildShaPlugin(), bundleListPlugin()],
  server: {
    host: true,
    allowedHosts: DEV_ALLOWED_HOSTS,
    proxy: {
      '/api': {
        target: DAEMON,
        ws: true,
        bypass: proxyBypass,
      },
      '/hook': { target: DAEMON, bypass: proxyBypass },
      '/ws': {
        target: DAEMON_WS,
        ws: true,
        bypass: proxyBypass,
      },
    },
  },
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    rolldownOptions: {
      input: { main: 'index.html', share: 'share.html' },
      output: {
        strictExecutionOrder: true,
        codeSplitting: {
          groups: [{
            name: 'react-dom',
            test: /node_modules[\\/]react-dom[\\/]/,
            includeDependenciesRecursively: false,
          }, {
            name: 'initial-ui',
            test: /src[\\/]components[\\/]/,
            tags: ['$initial'],
            minSize: 20 * 1024,
            includeDependenciesRecursively: false,
          }],
        },
      },
    },
  },
})
