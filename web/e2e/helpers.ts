import { expect, type Page } from '@playwright/test'
import { spawn } from 'node:child_process'
import { createHmac } from 'node:crypto'

export const admin = { email: 'yonetici@example.com', password: 'dogru-at-pil-zimba' }
export const shots = process.env.SHOTS ?? '/tmp/shots'

const formats = {
  mp3: ['-c:a', 'libmp3lame', '-content_type', 'audio/mpeg', '-f', 'mp3'],
  aac: ['-c:a', 'aac', '-content_type', 'audio/aac', '-f', 'adts'],
  vorbis: ['-c:a', 'libvorbis', '-content_type', 'application/ogg', '-f', 'ogg'],
  opus: ['-c:a', 'libopus', '-ar', '48000', '-content_type', 'audio/ogg', '-f', 'ogg'],
  flac: ['-c:a', 'flac', '-content_type', 'audio/flac', '-f', 'flac'],
  'ogg-flac': ['-c:a', 'flac', '-content_type', 'application/ogg', '-f', 'ogg'],
}
export type Codec = keyof typeof formats

/** encoder streams a tone, or noise in formats that would shrink a tone to nothing, with ffmpeg until the returned function is called. */
export function encoder(mount: string, password: string, codec: Codec, title = 'Barış Manço - Dağlar Dağlar') {
  const p = spawn(
    'ffmpeg',
    ['-loglevel', 'error', '-re', '-f', 'lavfi', '-i', codec === 'mp3' || codec === 'aac' ? 'sine=frequency=440:sample_rate=44100' : 'anoisesrc=color=pink:amplitude=0.2:sample_rate=44100', '-ac', '2', '-b:a', '128k', '-ice_name', 'test'].concat(
      ['-metadata', 'title=' + title],
      formats[codec],
      `icecast://source:${password}@127.0.0.1:8000${mount}`,
    ),
    { stdio: ['ignore', 'ignore', 'inherit'] },
  )
  // Like real encoders, send the song name separately once the stream is up.
  const url = `http://127.0.0.1:8000/admin/metadata?mode=updinfo&mount=${mount}&charset=UTF-8&song=${encodeURIComponent(title)}`
  const send = setInterval(async () => {
    const r = await fetch(url, { headers: { Authorization: 'Basic ' + btoa('source:' + password) } }).catch(() => null)
    if (r?.ok) clearInterval(send)
  }, 1000)
  return () => {
    clearInterval(send)
    p.kill('SIGKILL')
  }
}

/** watch collects everything the browser complains about. */
export function watch(page: Page, allowed: RegExp[] = []) {
  const problems: string[] = []
  const add = (s: string) => allowed.some((r) => r.test(s)) || problems.push(s)
  page.on('console', (m) => ['error', 'warning'].includes(m.type()) && add(`${m.text()} ${m.location().url}`))
  page.on('pageerror', (e) => add(String(e)))
  return problems
}

export async function fits(page: Page) {
  const over = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)
  expect(over, 'page scrolls sideways').toBeLessThanOrEqual(0)
}

