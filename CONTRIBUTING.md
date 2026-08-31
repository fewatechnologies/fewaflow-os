# Contributing to FewaFlow OS

Thank you for helping improve FewaFlow.

## Before starting

1. Search existing issues and pull requests.
2. Open an issue before a large architectural change.
3. Keep pull requests focused on one problem.
4. Never include credentials, private transcripts, local databases, or
   organization-specific operational details.

## Local setup

```bash
git clone https://github.com/fewatechnologies/fewaflow-os.git
cd fewaflow-os
go test ./...
go vet ./...
```

The project requires Go 1.25 or newer. Some tests require permission to open a
loopback TCP listener. Preflight tests require at least 10 GB of free disk by
design.

## Pull requests

- Add or update tests for behavior changes.
- Run `gofmt` on changed Go files.
- Run `go test ./...` and `go vet ./...`.
- Explain user-visible behavior and operational risk.
- Include screenshots for meaningful dashboard changes.
- Preserve the distinction between operational safety nets and security
  controls.

## Commit messages

Use short, imperative messages with an optional area:

```text
feat(dashboard): add activity summary
fix(worktree): preserve registered ownership
docs: clarify local installation
```

## Reporting security issues

Do not open a public issue for vulnerabilities or exposed credentials. Follow
[SECURITY.md](SECURITY.md).
