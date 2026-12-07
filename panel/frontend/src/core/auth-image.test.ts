import { describe, expect, it } from 'vitest'
import { blobToDataUrl, fetchImageDataUrl, isImageType } from './auth-image'

const raw = (body: BodyInit, type: string) => ({ requestRaw: async () => new Response(body, { headers: { 'Content-Type': type } }) })

describe('authImage', () => {
  it('turns image bytes into a data URL of the declared image type', async () => {
    const url = await fetchImageDataUrl(raw(new Uint8Array([0xff, 0xd8, 0xff]), 'image/jpeg'), 'v1/x')
    expect(url).toBe('data:image/jpeg;base64,/9j/')
  })

  it('refuses anything that is not an image, so no text/html or svg data URL is ever built', async () => {
    for (const type of ['text/html', 'image/svg+xml', 'application/json', '']) {
      await expect(fetchImageDataUrl(raw('<svg onload=alert(1)>', type), 'v1/x')).rejects.toThrow()
    }
    await expect(blobToDataUrl(new Blob(['<svg/>'], { type: 'image/svg+xml' }))).rejects.toThrow()
    expect(isImageType('image/PNG; charset=binary')).toBe(true)
    expect(isImageType('image/gif')).toBe(false)
  })

  it('handles images larger than one String.fromCharCode chunk', async () => {
    const big = new Uint8Array(0x8000 * 2 + 7).fill(65)
    const url = await blobToDataUrl(new Blob([big], { type: 'image/png' }))
    expect(atob(url.slice('data:image/png;base64,'.length)).length).toBe(big.length)
  })
})
