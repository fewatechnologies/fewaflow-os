-- Provider-neutral agent identity and self-reported activity.  FewaFlow owns
-- these facts; a provider transcript is only an optional additional signal.
-- Existing agents deliberately backfill as 'unknown' rather than being
-- guessed from a session id or a filesystem path.
ALTER TABLE agents ADD COLUMN provider TEXT NOT NULL DEFAULT 'unknown';
ALTER TABLE agents ADD COLUMN activity_source TEXT NOT NULL DEFAULT 'unknown';
ALTER TABLE agents ADD COLUMN last_activity TEXT NOT NULL DEFAULT '';
ALTER TABLE agents ADD COLUMN last_activity_at INTEGER;
