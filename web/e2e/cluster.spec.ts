import { expect, test, type Page } from '@playwright/test'
import { existsSync, writeFileSync } from 'node:fs'
import { addStation, addVideo, camera, encoder, fits, shots, watch } from './helpers'

// Run by scripts/test-cluster.sh, which starts two edge servers and stops
// and starts them when this test asks for it.
const edges: { id: string; url: string; code: string }[] = JSON.parse(process.env.EDGES ?? '[]')
test.skip(!edges.length, 'needs scripts/test-cluster.sh')

async function docker(action: 'kill' | 'start' | 'pause', edge: string) {
  const f = `${shots}/cluster-${action}-${edge}`
  writeFileSync(f, '')
  await expect.poll(() => existsSync(f), { timeout: 15_000, intervals: [50] }).toBe(false)
}

/** listen opens the player and measures the longest time without progress. */
async function listen(page: Page, id: string, way: 'icecast' | 'hls') {
  if (way === 'hls') await page.route(/canli\?t=/, (r) => r.abort())
  let server = ''
  page.on('response', (r) => {
    const u = new URL(r.url())
    if (r.status() < 300 && /\/hls\/.*\.(mp3|aac)$|\/canli$/.test(u.pathname)) server = u.origin
  })
  await page.addInitScript(() => {
    const A = window.Audio
    const w = window as any
    w.gap = { longest: 0, since: 0, played: 0 }
    window.Audio = function () {
      return (w.lastAudio = new A())
    } as any
    let last = -1
    setInterval(() => {
      const t = w.lastAudio?.currentTime ?? 0
      const now = performance.now()
      if (t !== last && t > 0) {
        if (last > 0 && t > last) w.gap.played += t - last
        w.gap.since = now
      } else if (w.gap.since) w.gap.longest = Math.max(w.gap.longest, now - w.gap.since)
      last = t
    }, 100)
  })
  await page.goto(`http://127.0.0.1:8000/${id}/player`)
  await page.getByRole('button', { name: 'Oynat' }).click()
  const gap = () => page.evaluate(() => ({ ...(window as any).gap }) as { longest: number; since: number; played: number })
  await expect.poll(async () => (await gap()).played, { timeout: 30_000 }).toBeGreaterThan(3)
  await expect(page.locator('#player')).toHaveAttribute('data-way', way)
  await page.evaluate(() => ((window as any).gap.longest = 0))
  return { way, page, gap, server: () => server, reset: () => page.evaluate(() => ((window as any).gap.longest = 0)) }
}

/** view opens the page of a video station and measures the longest time without progress. */
async function view(page: Page, id: string) {
  let server = ''
  page.on('response', (r) => {
    const u = new URL(r.url())
    if (r.status() < 300 && /\/hls\/.*\.m4s$/.test(u.pathname)) server = u.origin
  })
  await page.goto(`http://127.0.0.1:8000/${id}`)
  await page.evaluate(() => {
    const w = window as any
    w.gap = { longest: 0, since: performance.now(), played: 0, stops: [] }
    let last = 0
    setInterval(() => {
      const t = document.querySelector('video')!.currentTime
      const now = performance.now()
      if (t !== last && t > 0) {
        if (t > last && last > 0) w.gap.played += Math.min(t - last, 1)
        w.gap.longest = Math.max(w.gap.longest, now - w.gap.since)
        if (now - w.gap.since > 500) w.gap.stops.push(`${((now - w.gap.since) / 1000).toFixed(1)} s until ${new Date().toISOString().slice(14, 21)}`)
        w.gap.since = now
      }
      last = t
    }, 100)
  })
  const gap = () => page.evaluate(() => ({ ...(window as any).gap }) as { longest: number; since: number; played: number; stops: string[] })
  await expect.poll(async () => (await gap()).played, { timeout: 30_000 }).toBeGreaterThan(3)
  const reset = () => page.evaluate(() => Object.assign((window as any).gap, { longest: 0, stops: [] }))
  await reset()
  return { way: 'video', page, gap, server: () => server, reset }
}

