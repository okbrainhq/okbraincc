#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
APP_BASENAME="OkBrainCC"
DEV_APP_NAME="${APP_BASENAME}-Dev"
PROD_APP_NAME="$APP_BASENAME"
SCHEDULER_TEST_DIR="$(mktemp -d)"
MOCK_APP_STARTED="0"
SKIP_LAUNCH="0"
for arg in "$@"; do
  case "$arg" in
    --no-launch) SKIP_LAUNCH="1" ;;
    *) echo "Unknown argument: $arg" >&2; exit 2 ;;
  esac
done
TEST_HOME="$ROOT_DIR/.build/test-home"
SWIFTPM_CACHE="$ROOT_DIR/.build/swiftpm-cache"
SWIFTPM_FLAGS=(--disable-sandbox --cache-path "$SWIFTPM_CACHE")

export HOME="$TEST_HOME"
export CLANG_MODULE_CACHE_PATH="$ROOT_DIR/.build/clang-module-cache"
mkdir -p "$HOME"
mkdir -p "$CLANG_MODULE_CACHE_PATH"
mkdir -p "$SWIFTPM_CACHE"

cleanup() {
  rm -rf "$SCHEDULER_TEST_DIR"
  if [ "$MOCK_APP_STARTED" = "1" ]; then
    pkill -x "$DEV_APP_NAME" >/dev/null 2>&1 || true
    pkill -x "$PROD_APP_NAME" >/dev/null 2>&1 || true
  fi
}
trap cleanup EXIT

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
  for script in setup.sh local_ai.py; do
    cmp "$ROOT_DIR/scripts/deploy/LocalAI/$script" "$app_bundle/Contents/Resources/LocalAI/$script"
  done
  for asset in index.html style.css app.js assets/jetbrains-mono.woff2; do
    cmp "$ROOT_DIR/Resources/WebUI/$asset" "$app_bundle/Contents/Resources/WebUI/$asset"
  done
  /usr/bin/plutil -lint "$info_plist" >/dev/null
  test "$(/usr/libexec/PlistBuddy -c 'Print :CFBundleIconFile' "$info_plist")" = "$app_name"
  test "$(/usr/libexec/PlistBuddy -c 'Print :CFBundleIdentifier' "$info_plist")" = "$bundle_id"
  test "$(/usr/libexec/PlistBuddy -c 'Print :AppEnvironment' "$info_plist")" = "${3:-}"
  test "$(/usr/libexec/PlistBuddy -c 'Print :LSUIElement' "$info_plist")" = "true"
}

section "Swift package build"
swift build "${SWIFTPM_FLAGS[@]}" >/dev/null

section "Swift package tests"
if [ -d "$ROOT_DIR/Tests" ] && find "$ROOT_DIR/Tests" -type f -name '*.swift' | grep -q .; then
  swift test "${SWIFTPM_FLAGS[@]}"
else
  echo "No SwiftPM test target found; skipping swift test."
fi

section "Local AI setup console verification (fake commands)"
swiftc -parse-as-library -module-cache-path "$CLANG_MODULE_CACHE_PATH" \
  "$ROOT_DIR/Sources/OkBrainCC/Support/AppEnvironment.swift" \
  "$ROOT_DIR/Sources/OkBrainCC/Services/LocalAI.swift" \
  "$ROOT_DIR/Sources/OkBrainCC/Services/LocalAISetupStream.swift" \
  "$ROOT_DIR/Sources/OkBrainCC/Services/LocalAIServerStream.swift" \
  "$ROOT_DIR/Sources/OkBrainCC/Stores/LocalAIStore.swift" \
  "$ROOT_DIR/scripts/verify_local_ai_setup.swift" \
  -o "$SCHEDULER_TEST_DIR/verify_local_ai_setup"
"$SCHEDULER_TEST_DIR/verify_local_ai_setup"

section "Local AI headless verification"
/usr/bin/python3 "$ROOT_DIR/scripts/test-local-ai.py" "$(swift build "${SWIFTPM_FLAGS[@]}" --show-bin-path)/$APP_BASENAME"

section "Backup scheduler verification"
cp "$ROOT_DIR/scripts/verify_scheduler.swift" "$SCHEDULER_TEST_DIR/main.swift"
swiftc -module-cache-path "$CLANG_MODULE_CACHE_PATH" \
  "$ROOT_DIR/Sources/OkBrainCC/Support/AppEnvironment.swift" \
  "$ROOT_DIR/Sources/OkBrainCC/Models/BackupModels.swift" \
  "$SCHEDULER_TEST_DIR/main.swift" \
  -o "$SCHEDULER_TEST_DIR/verify_scheduler"
"$SCHEDULER_TEST_DIR/verify_scheduler"

section "DB maintenance verification"
bash "$ROOT_DIR/scripts/test-db-maintenance.sh"

section "Web server & loopback security verification"
/usr/bin/python3 "$ROOT_DIR/scripts/test-web-server.py" "$(swift build "${SWIFTPM_FLAGS[@]}" --show-bin-path)/$APP_BASENAME"

section "Shell syntax checks"
while IFS= read -r script; do
  bash -n "$script"
done < <(find "$ROOT_DIR/scripts" -type f -name '*.sh' | sort)

section "Dev app bundle build"
"$ROOT_DIR/scripts/build.sh" --dev >/dev/null

section "Backup deploy scripts"
test ! -e "$ROOT_DIR/Sources/OkBrainCC/Resources/BackupAgent"
test -f "$ROOT_DIR/scripts/deploy/BackupAgent/backup-prodbox.sh"
test -f "$ROOT_DIR/scripts/deploy/BackupAgent/backup-prodbox-sandbox.sh"
test -f "$ROOT_DIR/scripts/deploy/BackupAgent/restore-prodbox.sh"
test -f "$ROOT_DIR/scripts/deploy/BackupAgent/restore-prodbox-sandbox.sh"

section "Dev app bundle contents"
verify_bundle "$DEV_APP_NAME" "com.okbraincc.app.dev" "dev"

section "Prod app bundle build"
"$ROOT_DIR/scripts/build.sh" --prod >/dev/null

section "Prod app bundle contents"
verify_bundle "$PROD_APP_NAME" "com.okbraincc.app" "prod"

if [ "$SKIP_LAUNCH" = "0" ]; then
section "Mock dev app launch via run.sh"
pkill -x "$DEV_APP_NAME" >/dev/null 2>&1 || true
"$ROOT_DIR/scripts/run.sh" --mock-verify --dev
MOCK_APP_STARTED="1"

section "Mock prod app launch via run.sh"
pkill -x "$PROD_APP_NAME" >/dev/null 2>&1 || true
"$ROOT_DIR/scripts/run.sh" --mock-verify --prod
MOCK_APP_STARTED="1"

fi

echo "Tests passed"
