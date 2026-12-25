-- additive
-- Issue revision: every update of an issue moves its revision, so a writer
-- can guard a write with the revision it read. A level-5 client never reads
-- the column and its writes still succeed.
ALTER TABLE tracker.issues ADD COLUMN revision bigint NOT NULL DEFAULT 1;

CREATE FUNCTION tracker.bump_issue_revision() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.revision := OLD.revision + 1;
    RETURN NEW;
END;
$$;

CREATE TRIGGER issues_bump_revision BEFORE UPDATE ON tracker.issues
    FOR EACH ROW EXECUTE FUNCTION tracker.bump_issue_revision();
