import { lang } from './i18n'

export const num = (n: number, digits = 0) => new Intl.NumberFormat(lang.value, { maximumFractionDigits: digits }).format(n)

/** bytes uses decimal units, like network providers do. */
export function bytes(n: number): string {
  const units = ['B', 'kB', 'MB', 'GB', 'TB', 'PB']
  let i = 0
  while (n >= 1000 && i < units.length - 1) {
    n /= 1000
    i++
  }
  return num(n, n < 10 && i > 0 ? 1 : 0) + ' ' + units[i]
}

const codecs: Record<string, string> = { mp3: 'MP3', aac: 'AAC', vorbis: 'Ogg Vorbis', opus: 'Opus', 'ogg-flac': 'Ogg FLAC', flac: 'FLAC' }

/** format describes a sound format. Lossless formats have no fixed bit rate. */
export const format = (codec = '', kbps = 0, rate = 0) => [[codecs[codec] ?? codec.toUpperCase().replace('-', ' '), kbps && `${kbps} kbps`].filter(Boolean).join(' '), `${num(rate / 1000, 1)} kHz`].join(', ')

export function when(s: string | null | undefined, style: 'short' | 'medium' = 'short'): string {
  if (!s || s.startsWith('0001')) return '–'
  return new Intl.DateTimeFormat(lang.value, { dateStyle: 'medium', timeStyle: style }).format(new Date(s))
}

export function day(s: string): string {
  return new Intl.DateTimeFormat(lang.value, { dateStyle: 'medium', timeZone: 'UTC' }).format(new Date(s + 'T00:00:00Z'))
}

export function duration(seconds: number): string {
  const tr = lang.value === 'tr'
  const s = Math.max(0, Math.round(seconds))
  const d = Math.floor(s / 86400)
  const h = Math.floor(s / 3600) % 24
  const m = Math.floor(s / 60) % 60
  const [D, H, M, S] = tr ? ['g', 'sa', 'dk', 'sn'] : ['d', 'h', 'min', 's']
  if (d) return `${num(d)} ${D} ${h} ${H}`
  if (h) return `${h} ${H} ${m} ${M}`
  if (m) return `${m} ${M}`
  return `${s} ${S}`
}

/** clock is a playing time such as 1:02:03. */
export function clock(seconds: number): string {
  const s = Math.floor(seconds)
  const two = (n: number) => String(n).padStart(2, '0')
  return s >= 3600 ? `${Math.floor(s / 3600)}:${two(Math.floor(s / 60) % 60)}:${two(s % 60)}` : `${Math.floor(s / 60)}:${two(s % 60)}`
}

export const since = (s: string) => duration((Date.now() - new Date(s).getTime()) / 1000)

export function countryName(code: string): string {
  if (!/^[A-Z]{2}$/.test(code)) return code
  try {
    return new Intl.DisplayNames([lang.value], { type: 'region' }).of(code) ?? code
  } catch {
    return code
  }
}
