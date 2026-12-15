import test from 'node:test'
import assert from 'node:assert/strict'
import { formatSize, isImageFile, prepareChatAttachment, sizeLabel } from './attachmentsHelpers'
import { pendingReducer, runUpload } from './attachmentUpload'
import type { Pending, PendingAction } from './attachmentUpload'
import { HeicConvertError } from '../lib/heicConvert'

const MB = 1024 * 1024

test('KB 進位到 1024 時要寫成 MB，不寫 1024 KB（檔案大小一行）', () => {
  assert.equal(formatSize(MB - 1), '1.0 MB')
  assert.equal(sizeLabel(MB - 1, 3 * MB), '1.0 MB（原 3.0 MB）')
})

test('MB 一位小數進位到 10 時寫 10 MB，不寫 10.0 MB', () => {
  assert.equal(formatSize(Math.round(9.96 * MB)), '10 MB')
  assert.equal(formatSize(Math.round(9.5 * MB)), '9.5 MB')
})

const heicFile = (name = 'IMG_6894.HEIC') => new File([new Uint8Array(5000)], name, { type: 'image/heic' })
const jpgFile = (name = 'IMG_6894.jpg') => new File([new Uint8Array(1000)], name, { type: 'image/jpeg' })

test('主聊天室：HEIC 先轉 JPEG 再壓圖，壓圖拿到的是 JPEG 不是 HEIC', async () => {
  const seenTypes: string[] = []
  const out = await prepareChatAttachment(heicFile(), {
    convertHeic: async (f) => {
      assert.equal(f.type, 'image/heic')
      return jpgFile()
    },
    compress: async (f) => {
      seenTypes.push(f.type)
      return f
    },
  })
  assert.equal(out.name, 'IMG_6894.jpg')
  assert.equal(out.type, 'image/jpeg')
  assert.deepEqual(seenTypes, ['image/jpeg'])
  assert.equal(isImageFile(heicFile('a.heic')), true)
  assert.equal(isImageFile(new File(['x'], 'a.txt', { type: 'text/plain' })), false)
})

test('主聊天室：非 HEIC 不走 HEIC 轉換、HEIC 轉不了就報看不懂而不是送出壞檔', async () => {
  let converts = 0
  const png = new File([new Uint8Array(10)], 's.png', { type: 'image/png' })
  const out = await prepareChatAttachment(png, {
    convertHeic: async (f) => {
      converts++
      return f
    },
    compress: async (f) => f,
  })
  assert.equal(out, png)
  assert.equal(converts, 0)

  await assert.rejects(
    prepareChatAttachment(heicFile(), {
      convertHeic: async () => {
        throw new HeicConvertError()
      },
      compress: async (f) => f,
    }),
    /HEIC/,
  )
})

test('主聊天室上傳流程：轉好的 JPEG 才是被 uploadAttachment 送出的檔案，預覽改用該 JPEG', async () => {
  const actions: PendingAction[] = []
  let uploaded: File | null = null
  const item: Pending = {
    key: 'a1', fp: 'f', name: 'IMG_6894.HEIC', size: 5000, isImage: true, previewUrl: '',
    compressing: true, loaded: 0, id: null, error: null, retryable: true,
  }
  let items: Pending[] = [item]
  const prepared: File[] = []
  await runUpload(
    {
      compress: (f) => prepareChatAttachment(f, { convertHeic: async () => jpgFile(), compress: async (x) => x }),
      upload: async (f) => {
        uploaded = f
        return { id: 'att1', name: f.name, mime: f.type, size: f.size, path: '' }
      },
      dispatch: (a) => {
        actions.push(a)
        items = pendingReducer(items, a)
      },
      onPrepared: (f) => prepared.push(f),
      onError: () => assert.fail('不應失敗'),
      formatSize: (b) => `${b}B`,
    },
    'a1',
    heicFile(),
    true,
    new AbortController().signal,
  )
  assert.equal(uploaded!.name, 'IMG_6894.jpg')
  assert.equal(uploaded!.type, 'image/jpeg')
  assert.deepEqual(prepared.map((f) => f.name), ['IMG_6894.jpg'])
  assert.equal(items[0].name, 'IMG_6894.jpg')
  assert.equal(items[0].id, 'att1')

  const previewUrl = 'blob:converted-jpeg'
  const withPreview = pendingReducer(items, { type: 'preview', key: 'a1', previewUrl })
  assert.equal(withPreview[0].previewUrl, previewUrl)
  assert.equal(withPreview[0].isImage, true)
})
