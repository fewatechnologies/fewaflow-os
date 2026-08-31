-- Owner feedback is durable before any agent is started. A rework can be
-- retried, so runs are append-only rather than a status column on tasks.
CREATE TABLE feedback_runs (
  id INTEGER PRIMARY KEY,
  task_id INTEGER NOT NULL REFERENCES tasks(id),
  sid TEXT NOT NULL,
  provider TEXT NOT NULL,
  prompt TEXT NOT NULL,
  status TEXT NOT NULL, -- waiting | queued | running | completed | failed | unsupported
  detail TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL DEFAULT (unixepoch()),
  started_at INTEGER,
  finished_at INTEGER
);

CREATE INDEX ix_feedback_runs_task ON feedback_runs(task_id, id DESC);
CREATE INDEX ix_feedback_runs_queue ON feedback_runs(status, id) WHERE status='queued';
