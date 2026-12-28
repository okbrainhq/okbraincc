#!/usr/bin/env bash
set -euo pipefail

APP_BASENAME="OkBrainCC"
BUNDLE_ID_PROD="com.okbraincc.app"
BUNDLE_ID_DEV="com.okbraincc.app.dev"
export PATH="$PATH:/opt/homebrew/bin:/usr/local/go/bin:/usr/local/bin"
export GOTOOLCHAIN=local

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DIST_DIR="$ROOT_DIR/dist"
SWIFTPM_CACHE="$ROOT_DIR/.build/swiftpm-cache"
SWIFTPM_FLAGS=(--disable-sandbox --cache-path "$SWIFTPM_CACHE")
BACKUP_AGENT_SOURCE="$ROOT_DIR/scripts/deploy/BackupAgent"
APP_ICON_SYMBOL="server.rack"

ENV="dev"
for arg in "$@"; do
  case "$arg" in
    --prod) ENV="prod" ;;
    --dev)  ENV="dev" ;;
  esac
done

if [[ "$ENV" == "dev" ]]; then
  APP_NAME="${APP_BASENAME}-Dev"
  PLIST="$ROOT_DIR/Info-Dev.plist"
  BUNDLE_ID="$BUNDLE_ID_DEV"
else
  APP_NAME="$APP_BASENAME"
  PLIST="$ROOT_DIR/Info.plist"
  BUNDLE_ID="$BUNDLE_ID_PROD"
fi

APP_BUNDLE="$DIST_DIR/$APP_NAME.app"
APP_CONTENTS="$APP_BUNDLE/Contents"
APP_MACOS="$APP_CONTENTS/MacOS"
APP_RESOURCES="$APP_CONTENTS/Resources"
APP_BINARY="$APP_MACOS/$APP_NAME"
INFO_PLIST="$APP_CONTENTS/Info.plist"
APP_ICON_NAME="$APP_NAME"
APP_ICON="$APP_RESOURCES/$APP_ICON_NAME.icns"

cd "$ROOT_DIR"
mkdir -p "$SWIFTPM_CACHE"
swift build "${SWIFTPM_FLAGS[@]}"
BIN_DIR="$(swift build "${SWIFTPM_FLAGS[@]}" --show-bin-path)"
# Keep the SwiftPM executable usable for local-ai and for debugging outside a bundle.
go build -o "$BIN_DIR/okbrainccd" .

rm -rf "$APP_BUNDLE"
mkdir -p "$APP_MACOS"
mkdir -p "$APP_RESOURCES"
cp "$BIN_DIR/$APP_BASENAME" "$APP_BINARY"
cp "$BIN_DIR/okbrainccd" "$APP_MACOS/okbrainccd"
chmod +x "$APP_BINARY"
cp -R "$BACKUP_AGENT_SOURCE" "$APP_RESOURCES/BackupAgent"
mkdir -p "$APP_RESOURCES/LocalAI"
cp "$ROOT_DIR/scripts/deploy/LocalAI/local_ai.py" "$APP_RESOURCES/LocalAI/"
cp -R "$ROOT_DIR/Resources/WebUI" "$APP_RESOURCES/WebUI"
mkdir -p "$ROOT_DIR/.build/clang-module-cache"
/usr/bin/swift -module-cache-path "$ROOT_DIR/.build/clang-module-cache" "$ROOT_DIR/scripts/generate_app_icon.swift" "$APP_ICON" "$APP_ICON_SYMBOL"

cp "$PLIST" "$INFO_PLIST"

# Ensure the executable name and bundle identifier match the chosen environment.
/usr/libexec/PlistBuddy -c "Set :CFBundleExecutable $APP_NAME" "$INFO_PLIST" >/dev/null
/usr/libexec/PlistBuddy -c "Set :CFBundleIdentifier $BUNDLE_ID" "$INFO_PLIST" >/dev/null

export CODE_SIGNING_ALLOWED=NO
export CODE_SIGN_IDENTITY="-"
codesign --force --sign - --timestamp=none "$APP_MACOS/okbrainccd"
codesign --force --sign - --timestamp=none "$APP_BUNDLE"

echo "Built $APP_BUNDLE (env=$ENV)"
