-- Position in the engine's event files. "pending" is set before a batch is
-- written to ClickHouse, so that a crash repeats exactly the same batch.
CREATE TABLE spool_cursors (
  name    text PRIMARY KEY,
  cursor  text NOT NULL DEFAULT '',
  pending text NOT NULL DEFAULT ''
);

CREATE TABLE job_results (
  job    text PRIMARY KEY,
  at     timestamptz NOT NULL DEFAULT now(),
  ok     boolean NOT NULL,
  detail text NOT NULL DEFAULT ''
);
