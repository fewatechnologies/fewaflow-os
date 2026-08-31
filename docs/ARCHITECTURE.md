# Architecture

FewaFlow OS is a local orchestration service for AI-assisted software work.
Its central design choice is that the service owns workflow state while agent
sessions are disposable workers.

## Components

### `fw` CLI and daemon

The `fw` binary provides the daemon, lifecycle hooks, health checks, task and
agent commands, worktree helpers, and operational gates. `fw serve` listens on
`127.0.0.1:4601` by default.

### SQLite store

SQLite stores projects, repositories, tasks, sessions, agents, reviews,
questions, usage, and gate state. Schema migrations are embedded in the Go
binary and applied during startup.

### Dashboard and API

The daemon serves a dependency-free dashboard and JSON API. The dashboard
shows project activity, task lifecycle, agent reports, telemetry, commit
history, usage summaries, and system health.

### Integrations

Codex and Claude Code hooks report session lifecycle and prompt activity to the
daemon. Other runners can use the same CLI or HTTP endpoints.

### Operational gates

Gates inspect commands and context for common mistakes involving Git staging,
secrets, deployment, worktree ownership, and task tracking. They are safety
nets running at the same user privilege as the agent—not a security boundary.

## Data flow

```text
agent starts
    │
    ├─ session hook registers the session
    ├─ prompt hook creates or reuses a task
    ├─ agent reports checkpoints and branch state
    ├─ tool hooks evaluate operational gates
    └─ review feedback updates the persistent task lifecycle

daemon
    ├─ serializes state changes
    ├─ observes session liveness
    ├─ collects local telemetry and Git activity
    ├─ serves the dashboard and API
    └─ records owner decisions and review outcomes
```

## Project identity

A FewaFlow project is a container directory, not necessarily a single Git
repository. A project may contain zero, one, or several repositories. Sessions
bind to the nearest registered project and record repository context when one
exists.

## Design boundaries

- Local-first; no hosted control plane is required.
- The daemon never silently becomes a production security boundary.
- AI agents report work, but human review and repository controls remain
  authoritative.
- Provider quota percentages and local token totals are distinct metrics.
- State migrations and APIs should remain backward-aware as the project moves
  toward 1.0.
