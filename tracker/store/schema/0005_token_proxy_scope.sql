-- Token scope proxy: a process that writes on behalf of others (the gt daemon
-- and the bd gateway) holds a proxy token, so neither needs an admin token. The
-- scope check constraint admits it. Existing rows are unchanged: every seat and
-- admin token stays as it is, and the constraint only widens.
-- The name tokens_scope_check is the one Postgres gives the column check in 0002;
-- if it differs, this migration fails rather than leaving the old check in place.
ALTER TABLE tracker.tokens DROP CONSTRAINT tokens_scope_check;
ALTER TABLE tracker.tokens ADD CONSTRAINT tokens_scope_check CHECK (scope IN ('seat', 'admin', 'proxy'));
