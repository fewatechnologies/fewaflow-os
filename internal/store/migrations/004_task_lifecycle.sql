-- Activates agents as a real task<->subagent link (name), and adds the
-- columns/table the review gate needs. Every ALTER is additive and defaults
-- to today's effective behavior: deployed=0 (nothing marks a task deployed
-- yet — that's a future deploy-tracking sub-project), tests_passed=NULL
-- (unconfirmed, until an implementer's submit-review sets it).
ALTER TABLE agents ADD COLUMN name TEXT;
ALTER TABLE tasks ADD COLUMN deployed INTEGER NOT NULL DEFAULT 0;
ALTER TABLE tasks ADD COLUMN tests_passed INTEGER;

CREATE TABLE project_review_config (
  project_id INTEGER PRIMARY KEY REFERENCES projects(id),
  check_type TEXT NOT NULL,       -- 'browser' | 'emulator' | 'none'
  local_target TEXT,              -- browser: URL to hit when tasks.deployed=0
  prod_target TEXT,               -- browser: URL to hit when tasks.deployed=1
  emulator_cmd TEXT,              -- emulator: shell command; exit 0 = pass
  updated_at INTEGER NOT NULL DEFAULT (unixepoch())
);
