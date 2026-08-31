# FewaFlow OS

**A local-first orchestration control plane for AI coding agents.**

[![CI](https://github.com/fewatechnologies/fewaflow-os/actions/workflows/ci.yml/badge.svg)](https://github.com/fewatechnologies/fewaflow-os/actions/workflows/ci.yml)
[![License](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)

FewaFlow OS helps developers coordinate AI-assisted software work across
projects, repositories, sessions, branches, worktrees, and review cycles. It
runs locally as a single Go service backed by SQLite and provides a live web
dashboard for the work your agents are doing.

FewaFlow is designed for developers using tools such as Codex and Claude Code
who need more structure than disconnected chat sessions. The service owns the
workflow; chats and agents remain disposable workers that can register, claim
tasks, report progress, request review, and resume earlier work.

> [!IMPORTANT]
> FewaFlow's gates are operational safety nets, not security boundaries. They
> help prevent accidental mistakes, record important actions, and surface risks
> to the owner. Enforce real security in Git hosting, CI, credentials, and
> production infrastructure.

## Why FewaFlow?

AI coding tools are powerful, but multi-session work can quickly become hard to
follow:

- Which agent is working on which task?
- What branch or worktree owns the change?
- Are tests complete and is the result ready for review?
- Did a session disappear before recording its progress?
- Which projects are active, blocked, or waiting for an owner decision?
- How much local activity, token usage, and API-equivalent cost was recorded?

FewaFlow gives those questions one local source of truth.

## Features

- **Local-first and self-hosted** — your workflow state stays on your machine.
- **Single Go binary** — no application runtime or frontend build pipeline.
- **SQLite state** — lightweight local persistence with migrations.
- **Live dashboard** — projects, tasks, sessions, agents, reviews, and health.
- **Agent-neutral reporting** — integrations for Codex, Claude Code, and custom
  runners through a CLI and HTTP API.
- **Persistent task lifecycle** — inbox, active work, review, rework, and done.
- **Git and worktree awareness** — associate work with repositories, branches,
  and isolated worktrees.
- **Review workflows** — owner feedback, automated checks, and resumable rework.
- **Operational gates** — Git, secret, deploy, task, and worktree safety nets.
- **Activity telemetry** — commit calendar, token totals, API-equivalent cost,
  and daily/weekly/monthly summaries.
- **Protected streaks** — one missed activity day freezes a streak; two reset it.
- **Recovery tools** — health checks, liveness tracking, append-oriented events,
  and rebuildable local state.

## Architecture

```text
Codex / Claude Code / custom agents
              │ lifecycle hooks + HTTP
              ▼
       FewaFlow daemon (`fw serve`)
              │
       ┌──────┼───────────┐
       ▼      ▼           ▼
    SQLite  Dashboard   Safety gates
             :4601      and worktrees
```

The daemon is the local control plane. It tracks projects, tasks, sessions,
agents, review state, telemetry, and liveness. Integrations report small events
to the daemon instead of writing directly to the database.

See [Architecture](docs/ARCHITECTURE.md) for more detail.

## Requirements

- Linux
- Go 1.25 or newer
- Git
- `systemd --user` for the background-service installation
- Nginx for the optional `http://nexus.local` hostname
- `gitleaks` for secret scanning by `guard-secret`

## Quick start

Clone and build:

```bash
git clone https://github.com/fewatechnologies/fewaflow-os.git
cd fewaflow-os
go build -o ./bin/fw ./cmd/fw
./bin/fw version
```

Run the daemon in the foreground:

```bash
./bin/fw serve
```

Open <http://127.0.0.1:4601>.

For a persistent Linux installation with `systemd --user` and the
`nexus.local` Nginx route:

```bash
./deploy/install.sh
```

The installer writes the binary to `~/.local/bin/fw`, installs the user
service, and configures the local Nginx hostname. Review the script before
running it because the Nginx and hosts-file steps use `sudo`.

## Basic commands

```bash
fw version
fw serve
fw doctor
fw doctor --selftest
fw task start "Improve dashboard responsiveness"
fw worktree list /path/to/repository
fw panic      # immediately disable operational gates
fw unpanic
```

Agent reporting:

```bash
fw agent register --task 123 --name implementer-ui --role implementer \
  --sid stable-run-id --provider codex --model gpt-5.6

fw agent report 456 "validating responsive workspace" --branch feature/ui
```

## Integrations

### Codex

Merge the lifecycle hooks in [`plugin/codex/config.toml`](plugin/codex/config.toml)
into the active Codex project configuration. The `fw` binary must be on `PATH`.

### Claude Code

The plugin under [`plugin/`](plugin/) contains lifecycle hooks, commands, and
the FewaFlow operating skill. The installation script stages the plugin at
`~/.fewaflow/plugin`; it does not silently change Claude Code's global plugin
configuration. Start Claude Code with the staged plugin explicitly:

```bash
claude --plugin-dir "$HOME/.fewaflow/plugin"
```

The plugin hooks call `fw`, so ensure `~/.local/bin` is on `PATH`. Claude Code's
plugin manager can also be used to register the directory permanently.

## Development

```bash
go test ./...
go vet ./...
```

Some daemon tests open a loopback listener. Run them in an environment that
allows local TCP listeners. Preflight tests also intentionally require at least
10 GB of free disk.

Please read [CONTRIBUTING.md](CONTRIBUTING.md) before opening a pull request.

## Project status

FewaFlow OS is early-stage software. APIs, installation steps, and storage
schemas may change before a stable 1.0 release. Issues, design discussions, and
focused pull requests are welcome.

## Security

Do not report vulnerabilities or accidentally exposed credentials in a public
issue. Follow [SECURITY.md](SECURITY.md) and use GitHub's private security
advisory flow.

## License

Licensed under the [Apache License 2.0](LICENSE).
