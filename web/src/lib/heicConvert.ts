export interface DecodedImage {
  width: number
  height: number
  source: CanvasImageSource
  close(): void
}

export class HeicConvertError extends Error {
  constructor() {
    super('HEIC photo could not be converted to JPEG')
    this.name = 'HeicConvertError'
  }
}

export function isHeicFile(f: { name: string; type: string }): boolean {
  return /^image\/hei[cf]/i.test(f.type) || /\.hei[cf]s?$/i.test(f.name)
}

export function jpegName(name: string): string {
  const base = name.replace(/\.[^./\\]*$/, '')
  return `${base || 'photo'}.jpg`
}

export interface HeicConvertDeps {
  decodeNative?: (file: File) => Promise<DecodedImage | null>
  decodeFallback?: (file: File) => Promise<DecodedImage | null>
  encodeJpeg?: (source: CanvasImageSource, width: number, height: number, quality: number) => Promise<Blob | null>
  quality?: number
  maxEdge?: number
}

export async function decodeNativeHeic(file: File): Promise<DecodedImage | null> {
  if (typeof createImageBitmap !== 'function') return null
  let bmp: ImageBitmap
  try {
    try {
      bmp = await createImageBitmap(file, { imageOrientation: 'from-image' })
    } catch {
      bmp = await createImageBitmap(file)
    }
  } catch {
    return null
  }
  return { width: bmp.width, height: bmp.height, source: bmp, close: () => bmp.close() }
}

export async function decodeHeicFallback(file: File): Promise<DecodedImage | null> {
  const mod = await import('heic-to')
  const bmp = await mod.heicTo({ blob: file, type: 'bitmap', options: { imageOrientation: 'from-image' } })
  return { width: bmp.width, height: bmp.height, source: bmp, close: () => bmp.close() }
}

export async function encodeJpegCanvas(source: CanvasImageSource, width: number, height: number, quality: number): Promise<Blob | null> {
  if (typeof document === 'undefined') return null
  const canvas = document.createElement('canvas')
  canvas.width = width
  canvas.height = height
  const ctx = canvas.getContext('2d')
  if (!ctx) return null
  ctx.fillStyle = '#fff'
  ctx.fillRect(0, 0, width, height)
  ctx.drawImage(source, 0, 0, width, height)
  return new Promise((resolve) => canvas.toBlob((b) => resolve(b), 'image/jpeg', quality))
}

export async function convertHeicToJpeg(file: File, deps: HeicConvertDeps = {}): Promise<File> {
  if (!isHeicFile(file)) return file
  const decodeNative = deps.decodeNative ?? decodeNativeHeic
  const decodeFallback = deps.decodeFallback ?? decodeHeicFallback
  const encodeJpeg = deps.encodeJpeg ?? encodeJpegCanvas
  const quality = deps.quality ?? 0.9
  let img: DecodedImage | null = null
  try {
    img = await decodeNative(file)
  } catch {
    img = null
  }
  if (!img) {
    try {
      img = await decodeFallback(file)
    } catch {
      img = null
    }
  }
  if (!img) throw new HeicConvertError()
  try {
    const long = Math.max(img.width, img.height)
    const scale = deps.maxEdge && long > deps.maxEdge ? deps.maxEdge / long : 1
    const w = Math.max(1, Math.round(img.width * scale))
    const h = Math.max(1, Math.round(img.height * scale))
    const blob = await encodeJpeg(img.source, w, h, quality)
    if (!blob) throw new HeicConvertError()
    return new File([blob], jpegName(file.name), { type: 'image/jpeg', lastModified: file.lastModified })
  } finally {
    img.close()
  }
}
