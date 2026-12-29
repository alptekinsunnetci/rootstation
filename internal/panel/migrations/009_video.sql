-- A station sends radio or video. That is chosen when it is made and stays.
ALTER TABLE stations
	ADD COLUMN kind  text NOT NULL DEFAULT 'radio' CHECK (kind IN ('radio', 'video')),
	ADD COLUMN video jsonb NOT NULL DEFAULT '{"low_latency": true}'; -- settings of a video station
