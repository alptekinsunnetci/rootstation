import { expect, test, type Route } from '@playwright/test'
import { execFileSync } from 'node:child_process'
import { addStation, admin, encoder, fits, shots, totp, watch } from './helpers'

test('a station from its creation to the backup file', async ({ page }) => {
  const problems = watch(page, [/player|canli|frame|autoplay/i])
  await page.goto('/')
  await page.getByRole('button', { name: 'İstasyon ekle' }).first().click()
  await page.getByLabel('Ad', { exact: true }).fill('Radyo Şebnem')
  await page.getByLabel('Kısa ad').fill('sebnem')
  await page.getByRole('dialog').getByRole('button', { name: 'İstasyon ekle' }).click()
  await expect(page.getByText('Yayın programının şifresi bu')).toBeVisible()
  const password = (await page.getByRole('dialog').locator('code').textContent())!
  await page.getByRole('button', { name: 'İstasyonu aç' }).click()
  await expect(page.getByRole('heading', { name: 'Radyo Şebnem' })).toBeVisible()
  await expect(page.getByText('/sebnem/canli', { exact: true })).toBeVisible()
  await expect(page.getByText('/sebnem', { exact: true })).toBeVisible()
  await expect(page.locator('main .lamp')).toHaveText('Yayın yok')

  const stop = encoder('/sebnem/canli', password, 'mp3')
  try {
    await expect(page.locator('main .lamp')).toHaveText('Yayında', { timeout: 20_000 })
    await expect(page.getByText('Barış Manço - Dağlar Dağlar').first()).toBeVisible({ timeout: 15_000 })
    await fits(page)
    await page.screenshot({ path: `${shots}/02-baglanti.png`, fullPage: true })

    await page.getByRole('link', { name: 'Yayın noktaları ve yedek' }).click()
    execFileSync('ffmpeg', ['-y', '-loglevel', 'error', '-f', 'lavfi', '-i', 'sine=frequency=880:duration=12', '/tmp/yedek.wav'])
    await page.locator('input[type=file]').setInputFiles('/tmp/yedek.wav')
    await expect(page.getByText('Hazır: MP3 128 kbps')).toBeVisible({ timeout: 25_000 })
    await fits(page)
    await page.screenshot({ path: `${shots}/03-yayin-noktalari.png`, fullPage: true })
  } finally {
    stop()
  }
  await expect(page.locator('main .lamp').first()).toHaveText('Yedek dosya', { timeout: 20_000 })
  expect(problems).toEqual([])
})

const pages = ['/', '/report', '/users', '/security', '/law5651', '/settings', '/servers', '/backups', '/system', '/audit', '/about', '/account', '/account/password', '/account/two-factor', '/account/api-keys']

test('every page opens without errors and fits', async ({ page }) => {
  const problems = watch(page)
  for (const [w, h] of [[1280, 800], [390, 844]] as const) {
    await page.setViewportSize({ width: w, height: h })
    for (const p of pages) {
      await page.goto(p)
      await expect(page.locator('main h1')).toBeVisible()
      await page.waitForLoadState('networkidle')
      await expect(page.locator('main [role=alert]')).toHaveCount(0)
      await fits(page)
      await page.screenshot({ path: `${shots}/${w}${p.replaceAll('/', '-')}.png`, fullPage: true })
    }
  }
  expect(problems).toEqual([])
})

test('the licences are served', async ({ page }) => {
  await page.goto('/about')
  for (const [name, text] of [['Lisans metni', 'rootStation Community License'], ['Lisans metinleriyle tam liste', 'Fluent UI System Icons']] as const) {
    const r = await page.request.get((await page.getByRole('link', { name }).getAttribute('href'))!)
    expect(r.status()).toBe(200)
    expect(await r.text()).toContain(text)
  }
})

