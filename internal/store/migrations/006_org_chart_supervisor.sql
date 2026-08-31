-- internal/store/migrations/006_org_chart_supervisor.sql
-- Additive only, per the migration discipline established in 001-005: every
-- ALTER defaults to today's effective behavior until code starts writing the
-- new columns. See docs/superpowers/specs/2026-07-28-jarvis-command-and-supervisor-layer-design.md.

-- agents.role already exists (free TEXT, set at registration). This migration
-- formalizes complexity + the OTP-style revival circuit breaker; it does NOT
-- touch how agents.role is populated -- that path is untouched (spec §0 owner
-- ruling: existing agents are unmodified).
ALTER TABLE agents ADD COLUMN complexity TEXT;              -- 'simple'|'standard'|'heavy', written by Master
ALTER TABLE agents ADD COLUMN restart_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE agents ADD COLUMN restart_window_start INTEGER; -- unix epoch; NULL until the first revival

ALTER TABLE tasks ADD COLUMN expected_output TEXT;          -- Master's contract; NULL = no formal contract, falls back to today's manual review
ALTER TABLE tasks ADD COLUMN review_round INTEGER NOT NULL DEFAULT 0;

-- Master's own operational trail. Separate from `decisions` (owner Q&A that
-- must never be re-litigated, v2 spec §9.6) -- this is much higher volume.
CREATE TABLE master_log (
  id INTEGER PRIMARY KEY,
  task_id INTEGER NOT NULL REFERENCES tasks(id),
  at INTEGER NOT NULL DEFAULT (unixepoch()),
  decision_kind TEXT NOT NULL,      -- 'decompose' | 'assign' | 'accept' | 'reject' | 'escalate' | 'review_error'
  input_summary TEXT NOT NULL DEFAULT '',
  output_summary TEXT NOT NULL DEFAULT '',
  model_used TEXT
);
CREATE INDEX ix_master_log_task ON master_log(task_id, at DESC);

-- Ships in shadow like every gate must (v2 spec §5.4): the supervisor logs
-- what it WOULD do for a week against real orphaned-task history before it's
-- allowed to actually requeue anything.
INSERT INTO gates(name, mode) VALUES ('supervisor-revive', 'shadow');
