
export type SlidesErrorCode =
  | 'file_too_large'
  | 'too_many_pages'
  | 'pdf_broken'
  | 'pdf_password'
  | 'page_timeout'
  | 'page_too_large'
  | 'unsupported_type'
  | 'decode_failed'

export class SlidesError extends Error {
  code: SlidesErrorCode
  constructor(code: SlidesErrorCode) {
    super(code)
    this.code = code
  }
}

export const MAX_SLIDE_PAGES = 100
export const MAX_SLIDE_FILE_BYTES = 50 * 1024 * 1024
export const MAX_SLIDE_PAGE_BYTES = 1024 * 1024
export const SLIDE_PAGE_SECONDS = 20

export interface SlidesCancel {
  cancelled: boolean
}

export type SlidesProgress = (done: number, total: number) => void

function isPdf(file: File): boolean {
  return file.type === 'application/pdf' || /\.pdf$/i.test(file.name)
}

function isPicture(file: File): boolean {
  return /^image\/(png|jpeg|webp)$/.test(file.type) || /\.(png|jpe?g|webp)$/i.test(file.name)
}

function canvasToJpeg(canvas: HTMLCanvasElement): Promise<Blob> {
  return new Promise((resolve, reject) => {
    canvas.toBlob((blob) => {
      if (blob) resolve(blob)
      else reject(new SlidesError('decode_failed'))
    }, 'image/jpeg', 0.85)
  })
}

async function fitToJpeg(source: CanvasImageSource & { width: number; height: number }): Promise<Blob> {
  const canvas = document.createElement('canvas')
  canvas.width = 1280
  canvas.height = 720
  const ctx = canvas.getContext('2d')
  if (!ctx) throw new SlidesError('decode_failed')
  ctx.fillStyle = '#ffffff'
  ctx.fillRect(0, 0, 1280, 720)
  const scale = Math.min(1280 / source.width, 720 / source.height)
  const w = Math.max(1, Math.round(source.width * scale))
  const h = Math.max(1, Math.round(source.height * scale))
  ctx.drawImage(source, Math.round((1280 - w) / 2), Math.round((720 - h) / 2), w, h)
  let blob = await canvasToJpeg(canvas)
  for (const quality of [0.7, 0.55, 0.4]) {
    if (blob.size <= MAX_SLIDE_PAGE_BYTES) return blob
    blob = await new Promise<Blob>((resolve, reject) => {
      canvas.toBlob((next) => {
        if (next) resolve(next)
        else reject(new SlidesError('decode_failed'))
      }, 'image/jpeg', quality)
    })
  }
  if (blob.size > MAX_SLIDE_PAGE_BYTES) throw new SlidesError('page_too_large')
  return blob
}

function withTimeout<T>(promise: Promise<T>, seconds: number): Promise<T> {
  return new Promise<T>((resolve, reject) => {
    const timer = setTimeout(() => reject(new SlidesError('page_timeout')), seconds * 1000)
    promise.then(
      (value) => {
        clearTimeout(timer)
        resolve(value)
      },
      (error) => {
        clearTimeout(timer)
        reject(error)
      },
    )
  })
}

export async function convertFilesToSlides(
  files: File[],
  onProgress: SlidesProgress,
  cancel: SlidesCancel,
): Promise<Blob[]> {
  const pages: Blob[] = []
  const checkCancelled = () => {
    if (cancel.cancelled) throw new SlidesError('decode_failed')
  }
  for (const file of files) {
    checkCancelled()
    if (file.size > MAX_SLIDE_FILE_BYTES) throw new SlidesError('file_too_large')
    if (isPdf(file)) {
      const { openPdf } = await import('./pdfSlides')
      let doc
      try {
        doc = await openPdf(file)
      } catch (e) {
        const code = e && typeof e === 'object' && 'code' in e ? String((e as { code?: unknown }).code) : ''
        throw new SlidesError(code === 'pdf_password' ? 'pdf_password' : 'pdf_broken')
      }
      try {
        if (pages.length + doc.numPages > MAX_SLIDE_PAGES) throw new SlidesError('too_many_pages')
        for (let n = 1; n <= doc.numPages; n++) {
          checkCancelled()
          const canvas = await withTimeout(doc.renderPage(n), SLIDE_PAGE_SECONDS).catch((e) => {
            if (e instanceof SlidesError) throw e
            throw new SlidesError('pdf_broken')
          })
          pages.push(await fitToJpeg(canvas))
          onProgress(pages.length, pages.length + (doc.numPages - n))
        }
      } finally {
        doc.destroy()
      }
    } else if (isPicture(file)) {
      if (pages.length + 1 > MAX_SLIDE_PAGES) throw new SlidesError('too_many_pages')
      let bitmap: ImageBitmap
      try {
        bitmap = await createImageBitmap(file)
      } catch {
        throw new SlidesError('decode_failed')
      }
      try {
        pages.push(await fitToJpeg(bitmap))
      } finally {
        bitmap.close()
      }
      onProgress(pages.length, pages.length)
    } else {
      throw new SlidesError('unsupported_type')
    }
  }
  return pages
}
