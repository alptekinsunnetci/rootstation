import { expect, test } from '@playwright/test'
import { addStation, encoder, shots } from './helpers'

for (const codec of ['mp3', 'aac', 'vorbis', 'opus', 'flac', 'ogg-flac'] as const) {
  for (const way of ['icecast', 'hls'] as const) {
    if (codec === 'ogg-flac' && way === 'hls') continue // the same copy as for flac
    test(`player plays ${codec} by ${way}`, async ({ page }) => {
      const id = `p-${codec}-${way}`
      const stop = encoder(`/${id}/canli`, await addStation(page, id), codec, 'Zülfü Livaneli - Güneş Topla')
      try {
        await expect.poll(async () => (await fetch(`http://127.0.0.1:8000/${id}/canli`, { method: 'HEAD' })).status, { timeout: 20_000 }).toBe(200)
        if (way === 'hls') {
          await expect.poll(async () => (await fetch(`http://127.0.0.1:8000/${id}/canli/hls.m3u8`)).status, { timeout: 25_000, intervals: [1000] }).toBe(200)
          await page.route(/canli\?t=/, (r) => r.abort()) // the player then changes to HLS
        }
        await page.waitForTimeout(5000) // the server has its start buffer then
        await page.addInitScript(() => {
          const A = window.Audio
          window.Audio = function () {
            const a = new A()
            a.addEventListener('waiting', () => a.currentTime > 0 && ((window as any).pauses ??= []).push(a.currentTime))
            return ((window as any).lastAudio = a)
          } as any
        })
        await page.goto(`http://127.0.0.1:8000/${id}/player`)
        await expect(page.locator('#title')).toHaveText('Zülfü Livaneli - Güneş Topla', { timeout: 15_000 })
        await page.getByRole('button', { name: 'Oynat' }).click()
        const state = () => page.evaluate(() => ({ t: (window as any).lastAudio?.currentTime ?? 0, start: (window as any).lastAudio?.buffered.length ? (window as any).lastAudio.buffered.start(0) : 0 }))
        await expect.poll(async () => (await state()).t, { timeout: 30_000 }).toBeGreaterThan(0)
        const a = (await state()).t
        await page.waitForTimeout(15_000) // for HLS this passes at least two segment borders
        const played = (await state()).t - a
        expect(played).toBeGreaterThan(14)
        expect(played).toBeLessThan(16.5)
        expect(await page.evaluate(() => (window as any).pauses ?? []), 'the sound stopped at these seconds').toEqual([])
        await expect(page.locator('#player')).toHaveAttribute('data-way', way)
        await page.setViewportSize({ width: 360, height: 150 })
        await page.screenshot({ path: `${shots}/player-${codec}-${way}.png` })
      } finally {
        stop()
      }
    })
  }
}

test('a slow connection gets the extra quality and survives its removal', async ({ page }) => {
  const id = 'p-extra'
  const stop = encoder(`/${id}/canli`, await addStation(page, id), 'aac')
  const quotas = { max_listeners: 0, max_mounts: 2, max_bitrate_kbps: 320, monthly_traffic_gb: 0 }
  const extra = async (renditions: number[]) => {
    const r = await page.request.put(`/api/v1/stations/${id}/admin`, { headers: { 'X-Requested-With': 'rsbs' }, data: { quotas, renditions } })
    expect(r.status()).toBe(204)
  }
  try {
    await extra([48])
    const master = () => fetch(`http://127.0.0.1:8000/${id}/canli/hls.m3u8`).then((r) => r.text())
    await expect.poll(master, { timeout: 40_000, intervals: [1000] }).toContain('/hls/48/media.m3u8')
    await page.route(/canli\?t=/, (r) => r.abort())
    const wanted: string[] = []
    page.on('request', (r) => /\/hls\/.*\.aac/.test(r.url()) && wanted.push(new URL(r.url()).pathname))
    await page.addInitScript(() => {
      const A = window.Audio
      window.Audio = function () {
        return ((window as any).lastAudio = new A())
      } as any
    })
    await page.goto(`http://127.0.0.1:8000/${id}/player`)
    await page.getByRole('button', { name: 'Oynat' }).click()
    const at = () => page.evaluate(() => (window as any).lastAudio?.currentTime ?? 0)
    await expect.poll(at, { timeout: 30_000 }).toBeGreaterThan(0)
    const cdp = await page.context().newCDPSession(page)
    await cdp.send('Network.enable')
    // 96 kbit/s: too slow for the main quality with 128 kbit/s
    await cdp.send('Network.emulateNetworkConditions', { offline: false, latency: 50, downloadThroughput: 12_000, uploadThroughput: 12_000 })
    await expect.poll(() => wanted.at(-1), { timeout: 60_000 }).toContain('/hls/48/')
    const low = await at()
    await page.waitForTimeout(15_000)
    expect((await at()) - low, 'plays without a gap at the low quality').toBeGreaterThan(14)
    await cdp.send('Network.emulateNetworkConditions', { offline: false, latency: 0, downloadThroughput: -1, uploadThroughput: -1 })
    await extra([])
    const removed = await at()
    await page.waitForTimeout(15_000)
    expect((await at()) - removed, 'plays without a gap after the quality was removed').toBeGreaterThan(14)
  } finally {
    stop()
  }
})
