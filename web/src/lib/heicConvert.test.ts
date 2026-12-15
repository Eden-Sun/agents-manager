import test from 'node:test'
import assert from 'node:assert/strict'
import { HeicConvertError, convertHeicToJpeg, isHeicFile, jpegName } from './heicConvert.ts'
import type { DecodedImage, HeicConvertDeps } from './heicConvert.ts'

const file = (name: string, type: string, bytes = 5000) => new File([new Uint8Array(bytes)], name, { type })

function fakeImage(width: number, height: number): DecodedImage {
  return { width, height, source: {} as CanvasImageSource, close() {} }
}

function depsWith(over: Partial<HeicConvertDeps> & { drawn?: Array<[number, number, number]> } = {}): HeicConvertDeps {
  const drawn = over.drawn ?? []
  return {
    encodeJpeg: async (_s, w, h, q) => {
      drawn.push([w, h, q])
      return new Blob([new Uint8Array(1000)], { type: 'image/jpeg' })
    },
    ...over,
  }
}

test('isHeicFile 依 MIME 或副檔名判定 HEIC／HEIF', () => {
  assert.equal(isHeicFile(file('IMG_6894.HEIC', '')), true)
  assert.equal(isHeicFile(file('a.heif', 'image/heif')), true)
  assert.equal(isHeicFile(file('a.HEICS', '')), true)
  assert.equal(isHeicFile(file('noext', 'image/heic')), true)
  assert.equal(isHeicFile(file('photo.jpg', 'image/jpeg')), false)
  assert.equal(isHeicFile(file('photo.png', 'image/png')), false)
  assert.equal(jpegName('IMG_6894.HEIC'), 'IMG_6894.jpg')
  assert.equal(jpegName('a.b.heif'), 'a.b.jpg')
  assert.equal(jpegName('.heic'), 'photo.jpg')
})

test('Safari 原生路徑：createImageBitmap 成功就直接轉 JPEG，不碰 fallback', async () => {
  let fallbackCalls = 0
  const drawn: Array<[number, number, number]> = []
  const out = await convertHeicToJpeg(file('IMG_6894.HEIC', 'image/heic'), depsWith({
    drawn,
    decodeNative: async () => fakeImage(4032, 3024),
    decodeFallback: async () => {
      fallbackCalls++
      return fakeImage(10, 10)
    },
  }))
  assert.equal(out.name, 'IMG_6894.jpg')
  assert.equal(out.type, 'image/jpeg')
  assert.equal(fallbackCalls, 0)
  assert.deepEqual(drawn, [[4032, 3024, 0.9]])
})

test('Chrome／Firefox 原生解碼失敗：改用動態 fallback decoder，輸出 JPEG', async () => {
  let fallbackCalls = 0
  const drawn: Array<[number, number, number]> = []
  const out = await convertHeicToJpeg(file('IMG_6894.HEIC', 'image/heic'), depsWith({
    drawn,
    decodeNative: async () => null,
    decodeFallback: async () => {
      fallbackCalls++
      return fakeImage(800, 600)
    },
  }))
  assert.equal(fallbackCalls, 1)
  assert.equal(out.name, 'IMG_6894.jpg')
  assert.equal(out.type, 'image/jpeg')
  assert.deepEqual(drawn, [[800, 600, 0.9]])
})

test('非 HEIC 檔案原樣 pass-through，不呼叫任何 decoder', async () => {
  let calls = 0
  const orig = file('photo.jpg', 'image/jpeg')
  const out = await convertHeicToJpeg(orig, depsWith({
    decodeNative: async () => {
      calls++
      return fakeImage(1, 1)
    },
    decodeFallback: async () => {
      calls++
      return fakeImage(1, 1)
    },
  }))
  assert.equal(out, orig)
  assert.equal(calls, 0)
})

test('原生與 fallback 都失敗：拋 HeicConvertError，不回傳讀不了的 HEIC', async () => {
  await assert.rejects(
    convertHeicToJpeg(file('x.heic', 'image/heic'), depsWith({
      decodeNative: async () => null,
      decodeFallback: async () => null,
    })),
    HeicConvertError,
  )
  await assert.rejects(
    convertHeicToJpeg(file('x.heic', 'image/heic'), depsWith({
      decodeNative: async () => {
        throw new Error('unsupported')
      },
      decodeFallback: async () => {
        throw new Error('wasm failed')
      },
    })),
    HeicConvertError,
  )
})

test('maxEdge 會把長邊縮到上限、不放大', async () => {
  const drawn: Array<[number, number, number]> = []
  await convertHeicToJpeg(file('big.heic', 'image/heic'), depsWith({
    drawn,
    maxEdge: 2048,
    decodeNative: async () => fakeImage(4032, 3024),
    decodeFallback: async () => null,
  }))
  assert.deepEqual(drawn, [[2048, 1536, 0.9]])
})
