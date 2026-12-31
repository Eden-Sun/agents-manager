import { test } from 'node:test'
import assert from 'node:assert/strict'
import { downloadFailure, emptyReason, fileSize, INLINE_PREVIEW_EXTENSIONS, isBrowserPreviewable, isPlayableAudio, isPreviewableImage, isPreviewableVideo, lastSettledTurnKey, mergeOutboxFiles, orderFiles, outboxExtTone, previewPlacement, readOutbox, relayedOutboxRefs, remainingLabel, remainingNow, splitOutboxExt, splitOutboxName, videoMimeType } from './outboxList'
import { ApiError } from '../api/types'

const file = (name: string, modified: number, remainingSecs: number | null = 3600) => ({ name, size: 1, modified, remainingSecs })

test('檔案大小講的是「下載會多大」，個位數才給小數', () => {
  assert.equal(fileSize(0), '0 B')
  assert.equal(fileSize(-1), '0 B', '壞數字不要畫成 NaN')
  assert.equal(fileSize(512), '512 B')
  assert.equal(fileSize(18_432), '18 KB')
  assert.equal(fileSize(1024 * 1.5), '1.5 KB')
  assert.equal(fileSize(1024 ** 2 * 1.5), '1.5 MB')
  assert.equal(fileSize(1024 ** 2 * 64), '64 MB')
})

test('剩餘時間從讀清單那一刻往下扣，不看瀏覽器時鐘跟 daemon 差多少', () => {
  const fetchedAt = 1_789_600_000_000
  const f = file('a.md', 1, 3000)
  assert.equal(remainingNow(f, fetchedAt, fetchedAt), 3000)
  assert.equal(remainingNow(f, fetchedAt, fetchedAt + 600_000), 2400, '十分鐘後')
  assert.equal(remainingNow(f, fetchedAt, fetchedAt + 4_000_000), 0, '過期不出現負數')
  assert.equal(remainingNow(f, fetchedAt, fetchedAt - 60_000), 3000, '時鐘往回跳不加時間')
})

test('分享用 bot 的檔案走 14 天保留：沒有倒數，空清單也不講「1 小時後清掉」', () => {
  assert.equal(remainingNow(file('a.pdf', 1, null), 1_789_600_000_000, 1_789_700_000_000), null)
  assert.match(emptyReason(null, true, true), /保留 14 天/)
  assert.doesNotMatch(emptyReason(null, true, true), /不會自動清掉/)
  assert.doesNotMatch(emptyReason(null, true, true), /1 小時/)
  assert.match(emptyReason(null, true), /1 小時後會自動清掉/)
})

test('倒數以分鐘講、無條件進位，到期講即將清除', () => {
  assert.equal(remainingLabel(3600), '剩 60 分鐘')
  assert.equal(remainingLabel(2521), '剩 43 分鐘')
  assert.equal(remainingLabel(3601), '剩 2 小時')
  assert.equal(remainingLabel(7 * 86400 - 600), '剩 7 天')
  assert.equal(remainingLabel(47 * 3600), '剩 47 小時')
  assert.equal(remainingLabel(30), '剩 1 分鐘', '還沒到期就不能講 0 分鐘')
  assert.equal(remainingLabel(0), '即將清除')
  assert.equal(remainingLabel(Number.NaN), '即將清除')
})

test('沒有檔案的每一種原因都要講清楚，不能只留一片空白', () => {
  assert.match(emptyReason(null, false), /先選一顆 bot/)
  assert.match(emptyReason('outbox_remote', true), /遠端主機/)
  assert.match(emptyReason('outbox_remote_unreachable', true), /連不上/)
  assert.match(emptyReason(null, true), /AM_OUTBOX/)
  assert.match(emptyReason(null, true), /1 小時/)
  assert.ok(emptyReason('something_new', true).length > 0, '認不得的原因也要有話講')
})

test('讀不到清單不是「還沒有檔案」：講讀不到、指路去按重新讀取', () => {
  const text = emptyReason('load_failed', true)
  assert.doesNotMatch(text, /還沒有檔案/)
  assert.match(text, /讀不到/)
  assert.match(text, /重新讀取|↻/)
})

