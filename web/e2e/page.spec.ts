import { expect, test } from '@playwright/test'
import { deflateSync, crc32 } from 'node:zlib'
import { addStation, encoder, fits, shots, watch } from './helpers'

/** picture makes a PNG with a colour gradient. */
function picture(size = 256) {
  const chunk = (type: string, data: Buffer) => {
    const b = Buffer.concat([Buffer.from(type), data])
    const n = Buffer.alloc(8)
    n.writeUInt32BE(data.length)
    n.writeUInt32BE(crc32(b), 4)
    return Buffer.concat([n.subarray(0, 4), b, n.subarray(4)])
  }
  const head = Buffer.alloc(13)
  head.writeUInt32BE(size)
  head.writeUInt32BE(size, 4)
  head.set([8, 2], 8)
  const rows = Buffer.alloc(size * (1 + size * 3))
  for (let y = 0; y < size; y++) for (let x = 0; x < size; x++) rows.set([40 + (x * 180) / size, 60, 90 + (y * 160) / size], y * (1 + size * 3) + 1 + x * 3)
  return Buffer.concat([Buffer.from('\x89PNG\r\n\x1a\n', 'latin1'), chunk('IHDR', head), chunk('IDAT', deflateSync(rows)), chunk('IEND', Buffer.alloc(0))])
}

test('a public station page', async ({ page, browser }) => {
  const problems = watch(page)
  const id = 'sayfa'
  const password = await addStation(page, id)
  const url = `http://127.0.0.1:8000/${id}`
  const html = { headers: { Accept: 'text/html' } }
  expect((await fetch(url, html)).status).toBe(404)

  await page.goto(`/stations/${id}/settings`)
  await page.getByLabel('Ad', { exact: true }).fill('Radyo Gökkuşağı')
  await page.getByLabel('Açıklama').fill('Akdeniz’in sesi: gün boyu Türkçe pop ve caz.')
  await page.getByLabel('Tür', { exact: true }).fill('Pop, caz')
  await page.getByLabel('Web sitesi').fill('https://radyo.example.com')
  await page.getByRole('button', { name: 'Kaydet' }).first().click()
  await expect(page.getByText('Kaydedildi')).toBeVisible()
  await page.locator('input[type=file]').setInputFiles({ name: 'logo.png', mimeType: 'image/png', buffer: picture() })
  await expect(page.getByText('Logo kaydedildi')).toBeVisible()

  await page.getByRole('link', { name: 'Herkese açık sayfa' }).click()
  await page.getByText('Sayfayı herkes açabilir').click()
  await expect(page.getByLabel('Şarkıların kapağını göster')).toBeChecked()
  await page.getByLabel('İstasyon hakkında').fill('1998’den beri yayındayız.\n\n<script>alert(1)</script> burada yalnızca metindir.')
  await page.getByRole('button', { name: 'Bağlantı ekle' }).click()
  await page.getByLabel('1. bağlantının adı').fill('Instagram')
  await page.getByLabel('1. bağlantının adresi').fill('https://instagram.com/ornek')
  await page.getByRole('button', { name: 'Kaydet' }).click()
  await expect(page.getByRole('link', { name: 'Sayfayı aç' })).toBeVisible()
  for (const [w, h] of [[1280, 800], [390, 844]] as const) {
    await page.setViewportSize({ width: w, height: h })
    await fits(page)
    await page.screenshot({ path: `${shots}/sayfa-panel-${w}.png`, fullPage: true })
  }
  await page.setViewportSize({ width: 1280, height: 800 })

  await page.goto('/settings')
  await page.getByText('Herkese açık istasyonların listesi').click()
  await page.locator('form', { hasText: 'HTML kodu' }).getByRole('button', { name: 'Kaydet' }).click()
  await expect(page.getByText('Kaydedildi')).toBeVisible()

  let stop = encoder(`/${id}/canli`, password, 'opus', 'Sezen Aksu - Firuze')
  try {
    await expect.poll(async () => (await fetch(`${url}/nowplaying.json`).then((r) => r.json())).title, { timeout: 20_000 }).toBe('Sezen Aksu - Firuze')
    await page.waitForTimeout(2500) // songs are looked at once a second
    stop()
    stop = encoder(`/${id}/canli`, password, 'opus', 'Barış Manço - Gülpembe')
    await expect.poll(async () => (await fetch(`${url}/nowplaying.json`).then((r) => r.json())).title, { timeout: 25_000 }).toBe('Barış Manço - Gülpembe')
    for (const look of ['light', 'dark'] as const) {
      const ctx = await browser.newContext({ storageState: undefined, locale: 'tr-TR', colorScheme: look, viewport: { width: 1280, height: 900 } })
      const p = await ctx.newPage()
      const bad = watch(p)
      // The cover services are not part of this test.
      await p.route('**/nowplaying.json', async (route) => {
        const r = await route.fetch()
        await route.fulfill({ response: r, json: { ...(await r.json()), cover: `/${id}/cover?k=test` } })
      })
      await p.route('**/cover?k=test', (route) => route.fulfill({ contentType: 'image/png', body: picture(64) }))
      await p.goto(url)
      await expect(p.locator('.turn.back .side').nth(1).locator('img')).toHaveAttribute('src', /cover/, { timeout: 8000 }) // the logo and the cover take turns
      await expect(p.locator('.turn:not(.back) .side').first().locator('img')).toHaveAttribute('src', /logo$/, { timeout: 8000 })
      await expect(p.getByRole('heading', { name: 'Radyo Gökkuşağı' })).toBeVisible()
      await expect(p.locator('#title')).toHaveAttribute('data-now', 'Barış Manço - Gülpembe')
      await expect(p.locator('#recent')).toContainText('Firuze')
      await expect(p.locator('.about')).toContainText('<script>alert(1)</script>')
      await p.locator('#toggle').click()
      await expect(p.locator('#toggle')).toHaveAttribute('aria-pressed', 'true')
      await p.waitForTimeout(1500)
      for (const w of [1280, 390]) {
        await p.setViewportSize({ width: w, height: w === 390 ? 844 : 900 })
        await fits(p)
        await p.screenshot({ path: `${shots}/sayfa-${look}-${w}.png`, fullPage: true })
      }
      await p.goto('http://127.0.0.1:8000/stations')
      await expect(p.getByRole('link', { name: /Gökkuşağı/ })).toBeVisible()
      await fits(p)
      await p.screenshot({ path: `${shots}/liste-${look}.png`, fullPage: true })
      expect(bad).toEqual([])
      await ctx.close()
    }
  } finally {
    stop()
  }
  expect(problems).toEqual([])
})
