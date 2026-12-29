import { expect, test, type Page } from '@playwright/test'
import { addVideo, camera, fits, shots, watch } from './helpers'

const base = 'http://127.0.0.1:8000'

const onAir = (id: string) => expect.poll(async () => (await fetch(`${base}/${id}/live.m3u8`)).status, { timeout: 25_000 }).toBe(200)

/** clock reads the time of the test picture in milliseconds, modulo 65,536. */
const clock = (page: Page) =>
  page.evaluate(() => {
    const v = document.querySelector('video')!
    const c = document.createElement('canvas')
    ;[c.width, c.height] = [320, 20]
    const g = c.getContext('2d', { willReadFrequently: true })!
    g.drawImage(v, 0, 0, (320 * v.videoWidth) / 640, (20 * v.videoHeight) / 360, 0, 0, 320, 20)
    let n = 0
    for (let i = 0; i < 16; i++) if (g.getImageData(i * 20 + 10, 10, 1, 1).data[1]! > 128) n += 2 ** i
    return n
  })

for (const low of [true, false]) {
  test(`video plays with ${low ? 'low' : 'usual'} latency`, async ({ page }) => {
    const id = low ? 'v-hizli' : 'v-normal'
    const problems = watch(page)
    const cam = camera(await addVideo(page, id, low))
    try {
      await onAir(id)
      await page.goto(`${base}/${id}`)
      const v = () => page.evaluate(() => ({ at: document.querySelector('video')!.currentTime, w: document.querySelector('video')!.videoWidth }))
      await expect.poll(async () => (await v()).at, { timeout: 20_000 }).toBeGreaterThan(0)
      expect((await v()).w).toBe(640)
      await page.waitForTimeout(8000) // the player settles
      const [a, from] = [(await v()).at, Date.now()]
      await page.waitForTimeout(12_000)
      const played = (await v()).at - a
      const passed = (Date.now() - from) / 1000
      expect(passed - played, 'plays without a gap').toBeLessThan(1)
      expect(played, 'catches up at 1.1 times the speed at most').toBeLessThan(passed * 1.1 + 0.5)
      // ffmpeg needs a moment to start, so the real delay is a little shorter.
      const delays = []
      for (let i = 0; i < 9; i++) {
        const n = await clock(page)
        delays.push(((((Date.now() - cam.from - n) % 65536) + 65536) % 65536) / 1000)
        await page.waitForTimeout(210)
      }
      const delay = delays.sort((x, y) => x - y)[4]!
      console.log(`${id}: ${delay.toFixed(2)} s behind the encoder`)
      expect(delay).toBeLessThan(low ? 5 : 12)
      await page.screenshot({ path: `${shots}/video-${id}.png` })
      await page.setViewportSize({ width: 390, height: 844 })
      await fits(page)
      await page.screenshot({ path: `${shots}/video-${id}-telefon.png` })
      expect(problems).toEqual([])
    } finally {
      cam.stop()
    }
  })
}

test('add a video station and connect an encoder', async ({ page }) => {
  const problems = watch(page)
  await page.goto('/')
  await page.getByRole('button', { name: 'İstasyon ekle' }).click()
  await page.getByText('Görüntü ve ses, örneğin OBS’ten').click()
  await page.getByLabel('Ad', { exact: true }).fill('Escape TV')
  await page.getByLabel('Kısa ad').fill('v-panel')
  await page.screenshot({ path: `${shots}/video-ekle.png` })
  await page.getByRole('dialog').getByRole('button', { name: 'İstasyon ekle' }).click()
  const key = (await page.getByRole('dialog').locator('code').textContent())!
  expect(key).toMatch(/^v-panel_\w{20}$/)
  await page.getByRole('button', { name: 'İstasyonu aç' }).click()
  await expect(page.getByText('rtmp://127.0.0.1:1935/live')).toBeVisible()
  await expect(page.getByText('Bağlı yayın programı yok.')).toBeVisible()
  await expect(page.getByRole('link', { name: 'Şarkılar' })).toHaveCount(0)
  await page.waitForTimeout(4000) // the configuration arrives
  let cam = camera('v-panel_yanlis')
  await expect(page.getByText('Bir yayın programı yanlış yayın anahtarı kullandı.')).toBeVisible({ timeout: 20_000 })
  cam = camera(key)
  try {
    await expect(page.getByText('640 × 360')).toBeVisible({ timeout: 25_000 })
    await expect(page.locator('.lamp').first()).toHaveText('Yayında')
    await expect(page.locator('dd', { hasText: '2 saniye' })).toBeVisible()
    await page.waitForTimeout(6000)
    await page.screenshot({ path: `${shots}/video-baglanti.png`, fullPage: true })
    await fits(page)
    const other = await page.context().newPage()
    await other.goto(`${base}/v-panel/player`)
    await page.getByRole('link', { name: 'İzleyiciler' }).click()
    await expect(page.locator('tbody tr').first()).toBeVisible({ timeout: 25_000 })
    await page.screenshot({ path: `${shots}/video-izleyiciler.png` })
    await page.getByRole('link', { name: 'Ayarlar' }).last().click()
    await expect(page.getByText('Düşük gecikme')).toBeVisible()
    await page.screenshot({ path: `${shots}/video-ayarlar.png`, fullPage: true })
    await page.goto('/')
    await expect(page.getByText('Şu anda izleyen')).toBeVisible()
    await page.screenshot({ path: `${shots}/video-istasyonlar.png` })
    await page.setViewportSize({ width: 390, height: 844 })
    await page.goto('/stations/v-panel')
    await expect(page.getByText('640 × 360')).toBeVisible()
    await fits(page)
    await page.screenshot({ path: `${shots}/video-baglanti-telefon.png`, fullPage: true })
    expect(problems).toEqual([])
  } finally {
    cam.stop()
  }
})

