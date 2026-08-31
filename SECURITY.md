# Security Policy

## Supported versions

FewaFlow OS is currently pre-1.0. Security fixes are applied to the latest
published version and the `main` branch.

## Reporting a vulnerability

Please use GitHub's private vulnerability reporting or security advisory flow
for this repository. Do not include credentials, private repository content,
transcripts, or production details in a public issue.

Include:

- the affected version or commit;
- clear reproduction steps;
- expected and actual behavior;
- the potential impact; and
- a suggested mitigation, if available.

## Security boundary

FewaFlow runs locally with the same operating-system privileges as the user and
the coding agents it coordinates. Its Git, secret, deployment, task, and
worktree gates reduce accidental mistakes and improve visibility; they do not
provide privilege isolation.

Use Git hosting protections, restricted credentials, CI policies, isolated
environments, backups, and production access controls as the authoritative
security layer.
