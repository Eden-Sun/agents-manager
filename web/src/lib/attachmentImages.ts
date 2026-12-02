export function isSvg(file: Pick<File, 'type' | 'name'>): boolean {
  return file.type.toLowerCase() === 'image/svg+xml' || /\.svgz?$/i.test(file.name)
}

export function isRasterImage(type: string): boolean {
  return /^image\/(apng|avif|bmp|gif|heic|heif|jpeg|png|tiff|webp|x-icon|vnd\.microsoft\.icon)$/.test(type)
}

export async function attachmentImageUrl(blob: Blob): Promise<string> {
  if (blob.type !== 'image/svg+xml') return URL.createObjectURL(blob)
  return rasterSvgUrl(blob)
}

export async function rasterSvgUrl(blob: Blob): Promise<string> {
  const source = URL.createObjectURL(blob.slice(0, blob.size, 'image/svg+xml'))
  try {
    const image = new Image()
    image.src = source
    await image.decode()
    const scale = Math.min(1, 2048 / Math.max(image.naturalWidth, image.naturalHeight))
    const canvas = document.createElement('canvas')
    canvas.width = Math.max(1, Math.round(image.naturalWidth * scale))
    canvas.height = Math.max(1, Math.round(image.naturalHeight * scale))
    const context = canvas.getContext('2d')
    if (!context) throw new Error('Image rendering unavailable')
    context.drawImage(image, 0, 0, canvas.width, canvas.height)
    const output = await new Promise<Blob>((resolve, reject) => {
      canvas.toBlob((result) => result ? resolve(result) : reject(new Error('Image rendering failed')), 'image/png')
    })
    return URL.createObjectURL(output)
  } finally {
    URL.revokeObjectURL(source)
  }
}
