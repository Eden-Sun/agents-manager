import { mkdirSync, writeFileSync } from 'node:fs'
import { abPage } from './ab-cdp.mjs'
const OUT = process.env.OUT ?? 'docs/screenshots/pinned-drag'
const BASE = process.env.BASE ?? 'http://127.0.0.1:5199/'
mkdirSync(OUT, { recursive: true })
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
const { send, close } = await abPage(BASE)
try {
  await send('Runtime.enable'); await send('Page.enable')
  const ev = async (expr) => (await send('Runtime.evaluate', { expression: expr, awaitPromise: true, returnByValue: true })).result?.value
  const shot = async (name, clip) => { const { data } = await send('Page.captureScreenshot', { format: 'png', clip }); writeFileSync(`${OUT}/${name}.png`, Buffer.from(data, 'base64')); console.log('saved', name) }
  await send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 2, mobile: false })
  await send('Page.navigate', { url: BASE }); await sleep(3000)
  const chips = () => ev(`JSON.stringify([...document.querySelectorAll('.unread-chip.pinned[data-bot-id]')].map(c=>{const r=c.getBoundingClientRect();return {n:c.textContent.trim(),x:r.left,y:r.top,w:r.width,h:r.height}}))`).then(JSON.parse)
  const before = await chips()
  console.log('before', before.map((c) => c.n).join(' | '))
  const bar = await ev(`(()=>{const r=document.querySelector('.unread-bar').getBoundingClientRect();return JSON.stringify({x:r.left,y:r.top-6,width:r.width,height:r.height+12,scale:1})})()`).then(JSON.parse)
  await shot('1-before', bar)
  const first = before[0], last = before[before.length - 1]
  const mouse = (type, x, y, extra = {}) => send('Input.dispatchMouseEvent', { type, x, y, button: 'left', buttons: type === 'mouseReleased' ? 0 : 1, clickCount: 1, ...extra })
  await mouse('mousePressed', first.x + first.w / 2, first.y + first.h / 2)
  const tx = last.x - 18, ty = last.y + last.h / 2 + 14
  for (let i = 1; i <= 12; i++) { await mouse('mouseMoved', first.x + first.w / 2 + ((tx - first.x - first.w / 2) * i) / 12, ty); await sleep(16) }
  await sleep(250)
  await shot('2-dragging-drop-slot-marked', bar)
  await mouse('mouseReleased', tx, ty)
  await sleep(70)
  await shot('3-release-sliding', bar)
  await sleep(500)
  await shot('4-after', bar)
  console.log('after', (await chips()).map((c) => c.n).join(' | '))
  await send('Emulation.setEmulatedMedia', { features: [{ name: 'prefers-reduced-motion', value: 'reduce' }] })
  const now = await chips(); const f2 = now[0], l2 = now[now.length - 1]
  await mouse('mousePressed', f2.x + f2.w / 2, f2.y + f2.h / 2)
  for (let i = 1; i <= 12; i++) { await mouse('mouseMoved', f2.x + f2.w / 2 + ((l2.x + l2.w / 2 - f2.x - f2.w / 2) * i) / 12, l2.y + l2.h / 2); await sleep(16) }
  await sleep(250)
  await shot('5-reduced-motion-dragging', bar)
  await mouse('mouseReleased', l2.x + l2.w / 2, l2.y + l2.h / 2)
} finally {
  close()
}
process.exit(0)
