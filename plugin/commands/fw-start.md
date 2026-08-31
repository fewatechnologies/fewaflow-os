---
description: Bootstrap this session — bind to its project, list unclaimed work, begin.
---

Begin a FewaFlow work session for the current project.

Your session is already registered with the daemon (the SessionStart hook did that). Now:

1. Read this project's **unclaimed tasks** from the daemon: `curl -s http://nexus.local/api/state` and filter `tasks` to `status:"unclaimed"` for your bound project. (Or check the Inbox on the dashboard.)
2. For each task you pick up: size it → select a gear (Gear 1 direct / Gear 2 squad / Gear 3 fleet) → work it per the fewaflow skill.
3. If you hit a decision you must not make alone, write a **question** for the owner rather than guessing.
4. Keep the board honest — a task that isn't moving is not "in progress".

Follow the `fewaflow` skill for the full contract (gears, gates, priority order, deterministic-first).
