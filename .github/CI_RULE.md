# CI/CD rule

Fewa Technologies rule from 2026-12-07, approved by Roshan (Teams task #908).
GitHub Actions stopped running jobs because of a billing limit. Checks now run on
fewa-tech-main, and GitHub Actions is used only where it is still worth it.

This is an **app** repo.

- **No GitHub Actions.** `.github/workflows/` is empty on purpose. Don't add workflows back.
- Checks run on fewa-tech-main **before every push to main and before every store build**:
  `fewa-app-check <repo-dir>` runs `flutter pub get`, `flutter analyze` and `flutter test`, plus
  `.github/checks/local.sh` when the repo has one.
- The old workflow files are kept in `.github/checks/` for reference only; GitHub never runs them.
- Store builds and releases are made locally.