test('statistics arrive and match', async ({ page }) => {
  test.setTimeout(150_000)
  const problems = watch(page)
  const password = await addStation(page, 'sayim')
  const stop = encoder('/sayim/canli', password, 'mp3')
  try {
    const url = 'http://127.0.0.1:8000/sayim/canli'
    await expect.poll(async () => (await fetch(url, { method: 'HEAD' })).status, { timeout: 20_000 }).toBe(200)
    for (let i = 0; i < 12; i++) { // groups below 10 are not named
      const c = new AbortController()
      const r = await fetch(url, { signal: c.signal, headers: { 'User-Agent': 'VLC/3.0.21' } })
      await r.body!.getReader().read()
      c.abort()
    }
    await page.goto('/stations/sayim/listeners')
    await expect(page.getByText('Şu an kimse dinlemiyor.')).toBeVisible({ timeout: 25_000 })
    await expect
      .poll(async () => (await (await page.request.get('/api/v1/stations/sayim/report')).json()).total.sessions, { timeout: 40_000 })
      .toBe(12)
    await page.goto('/stations/sayim/statistics')
    await expect(page.getByRole('cell', { name: 'VLC' })).toBeVisible()
    await expect(page.locator('dl.figures div').first()).toContainText('12')
    // The listener curve gets its first point at the next full minute.
    await expect
      .poll(async () => (await (await page.request.get('/api/v1/stations/sayim/timeline?hours=6')).json()).points.length, { timeout: 75_000, intervals: [2000] })
      .toBeGreaterThan(0)
    await page.reload()
    await expect(page.locator('.chart svg')).toBeVisible()
    await page.locator('.chart').hover()
    await expect(page.locator('.tip')).toBeVisible()
    await fits(page)
    await page.screenshot({ path: `${shots}/04-istatistik.png`, fullPage: true })
    for (const f of ['PDF', 'CSV']) {
      const d = page.waitForEvent('download')
      await page.getByRole('button', { name: f }).click()
      expect((await d).suggestedFilename()).toContain('.' + f.toLowerCase())
    }
  } finally {
    stop()
  }
  expect(problems).toEqual([])
})

test('an owner sees only the own station', async ({ page, browser }) => {
  await addStation(page, 'benim')
  await page.goto('/users')
  await page.getByRole('button', { name: 'Kullanıcı ekle' }).click()
  const d = page.getByRole('dialog')
  await d.getByLabel('E-posta adresi').fill('sahip@example.com')
  await d.getByLabel('Şifre').fill('baska-bir-sifre')
  await d.getByLabel('benim', { exact: true }).check()
  await d.getByRole('button', { name: 'Kaydet' }).click()
  await expect(page.getByText('sahip@example.com')).toBeVisible()

  const ctx = await browser.newContext({ storageState: undefined, locale: 'en-US' })
  const own = await ctx.newPage()
  await own.goto(process.env.PANEL_URL ?? 'http://127.0.0.1:8080/')
  await own.getByLabel('E-mail address').fill('sahip@example.com')
  await own.getByLabel('Password').fill('baska-bir-sifre')
  await own.getByRole('button', { name: 'Sign in' }).click()
  await expect(own.getByRole('heading', { name: 'Stations', exact: true })).toBeVisible()
  await expect(own.locator('.strip')).toHaveCount(1)
  await expect(own.getByRole('link', { name: 'Users' })).toHaveCount(0)
  await own.goto('http://127.0.0.1:8080/users')
  await expect(own.getByRole('heading', { name: 'Stations', exact: true })).toBeVisible()
  await own.goto('http://127.0.0.1:8080/stations/benim/settings')
  await expect(own.getByText('Limits (administrator)')).toHaveCount(0)
  await own.screenshot({ path: `${shots}/05-sahip-en.png`, fullPage: true })
  await ctx.close()
})

