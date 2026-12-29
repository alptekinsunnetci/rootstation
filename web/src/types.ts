export interface Live {
  state: 'idle' | 'live' | 'hold' | 'backup_mount' | 'backup_file' | string
  codec?: string
  sample_rate?: number
  channels?: number
  bitrate_kbps?: number
  title: string
  listeners: number
  hls_listeners: number
  listener_peak: number
  source_connected: boolean
  source_since?: string
  encoder?: string
  chunks_skipped: number
  renditions?: Encoder[]
  hls_copy?: Encoder
}

export interface Encoder {
  bitrate_kbps: number
  state: string
  error?: string
}

export interface Mount {
  name: string
  alias: string
  auto_alias: string
  max_listeners: number
  fallback_mount: string
  use_backup_file: boolean
  fallback_title: string
  hold_seconds: number
  give_up_seconds: number
  live: Live | null
}

export interface Quotas {
  max_listeners: number
  max_mounts: number
  max_bitrate_kbps: number
  monthly_traffic_gb: number
}

export interface Station {
  id: string
  server_id: string
  name: string
  description: string
  genre: string
  url: string
  disabled: boolean
  metadata_charset: string
  hls_enabled: boolean
  renditions: number[]
  quotas: Quotas
  player_accent: string
  player_background: string
  player_mount: string
  has_logo: boolean
  traffic_bytes_month: number
  over_quota: boolean
  page: { enabled: boolean; about: string; links: { label: string; url: string }[] | null; no_covers?: boolean }
  mounts: Mount[]
  backup_file: {
    name: string
    size: number
    uploaded_at: string
    variants: { codec: string; sample_rate: number; channels: number; bitrate_kbps: number; status: string; error?: string; seconds: number }[] | null
  } | null
  connection?: { host: string; port: number; tls: boolean; plain_port: number; public_url: string }
}

export interface Group {
  value: string
  sessions: number
  seconds: number
  bytes: number
}

export interface Report {
  from: string
  to: string
  timezone: string
  total: Group
  peak_listeners: number
  peak_at: string | null
  days: { date: string; sessions: number; seconds: number; bytes: number }[] | null
  by: Record<string, Group[]>
  min_group: number
  credit: string
}