test('record a broadcast and watch it later', async ({ page }) => {
  const problems = watch(page)
  const id = 'v-kayit'
  const cam = camera(await addVideo(page, id))
  try {
    await onAir(id)
    await page.goto(`/stations/${id}`)
    await page.getByRole('link', { name: 'Kayıtlar' }).click()
    await expect(page.getByText('Henüz kayıt yok.')).toBeVisible()
    await page.getByText('Kayıt açık').click()
    await page.getByRole('button', { name: 'Kaydet' }).click()
    await expect(page.locator('li').getByText('Kaydediliyor')).toBeVisible({ timeout: 25_000 })
    await page.waitForTimeout(16_000)
    await page.getByText('Kayıt açık').click()
    await page.getByRole('button', { name: 'Kaydet' }).click()
    await expect(page.getByRole('button', { name: 'Sil' })).toBeVisible({ timeout: 25_000 })
    await page.screenshot({ path: `${shots}/video-kayitlar.png`, fullPage: true })
    await fits(page)
    await page.getByRole('button', { name: 'İzle' }).click()
    await page.getByLabel('Başlık').fill('Açılış yayını')
    const frame = page.frameLocator('dialog iframe')
    await frame.locator('#big').click()
    await expect.poll(() => frame.locator('video').evaluate((v: HTMLVideoElement) => v.currentTime), { timeout: 15_000 }).toBeGreaterThan(1)
    await page.screenshot({ path: `${shots}/video-kayit-izle.png` })
    await page.getByRole('dialog').getByRole('button', { name: 'Kaydet' }).click()
    await expect(page.getByText('Açılış yayını')).toBeVisible()
    const saved = page.waitForEvent('download')
    await page.getByRole('link', { name: 'İndir' }).click()
    expect((await saved).suggestedFilename()).toMatch(/^v-kayit-\d{8}-\d{6}\.mp4$/)
    await page.locator('li').getByLabel('Herkese açık sayfada').click()
    await expect(page.locator('li').getByLabel('Herkese açık sayfada')).toBeChecked()

    await page.goto(`${base}/${id}`)
    await page.screenshot({ path: `${shots}/video-kayit-sayfa.png`, fullPage: true })
    await page.getByRole('link', { name: 'Açılış yayını' }).click()
    await expect(page.getByRole('heading', { name: 'Açılış yayını' })).toBeVisible()
    await page.locator('#big').click()
    const at = () => page.evaluate(() => document.querySelector('video')!.currentTime)
    await expect.poll(at, { timeout: 15_000 }).toBeGreaterThan(0.5)
    await page.locator('#seek').fill('9')
    await page.locator('#seek').dispatchEvent('change')
    await expect.poll(at, { timeout: 15_000 }).toBeGreaterThan(9)
    await page.screenshot({ path: `${shots}/video-kayit-oynat.png`, fullPage: true })
    await expect.poll(() => page.evaluate(() => document.querySelector('video')!.ended), { timeout: 25_000 }).toBe(true)
    await page.setViewportSize({ width: 390, height: 844 })
    await fits(page)
    await page.screenshot({ path: `${shots}/video-kayit-telefon.png`, fullPage: true })
    expect(problems).toEqual([])
  } finally {
    cam.stop()
  }
})

