-- A station sends radio or video. That is chosen when it is made and stays.
ALTER TABLE stations
	ADD COLUMN kind  text NOT NULL DEFAULT 'radio' CHECK (kind IN ('radio', 'video')),
	ADD COLUMN video jsonb NOT NULL DEFAULT '{"low_latency": true, "keep_days": 30, "record_gb": 20}'; -- settings of a video station
