-- What a live session is actually working on, so the board shows the branch and
-- worktree instead of a generic "live session" card. Captured at registration.
ALTER TABLE sessions ADD COLUMN cwd TEXT;
ALTER TABLE sessions ADD COLUMN branch TEXT;
ALTER TABLE sessions ADD COLUMN worktree TEXT;
