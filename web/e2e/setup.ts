import { expect, test } from '@playwright/test'
import { admin, fits, shots, watch } from './helpers'

test('first start', async ({ page }) => {
  const problems = watch(page, [/401/, /403/])
  await page.goto('/')
  await expect(page.getByRole('heading', { name: 'Sunucunu kur' })).toBeVisible()
  await page.getByLabel('Kurulum kodu').fill('yanlis')
  await page.getByLabel('E-posta adresi').fill(admin.email)
  await page.getByLabel('Şifre').fill(admin.password)
  await page.getByText('Türkiye’de yer sağlayıcı').click()
  await page.getByRole('button', { name: 'Yönetici hesabını oluştur' }).click()
  await expect(page.getByRole('alert')).toContainText('Kurulum kodu yanlış')
  await fits(page)
  await page.screenshot({ path: `${shots}/01-kurulum.png` })
  await page.getByLabel('Kurulum kodu').fill(process.env.SETUP_CODE!)
  await page.getByRole('button', { name: 'Yönetici hesabını oluştur' }).click()
  await expect(page.getByRole('heading', { name: 'İstasyonlar' })).toBeVisible()
  await page.context().storageState({ path: '/tmp/admin.json' })
  expect(problems).toEqual([])
})
