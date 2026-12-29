-- bit rates of extra HLS qualities in kbps
ALTER TABLE stations ADD COLUMN renditions integer[] NOT NULL DEFAULT '{}';
