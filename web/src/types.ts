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
  // Only of video stations.
  protocol?: string
  encrypted?: boolean
  video_kbps?: number
  width?: number
  height?: number
  fps?: number
  keyframe_seconds?: number
  codecs?: string
  sound?: boolean
  problem?: { at: string; code: string }
  qualities?: number[]
  quality_kbps?: number
  quality_problem?: string
  webrtc?: { viewers: number; problem?: string }
  line?: { rtt_ms: number; latency_ms: number; packets: number; repeated: number; lost: number }
  targets?: { id: string; state: string; since: string; problem?: string; detail?: string }[]
  recording?: boolean
  record_problem?: { at: string; code: string }
  recording_viewers?: number
}

/** Another platform that gets the stream of a video station. */
export interface VideoTarget {
  id: string
  name: string
  url: string
  enabled: boolean
}

export interface Recording {
  id: string
  title: string
  public: boolean
  keep: boolean
  link: string
  began: string
  seconds: number
  bytes: number
  width: number
  height: number
  done: boolean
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
  kind: 'radio' | 'video'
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
  /** The state and settings of a video station. */
  live?: Live | null
  srt?: boolean
  targets?: VideoTarget[]
  video?: { low_latency?: boolean; realtime?: boolean; record?: boolean; publish?: boolean; keep_days?: number; record_gb?: number; qualities?: number[]; backup_minutes?: number }
  backup_file: {
    name: string
    size: number
    uploaded_at: string
    variants: { codec: string; sample_rate: number; channels: number; bitrate_kbps: number; status: string; error?: string; seconds: number }[] | null
  } | null
  connection?: { host: string; port: number; tls: boolean; plain_port: number; public_url: string; rtmp_port: number; srt_port: number }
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
