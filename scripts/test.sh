#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
APP_BASENAME="OkBrainCC"
DEV_APP_NAME="${APP_BASENAME}-Dev"
PROD_APP_NAME="$APP_BASENAME"
# Both modes run only isolated mock processes, never launch an app or use pkill.
for arg in "$@"; do
  case "$arg" in
    --no-launch) ;;
    *) echo "Unknown argument: $arg" >&2; exit 2 ;;
  esac
done
TEST_HOME="$(mktemp -d)"
trap 'rm -rf "$TEST_HOME"' EXIT
export HOME="$TEST_HOME" PYTHONDONTWRITEBYTECODE=1
export PATH="$PATH:/opt/homebrew/bin:/usr/local/go/bin:/usr/local/bin"
export GOCACHE="$ROOT_DIR/.build/go-cache" GOTOOLCHAIN=local GOPROXY=off
export CLANG_MODULE_CACHE_PATH="$ROOT_DIR/.build/clang-module-cache"
unset OKBRAINCC_LOCAL_AI_HOME OKBRAINCC_ENV OKBRAINCC_BACKUP_MOCK OKBRAINCC_PORT
cd "$ROOT_DIR"

section() {
  printf '\n==> %s\n' "$1"
}

verify_bundle() {
  local app_name="$1"
  local bundle_id="$2"
  local app_bundle="$ROOT_DIR/dist/$app_name.app"
  local app_binary="$app_bundle/Contents/MacOS/$app_name"
  local info_plist="$app_bundle/Contents/Info.plist"
  local app_icon="$app_bundle/Contents/Resources/$app_name.icns"
  local backup_agent_dir="$app_bundle/Contents/Resources/BackupAgent"
  local deploy_backup_agent_dir="$ROOT_DIR/scripts/deploy/BackupAgent"

  test -d "$app_bundle"
  test -x "$app_binary"
  test -x "$app_bundle/Contents/MacOS/okbrainccd"
  codesign --verify --deep --strict "$app_bundle"
  test -f "$info_plist"
  test -f "$app_icon"
  test -f "$backup_agent_dir/backup-prodbox.sh"
  test -f "$backup_agent_dir/backup-prodbox-sandbox.sh"
  test -f "$backup_agent_dir/restore-prodbox.sh"
  test -f "$backup_agent_dir/restore-prodbox-sandbox.sh"
  cmp "$deploy_backup_agent_dir/backup-prodbox.sh" "$backup_agent_dir/backup-prodbox.sh"
  cmp "$deploy_backup_agent_dir/backup-prodbox-sandbox.sh" "$backup_agent_dir/backup-prodbox-sandbox.sh"
  cmp "$deploy_backup_agent_dir/restore-prodbox.sh" "$backup_agent_dir/restore-prodbox.sh"
  cmp "$deploy_backup_agent_dir/restore-prodbox-sandbox.sh" "$backup_agent_dir/restore-prodbox-sandbox.sh"
  for script in db-maintenance.py db-retention.py db-maintenance-dry-run.sh db-maintenance-apply.sh db-maintenance-vacuum.sh; do
    cmp "$deploy_backup_agent_dir/$script" "$backup_agent_dir/$script"
  done
  cmp "$ROOT_DIR/scripts/deploy/LocalAI/local_ai.py" "$app_bundle/Contents/Resources/LocalAI/local_ai.py"
  for asset in index.html style.css app.js observability.js assets/jetbrains-mono.woff2; do
    cmp "$ROOT_DIR/Resources/WebUI/$asset" "$app_bundle/Contents/Resources/WebUI/$asset"
  done
  /usr/bin/plutil -lint "$info_plist" >/dev/null
  test "$(/usr/libexec/PlistBuddy -c 'Print :CFBundleIconFile' "$info_plist")" = "$app_name"
  test "$(/usr/libexec/PlistBuddy -c 'Print :CFBundleIdentifier' "$info_plist")" = "$bundle_id"
  test "$(/usr/libexec/PlistBuddy -c 'Print :AppEnvironment' "$info_plist")" = "${3:-}"
  test "$(/usr/libexec/PlistBuddy -c 'Print :LSUIElement' "$info_plist")" = "true"
  /usr/bin/python3 "$ROOT_DIR/scripts/test-web-server.py" --menu "$app_bundle/Contents/MacOS/okbrainccd" "$3"
}

section "Go backend and scheduler tests"
go test -race ./...
go build -o "$TEST_HOME/okbrainccd" .

section "Web server & loopback security verification"
/usr/bin/python3 "$ROOT_DIR/scripts/test-web-server.py" "$TEST_HOME/okbrainccd"

section "Local AI headless mock verification"
/usr/bin/python3 "$ROOT_DIR/scripts/test-local-ai.py" "$TEST_HOME/okbrainccd"

section "DB maintenance fixtures"
python3 "$ROOT_DIR/scripts/test-db-maintenance.py"

section "Shell syntax checks"
while IFS= read -r script; do
  bash -n "$script"
done < <(find "$ROOT_DIR/scripts" -type f -name '*.sh' | sort)

section "Dev and prod bundle builds and contents"
"$ROOT_DIR/scripts/build.sh" --dev >/dev/null
verify_bundle "$DEV_APP_NAME" "com.okbraincc.app.dev" "dev"
"$ROOT_DIR/scripts/build.sh" --prod >/dev/null
verify_bundle "$PROD_APP_NAME" "com.okbraincc.app" "prod"

echo "Tests passed"
