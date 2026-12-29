import { expect, firefox, test, webkit } from '@playwright/test'
import { spawnSync } from 'node:child_process'
import { addStation, encoder } from './helpers'

// Firefox does not play without a sound device. Chrome gets out of step with this one, so only Firefox sees it.
const sound = '/tmp/sound-' + process.pid
if (process.env.TEST_WORKER_INDEX)
  spawnSync('pulseaudio', ['-n', '--daemonize', '--exit-idle-time=60', '-L', `module-native-protocol-unix socket=${sound} auth-anonymous=1`, '-L', 'module-null-sink'], { env: { ...process.env, PULSE_RUNTIME_PATH: sound + '.d' } })

// The other tests use Chrome. This one plays in Firefox and in WebKit, the engine of Safari.
// Ogg does not play in every Safari; the player then uses the AAC copy by HLS.
for (const browser of [firefox, webkit]) {
  for (const [codec, way] of [['mp3', 'icecast'], ['mp3', 'hls'], ['opus', ''], ['flac', '']] as const) {
    test(`${browser.name()} plays ${codec} ${way && 'by ' + way}`, async ({ page }) => {
      const id = `b-${browser.name()}-${codec}${way && '-' + way}`
      const stop = encoder(`/${id}/canli`, await addStation(page, id), codec)
      const b = await browser.launch({ channel: undefined, args: [], env: { ...process.env, PULSE_SERVER: 'unix:' + sound } as Record<string, string>, firefoxUserPrefs: { 'media.autoplay.default': 0 } })
      try {
        await expect.poll(async () => (await fetch(`http://127.0.0.1:8000/${id}/canli/hls.m3u8`)).status, { timeout: 25_000, intervals: [1000] }).toBe(200)
        const p = await (await b.newContext({ locale: 'en-GB' })).newPage()
        if (way === 'hls') await p.route(/canli\?t=/, (r) => r.abort())
        await p.addInitScript(() => {
          const A = window.Audio
          window.Audio = function () {
            return ((window as any).lastAudio = new A())
          } as any
        })
        await p.goto(`http://127.0.0.1:8000/${id}/player`)
        await p.getByRole('button', { name: 'Play' }).click()
        const at = () => p.evaluate(() => (window as any).lastAudio?.currentTime ?? 0)
        await expect.poll(at, { timeout: 30_000 }).toBeGreaterThan(2) // WebKit sometimes buffers once more in the first second
        const start = await at()
        await p.waitForTimeout(15_000)
        const played = (await at()) - start
        expect(played).toBeGreaterThan(14)
        expect(played).toBeLessThan(16.5)
        if (way) await expect(p.locator('#player')).toHaveAttribute('data-way', way)
        else console.log(browser.name(), codec, await p.locator('#player').getAttribute('data-way'))
      } finally {
        await b.close()
        stop()
      }
    })
  }
}
