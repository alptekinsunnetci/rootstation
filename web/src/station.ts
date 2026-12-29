import type { Live, Station } from './types'

export const isVideo = (s: Station) => s.kind === 'video'

/** main is the state of the stream that the player plays. */
export const main = (s: Station): Live | null | undefined => (isVideo(s) ? s.live : (s.mounts.find((m) => m.name === s.player_mount) ?? s.mounts[0])?.live)

const all = (s: Station) => (isVideo(s) ? [s.live] : s.mounts.map((m) => m.live)).filter((l) => !!l)
export const audience = (s: Station) => all(s).reduce((n, l) => n + l.listeners, 0)
export const onAir = (s: Station) => all(s).some((l) => l.state === 'live')
export const onBackup = (s: Station) => all(s).some((l) => l.state !== 'idle' && l.state !== 'live')
