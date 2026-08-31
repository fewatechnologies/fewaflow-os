package store

import _ "embed"

const SchemaVersion = 13

//go:embed migrations/001_init.sql
var migration001 string

//go:embed migrations/002_session_context.sql
var migration002 string

//go:embed migrations/003_guard_task.sql
var migration003 string

//go:embed migrations/004_task_lifecycle.sql
var migration004 string

//go:embed migrations/005_agent_steps.sql
var migration005 string

//go:embed migrations/006_org_chart_supervisor.sql
var migration006 string

//go:embed migrations/007_supervisor_extensions.sql
var migration007 string

//go:embed migrations/008_agent_identity_activity.sql
var migration008 string

//go:embed migrations/009_session_provider.sql
var migration009 string

//go:embed migrations/010_cleanup_internal_briefing_tasks.sql
var migration010 string

//go:embed migrations/011_activity_calendar_indexes.sql
var migration011 string

//go:embed migrations/012_clean_ide_prompt_titles.sql
var migration012 string

//go:embed migrations/013_owner_feedback_runs.sql
var migration013 string

var migrations = map[int]string{1: migration001, 2: migration002, 3: migration003, 4: migration004, 5: migration005, 6: migration006, 7: migration007, 8: migration008, 9: migration009, 10: migration010, 11: migration011, 12: migration012, 13: migration013}
