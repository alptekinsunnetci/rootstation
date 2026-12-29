import { expect, firefox, test, type Page } from '@playwright/test'
import { addVideo, behind, camera, fits, shots, watch } from './helpers'

const base = 'http://127.0.0.1:8000'
const way = (page: Page) => page.locator('#video').getAttribute('data-way')
const at = (page: Page) => page.evaluate(() => document.querySelector('video')!.currentTime)
const offered = (id: string) => expect.poll(async () => (await (await fetch(`${base}/${id}/status.json`)).json()).webrtc, { timeout: 25_000 }).toBe(true)

/** spy keeps the connections of the page, to read their statistics. */
const spy = (page: Page) =>
  page.addInitScript(() => {
    const list = ((window as any).pcs = [] as RTCPeerConnection[])
    const Real = window.RTCPeerConnection
    window.RTCPeerConnection = class extends Real {
      constructor(c?: RTCConfiguration) {
        super(c)
        list.push(this)
      }
    }
  })
const stats = (page: Page) =>
  page.evaluate(async () => {
    const list = (window as any).pcs as RTCPeerConnection[]
    const o: Record<string, any> = { connections: list.length }
    ;(await list.at(-1)!.getStats()).forEach((x) => x.type === 'inbound-rtp' && (o[x.kind] = x))
    return o
  })

test('WebRTC shows the picture within a second', async ({ page }) => {
  test.setTimeout(150_000)
  const problems = watch(page)
  const id = 'v-anlik'
  const key = await addVideo(page, id, true, true)
  let cam = camera(key)
  try {
    await offered(id)
    const viewer = await page.context().newPage()
    const theirs = watch(viewer)
    await spy(viewer)
    const from = Date.now()
    await viewer.goto(`${base}/${id}`)
    await expect.poll(() => at(viewer), { timeout: 15_000, intervals: [100] }).toBeGreaterThan(0)
    console.log(`first picture after ${((Date.now() - from) / 1000).toFixed(1)} s, then ${(await behind(viewer)).toFixed(2)} s behind`)
    expect(await way(viewer)).toBe('webrtc')
    await viewer.waitForTimeout(6000)
    const [a, t] = [await at(viewer), Date.now()]
    await viewer.waitForTimeout(12_000)
    expect((Date.now() - t) / 1000 - (await at(viewer)) + a, 'plays without a gap').toBeLessThan(0.5)
    const delay = await behind(viewer)
    await viewer.locator('#sound').click()
    await viewer.waitForTimeout(1500)
    const s = await stats(viewer)
    console.log(`${id}: ${delay.toFixed(2)} s behind the encoder`, {
      frames: s.video.framesDecoded, dropped: s.video.framesDropped, lost: s.video.packetsLost, freezes: s.video.freezeCount, energy: s.audio.totalAudioEnergy, concealed: s.audio.concealedSamples, of: s.audio.totalSamplesReceived,
      apart: s.video.estimatedPlayoutTimestamp - s.audio.estimatedPlayoutTimestamp,
    })
    expect(delay).toBeLessThan(1)
    expect(s.video.freezeCount).toBe(0)
    expect(s.audio.totalAudioEnergy).toBeGreaterThan(0)
    await viewer.locator('#video').hover()
    await viewer.screenshot({ path: `${shots}/webrtc-izle.png` })

    await page.goto(`/stations/${id}`)
    await expect(page.getByText('WebRTC ile izleyen')).toBeVisible()
    await expect(page.locator('dl div', { hasText: 'WebRTC ile izleyen' }).locator('dd')).toHaveText('1', { timeout: 15_000 })
    await page.screenshot({ path: `${shots}/webrtc-panel.png`, fullPage: true })
    await page.goto(`/stations/${id}/settings`)
    await expect(page.getByLabel(/^WebRTC/)).toBeChecked()
    await page.screenshot({ path: `${shots}/webrtc-ayar.png`, fullPage: true })

    // Pause and go on: live again at once.
    await viewer.locator('#video').hover({ position: { x: 100, y: 100 } })
    await viewer.locator('#play').click()
    await viewer.waitForTimeout(3000)
    await viewer.locator('#video').hover({ position: { x: 120, y: 120 } })
    await viewer.locator('#play').click()
    await viewer.waitForTimeout(1500)
    expect(await behind(viewer)).toBeLessThan(1)

    // The encoder drops out for a moment.
    cam.stop()
    await viewer.waitForTimeout(3000)
    cam = camera(key)
    await viewer.waitForTimeout(8000)
    const again = await at(viewer)
    await viewer.waitForTimeout(3000)
    expect((await at(viewer)) - again, 'the stream is back').toBeGreaterThan(2)
    expect(await way(viewer)).toBe('webrtc')
    expect(await behind(viewer)).toBeLessThan(1)
    expect((await stats(viewer)).connections, 'over the same connection').toBe(1)

    cam.stop()
    await expect(viewer.getByText('Yayın şu anda kapalı')).toBeVisible({ timeout: 40_000 })
    cam = camera(key)
    await offered(id)
    await expect.poll(() => at(viewer), { timeout: 20_000 }).toBeGreaterThan(1)
    expect(await way(viewer)).toBe('webrtc')
    await viewer.close()
    await expect.poll(async () => (await (await page.request.get(`/api/v1/stations/${id}`)).json()).live.webrtc.viewers, { timeout: 10_000 }).toBe(0)
    expect(theirs).toEqual([])
    expect(problems).toEqual([])
  } finally {
    cam.stop()
  }
})

