-- A station sends radio or video. That is chosen when it is made and stays.
ALTER TABLE stations
	ADD COLUMN kind  text NOT NULL DEFAULT 'radio' CHECK (kind IN ('radio', 'video')),
	ADD COLUMN video jsonb NOT NULL DEFAULT '{"low_latency": true, "keep_days": 30, "record_gb": 20}'; -- settings of a video station

-- The passphrase for encoders that send by SRT, sealed; empty: SRT is off.
ALTER TABLE stations ADD COLUMN srt_secret text NOT NULL DEFAULT '';

-- Other platforms that get the stream of a video station, too.
CREATE TABLE video_targets (
	id         text PRIMARY KEY,
	station_id text NOT NULL REFERENCES stations ON DELETE CASCADE,
	name       text NOT NULL,
	url        text NOT NULL,
	secret     text NOT NULL, -- the stream key of the platform, sealed
	enabled    boolean NOT NULL DEFAULT true,
	created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON video_targets (station_id);
