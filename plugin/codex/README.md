# Codex integration

Merge [`config.toml`](config.toml) into the Codex project configuration. The
`SessionStart` hook registers Codex with the FewaFlow daemon and supplies the
exact command needed to bind the first task:

```sh
fw task start --session <session-id-from-hook-context> "Short task title"
```

This explicit session form is intentional. Codex gives hooks a stable session
ID, but a later shell command does not inherit it as an environment variable.
It avoids depending on Codex transcript files, which are not a stable hook
interface.