test('HLS takes over where WebRTC does not work', async ({ page }) => {
  test.setTimeout(150_000)
  const id = 'v-geri'
  const key = await addVideo(page, id, true, true)
  let cam = camera(key)
  try {
    await offered(id)
    // UDP does not get through.
    const viewer = await page.context().newPage()
    await viewer.addInitScript(() => {
      const real = RTCPeerConnection.prototype.setRemoteDescription
      RTCPeerConnection.prototype.setRemoteDescription = function (d: any) {
        return real.call(this, { type: d.type, sdp: d.sdp.replace(/ 9000 typ/g, ' 9 typ') })
      } as typeof real
    })
    await viewer.goto(`${base}/${id}`)
    await expect.poll(() => at(viewer), { timeout: 25_000 }).toBeGreaterThan(2)
    expect(await way(viewer)).toBe('hls.js')
    await viewer.close()

    // A browser without H.264 for WebRTC.
    const b = await firefox.launch({ channel: undefined, args: [], firefoxUserPrefs: { 'media.autoplay.default': 0 } })
    const fox = await b.newPage()
    await fox.goto(`${base}/${id}`)
    await expect.poll(() => at(fox), { timeout: 25_000 }).toBeGreaterThan(2)
    console.log('Firefox plays by', await way(fox))
    await b.close()

    // The encoder uses B-frames.
    cam.stop()
    await page.waitForTimeout(1000)
    cam = camera(key, '640x360', 60, '', ['-bf', '2'])
    await page.goto(`/stations/${id}`)
    await expect(page.getByText(/Yayın programı B-frame kullandığı için/)).toBeVisible({ timeout: 25_000 })
    await page.screenshot({ path: `${shots}/webrtc-b-frame.png`, fullPage: true })
    await page.setViewportSize({ width: 390, height: 844 })
    await fits(page)
    const other = await page.context().newPage()
    await other.goto(`${base}/${id}`)
    await expect.poll(() => at(other), { timeout: 25_000 }).toBeGreaterThan(2)
    expect(await way(other)).toBe('hls.js')

    // Somebody who watches by WebRTC goes on when the encoder begins with them.
    cam.stop()
    await other.close()
    await page.waitForTimeout(1000)
    cam = camera(key)
    await offered(id)
    const last = await page.context().newPage()
    await last.goto(`${base}/${id}`)
    await expect.poll(() => at(last), { timeout: 25_000 }).toBeGreaterThan(1)
    expect(await way(last)).toBe('webrtc')
    cam.stop()
    cam = camera(key, '640x360', 60, '', ['-bf', '2'])
    await expect.poll(() => way(last), { timeout: 30_000 }).toBe('hls.js')
    await expect.poll(() => at(last), { timeout: 25_000 }).toBeGreaterThan(2)
  } finally {
    cam.stop()
  }
})

test('a viewer who is sent away stays away, and a double click starts one player', async ({ page }) => {
  const id = 'v-gonder'
  const headers = { 'X-Requested-With': 'rsbs' }
  const cam = camera(await addVideo(page, id, true, true))
  try {
    await offered(id)
    const viewer = await page.context().newPage()
    await viewer.goto(`${base}/${id}`)
    await expect.poll(() => at(viewer), { timeout: 15_000 }).toBeGreaterThan(0)
    expect(await way(viewer)).toBe('webrtc')
    const list = await (await page.request.get(`/api/v1/stations/${id}/listeners`)).json()
    const all = Array.isArray(list) ? list : list.listeners
    expect(all).toHaveLength(1)
    expect((await page.request.delete(`/api/v1/stations/${id}/listeners/${all[0].id}`, { headers })).ok()).toBe(true)
    await expect(viewer.locator('#message')).toHaveText('İstasyon bu bağlantıyı sonlandırdı.', { timeout: 15_000 })
    await viewer.waitForTimeout(6000)
    await expect.poll(async () => (await (await page.request.get(`/api/v1/stations/${id}`)).json()).live.listeners).toBe(0)
    await viewer.close()

    const slow = await page.context().newPage()
    await slow.addInitScript(() => delete (window as any).RTCPeerConnection)
    await slow.route('**/player-assets/hls.js', async (r) => {
      await new Promise((ok) => setTimeout(ok, 7000)) // longer than the player asks for the state
      await r.continue()
    })
    await slow.goto(`${base}/${id}/player?autoplay=0`)
    await slow.locator('#big').dblclick()
    await slow.waitForTimeout(500)
    if (await slow.locator('#big').isVisible()) await slow.locator('#big').click()
    await expect.poll(() => at(slow), { timeout: 30_000 }).toBeGreaterThan(2)
    await expect.poll(async () => (await (await page.request.get(`/api/v1/stations/${id}`)).json()).live.listeners, { timeout: 15_000 }).toBe(1)
  } finally {
    cam.stop()
  }
})
