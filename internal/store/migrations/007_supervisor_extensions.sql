-- internal/store/migrations/007_supervisor_extensions.sql
-- Additive only, per the migration discipline established in 001-006. See
-- docs/superpowers/specs/2026-07-30-jarvis-supervisor-extensions-design.md §2.

-- Master's own outcome, so a bad call is visible without inferring it from
-- decision_kind alone. Defaults to 'ok' -- existing master_log rows from 006
-- backfill as 'ok' since none of them were bad-outcome calls to begin with.
ALTER TABLE master_log ADD COLUMN outcome TEXT NOT NULL DEFAULT 'ok'; -- 'ok' | 'malformed' | 'error'

-- Master's own circuit breaker. ONE row, not per-task -- a flaky Master is a
-- systemic problem (bad model, bad prompt, broken API), not a local one, and
-- must trip globally the same way a mis-wired dependency shouldn't need N
-- separate outages before anyone notices (addendum spec §3.2).
CREATE TABLE master_breaker (
  id INTEGER PRIMARY KEY CHECK (id = 1),  -- singleton row, enforced by the CHECK
  trip_count INTEGER NOT NULL DEFAULT 0,
  window_start INTEGER,                   -- unix epoch; NULL until the first bad outcome
  tripped INTEGER NOT NULL DEFAULT 0,      -- 0|1; 1 = Master calls paused pending owner reset
  tripped_at INTEGER
);
INSERT INTO master_breaker (id) VALUES (1);

-- One row per calendar day, so "first open today" is a plain existence
-- check, never a recomputation. TEXT date key (not INTEGER epoch) because
-- the question is always "today's date", never a time-of-day comparison.
CREATE TABLE briefings (
  date TEXT PRIMARY KEY,          -- 'YYYY-MM-DD', local time
  text TEXT NOT NULL,
  generated_at INTEGER NOT NULL DEFAULT (unixepoch())
);

-- Diagnostic tag on the stall that triggered a revival, folded into the
-- re-decompose context (v1 §4.1's "partial output folded in", now paired
-- with a diagnosis of WHAT kind of stuck it was).
ALTER TABLE agents ADD COLUMN last_stall_signature TEXT; -- 'loop'|'repeated_error'|'monologue'|'ping_pong'|'context_blowup'
