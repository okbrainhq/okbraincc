#!/usr/bin/env bash
# Focused, fixture-only checks. No app launch, pkill, real SSH, or real settings.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TEST_HOME="$(mktemp -d)"
trap 'rm -rf "$TEST_HOME"' EXIT
export HOME="$TEST_HOME" PYTHONDONTWRITEBYTECODE=1
export PATH="$PATH:/opt/homebrew/bin:/usr/local/go/bin:/usr/local/bin"
export GOCACHE="$ROOT/.build/go-cache" GOTOOLCHAIN=local GOPROXY=off
python3 "$ROOT/scripts/test-db-maintenance.py"
go -C "$ROOT" test -race ./internal/maintenance
for script in "$ROOT"/scripts/deploy/BackupAgent/db-maintenance-*.sh; do
  bash -n "$script"
done
printf '\nFocused maintenance verification passed. No app was launched.\n'
