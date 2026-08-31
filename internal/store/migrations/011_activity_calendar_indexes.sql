-- The dashboard polls the provider-neutral 366-day calendar every four
-- seconds. These indexes keep each bounded timestamp rollup proportional to
-- the visible year instead of the lifetime history of the installation.
CREATE INDEX IF NOT EXISTS ix_events_at ON events(at);
CREATE INDEX IF NOT EXISTS ix_tasks_created_at ON tasks(created_at);
CREATE INDEX IF NOT EXISTS ix_tasks_claimed_at ON tasks(claimed_at) WHERE claimed_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS ix_tasks_review_at ON tasks(review_at) WHERE review_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS ix_tasks_done_at ON tasks(done_at) WHERE done_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS ix_sessions_started_at ON sessions(started_at);
CREATE INDEX IF NOT EXISTS ix_sessions_seen_at ON sessions(seen_at);
CREATE INDEX IF NOT EXISTS ix_agents_started_at ON agents(started_at);
CREATE INDEX IF NOT EXISTS ix_agents_activity_at ON agents(last_activity_at) WHERE last_activity_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS ix_agents_ended_at ON agents(ended_at) WHERE ended_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS ix_master_log_at ON master_log(at);