test('讀清單失敗回 load_failed，不是 reason 為 null 的空清單；成功的照舊排序、原樣帶 reason', async () => {
  for (const err of [new TypeError('Failed to fetch'), new Error('HTTP 500'), Object.assign(new Error('not found'), { status: 404 })]) {
    const out = await readOutbox(() => Promise.reject(err))
    assert.deepEqual(out, { dir: '', reason: 'load_failed', ttlSecs: 0, files: [] }, String(err))
  }
  const ok = await readOutbox(() => Promise.resolve({ dir: '/o', reason: null, ttlSecs: 3600, files: [file('a.md', 1), file('b.md', 9)] }))
  assert.deepEqual(ok.files.map((f) => f.name), ['b.md', 'a.md'])
  assert.equal(ok.reason, null)
  assert.equal((await readOutbox(() => Promise.resolve({ dir: '', reason: 'outbox_remote', ttlSecs: 3600, files: [] }))).reason, 'outbox_remote')
})

test('新的排前面，同一秒的依名字排（順序不要每次重整都在跳）', () => {
  const out = orderFiles([file('b.txt', 100), file('a.txt', 100), file('newest.txt', 200), file('old.txt', 50)])
  assert.deepEqual(out.map((x) => x.name), ['newest.txt', 'a.txt', 'b.txt', 'old.txt'])
})

test('outbox 被判不可信時講清楚，不說成還沒有檔案', () => {
  const text = emptyReason('outbox_untrusted', true)
  assert.match(text, /符號連結|擁有者/)
  assert.doesNotMatch(text, /還沒有檔案/)
})

test('回合一結束清單就該重讀：鍵跟著最近一個結束的回合變，還在跑的不算', () => {
  const t = (id: string, status: string, completed_at: string | null) => ({ id, status, completed_at }) as never
  assert.equal(lastSettledTurnKey(undefined), '')
  assert.equal(lastSettledTurnKey({ a: t('a', 'in_flight', null) }), '', '還在跑：不重讀')
  const before = lastSettledTurnKey({ a: t('a', 'completed', '2026-09-16T12:28:00Z') })
  assert.equal(before, 'a:2026-09-16T12:28:00Z')
  assert.equal(lastSettledTurnKey({ a: t('a', 'completed', '2026-09-16T12:28:00Z'), b: t('b', 'in_flight', null) }), before)
  assert.equal(
    lastSettledTurnKey({ a: t('a', 'completed', '2026-09-16T12:28:00Z'), b: t('b', 'completed', '2026-09-16T12:36:30Z') }),
    'b:2026-09-16T12:36:30Z',
  )
  assert.equal(lastSettledTurnKey({ c: t('c', 'failed', '2026-09-16T12:40:00Z') }), 'c:2026-09-16T12:40:00Z')
})

test('只有瀏覽器畫得出來、daemon 也肯給 image/* 的圖檔才預覽', () => {
  for (const n of ['a.png', 'B.PNG', 'c.jpg', 'd.jpeg', 'e.gif', 'f.webp']) assert.equal(isPreviewableImage(n), true, n)
  for (const n of ['a.svg', 'png', 'a.png.txt', 'report.md', 'x.log']) assert.equal(isPreviewableImage(n), false, n)
})

test('預覽框放在那一列左邊、夾在視窗內；左邊放不下改放下方', () => {
  const vp = { width: 1600, height: 1000 }
  const box = { width: 360, height: 300 }
  assert.deepEqual(previewPlacement({ left: 1250, top: 600, bottom: 660 }, box, vp), { left: 882, top: 600 })
  assert.deepEqual(previewPlacement({ left: 1250, top: 900, bottom: 960 }, box, vp), { left: 882, top: 692 })
  assert.deepEqual(previewPlacement({ left: 100, top: 100, bottom: 150 }, box, { width: 390, height: 800 }), { left: 22, top: 158 })
  assert.deepEqual(previewPlacement({ left: 1700, top: 100, bottom: 140 }, box, vp), { left: 1232, top: 100 })
  assert.deepEqual(previewPlacement({ left: 280, top: 500, bottom: 540 }, { width: 420, height: 320 }, { width: 640, height: 700 }), { left: 212, top: 372 })
})

