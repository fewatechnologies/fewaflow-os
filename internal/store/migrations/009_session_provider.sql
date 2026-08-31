-- Session provider is asserted by the lifecycle hook that opened the session.
-- It lets the UI choose the relevant account-capacity surface before a task
-- agent has registered, without guessing from transcript paths or process names.
ALTER TABLE sessions ADD COLUMN provider TEXT NOT NULL DEFAULT 'unknown';
