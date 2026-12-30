import * as pdfjs from 'pdfjs-dist/legacy/build/pdf.mjs'
import workerUrl from 'pdfjs-dist/legacy/build/pdf.worker.min.mjs?url'

pdfjs.GlobalWorkerOptions.workerSrc = workerUrl

export interface PdfDocument {
  numPages: number
  renderPage: (pageNumber: number) => Promise<HTMLCanvasElement>
  destroy: () => void
}

export class PdfOpenError extends Error {
  code: 'pdf_broken' | 'pdf_password'
  constructor(code: 'pdf_broken' | 'pdf_password') {
    super(code)
    this.code = code
  }
}

export async function openPdf(file: Blob): Promise<PdfDocument> {
  const data = await file.arrayBuffer()
  let doc: pdfjs.PDFDocumentProxy
  let loadingTask: ReturnType<typeof pdfjs.getDocument>
  try {
    loadingTask = pdfjs.getDocument({
      data,
      standardFontDataUrl: '/pdfjs/standard_fonts/',
      cMapUrl: '/pdfjs/cmaps/',
      cMapPacked: true,
      wasmUrl: '/pdfjs/wasm/',
    })
    doc = await loadingTask.promise
  } catch (e) {
    const name = e && typeof e === 'object' && 'name' in e ? String((e as { name?: unknown }).name) : ''
    throw new PdfOpenError(name === 'PasswordException' ? 'pdf_password' : 'pdf_broken')
  }
  return {
    numPages: doc.numPages,
    async renderPage(pageNumber) {
      const page = await doc.getPage(pageNumber)
      const base = page.getViewport({ scale: 1 })
      const scale = Math.min(1280 / base.width, 720 / base.height)
      const viewport = page.getViewport({ scale })
      const canvas = document.createElement('canvas')
      canvas.width = Math.max(1, Math.round(viewport.width))
      canvas.height = Math.max(1, Math.round(viewport.height))
      const ctx = canvas.getContext('2d')
      if (!ctx) throw new PdfOpenError('pdf_broken')
      ctx.fillStyle = '#ffffff'
      ctx.fillRect(0, 0, canvas.width, canvas.height)
      await page.render({ canvas, viewport }).promise
      page.cleanup()
      return canvas
    },
    destroy() {
      void loadingTask.destroy()
    },
  }
}
