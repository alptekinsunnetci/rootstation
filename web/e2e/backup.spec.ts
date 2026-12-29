import { expect, test } from '@playwright/test'
import { statSync } from 'node:fs'
import { admin, fits, shots, watch } from './helpers'

// With STORAGE=http://127.0.0.1:7070 the copies go to an S3 storage there: bucket "yedek", keys "anahtar" and "gizli-anahtar".
test('backups from the panel', async ({ page }) => {
  const problems = watch(page, [/403/])
  await page.goto('/backups')
  await expect(page.getByText('Henüz yedek alınmıyor.')).toBeVisible()
  await expect(page.getByRole('button', { name: 'Şimdi yedekle' })).toBeDisabled()
  await page.getByRole('button', { name: 'Parola üret' }).click()
  await expect(page.getByLabel('Yedek parolası')).toHaveValue(/^(\w{5}-){4}\w{5}$/)
  await page.getByLabel('Yedek parolası').fill('kurtarma parolasi 2026')
  if (process.env.STORAGE) {
    await page.getByText('Her yedeği bir depoya gönder').click()
    await page.getByLabel('Adres', { exact: true }).fill(process.env.STORAGE)
    await page.getByLabel('Bucket').fill('yedek')
    await page.getByLabel('Klasör').fill('radyo')
    await page.getByLabel('Erişim anahtarı').fill('anahtar')
    await page.getByLabel('Gizli anahtar').fill('gizli-anahtar')
  }
  await fits(page)
  await page.getByRole('button', { name: 'Kaydet' }).click()
  const d = page.getByRole('dialog')
  await expect(d).toContainText('bu sunucunun dışında')
  await d.getByLabel('Şifren').fill('yanlis-sifre')
  await d.getByRole('button', { name: 'Kaydet' }).click()
  await expect(d.getByRole('alert')).toBeVisible()
  await d.getByLabel('Şifren').fill(admin.password)
  await d.getByRole('button', { name: 'Kaydet' }).click()
  await expect(d).toBeHidden()
  await expect(page.getByLabel('Yedek parolası')).not.toHaveValue(/kurtarma/)

  await page.getByRole('button', { name: 'Şimdi yedekle' }).click()
  await expect(page.getByText('Tamam', { exact: true })).toBeVisible({ timeout: 50_000 })
  if (process.env.STORAGE) await expect(page.getByRole('cell', { name: /Bu sunucuda, Depoda/ })).toBeVisible()
  await page.getByText('Otomatik yedek al').click()
  await page.getByRole('button', { name: 'Kaydet' }).click()
  await d.getByLabel('Şifren').fill(admin.password)
  await d.getByRole('button', { name: 'Kaydet' }).click()
  await expect(page.getByText('Kaydedildi').last()).toBeVisible()
  for (const [w, h] of [[390, 844], [1280, 800]] as const) {
    await page.setViewportSize({ width: w, height: h })
    await fits(page)
    await page.screenshot({ path: `${shots}/yedekler-${w}.png`, fullPage: true })
  }
  await page.getByRole('button', { name: 'İndir', exact: true }).last().click()
  await d.getByLabel('Şifren').fill(admin.password)
  const file = page.waitForEvent('download')
  await d.getByRole('button', { name: 'İndir' }).click()
  const f = await file
  expect(f.suggestedFilename()).toMatch(/^rootstation-\d{8}-\d{6}\.tar\.gz\.age$/)
  await f.saveAs(`${shots}/yedek.tar.gz.age`)
  expect(statSync(`${shots}/yedek.tar.gz.age`).size).toBeGreaterThan(10_000)
  expect(problems).toEqual([])
})
