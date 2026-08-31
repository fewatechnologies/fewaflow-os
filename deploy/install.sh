#!/usr/bin/env bash
# Idempotent install: build fw, run it as an always-on user service, and expose
# it at http://nexus.local. Re-runnable; safe to run after every rebuild.
set -euo pipefail
export PATH="$PATH:/usr/local/go/bin:$HOME/go/bin"
REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

echo "==> build fw"
cd "$REPO"
install -d "$HOME/.local/bin"
go build -o "$HOME/.local/bin/fw" ./cmd/fw
# The plugin hooks call `fw` from PATH. Keep a bundled copy as well so users
# can opt into plugin-relative launchers without rebuilding the binary.
install -d "$HOME/.fewaflow/plugin/bin"
cp -r "$REPO/plugin/." "$HOME/.fewaflow/plugin/"
cp "$HOME/.local/bin/fw" "$HOME/.fewaflow/plugin/bin/fw"
"$HOME/.local/bin/fw" version >/dev/null && echo "    fw installed: $($HOME/.local/bin/fw version)"

echo "==> systemd user service (always on, survives reboot)"
install -Dm644 "$REPO/deploy/fewaflow.service" "$HOME/.config/systemd/user/fewaflow.service"
loginctl enable-linger "$USER" 2>/dev/null || true
systemctl --user daemon-reload
systemctl --user enable --now fewaflow
sleep 2
systemctl --user is-active fewaflow && echo "    fewaflow.service active"

echo "==> nginx @ nexus.local"
grep -q 'nexus.local' /etc/hosts || echo '127.0.0.1 nexus.local' | sudo tee -a /etc/hosts >/dev/null
sudo install -m644 "$REPO/deploy/nexus.local.conf" /etc/nginx/sites-available/nexus.local.conf
sudo ln -sf /etc/nginx/sites-available/nexus.local.conf /etc/nginx/sites-enabled/nexus.local.conf
sudo nginx -t
sudo systemctl reload nginx

echo "==> verify"
sleep 1
curl -fsS http://nexus.local/healthz && echo "  <- http://nexus.local is LIVE"
