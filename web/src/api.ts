import { reactive } from 'vue'
import { t } from './i18n'
import { explain } from './messages'

export class ApiError extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    message: string,
  ) {
    super(message)
  }
}

export interface User {
  id: number
  email: string
  name: string
  role: 'admin' | 'owner'
  totp_enabled: boolean
  totp_required: boolean
  recovery_codes_left: number
  disabled: boolean
  stations: string[]
  last_login?: string | null // in the list of all users
}

export const session = reactive({ user: null as User | null, loaded: false })

export const isAdmin = () => session.user?.role === 'admin'

/** The administrator requires a second factor that this user has not set up yet. */
export const mustEnroll = () => !!session.user?.totp_required && !session.user.totp_enabled

/** inside returns the page to open after signing in, never another web site. */
export function inside(to: unknown): string {
  const p = String(to ?? '/')
  return p.startsWith('/') && !/^\/[/\\]/.test(p) ? p : '/'
}

function init(method: string, body?: unknown, signal?: AbortSignal): RequestInit {
  const headers: Record<string, string> = { 'X-Requested-With': 'rsbs' }
  let b: BodyInit | undefined
  if (body instanceof Blob) b = body
  else if (body !== undefined) {
    headers['Content-Type'] = 'application/json'
    b = JSON.stringify(body)
  }
  return { method, headers, body: b, signal }
}

async function send(method: string, path: string, body?: unknown, signal?: AbortSignal): Promise<Response> {
  let r: Response
  try {
    r = await fetch('/api/v1' + path, init(method, body, signal))
  } catch {
    throw new ApiError(0, 'offline', '')
  }
  if (r.ok) return r
  const e = (await r.json().catch(() => null))?.error
  if (r.status === 401 && e?.code === 'sign_in') session.user = null
  if (e?.code === 'totp_setup' && session.user) session.user = { ...session.user, totp_required: true, totp_enabled: false }
  throw new ApiError(r.status, e?.code ?? 'http', e?.message ?? r.statusText)
}

export async function api<T = void>(method: string, path: string, body?: unknown, signal?: AbortSignal): Promise<T> {
  const r = await send(method, path, body, signal)
  return (r.status === 204 ? undefined : await r.json()) as T
}

export const get = <T>(path: string, signal?: AbortSignal) => api<T>('GET', path, undefined, signal)

/** download saves an answer as a file, using the name the server gives. */
export async function download(method: string, path: string, body?: unknown): Promise<Response> {
  const r = await send(method, path, body)
  const name = /filename="([^"]+)"/.exec(r.headers.get('Content-Disposition') ?? '')?.[1] ?? 'download'
  const a = document.createElement('a')
  a.href = URL.createObjectURL(await r.blob())
  a.download = name
  a.click()
  setTimeout(() => URL.revokeObjectURL(a.href), 60_000)
  return r
}

export function errorText(e: unknown): string {
  if (!(e instanceof ApiError)) return String(e)
  const texts: Record<string, string> = {
    offline: t('The panel cannot be reached. Check your connection and try again.'),
    internal: t('Something went wrong on the server. The panel log has the details.'),
    http: t('The panel gave an unexpected answer ({0}).', e.status),
    sign_in: t('Your session has ended. Sign in again.'),
    forbidden: t('Your account may not do this.'),
    not_found: t('Not found. It may have been deleted.'),
    exists: t('This name is already in use.'),
    wrong_login: t('Wrong e-mail address or password.'),
    wrong_password: t('The current password is wrong.'),
    weak_password: t('The password needs at least 10 characters.'),
    totp_wrong: t('This code is wrong or was already used. Wait for the next one.'),
    totp_needed: t('Turn on two-factor sign-in on your account page first.'),
    too_many: t('Too many failed attempts. Try again in 15 minutes.'),
    setup_code: t('The setup code is wrong. The installer showed it; it is also in the .env file.'),
    setup_done: t('Setup is already complete. Sign in instead.'),
    email: t('Enter a valid e-mail address.'),
    reason: t('Give a reason of at least 5 characters. It is kept in the activity log.'),
    own_address: t('This range contains your own address. You would lock yourself out.'),
    own_account: t('You cannot remove your own access.'),
    image_type: t('Use a PNG, JPEG or WebP image.'),
    no_stats: t('Statistics are not available right now. The stream is not affected.'),
    join_code: t('This join code is not valid. Copy all of it from the other server.'),
    server_id: t('Both servers have the same SERVER_ID. Change it in the .env file of the new server.'),
    main_address: t('Enter the address of the main server first: choose Edit in its row.'),
    edge_unreachable: t('The new server cannot be reached. Check that it runs and that its firewall opens port 8444 for this server.'),
    uploading: t('Another file of yours is still being sent. Wait until it is finished.'),
    busy: t('The server is busy. Try again in a moment.'),
    own_password: t('Change your own password on your account page.'),
    station_id_used: t('A deleted station had this short name. Choose another one, because its reports and records still carry it.'),
    video_missing: t('The video service is not installed on this server.'),
    video_engine: t('The streaming engine has to be updated before you can add a video station. You find this under System.'),
    recording_running: t('This recording is still running. Switch recording off first.'),
    no_record_space: t('Your administrator has not given this station any space for recordings.'),
    target_address: t('Enter an address such as rtmps://server/app.'),
    target_key: t('Enter the stream key of the platform.'),
    too_many_targets: t('A station can send to at most five platforms.'),
    video_station: t('A video station does not have this.'),
    archive_off: t('The 5651 archive service is not installed.'),
    too_large: t('This file is too large. The limit is {0} MB.', e.message.match(/(\d+) MB/)?.[1] ?? ''),
    mount_quota: t('This station has used up its mounts. The server administrator can allow more.'),
    last_mount: t('A station needs at least one mount.'),
    station_id: t('This short name is not possible. Use small letters, digits and hyphens.'),
    engine: t('The streaming engine did not do this: {0}', e.message),
    short_passphrase: t('The passphrase needs at least 12 characters.'),
    no_backup_service: t('The backup service has not started yet. Try again in a minute.'),
    no_passphrase: t('Choose a passphrase for the backups first.'),
    backup_running: t('A backup is already being made.'),
    totp_on: t('Two-factor sign-in is already on.'),
    totp_setup: t('Set up two-factor sign-in first.'),
    totp_forced: t('The administrator requires it, so you cannot turn it off.'),
  }
  return texts[e.code] ?? explain(e.message)
}
