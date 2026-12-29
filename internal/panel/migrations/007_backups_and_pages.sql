-- Backups of the whole system. The panel writes wishes, the backup service
-- carries them out; the panel has no access to the data of the other services.
CREATE TABLE system_backups (
	id           bigserial PRIMARY KEY,
	name         text NOT NULL UNIQUE,
	-- 'deleted' stays for some days: the schedule must know that it was made.
	scheduled    bool NOT NULL DEFAULT false, -- or an administrator asked for it
	state        text NOT NULL DEFAULT 'waiting' CHECK (state IN ('waiting', 'running', 'ready', 'failed', 'deleted')),
	step         text NOT NULL DEFAULT '',
	created_at   timestamptz NOT NULL DEFAULT now(),
	finished_at  timestamptz,
	size         bigint NOT NULL DEFAULT 0,
	error        text NOT NULL DEFAULT '',
	stored       bool NOT NULL DEFAULT false, -- the file is on this server
	remote       text NOT NULL DEFAULT '' CHECK (remote IN ('', 'stored', 'failed')),
	remote_error text NOT NULL DEFAULT '',
	remove       bool NOT NULL DEFAULT false
);

-- The public page of a station.
ALTER TABLE stations
	ADD COLUMN page_enabled bool NOT NULL DEFAULT false,
	ADD COLUMN page_about   text NOT NULL DEFAULT '',
	ADD COLUMN page_links   jsonb NOT NULL DEFAULT '[]';