test('two-factor sign-in and the 5651 package', async ({ page, browser }) => {
  const problems = watch(page)
  await page.goto('/account')
  await page.getByRole('navigation', { name: 'Hesabım' }).getByRole('link', { name: 'İki aşamalı giriş' }).click()
  await page.getByRole('button', { name: 'Aç', exact: true }).click()
  const secret = (await page.locator('form code').first().textContent())!
  await page.getByLabel('Uygulamanın gösterdiği kodu gir').fill(totp(secret, -1))
  await page.getByRole('button', { name: 'Aç', exact: true }).click()
  await expect(page.locator('pre')).toHaveText(/^(\w{5}-\w{5}\s*){8}$/)

  await page.goto('/law5651')
  await expect(page.getByText('Zaman damgası hizmeti tanımlı değil')).toBeVisible()
  const local = (ms: number) => new Date(Date.now() + ms + 3 * 3600e3).toISOString().slice(0, 16)
  const form = page.locator('form', { hasText: 'Resmi talebi yanıtla' })
  await form.getByLabel('Başlangıç').fill(local(-3600e3))
  await form.getByLabel('Bitiş').fill(local(3600e3))
  await form.getByLabel('Adres veya aralık').fill('127.0.0.1')
  await form.getByLabel('Gerekçe').fill('Deneme talebi 2026/1')
  await form.getByLabel('Doğrulama uygulamandaki kod').fill(totp(secret))
  const d = page.waitForEvent('download')
  await form.getByRole('button', { name: 'Paketi oluştur' }).click()
  await (await d).saveAs(`${shots}/5651.zip`)
  await page.getByRole('button', { name: 'Tüm dosyaları denetle' }).click()
  await expect(page.locator('section .note')).toBeVisible()
  await page.screenshot({ path: `${shots}/06-5651.png`, fullPage: true })
  expect(problems).toEqual([])

  const ctx = await browser.newContext({ storageState: undefined, locale: 'tr-TR' })
  const p = await ctx.newPage()
  await p.goto('http://127.0.0.1:8080/')
  await p.getByLabel('E-posta adresi').fill(admin.email)
  await p.getByLabel('Şifre').fill(admin.password)
  await p.getByRole('button', { name: 'Giriş yap' }).click()
  await p.getByLabel('Doğrulama uygulamandaki kod').fill(totp(secret, 1))
  await p.getByRole('button', { name: 'Giriş yap' }).click()
  await expect(p.getByRole('heading', { name: 'İstasyonlar' })).toBeVisible()
  await ctx.close()
})