test('smaller qualities and the backup video', async ({ page }) => {
  test.setTimeout(150_000)
  const problems = watch(page)
  const id = 'v-kalite'
  const key = await addVideo(page, id)
  await page.goto(`/stations/${id}/settings`)
  await page.getByLabel('480p').check()
  await page.getByLabel('360p').check()
  await page.getByRole('button', { name: 'Kaydet' }).last().click()
  await expect(page.getByText('Kaydedildi')).toBeVisible()
  await page.screenshot({ path: `${shots}/video-kalite-ayar.png`, fullPage: true })
  await page.goto(`/stations/${id}`)
  await page.locator('input[type=file]').setInputFiles({ name: 'birazdan.png', mimeType: 'image/png', buffer: await page.screenshot() })
  await expect(page.getByText(/^Hazır, 10 sn/)).toBeVisible({ timeout: 60_000 })
  let cam = camera(key, '1280x720')
  try {
    await expect(page.getByText('480p, 360p')).toBeVisible({ timeout: 40_000 })
    await page.screenshot({ path: `${shots}/video-kalite-panel.png`, fullPage: true })
    const viewer = await page.context().newPage()
    const theirs = watch(viewer)
    await viewer.goto(`${base}/${id}`)
    const width = () => viewer.evaluate(() => document.querySelector('video')!.videoWidth)
    const at = () => viewer.evaluate(() => document.querySelector('video')!.currentTime)
    await expect(viewer.locator('#quality')).toBeVisible({ timeout: 20_000 })
    await viewer.locator('#quality select').selectOption({ label: '360p' })
    await expect.poll(width, { timeout: 20_000 }).toBe(640)
    await viewer.locator('#quality select').selectOption({ label: '720p' })
    await expect.poll(width, { timeout: 20_000 }).toBe(1280)
    await viewer.locator('#video').hover()
    await viewer.screenshot({ path: `${shots}/video-kalite-izle.png` })
    cam.stop()
    await expect(page.getByText('İzleyiciler yedek görüntüyü görüyor.')).toBeVisible({ timeout: 25_000 })
    await viewer.waitForTimeout(6000)
    const before = await at()
    await viewer.waitForTimeout(4000)
    expect((await at()) - before, 'the backup video plays').toBeGreaterThan(3)
    await viewer.screenshot({ path: `${shots}/video-yedek.png` })
    await page.screenshot({ path: `${shots}/video-yedek-panel.png`, fullPage: true })
    cam = camera(key, '1280x720')
    await expect(page.locator('.lamp').first()).toHaveText('Yayında', { timeout: 25_000 })
    await viewer.waitForTimeout(8000)
    const again = await at()
    await viewer.waitForTimeout(3000)
    expect((await at()) - again, 'the stream is back').toBeGreaterThan(2)
    expect(theirs).toEqual([])
    expect(problems).toEqual([])
  } finally {
    cam.stop()
  }
})

test('send by SRT, and on to another platform', async ({ page }) => {
  test.setTimeout(120_000)
  const problems = watch(page)
  const id = 'v-srt'
  await addVideo(page, id)
  const there = await addVideo(page, 'v-platform') // stands for the other platform
  await page.goto(`/stations/${id}`)
  await page.getByRole('button', { name: 'SRT adresi oluştur' }).click()
  const code = page.locator('code', { hasText: 'srt://' })
  await expect(code).toBeVisible()
  const address = (await code.textContent())!
  expect(address).toMatch(/^srt:\/\/127\.0\.0\.1:9000\?streamid=v-srt&passphrase=\w{26}$/)
  await page.screenshot({ path: `${shots}/video-srt.png`, fullPage: true })

  await page.locator('nav').getByRole('link', { name: 'Platformlar' }).click()
  await page.getByRole('button', { name: 'Platform ekle' }).click()
  await page.screenshot({ path: `${shots}/video-platform-ekle.png` })
  await page.locator('dialog select').selectOption({ label: 'Başka bir platform' })
  await page.getByLabel('Ad', { exact: true }).fill('Öteki kanal')
  await page.getByLabel(/^Sunucu adresi/).fill('rtmp://127.0.0.1:1935/live')
  await page.getByLabel(/^Platformun yayın anahtarı/).fill(there + 'x')
  await page.getByRole('button', { name: 'Kaydet' }).click()
  await expect(page.getByText('Yayınla birlikte başlar')).toBeVisible()

  await page.waitForTimeout(2000) // the video service learns the passphrase
  const cam = camera('', '640x360', 60, address)
  try {
    await expect(page.getByText(/Platform yayını kabul etmiyor/)).toBeVisible({ timeout: 30_000 })
    await page.getByRole('button', { name: 'Düzenle' }).click()
    await page.getByLabel(/^Platformun yayın anahtarı/).fill(there)
    await page.getByRole('button', { name: 'Kaydet' }).click()
    await expect(page.getByText(/^Gönderiliyor/)).toBeVisible({ timeout: 40_000 })
    await page.screenshot({ path: `${shots}/video-platformlar.png`, fullPage: true })
    await onAir('v-platform')
    const viewer = await page.context().newPage()
    await viewer.goto(`${base}/v-platform`)
    await expect.poll(() => viewer.evaluate(() => document.querySelector('video')!.currentTime), { timeout: 20_000 }).toBeGreaterThan(1)
    await viewer.close()
    await page.locator('nav').getByRole('link', { name: 'Bağlantı' }).click()
    await expect(page.getByText('SRT · şifreli')).toBeVisible({ timeout: 10_000 })
    await expect(page.getByText(/ms gidiş-dönüş/)).toBeVisible()
    await page.screenshot({ path: `${shots}/video-srt-yayinda.png`, fullPage: true })
    await page.setViewportSize({ width: 390, height: 800 })
    await page.goto(`/stations/${id}/platforms`)
    await expect(page.getByText(/^Gönderiliyor/)).toBeVisible({ timeout: 10_000 })
    await fits(page)
    await page.screenshot({ path: `${shots}/video-platformlar-telefon.png` })
    expect(problems).toEqual([])
  } finally {
    cam.stop()
  }
})
