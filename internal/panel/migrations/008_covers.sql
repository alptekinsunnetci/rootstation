-- Songs are looked up at music services to show their covers.
ALTER TABLE stations ADD COLUMN page_no_covers bool NOT NULL DEFAULT false;