/** totp is an authenticator app. */
export function totp(secret: string, offset = 0) {
  const bits = [...secret].map((c) => 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'.indexOf(c).toString(2).padStart(5, '0')).join('')
  const key = Buffer.from(bits.match(/.{8}/g)!.map((b) => parseInt(b, 2)))
  const msg = Buffer.alloc(8)
  msg.writeBigUInt64BE(BigInt(Math.floor(Date.now() / 30000) + offset))
  const h = createHmac('sha1', key).update(msg).digest()
  return String((h.readUInt32BE(h[19]! & 15) & 0x7fffffff) % 1e6).padStart(6, '0')
}

export async function addStation(page: Page, id: string) {
  const r = await page.request.post('/api/v1/stations', { headers: { 'X-Requested-With': 'rsbs' }, data: { id, name: id, quotas: { max_listeners: 0, max_mounts: 2, max_bitrate_kbps: 0, monthly_traffic_gb: 0 } } }) // FLAC needs more than the usual limit
  expect(r.status()).toBe(201)
  await expect.poll(async () => (await page.request.get(`http://127.0.0.1:8000/${id}/nowplaying.json`)).status(), { timeout: 15_000 }).toBe(200)
  return (await r.json()).source_password as string
}

/** camera sends a test picture with a clock, as OBS would, until stop is called. */
export function camera(key: string, size = '640x360', keyEvery = 60, srt = '', encoder = ['-tune', 'zerolatency']) {
  // The top left corner shows the time of day in black and white stripes, see behind().
  const bits = Array.from({ length: 16 }, (_, i) => `drawbox=x=${i * 20}:y=0:w=20:h=20:color=white:t=fill:enable='mod(floor(time(0)*1000/pow(2\\,${i}))\\,2)'`)
  const p = spawn(
    'ffmpeg',
    ['-loglevel', 'error', '-re', '-f', 'lavfi', '-i', `testsrc2=size=${size}:rate=30,drawbox=x=0:y=0:w=320:h=20:color=black:t=fill,${bits.join(',')}`, '-re', '-f', 'lavfi', '-i', 'sine=frequency=440:sample_rate=48000'].concat(
      ['-c:v', 'libx264', '-preset', 'veryfast', ...encoder, '-pix_fmt', 'yuv420p', '-g', String(keyEvery), '-b:v', '1500k', '-c:a', 'aac', '-b:a', '96k', ...(srt ? ['-f', 'mpegts', srt] : ['-f', 'flv', `rtmp://127.0.0.1:1935/live/${key}`])],
    ),
    { stdio: ['ignore', 'ignore', 'inherit'] },
  )
  return { stop: () => p.kill('SIGKILL') }
}

/** behind tells how many seconds the picture in the player is old. */
export async function behind(page: Page) {
  const list: number[] = []
  for (let i = 0; i < 9; i++) {
    list.push(
      await page.evaluate(() => {
        const v = document.querySelector('video')!
        const c = document.createElement('canvas')
        ;[c.width, c.height] = [320, 20]
        const g = c.getContext('2d', { willReadFrequently: true })!
        g.drawImage(v, 0, 0, (320 * v.videoWidth) / 640, (20 * v.videoHeight) / 360, 0, 0, 320, 20)
        const now = Date.now()
        let n = 0
        for (let i = 0; i < 16; i++) if (g.getImageData(i * 20 + 10, 10, 1, 1).data[1]! > 128) n += 2 ** i
        return ((now - n) & 65535) / 1000
      }),
    )
    await page.waitForTimeout(210)
  }
  return list.sort((x, y) => x - y)[4]!
}

/** addVideo makes a video station with a public page and returns its stream key. */
export async function addVideo(page: Page, id: string, low = true, realtime = false) {
  const headers = { 'X-Requested-With': 'rsbs' }
  await expect.poll(async () => (await (await page.request.get('/api/v1/overview')).json()).video_ready, { timeout: 15_000 }).toBe(true)
  const r = await page.request.post('/api/v1/stations', { headers, data: { id, name: id, kind: 'video' } })
  expect(r.status()).toBe(201)
  const station = { name: id, metadata_charset: 'windows-1254', hls_enabled: true, player_accent: '#e0457b', player_background: '#16181d', video: { low_latency: low, realtime } }
  expect((await page.request.put(`/api/v1/stations/${id}`, { headers, data: station })).status()).toBe(204)
  await page.request.put(`/api/v1/stations/${id}/page`, { headers, data: { enabled: true, about: 'Deneme yayını', links: [], no_covers: false } })
  await expect.poll(async () => (await (await page.request.get(`/api/v1/stations/${id}`)).json()).live?.state, { timeout: 15_000 }).toBe('idle')
  return (await r.json()).stream_key as string
}