test('listeners move to another server when one fails', async ({ page, context }) => {
  test.setTimeout(240_000)
  const problems = watch(page)
  const id = 'p-cluster'
  const password = await addStation(page, id)
  await page.goto('/servers')
  const row = (text: string) => page.getByRole('row').filter({ hasText: text })
  await row('Ana sunucu').getByRole('button', { name: 'Düzenle' }).click()
  await page.getByLabel('Diğer sunucuların kullanacağı adres').fill(process.env.MAIN_ADDRESS!)
  await page.getByRole('button', { name: 'Kaydet' }).click()
  await expect(page.getByRole('dialog')).toHaveCount(0)
  for (const e of edges) {
    await page.getByRole('button', { name: 'Sunucu ekle' }).click()
    await page.getByLabel('Katılma kodu').fill(e.code)
    await page.getByLabel('Ad', { exact: true }).fill(`Kenar ${e.id}`)
    await page.getByLabel('Dışarıya açık adres').fill(e.url)
    if (e === edges[0]) await page.screenshot({ path: `${shots}/cluster-add.png` })
    await page.getByRole('button', { name: 'Kaydet' }).click()
    await expect(row(e.url)).toContainText('Çalışıyor', { timeout: 20_000 })
  }
  await page.screenshot({ path: `${shots}/cluster-servers.png` })
  await page.setViewportSize({ width: 390, height: 844 })
  await fits(page)
  await page.setViewportSize({ width: 1280, height: 800 })

  const stop = encoder(`/${id}/canli`, password, 'mp3')
  const cam = camera(await addVideo(page, 'v-cluster'))
  const report: string[] = []
  try {
    await expect.poll(async () => (await fetch(`http://127.0.0.1:8000/${id}/canli/hls.m3u8`)).status, { timeout: 40_000, intervals: [1000] }).toBe(200)
    await expect.poll(async () => (await (await fetch(`http://127.0.0.1:8000/${id}/canli/hls.m3u8`)).text()).match(/http:/g)?.length ?? 0, { timeout: 20_000 }).toBeGreaterThan(1)
    const all: { way: string; page: Page; gap: () => Promise<{ longest: number; since: number; stops?: string[] }>; server: () => string; reset: () => Promise<unknown> }[] = await Promise.all([0, 1, 2, 3].map(async (i) => listen(await context.newPage(), id, i % 2 ? 'hls' : 'icecast')))
    // The edges learn about the new station within seconds.
    await expect.poll(async () => (await fetch('http://127.0.0.1:8000/v-cluster/live.m3u8')).url, { timeout: 40_000 }).toMatch(/^http:\/\/172\./)
    all.push(await view(await context.newPage(), 'v-cluster'), await view(await context.newPage(), 'v-cluster'))
    for (const l of all) expect(edges.map((e) => e.url)).toContain(l.server())
    await expect(page.getByText(/^\+ \d izleyici$/).first()).toBeVisible({ timeout: 15_000 })
    await page.screenshot({ path: `${shots}/cluster-video.png` })

    const first = edges.find((e) => e.url === all[0]!.server())!
    const second = edges.find((e) => e !== first)!
    const moved = async (name: string, targets: string[], from: string) => {
      const affected = all.filter((l) => l.server() === from)
      for (const l of all) await expect.poll(() => targets.includes(l.server()), { message: `${name}: ${l.way} moves`, timeout: 60_000 }).toBe(true)
      await page.waitForTimeout(10_000) // what was buffered from the old server has been played by now
      for (const l of all) {
        const g = await l.gap()
        if (g.stops?.length) report.push(`  stops: ${g.stops.join(', ')}; it is ${new Date().toISOString().slice(14, 21)}`)
        report.push(`${name}: ${l.way} ${affected.includes(l) ? 'was on it' : 'was elsewhere'}, longest silence ${(g.longest / 1000).toFixed(1)} s, now on ${l.server()}`)
        expect(await l.page.evaluate(() => performance.now() - (window as any).gap.since), `${name}: ${l.way} plays`).toBeLessThan(l.way === 'video' ? 2500 : 1000) // six pages on one computer
        await l.reset()
      }
    }
    await docker('kill', first.id)
    await moved('first edge crashed', [second.url], first.url)
    await expect(row(first.url)).toContainText('Ulaşılamıyor', { timeout: 40_000 })
    await expect(row(second.url)).toContainText('Çalışıyor')
    await page.screenshot({ path: `${shots}/cluster-failed.png` })

    await docker('start', first.id)
    await expect(row(first.url)).toContainText('Çalışıyor', { timeout: 40_000 })
    await expect
      .poll(async () => (await fetch(`http://127.0.0.1:8000/${id}/canli`, { method: 'GET', redirect: 'manual' })).headers.get('location') ?? '', { timeout: 20_000 })
      .toContain(first.url)
    report.push('first edge started again: new listeners are sent to it')

    // A server that hangs keeps its connections open but sends nothing.
    await docker('pause', second.id)
    await moved('second edge hangs', [first.url], second.url)

    await docker('kill', first.id)
    await moved('no edge left', ['http://127.0.0.1:8000'], first.url)
  } finally {
    stop()
    cam.stop()
    console.log(report.join('\n'))
  }
  expect(problems).toEqual([])
})
