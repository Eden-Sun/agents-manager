import react from '@vitejs/plugin-react'
import type { IncomingMessage } from 'node:http'
import { defineConfig, type ProxyOptions } from 'vite'
import { DEV_ALLOWED_HOSTS, devHostAllowed } from './src/lib/devHosts.ts'

const DAEMON = process.env.VITE_DAEMON ?? 'http://127.0.0.1:7788'
const DAEMON_WS = DAEMON.replace(/^http/, 'ws')

function loopbackPeer(req: IncomingMessage): boolean {
  const peer = req.socket.remoteAddress ?? ''
  return peer === '::1' || /^(?:::ffff:)?127\./i.test(peer)
}

const proxyBypass: ProxyOptions['bypass'] = req => {
  const host = req.headers.host?.trim() ?? ''
  if (!devHostAllowed(host, DEV_ALLOWED_HOSTS)) return false
  const loopbackHost = /^(localhost|127\.0\.0\.1|\[::1\])(?::\d+)?$/i.test(host)
  if (!loopbackPeer(req)) {
    if (loopbackHost) return false
    delete req.headers['x-forwarded-proto']
  }
}

export default defineConfig({
  plugins: [react()],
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
