-- The row that existed before is the main server. Tokens and keys are encrypted.
ALTER TABLE servers
  ADD COLUMN edge          boolean NOT NULL DEFAULT false,
  ADD COLUMN address       text NOT NULL DEFAULT '', -- host:port for other servers
  ADD COLUMN fingerprint   text NOT NULL DEFAULT '',
  ADD COLUMN control_token text NOT NULL DEFAULT '', -- the panel controls the edge with it
  ADD COLUMN relay_token   text NOT NULL DEFAULT '', -- the edge gets streams from the main server with it
  ADD COLUMN public_url    text NOT NULL DEFAULT '',
  ADD COLUMN max_listeners integer NOT NULL DEFAULT 0 CHECK (max_listeners >= 0),
  ADD COLUMN paused        boolean NOT NULL DEFAULT false,
  ADD COLUMN main_serves   boolean NOT NULL DEFAULT false,
  ADD COLUMN hls_key       text NOT NULL DEFAULT '';

ALTER TABLE traffic_counters ADD COLUMN edge text NOT NULL DEFAULT ''; -- '' is the main server
ALTER TABLE traffic_counters DROP CONSTRAINT traffic_counters_pkey;
ALTER TABLE traffic_counters ADD PRIMARY KEY (edge, station_id, mount);
