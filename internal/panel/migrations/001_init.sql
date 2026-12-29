CREATE TABLE servers (
  id         text PRIMARY KEY,
  name       text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE users (
  id             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  email          text NOT NULL,
  name           text NOT NULL DEFAULT '',
  role           text NOT NULL CHECK (role IN ('admin', 'owner')),
  password_hash  text NOT NULL,
  totp_secret    text NOT NULL DEFAULT '', -- encrypted
  totp_enabled   boolean NOT NULL DEFAULT false,
  totp_last_step bigint NOT NULL DEFAULT 0,
  recovery_codes text[] NOT NULL DEFAULT '{}', -- hashed
  disabled       boolean NOT NULL DEFAULT false,
  created_at     timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX users_email ON users (lower(email));

CREATE TABLE sessions (
  token_hash bytea PRIMARY KEY,
  user_id    bigint NOT NULL REFERENCES users ON DELETE CASCADE,
  created_at timestamptz NOT NULL DEFAULT now(),
  last_seen  timestamptz NOT NULL DEFAULT now(),
  expires_at timestamptz NOT NULL
);

CREATE TABLE api_keys (
  id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  user_id    bigint NOT NULL REFERENCES users ON DELETE CASCADE,
  name       text NOT NULL,
  key_hash   bytea NOT NULL UNIQUE,
  created_at timestamptz NOT NULL DEFAULT now(),
  last_used  timestamptz,
  expires_at timestamptz
);

CREATE TABLE stations (
  id                   text PRIMARY KEY,
  server_id            text NOT NULL REFERENCES servers,
  name                 text NOT NULL,
  description          text NOT NULL DEFAULT '',
  genre                text NOT NULL DEFAULT '',
  url                  text NOT NULL DEFAULT '',
  disabled             boolean NOT NULL DEFAULT false,
  source_password_hash text NOT NULL,
  metadata_charset     text NOT NULL DEFAULT 'windows-1254',
  hls_enabled          boolean NOT NULL DEFAULT true,
  max_listeners        integer NOT NULL DEFAULT 0 CHECK (max_listeners >= 0),
  max_mounts           integer NOT NULL DEFAULT 2 CHECK (max_mounts >= 1),
  max_bitrate_kbps     integer NOT NULL DEFAULT 320 CHECK (max_bitrate_kbps >= 0),
  monthly_traffic_gb   integer NOT NULL DEFAULT 0 CHECK (monthly_traffic_gb >= 0),
  player_accent        text NOT NULL DEFAULT '#e0457b',
  player_background    text NOT NULL DEFAULT '#16181d',
  player_mount         text NOT NULL DEFAULT '',
  logo                 text NOT NULL DEFAULT '',
  created_at           timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE station_owners (
  station_id text NOT NULL REFERENCES stations ON DELETE CASCADE,
  user_id    bigint NOT NULL REFERENCES users ON DELETE CASCADE,
  PRIMARY KEY (station_id, user_id)
);
CREATE INDEX station_owners_user ON station_owners (user_id);

CREATE TABLE mounts (
  station_id        text NOT NULL REFERENCES stations ON DELETE CASCADE,
  name              text NOT NULL,
  position          integer NOT NULL DEFAULT 0,
  alias             text NOT NULL DEFAULT '',
  max_listeners     integer NOT NULL DEFAULT 0 CHECK (max_listeners >= 0),
  fallback_mount    text NOT NULL DEFAULT '',
  use_fallback_file boolean NOT NULL DEFAULT true,
  fallback_title    text NOT NULL DEFAULT '',
  hold_seconds      real NOT NULL DEFAULT 5,
  give_up_seconds   real NOT NULL DEFAULT 30,
  -- last format seen on air; the backup file is converted to it
  codec             text NOT NULL DEFAULT 'mp3',
  sample_rate       integer NOT NULL DEFAULT 44100,
  channels          integer NOT NULL DEFAULT 2,
  bitrate_kbps      integer NOT NULL DEFAULT 128,
  PRIMARY KEY (station_id, name)
);
CREATE UNIQUE INDEX mounts_alias ON mounts (alias) WHERE alias <> '';

CREATE TABLE backup_files (
  station_id  text PRIMARY KEY REFERENCES stations ON DELETE CASCADE,
  name        text NOT NULL,
  path        text NOT NULL,
  size        bigint NOT NULL,
  uploaded_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE backup_variants (
  station_id   text NOT NULL REFERENCES backup_files ON DELETE CASCADE,
  codec        text NOT NULL,
  sample_rate  integer NOT NULL,
  channels     integer NOT NULL,
  bitrate_kbps integer NOT NULL,
  path         text NOT NULL,
  status       text NOT NULL CHECK (status IN ('ready', 'error')),
  error        text NOT NULL DEFAULT '',
  seconds      real NOT NULL DEFAULT 0,
  updated_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (station_id, codec, sample_rate, channels)
);

CREATE TABLE traffic_counters (
  station_id     text NOT NULL,
  mount          text NOT NULL,
  engine_started timestamptz NOT NULL,
  bytes          bigint NOT NULL,
  PRIMARY KEY (station_id, mount)
);

CREATE TABLE traffic_monthly (
  station_id text NOT NULL,
  month      date NOT NULL,
  bytes      bigint NOT NULL DEFAULT 0,
  PRIMARY KEY (station_id, month)
);

CREATE TABLE ip_blocks (
  id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  prefix     cidr NOT NULL,
  reason     text NOT NULL,
  expires_at timestamptz NOT NULL, -- every block ends
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE settings (
  key   text PRIMARY KEY,
  value jsonb NOT NULL
);

CREATE TABLE audit_log (
  id      bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  at      timestamptz NOT NULL DEFAULT now(),
  user_id bigint,
  actor   text NOT NULL,
  action  text NOT NULL,
  target  text NOT NULL DEFAULT '',
  detail  jsonb NOT NULL DEFAULT '{}'
);
CREATE INDEX audit_log_at ON audit_log (at DESC);