test('下載失敗講人話：404 是「被清掉了」並要求呼叫端移除那一列（issue #547）', () => {
  const gone = downloadFailure('shot.png', new ApiError(404, { error: 'not_found', what: 'file' }, 'GET … failed (404)'))
  assert.equal(gone.gone, true)
  assert.match(gone.text, /shot\.png.*不在了/)
  assert.doesNotMatch(gone.text, /Not Found|404/)

  const big = downloadFailure('dump.bin', new ApiError(409, { error: 'conflict', reason: 'file_too_large', size: 60 * 1024 ** 2, max: 50 * 1024 ** 2 }, 'x'))
  assert.equal(big.gone, false)
  assert.match(big.text, /60 MB.*50 MB/)

  assert.match(downloadFailure('a.txt', new ApiError(409, { error: 'conflict', reason: 'outbox_remote', host: 'mini' }, 'x')).text, /遠端主機/)
  assert.match(downloadFailure('a.txt', new ApiError(409, { error: 'conflict', reason: 'outbox_remote_unreachable', host: 'mini' }, 'x')).text, /連不上/)
  assert.match(downloadFailure('a.txt', new ApiError(500, { error: 'upstream', message: '壞了' }, 'x')).text, /HTTP 500/)
  assert.match(downloadFailure('a.txt', new Error('連線中斷')).text, /連線中斷/)
})

test('分享用 bot 的檔案 404：不說「一小時」，說保留 14 天', () => {
  const e = new ApiError(404, { error: 'not_found', what: 'file' }, 'GET … failed (404)')
  const kept = downloadFailure('報價.pdf', e, true)
  assert.equal(kept.gone, true)
  assert.match(kept.text, /14 天/)
  assert.doesNotMatch(kept.text, /一小時/)
  assert.match(downloadFailure('報價.pdf', e).text, /過期保留區/, '一般 bot 移進保留區可叫回')
  assert.match(downloadFailure('報價.pdf', e, false).text, /過期保留區/)
  assert.doesNotMatch(downloadFailure('報價.pdf', e).text, /一小時後會自動清掉/)
})

test('子資料夾裡的檔：相對路徑拆成資料夾前綴與檔名（存檔名只取最後一段）', () => {
  assert.deepEqual(splitOutboxName('report.pdf'), { dir: '', base: 'report.pdf' })
  assert.deepEqual(splitOutboxName('報價_晶輝企業_Q-2026-1009-01/報價單.pdf'), { dir: '報價_晶輝企業_Q-2026-1009-01/', base: '報價單.pdf' })
  assert.deepEqual(splitOutboxName('a/b/c.csv'), { dir: 'a/b/', base: 'c.csv' })
  assert.equal(isPreviewableImage('相簿/IMG_1.PNG'), true, '子資料夾裡的圖照樣能預覽')
})

test('isBrowserPreviewable：PDF、點陣圖、純文字與 JSON 可開新分頁預覽，可執行內容（SVG/HTML）不可', () => {
  for (const n of ['demo.pdf', 'doc.PDF', 'clip.mp4', 'clip.MP4', 'a.png', 'b.jpg', 'c.jpeg', 'd.gif', 'e.webp', 'f.txt', 'g.log', 'h.md', 'i.csv', 'j.tsv', 'k.json']) {
    assert.equal(isBrowserPreviewable(n), true, `${n} 應該可預覽`)
    assert.equal(isBrowserPreviewable(`folder/${n}`), true, `子路徑 ${n} 應該可預覽`)
  }
  for (const n of ['evil.svg', 'x.html', 'y.htm', 'z.xml', 'a.exe', 'b.sh', 'c.py', 'd.zip']) {
    assert.equal(isBrowserPreviewable(n), false, `${n} 絕不可預覽`)
  }
})

test('isPreviewableVideo：mp4／mov／webm／m4v 不分大小寫都是影片，其他不是', () => {
  for (const n of ['clip.mp4', 'clip.MOV', 'a/b.webm', 'x.M4V']) assert.equal(isPreviewableVideo(n), true, n)
  for (const n of ['clip.mkv', 'a.png', 'mp4.txt', 'mp4']) assert.equal(isPreviewableVideo(n), false, n)
  assert.equal(videoMimeType('clip.mov'), 'video/quicktime')
  assert.equal(videoMimeType('clip.WEBM'), 'video/webm')
  assert.equal(videoMimeType('clip.m4v'), 'video/mp4')
  assert.equal(videoMimeType('clip.mp4'), 'video/mp4')
})

