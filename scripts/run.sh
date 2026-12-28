#!/usr/bin/env bash
set -euo pipefail

APP_BASENAME="OkBrainCC"
BUNDLE_ID_PROD="com.okbraincc.app"
BUNDLE_ID_DEV="com.okbraincc.app.dev"

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

ENV="dev"
MODE=""

for arg in "$@"; do
  case "$arg" in
    --prod) ENV="prod" ;;
    --dev)  ENV="dev" ;;
    *)
      if [[ -z "$MODE" ]]; then
        MODE="$arg"
      else
        echo "usage: $0 [run|--debug|--logs|--telemetry|--verify|--mock|--mock-verify] [--dev|--prod]" >&2
        exit 2
      fi
      ;;
  esac
done

MODE="${MODE:-run}"

if [[ "$ENV" == "dev" ]]; then
  APP_NAME="${APP_BASENAME}-Dev"
  BUNDLE_ID="$BUNDLE_ID_DEV"
  APP_URL="http://127.0.0.1:4772/"
else
  APP_NAME="$APP_BASENAME"
  BUNDLE_ID="$BUNDLE_ID_PROD"
  APP_URL="http://127.0.0.1:4771/"
fi

APP_BUNDLE="$ROOT_DIR/dist/$APP_NAME.app"
APP_BINARY="$APP_BUNDLE/Contents/MacOS/$APP_NAME"

# Never kill a running app or accidentally reuse a live instance for --mock.
if /usr/bin/pgrep -x "$APP_NAME" >/dev/null 2>&1; then
  echo "$APP_NAME is already running. Quit it from the menu bar before rebuilding." >&2
  exit 1
fi
"$ROOT_DIR/scripts/build.sh" "--$ENV"

open_app() {
  /usr/bin/open -n "$APP_BUNDLE"
  echo "Launched $APP_NAME (menu bar app) — Control Center: $APP_URL"
}

open_mock_app() {
  /usr/bin/open -n "$APP_BUNDLE" --args --mock-backups
  echo "Launched $APP_NAME in mock mode (menu bar app) — Control Center: $APP_URL"
}

case "$MODE" in
  run)
    open_app
    ;;
  --debug|debug)
    lldb -- "$APP_BINARY"
    ;;
  --logs|logs)
    open_app
    /usr/bin/log stream --info --style compact --predicate "process == \"$APP_NAME\""
    ;;
  --telemetry|telemetry)
    open_app
    /usr/bin/log stream --info --style compact --predicate "subsystem == \"$BUNDLE_ID\""
    ;;
  --verify|verify)
    open_app
    sleep 1
    pgrep -x "$APP_NAME" >/dev/null
    ;;
  --mock|mock)
    open_mock_app
    ;;
  --mock-verify|mock-verify)
    open_mock_app
    sleep 1
    pgrep -x "$APP_NAME" >/dev/null
    ;;
  *)
    echo "usage: $0 [run|--debug|--logs|--telemetry|--verify|--mock|--mock-verify] [--dev|--prod]" >&2
    exit 2
    ;;
esac
