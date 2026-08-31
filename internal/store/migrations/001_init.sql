-- A project is a CONTAINER, not a repo. Some of the owner's real projects
-- (commerce-platform, warehouse-suite) hold multiple repos; some (notes-lab) hold zero,
-- and a zero-repo project is a first-class project, not an error. See
-- docs/superpowers/specs/2026-07-14-fewaflow-os-design.md §4.0.
CREATE TABLE projects (
  id INTEGER PRIMARY KEY, tag TEXT NOT NULL UNIQUE,
  root_path TEXT NOT NULL,
  root_dev INTEGER NOT NULL, root_ino INTEGER NOT NULL,  -- ground truth for project identity
  name TEXT NOT NULL,
  provisional INTEGER NOT NULL DEFAULT 1,
  created_at INTEGER NOT NULL DEFAULT (unixepoch()),
  UNIQUE(root_dev, root_ino)
);

-- 0..N per project. Owns branches, worktrees, deploy legs.
CREATE TABLE repos (
  id INTEGER PRIMARY KEY,
  project_id INTEGER NOT NULL REFERENCES projects(id),
  git_common_dir TEXT NOT NULL UNIQUE,     -- ground truth for repo identity
  path TEXT NOT NULL, name TEXT NOT NULL,
  deploy_legs TEXT,
  created_at INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE TABLE sessions (
  sid TEXT PRIMARY KEY,
  boot_id TEXT NOT NULL, pid INTEGER NOT NULL,
  pid_starttime INTEGER NOT NULL,          -- /proc/<pid>/stat field 22; pids are reused
  pgid INTEGER NOT NULL, host TEXT NOT NULL,
  project_id INTEGER NOT NULL REFERENCES projects(id),
  repo_id INTEGER REFERENCES repos(id),    -- NULL if the session isn't inside a repo
  state TEXT NOT NULL DEFAULT 'live',      -- live | suspect | dead
  suspect_ticks INTEGER NOT NULL DEFAULT 0,
  harness_version TEXT,
  started_at INTEGER NOT NULL DEFAULT (unixepoch()),
  seen_at INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE TABLE tasks (
  id INTEGER PRIMARY KEY,
  project_id INTEGER NOT NULL REFERENCES projects(id),
  repo_id INTEGER REFERENCES repos(id),    -- NULL for a repo-less project (e.g. notes-lab)
  epic_id INTEGER, title TEXT NOT NULL, body TEXT,
  gear INTEGER NOT NULL DEFAULT 2,         -- precomputed by the daemon, never by an LLM
  risk_tier TEXT NOT NULL DEFAULT 'green', -- green | red
  status TEXT NOT NULL DEFAULT 'unclaimed',
  owner_sid TEXT,                          -- loose ref, like every other sid column below --
                                            -- see agents.sid/events.sid/worktrees.sid/usage.sid/
                                            -- questions.sid. A hard FK here would also block
                                            -- future session retention/archival (spec §10/11)
                                            -- while historical tasks still cite an old owner_sid.
  claim_seq INTEGER NOT NULL DEFAULT 0,    -- fencing token
  branch TEXT, source TEXT,
  created_at INTEGER NOT NULL DEFAULT (unixepoch()),
  claimed_at INTEGER, review_at INTEGER, done_at INTEGER
);

-- A task may only be released, then claimed. Never handed owner->owner.
-- This enforces in the DB what would otherwise rely on every future author
-- remembering the `WHERE owner_sid IS NULL` guard.
CREATE TRIGGER tasks_no_steal BEFORE UPDATE OF owner_sid ON tasks
WHEN OLD.owner_sid IS NOT NULL AND NEW.owner_sid IS NOT NULL
 AND OLD.owner_sid <> NEW.owner_sid
BEGIN SELECT RAISE(ABORT, 'task already owned'); END;

CREATE TABLE agents (
  id INTEGER PRIMARY KEY, task_id INTEGER NOT NULL REFERENCES tasks(id),
  sid TEXT NOT NULL, role TEXT NOT NULL, model TEXT,
  state TEXT NOT NULL DEFAULT 'running',
  started_at INTEGER NOT NULL DEFAULT (unixepoch()), ended_at INTEGER, result TEXT
);

CREATE TABLE events (
  id INTEGER PRIMARY KEY AUTOINCREMENT,    -- the SSE cursor. NEVER cursor on a timestamp.
  project_id INTEGER, task_id INTEGER, sid TEXT,
  kind TEXT NOT NULL,
  text TEXT NOT NULL DEFAULT '',           -- HARD-CAPPED at 2 KB by the writer
  at INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE TABLE locks (
  scope TEXT PRIMARY KEY,                  -- e.g. 'deploy:wms:prod'
  sid TEXT NOT NULL, task_id INTEGER,
  token INTEGER NOT NULL,                  -- monotone fence; recorded on the deploy target
  acquired_at INTEGER NOT NULL DEFAULT (unixepoch()),
  expires_at INTEGER NOT NULL             -- a lease. You may only steal an EXPIRED lock.
);

CREATE TABLE worktrees (
  path TEXT PRIMARY KEY,
  dev INTEGER NOT NULL, ino INTEGER NOT NULL,
  project_id INTEGER NOT NULL REFERENCES projects(id),
  task_id INTEGER, sid TEXT,
  state TEXT NOT NULL DEFAULT 'creating',  -- creating | ready | salvage
  created_at INTEGER NOT NULL DEFAULT (unixepoch())
);
-- The kernel already collapses symlinks, bind mounts, '..', trailing slashes,
-- case-folding and NFC/NFD. A TEXT path PK does not.
CREATE UNIQUE INDEX ux_worktrees_inode ON worktrees(dev, ino);

CREATE TABLE approvals (
  id INTEGER PRIMARY KEY, task_id INTEGER NOT NULL REFERENCES tasks(id),
  kind TEXT NOT NULL, requested_at INTEGER NOT NULL DEFAULT (unixepoch()),
  decided_at INTEGER, decision TEXT
);
CREATE TABLE ledger    (id INTEGER PRIMARY KEY, task_id INTEGER, shipped_at INTEGER, sha TEXT, deployed INTEGER, summary TEXT);
CREATE TABLE rules     (id INTEGER PRIMARY KEY, at INTEGER, change TEXT, reason TEXT, task_id INTEGER, approved INTEGER DEFAULT 0);
CREATE TABLE decisions (id INTEGER PRIMARY KEY, project_id INTEGER, at INTEGER, question TEXT, decision TEXT, rationale TEXT, task_id INTEGER);
CREATE TABLE usage     (id INTEGER PRIMARY KEY, task_id INTEGER, sid TEXT, agent_id INTEGER, model TEXT, input_tok INTEGER, output_tok INTEGER, at INTEGER);
CREATE TABLE deploys   (id INTEGER PRIMARY KEY, task_id INTEGER, scope TEXT, token INTEGER, phase TEXT, phase_at INTEGER);
CREATE TABLE gates     (name TEXT PRIMARY KEY, mode TEXT NOT NULL DEFAULT 'shadow');  -- shadow | enforce | disabled
CREATE TABLE repo_map  (repo_id INTEGER NOT NULL REFERENCES repos(id), file_path TEXT NOT NULL, blob_sha TEXT NOT NULL, symbols_json TEXT,
                        PRIMARY KEY(repo_id, file_path));

-- Agents ask the owner questions and he answers FROM THE DASHBOARD (spec §9.6).
-- A question in flight sets the task to 'blocked' (never 'in_progress' -- the
-- board must not show a task as working when nothing is working). The answer
-- is written to `decisions` so the same call is never re-litigated.
CREATE TABLE questions (
  id INTEGER PRIMARY KEY,
  project_id INTEGER NOT NULL REFERENCES projects(id),
  task_id INTEGER REFERENCES tasks(id),
  sid TEXT, agent_id INTEGER,
  asked_at INTEGER NOT NULL DEFAULT (unixepoch()),
  question TEXT NOT NULL, options_json TEXT,
  answered_at INTEGER, answer TEXT
);

-- Indexes. session-start injects the unclaimed count on EVERY chat open -> make it O(1).
CREATE INDEX ix_tasks_unclaimed   ON tasks(project_id) WHERE status='unclaimed';
CREATE INDEX ix_tasks_proj_status ON tasks(project_id, status);
CREATE INDEX ix_tasks_owner       ON tasks(owner_sid) WHERE owner_sid IS NOT NULL;
CREATE INDEX ix_events_proj_at    ON events(project_id, at DESC);
CREATE INDEX ix_events_task_at    ON events(task_id, at DESC);
CREATE INDEX ix_events_kind_at    ON events(kind, at DESC);
CREATE INDEX ix_usage_task        ON usage(task_id);
CREATE INDEX ix_ledger_shipped    ON ledger(shipped_at DESC);
CREATE INDEX ix_sessions_state    ON sessions(state, seen_at);
CREATE INDEX ix_agents_task       ON agents(task_id);
CREATE INDEX ix_decisions_proj    ON decisions(project_id, at DESC);
CREATE INDEX ix_approvals_pending ON approvals(task_id) WHERE decided_at IS NULL;
CREATE INDEX ix_repos_project     ON repos(project_id);
CREATE INDEX ix_questions_pending ON questions(project_id) WHERE answered_at IS NULL;

INSERT INTO gates(name,mode) VALUES
  ('guard-git','shadow'), ('guard-secret','shadow'),
  ('guard-worktree','shadow'), ('guard-deploy','shadow');
