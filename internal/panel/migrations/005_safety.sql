-- What the panel has seen of the 5651 archive. A file that disappears or is
-- replaced together with its manifest is noticed here.
CREATE TABLE archive_witness (
  file            text PRIMARY KEY,
  manifest_sha256 text NOT NULL DEFAULT '', -- empty while the file is open
  records         bigint NOT NULL DEFAULT 0,
  closed_at       timestamptz,
  seen_at         timestamptz NOT NULL DEFAULT now()
);

-- Days of detailed sessions that are being turned into totals. The run marks
-- the totals in ClickHouse, so that a repeated step adds nothing twice.
CREATE TABLE rollups (
  day date PRIMARY KEY,
  run text NOT NULL
);

-- Old records and reports carry the id, so nobody else may get it.
CREATE TABLE deleted_stations (
  id         text PRIMARY KEY,
  deleted_at timestamptz NOT NULL DEFAULT now()
);
