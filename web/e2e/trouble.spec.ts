import { expect, test } from '@playwright/test'
import { addStation } from './helpers'

// What the interface does when a request fails, comes late or is refused.

test('signing out that fails is not shown as done', async ({ page }) => {
  await page.goto('/')
  await page.route('**/api/v1/logout', (r) => r.abort())
  await page.getByRole('button', { name: 'Hesap menüsü' }).click()
  await page.getByRole('button', { name: 'Çıkış' }).click()
  await expect(page.locator('.toast.bad')).toContainText('Panele ulaşılamıyor')
  await expect(page.getByRole('heading', { name: 'İstasyonlar' })).toBeVisible()
})

test('copying works without HTTPS, also in a dialog', async ({ page }) => {
  await page.addInitScript(() => {
    Object.defineProperty(navigator, 'clipboard', { value: undefined })
    document.addEventListener('copy', () => ((window as any).copied = String(getSelection())))
  })
  await page.goto('/')
  await page.getByRole('button', { name: 'İstasyon ekle' }).first().click()
  await page.getByLabel('Ad', { exact: true }).fill('Kopya')
  await page.getByLabel('Kısa ad').fill('kopya')
  const d = page.getByRole('dialog')
  await d.getByRole('button', { name: 'İstasyon ekle' }).click()
  const password = await d.locator('code').textContent()
  await d.getByRole('button', { name: 'Kopyala' }).click()
  await expect(d.getByText('Kopyalandı')).toBeVisible()
  expect(await page.evaluate(() => (window as any).copied)).toBe(password)
})

test('a late answer does not replace a newer one', async ({ page }) => {
  await addStation(page, 'gec' + test.info().repeatEachIndex)
  const point = (listeners: number, h: number) => ({ at: new Date(Date.now() - h * 3600e3).toISOString(), listeners, peak: listeners })
  await page.route('**/timeline?hours=720', async (r) => {
    await new Promise((ok) => setTimeout(ok, 2000))
    await r.fulfill({ json: { step_seconds: 3600, points: [point(7000, 2), point(7000, 1)] } }).catch(() => {})
  })
  await page.route('**/timeline?hours=6', (r) => r.fulfill({ json: { step_seconds: 3600, points: [point(5, 2), point(5, 1)] } }))
  await page.goto(`/stations/gec${test.info().repeatEachIndex}/statistics`)
  const period = page.getByLabel('Dönem').first()
  await period.selectOption({ label: '30 gün' })
  await period.selectOption({ label: '6 saat' })
  const chart = page.locator('section', { hasText: 'Zaman içinde dinleyici' }).locator('.chart')
  await expect(chart.locator('svg')).toBeVisible()
  await page.waitForTimeout(3000)
  await expect(chart).not.toContainText('7.000')
})

test('a page whose file is gone after an update is loaded anew', async ({ page }) => {
  await page.goto('/')
  let first = true
  await page.route(/\/assets\/Users-.*\.js/, (r) => (first ? ((first = false), r.fulfill({ status: 404 })) : r.continue()))
  await page.getByRole('link', { name: 'Kullanıcılar' }).click()
  await expect(page.getByRole('heading', { name: 'Kullanıcılar' })).toBeVisible()
  expect(first).toBe(false)
})

test('the reason for a retention time stays in its form, and errors are translated', async ({ page }) => {
  await page.goto('/settings')
  const sent: any[] = []
  await page.route('**/api/v1/settings/limits', (r) => (sent.push(r.request().postDataJSON()), r.fulfill({ status: 204 })))
  await page.getByLabel('Değişikliğin gerekçesi').fill('Avukatın önerisi')
  await page.locator('form', { hasText: 'Sınırlar' }).getByRole('button', { name: 'Kaydet' }).click()
  await expect(page.locator('.toast')).toHaveText('Kaydedildi')
  expect(sent[0].reason).toBe('')
  await expect(page.getByLabel('Değişikliğin gerekçesi')).toHaveValue('Avukatın önerisi')
  await page.getByLabel('Yayın alan adı').fill('https://yayin.example.com')
  await page.locator('form', { hasText: 'Yayın alan adı' }).getByRole('button', { name: 'Kaydet' }).click()
  await expect(page.locator('form [role=alert]')).toContainText('bir alan adı değil')
})

test('the player keeps a stream that comes back by itself', async ({ page }) => {
  await addStation(page, 'donus')
  await page.addInitScript(() => {
    const w = window as any
    w.made = []
    w.Audio = class extends EventTarget {
      paused = false
      readyState = 4
      currentTime = 1
      volume = 1
      src = ''
      constructor() {
        super()
        w.made.push(this)
      }
      canPlayType = () => ''
      play = async () => {}
      pause() {}
      load() {}
      removeAttribute() {}
    }
  })
  await page.goto('http://127.0.0.1:8000/donus/player')
  await page.getByRole('button', { name: 'Oynat' }).click()
  await page.route('**/nowplaying.json', async (r) => {
    await new Promise((ok) => setTimeout(ok, 2000))
    await r.fulfill({ json: { playing: true } }).catch(() => {})
  })
  const [audio] = [await page.evaluateHandle(() => (window as any).made[0])]
  await audio.evaluate((a: any) => ((a.readyState = 2), a.dispatchEvent(new Event('waiting'))))
  await page.waitForTimeout(6000) // it asks after 5 s and is answered after 7 s
  await audio.evaluate((a: any) => (a.readyState = 4))
  await page.waitForTimeout(3000)
  expect(await page.evaluate(() => (window as any).made.length)).toBe(1)
  await audio.evaluate((a: any) => ((a.readyState = 2), a.dispatchEvent(new Event('waiting'))))
  await expect.poll(() => page.evaluate(() => (window as any).made.length), { timeout: 15_000 }).toBe(2) // and changes the way if it does not
})