test('isPlayableAudio：wav／mp3／m4a／aac／ogg／oga／opus／flac／weba 不分大小寫都是音訊，其他不是', () => {
  for (const n of ['a.wav', 'a.WAV', 'a.mp3', 'a.MP3', 'a/b.m4a', 'x.AAC', 'x.ogg', 'x.OGA', 'x.opus', 'x.FLAC', 'x.weba']) {
    assert.equal(isPlayableAudio(n), true, n)
  }
  for (const n of ['clip.mp4', 'a.png', 'wav.txt', 'wav', 'a.mid']) {
    assert.equal(isPlayableAudio(n), false, n)
  }
})

test('前端 isBrowserPreviewable 白名單與後端 is_inline_allowed 完全相同（issue #1868）', () => {
  const backendExtensions = [
    'pdf', 'mp4',
    'wav', 'mp3', 'm4a', 'aac', 'ogg', 'oga', 'opus', 'flac', 'weba',
    'png', 'jpg', 'jpeg', 'gif', 'webp', 'txt', 'log', 'md', 'csv', 'tsv', 'json',
  ]
  assert.deepEqual(
    [...INLINE_PREVIEW_EXTENSIONS].sort(),
    [...backendExtensions].sort(),
    '前端與後端 inline preview 副檔名白名單必須完全一致',
  )
  for (const ext of backendExtensions) {
    assert.equal(isBrowserPreviewable(`file.${ext}`), true, `白名單副檔名 ${ext} 應被判定可預覽`)
    assert.equal(isBrowserPreviewable(`file.${ext.toUpperCase()}`), true, `大寫副檔名 ${ext.toUpperCase()} 應被判定可預覽`)
  }
})

test('fileSize 邊界：進位後不出現「1024 KB」「10.0 KB」「10.0 MB」', () => {
  assert.equal(fileSize(1024 * 1024 - 1), '1.0 MB')
  assert.equal(fileSize(1023.4 * 1024), '1023 KB')
  assert.equal(fileSize(10 * 1024 - 1), '10 KB')
  assert.equal(fileSize(10 * 1024 ** 2 - 1), '10 MB')
  assert.equal(fileSize(1023), '1023 B')
  assert.equal(fileSize(1024), '1.0 KB')
  assert.equal(fileSize(18 * 1024), '18 KB')
  assert.equal(fileSize(1.1 * 1024 ** 2), '1.1 MB')
  assert.equal(fileSize(0), '0 B')
})

test('fileSize 進位到 1 GB 要寫成 GB，不印「1024 MB」「10199 MB」（#1751）', () => {
  assert.equal(fileSize(1024 ** 2 * 1023.6), '1.0 GB')
  assert.equal(fileSize(1073741823), '1.0 GB', '1 GiB 減 1 byte 不能寫成 1024 MB')
  assert.equal(fileSize(1024 ** 3), '1.0 GB')
  assert.equal(fileSize(1024 ** 3 * 1.5), '1.5 GB')
  assert.equal(fileSize(1024 ** 3 * 10.7), '11 GB', '≥10 的 GB 寫整數，不寫 10199 MB')
  assert.equal(fileSize(1024 ** 3 * 9.96), '10 GB', '9.96 進位到 10，不寫 10.0 GB')
  assert.equal(fileSize(1024 ** 2 * 1023), '1023 MB', 'MB 還沒進位就照舊')
})

test('relayedOutboxRefs: picks other bots’ outbox files from relayed paths, not its own', () => {
  const self = '01M2P8XW354JXMMMYS6DBF3XQ3'
  const other = '01M6WN4N1Z7H10CQ122W4G8JKV'
  const refs = relayedOutboxRefs(
    [
      { content: `- **Download:** \`~/.config/agents-manager/outbox/${other}/錠嵂車險_手機版.pdf\`` },
      { content: `[PDF](/Users/m4p/.config/agents-manager/outbox/${other}/報價/Q-1.pdf)。` },
      { content: `mine: ~/.config/agents-manager/outbox/${self}/x.pdf` },
      { content: `dir only: outbox/${other}/` },
      { content: `encoded: outbox/${other}/a%20b.pdf.` },
    ],
    self,
  )
  assert.deepEqual(refs, { [other]: ['a b.pdf', '報價/Q-1.pdf', '錠嵂車險_手機版.pdf'] })
})

