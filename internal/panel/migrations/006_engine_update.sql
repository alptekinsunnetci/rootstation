-- A new engine that update.sh has prepared. The engine is replaced at "at".
CREATE TABLE engine_update (
	one      bool PRIMARY KEY DEFAULT true CHECK (one),
	version  text NOT NULL,
	at       timestamptz,
	asked_at timestamptz NOT NULL DEFAULT now() -- when update.sh asked last
);
