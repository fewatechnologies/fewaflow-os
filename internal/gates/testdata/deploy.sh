#!/usr/bin/env bash
# Minimal deploy.sh fixture mirroring the pre-mortem's live data-loss path:
# a seeder run with --force against prod, plus a sibling script that no
# static path glob would ever cover.
set -euo pipefail

php artisan migrate --force
php artisan db:seed --class=ModuleSectorSeeder --force
php artisan tenants:migrate --force
bash scripts/rotate-keys.sh
