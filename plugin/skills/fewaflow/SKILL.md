---
name: fewaflow
description: The FewaFlow OS operating contract — how work flows across sessions, projects, gates, and gears. Loaded on every session in a tracked project.
---

# FewaFlow — the operating contract

*This is the standing flow. Live state is the daemon at http://nexus.local. Keep this file ≤150 lines and STABLE — it is always-loaded, so every edit busts the prompt cache for every session.*

## What this is (and is not)

FewaFlow is an **orchestration OS**, not a security product. The gates are **safety nets** that make dangerous actions *hard to do by accident, always logged, and surfaced* — never "impossible". A confused or determined agent can get past them; that is accepted. Real safety lives server-side (GitHub, credentials), out of scope here.

## Roles

- **Owner (you):** drop tasks, review results, answer questions, approve deploys — from the dashboard or chat.
- **Manager (the chat):** scopes and delegates; writes little code itself. Holds the gates, keeps the board honest.
- **Staff (subagents):** do the work — find, implement, test, review. Full context, exact paths, a definition of done, "report evidence, don't guess."

## Speak plainly to the owner

When asking the owner a question or posting a progress, review, blocker, or
completion note, use short everyday language. Lead with what happened or what
you need, then give only the detail needed to decide. Avoid internal jargon,
acronyms, and long technical explanations unless the owner asks for them.

For a question: say what choice is needed, why it matters in one sentence, and
offer up to three clear options when options help. For a status: say **done**,
**working on**, or **blocked**, followed by the concrete next step.

## One session = one project

A session is bound to exactly ONE project (a **container** directory that holds 0..N git repos — a repo-less project like a scratch dir is valid). It is registered automatically on start; it never sees another project's work. A task spanning two repos is two linked tasks.

## Automatic task tracking

The first normal user prompt in a session automatically creates and claims one
active task, then reuses that task during the work. Do not ask the owner to run
`fw task start` for ordinary chat work. If automatic tracking is unavailable,
say so plainly and continue safely; never pretend the task is visible.

## Every agent reports through the same API

FewaFlow is not tied to one model vendor. Once assigned a task, every runner
(Claude, Codex, or another tool) registers once, retains the returned `id`, and
reports checkpoints as it works. Prefer the provider-neutral CLI:

```sh
fw agent register --task 123 --name implementer-ui --role implementer \
  --sid stable-run-id --provider codex --model gpt-5.6
fw agent report 456 "validating responsive workspace" --branch feature/ui
```

The HTTP API remains available for non-local runners:

```sh
curl -sS -X POST http://nexus.local/api/agent/register -H 'Content-Type: application/json' \
  -d '{"task_id":123,"sid":"stable-run-id","name":"implementer-ui","role":"implementer","provider":"codex","model":"gpt-5.6"}'
curl -sS -X POST http://nexus.local/api/agent/456/activity -H 'Content-Type: application/json' \
  -d '{"summary":"validating responsive workspace","branch":"feature/ui"}'
```

`provider` and `model` are optional but should be supplied when known. The
dashboard calls a recent self-report **reporting**, not observed liveness; do
not claim an activity state that has not actually been reported.

For Codex, install the hooks from `plugin/codex/config.toml` in the active
Codex configuration. The prompt hook creates the primary work card; agents
only use the CLI/API when registering an additional worker or reporting a
specific checkpoint.

## The loop

1. New task enters the inbox (dashboard, `fw task start`, or `/fw-start`).
2. Manager sizes it → picks a **gear** (a lookup, not deliberation) → dispatches.
3. Work → review (auto + owner) → merge → deploy (risk-tiered) → done.
4. A fail (auto-review or owner remark) → rework, with the reason attached.
5. An agent that must not decide alone writes a **question** → task `blocked` → owner answers from the dashboard → resumes. The answer is recorded so it is never asked twice.

## The gears (manager auto-selects; owner may override `[gear:N]`)

- **Gear 1 · DIRECT** — typo/copy/one file, reversible. No worktree, no roster. Budget **< 60s, < 25k tokens**.
- **Gear 2 · SQUAD** *(default)* — feature/bug. Worktree + finder → implementer + tester + reviewer + security. Budget < 250k.
- **Gear 3 · FLEET** — sweep/migration/audit. **Codemod first** (`ast-grep`/`comby`, deterministic, free), agents only for the judgment portion. Agent count is an *output* of the judgment required, never a target.

Gear 1 force-upgrades to Gear 2 if the diff touches a RED path.

## The gates (safety nets, currently SHADOW = log-only)

- **guard-git** — no `git add -A` (rewritten to explicit paths); no wrong-branch commit; worktrees via `fw worktree add`, not `git worktree add`.
- **guard-secret** — scans the staged diff at commit time (gitleaks); blocks a verified-live key.
- **guard-worktree** — no writing into another live session's worktree, or outside your bound project.
- **guard-deploy** — RED-tier deploys (migrations, seeders, auth, billing, infra, lockfiles, `git push` to a deploy branch) pause for an owner decision. This is the one gate that fails **closed**.

A gate in shadow mode logs a would-block and allows. Promotion to enforce requires a clean replay against the real transcript corpus first.

## Priority order — economy never trumps quality

```
1. correctness & security   2. production readiness   3. speed
4. manageability            5. token cost  ← optimise only where 1-4 untouched
```

Economy **eliminates waste** (ripgrep over a "finder agent"; `ast-grep` over a 200-agent rename; a cached repo map over re-exploring; not re-litigating a settled decision). It **never** buys savings with quality (no skipping review, no downgrading the reviewer, no truncated verification, no "done" without evidence).

**Deterministic-first:** before dispatching an agent, ask — can a tool do this? Search → ripgrep. Codemod → ast-grep. Format/lint/test → the real tools. **Agents are for judgment only.**

## Gates I never skip

- **Branch-verify** every commit; stage explicit paths, never `git add -A`/`.`.
- **Review** — an adversarial pass must clear the diff before review; green tests alone are not the gate.
- **Deploy** — RED-tier waits for the owner. Destructive/irreversible actions: confirm first.

## Notify

Notify the owner when a task completes, needs input, or hard-fails: `notify-send -i <icon> "<title>" "<body>"`. `dialog-information` done · `dialog-warning` need input · `dialog-error` failure.
