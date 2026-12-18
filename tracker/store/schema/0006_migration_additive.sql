-- additive
ALTER TABLE tracker.schema_migrations ADD COLUMN additive boolean NOT NULL DEFAULT false; -- marks versions a binary behind may serve