test('splitOutboxExt 與 outboxExtTone：拆出乾淨副檔名、保留無副檔名與隱藏檔', () => {
  assert.deepEqual(splitOutboxExt('車險報價-本次更新重點.pdf'), { stem: '車險報價-本次更新重點', ext: 'pdf' })
  assert.deepEqual(splitOutboxExt('report.v2.PPTX'), { stem: 'report.v2', ext: 'pptx' })
  assert.deepEqual(splitOutboxExt('README'), { stem: 'README', ext: null })
  assert.deepEqual(splitOutboxExt('.env'), { stem: '.env', ext: null })
  assert.deepEqual(splitOutboxExt('note.'), { stem: 'note.', ext: null })
  assert.deepEqual(splitOutboxExt('a.中文副檔名'), { stem: 'a.中文副檔名', ext: null })
  assert.equal(outboxExtTone('pdf'), 'pdf')
  assert.equal(outboxExtTone('PNG'), 'image')
  assert.equal(outboxExtTone('pptx'), 'doc')
  assert.equal(outboxExtTone('html'), 'other')
})

test('outbox 合併選最新版本的副本，大小不同維持分列', () => {
  const mine = file('result/movie.mp4', 1, 60)
  const older = { ...file('movie.mp4', 2, 120), owner: 'worker-a' }
  const longer = { ...file('render/movie.mp4', 3, 240), owner: 'worker-b' }
  const bigger = { ...older, size: 2 }
  const kept = { ...file('keep/movie.mp4', 4, null), owner: 'worker-c' }
  const newestRow = mergeOutboxFiles([mine, older, longer, bigger], 'self').find((row) => row.size === 1)!
  assert.equal(newestRow.owner, 'worker-b')
  assert.deepEqual(newestRow.copies, [longer, older, mine])
  assert.deepEqual(mergeOutboxFiles([older, longer, bigger, kept], 'self').map((row) => row.copies), [[kept, longer, older], [bigger]])
})

test('同一個 bot 的不同路徑維持分列，每個副本只屬於一列', () => {
  const a = file('a/movie.mp4', 1)
  const b = file('b/movie.mp4', 2)
  const c = { ...file('a/movie.mp4', 3), owner: 'worker' }
  const d = { ...file('b/movie.mp4', 4), owner: 'worker' }
  const rows = mergeOutboxFiles([d, b, c, a], 'self')
  assert.deepEqual(rows.map((row) => row.copies), [[d, b], [c, a]])
  assert.equal(new Set(rows.map((row) => row.key)).size, 2)
  assert.deepEqual(mergeOutboxFiles([a, b, d], 'self').map((row) => row.copies), [[d, b], [a]])
})

test('orderFiles orders by landed (falling back to modified) so old-mtime moved files surface first', () => {
  const olderArrival = { ...file('older.pdf', 500), landed: 500 }
  const movedWithOldMtime = { ...file('moved.pdf', 100), landed: 900 }
  const legacyNoLanded = file('legacy.pdf', 700)
  assert.deepEqual(
    orderFiles([olderArrival, movedWithOldMtime, legacyNoLanded]).map((f) => f.name),
    ['moved.pdf', 'legacy.pdf', 'older.pdf'],
  )
})

test('mergeOutboxFiles surfaces a grouped row to the top with the newest copy landed time', () => {
  const selfOld = { ...file('report.pdf', 100, 600), landed: 100 }
  const workerUpdated = { ...file('report.pdf', 100, 3500), landed: 900, owner: 'worker-a' }
  const otherFile = { ...file('other.pdf', 500, 2000), landed: 500 }
  const rows = mergeOutboxFiles([selfOld, workerUpdated, otherFile], 'self')
  assert.deepEqual(rows.map((r) => r.name), ['report.pdf', 'other.pdf'])
  assert.equal(rows[0].landed, 900)
  assert.equal(rows[0].remainingSecs, 3500)
})