test('a user has to set up the second factor that the administrator requires', async ({ page, browser }) => {
  const r = await page.request.post('/api/v1/users', { headers: { 'X-Requested-With': 'rsbs' }, data: { email: 'zorunlu@example.com', role: 'owner', password: 'baska-bir-sifre', stations: [] } })
  expect(r.status()).toBe(201)
  await page.goto('/users')
  await expect(page.getByLabel('Kimler kullanmak zorunda?')).toHaveValue('')
  await fits(page)
  await page.screenshot({ path: `${shots}/kullanicilar.png`, fullPage: true })

  const ctx = await browser.newContext({ storageState: undefined, locale: 'tr-TR', viewport: { width: 390, height: 844 } })
  const own = await ctx.newPage()
  const problems = watch(own, [/401/])
  // The other tests share this server, so only this browser is told that it is required.
  const required = async (route: Route) => {
    const res = await route.fetch()
    await route.fulfill({ response: res, json: { ...(await res.json()), totp_required: true } })
  }
  await own.route('**/api/v1/login', required)
  await own.route('**/api/v1/me', required)
  const url = (process.env.PANEL_URL ?? 'http://127.0.0.1:8080').replace(/\/$/, '')
  await own.goto(url + '/about')
  await own.getByLabel('E-posta adresi').fill('zorunlu@example.com')
  await own.getByLabel('Şifre').fill('baska-bir-sifre')
  await own.getByRole('button', { name: 'Giriş yap' }).click()
  await expect(own.getByText('Bu sunucunun yöneticisi girişte ikinci bir adım istiyor')).toBeVisible()
  await own.goto(url + '/account')
  await expect(own).toHaveURL(/two-factor/)
  await own.getByRole('button', { name: 'Aç', exact: true }).click()
  const secret = (await own.locator('form code').first().textContent())!
  await expect(own.getByRole('link', { name: 'Uygulama bu cihazda: aç' })).toHaveAttribute('href', /^otpauth:\/\/totp\//)
  await fits(own)
  await own.screenshot({ path: `${shots}/iki-asama-kur.png`, fullPage: true })
  await own.getByLabel('Uygulamanın gösterdiği kodu gir').fill(totp(secret, -1))
  await own.getByRole('button', { name: 'Aç', exact: true }).click()
  await expect(own.locator('pre')).toHaveText(/^(\w{5}-\w{5}\s*){8}$/)
  const file = own.waitForEvent('download')
  await own.getByRole('button', { name: 'Dosya olarak kaydet' }).click()
  expect((await file).suggestedFilename()).toBe('recovery-codes.txt')
  await fits(own)
  await own.screenshot({ path: `${shots}/iki-asama-kodlar.png`, fullPage: true })
  await own.getByRole('button', { name: 'Kodları sakladım, devam et' }).click()
  await expect(own).toHaveURL(/account$/)
  await own.getByRole('navigation', { name: 'Hesabım' }).getByRole('link', { name: 'İki aşamalı giriş' }).click()
  await expect(own.getByText('Yönetici zorunlu tuttuğu için kapatamazsın.')).toBeVisible()
  await expect(own.getByRole('button', { name: 'Kapat', exact: true })).toHaveCount(0)
  await own.locator('section', { hasText: 'İki aşamalı giriş' }).getByLabel('Şifren').fill('baska-bir-sifre')
  await own.getByRole('button', { name: 'Yeni kurtarma kodları' }).click()
  await expect(own.locator('pre')).toHaveText(/^(\w{5}-\w{5}\s*){8}$/)
  await own.setViewportSize({ width: 1280, height: 800 })
  await own.reload()
  await own.getByRole('button', { name: 'Hesap menüsü' }).click()
  await own.screenshot({ path: `${shots}/iki-asama-hesap.png` })
  expect(problems).toEqual([])
  await ctx.close()
})

test('an API key and a new password on the account page', async ({ page, browser }) => {
  const r = await page.request.post('/api/v1/users', { headers: { 'X-Requested-With': 'rsbs' }, data: { email: 'hesap@example.com', role: 'owner', password: 'baska-bir-sifre', stations: [] } })
  expect(r.status()).toBe(201)
  const ctx = await browser.newContext({ storageState: undefined, locale: 'tr-TR' })
  const own = await ctx.newPage()
  const problems = watch(own, [/401/])
  const url = (process.env.PANEL_URL ?? 'http://127.0.0.1:8080').replace(/\/$/, '')
  await own.goto(url + '/account/api-keys')
  await own.getByLabel('E-posta adresi').fill('hesap@example.com')
  await own.getByLabel('Şifre').fill('baska-bir-sifre')
  await own.getByRole('button', { name: 'Giriş yap' }).click()
  await expect(own.getByText('API anahtarın yok.')).toBeVisible()
  await own.getByLabel('Ad', { exact: true }).fill('Stüdyo ekranı')
  await own.getByRole('button', { name: 'API anahtarı oluştur' }).click()
  await expect(own.getByText('Anahtarı şimdi kopyala')).toBeVisible()
  await expect(own.getByRole('cell', { name: 'Stüdyo ekranı' })).toBeVisible()
  await fits(own)
  await own.screenshot({ path: `${shots}/hesap-anahtar.png`, fullPage: true })

  const menu = own.getByRole('navigation', { name: 'Hesabım' })
  await menu.getByRole('link', { name: 'Şifre' }).click()
  await own.getByLabel('Şimdiki şifre').fill('baska-bir-sifre')
  await own.getByLabel('Yeni şifre').fill('yepyeni-bir-sifre')
  await own.getByRole('button', { name: 'Şifreyi değiştir' }).click()
  await expect(own.getByText('Şifre değişti.')).toBeVisible()
  await menu.getByRole('link', { name: 'API anahtarları' }).click()
  await expect(own.getByText('API anahtarın yok.')).toBeVisible()

  await menu.getByRole('link', { name: 'Genel' }).click()
  await own.getByRole('combobox', { name: 'Dil' }).selectOption('en')
  await expect(own.getByText('Your administrator can change them.')).toBeVisible()
  expect(problems).toEqual([])
  await ctx.close()
})
