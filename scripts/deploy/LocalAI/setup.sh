#!/bin/bash
# Install only into the Local AI state directory; no brew, shell profile, or system pip.
set -euo pipefail
umask 077
root="$1"
here="$(dirname "$0")"
# GUI reads the stage ID for its failure callout. CLI users see just the description.
stage() {
  if [[ "${OKBRAINCC_SETUP_CONSOLE:-}" == 1 ]]; then printf 'OKBRAINCC_SETUP_STAGE=%s\n' "$1"; fi
  printf '%s\n' "$2"
}
stage prepare 'Preparing the private runtime directory…'
[[ "$(/usr/bin/uname -m)" == arm64 ]] || { echo 'MLX needs native Apple silicon.' >&2; exit 1; }
mkdir -p "$root"
export UV_CACHE_DIR="$root/cache/uv" UV_PYTHON_INSTALL_DIR="$root/python"
export UV_NO_CONFIG=1 UV_NO_PROGRESS=1 UV_KEYRING_PROVIDER=disabled NO_COLOR=1
uv="$root/uv-0.11.14"
child=''
staging=''
cleanup() { if [[ -n "$staging" ]]; then rm -rf "$staging"; fi; }
stop() { if [[ -n "$child" ]]; then kill "$child" 2>/dev/null || true; wait "$child" || true; fi; exit 1; }
trap cleanup EXIT
trap stop HUP INT TERM
run() { "$@" & child=$!; wait "$child"; child=''; }
if [[ ! -x "$uv" ]]; then
  stage downloadUV 'Downloading the pinned Astral uv executable (may take a few minutes)…'
  staging="$(mktemp -d "$root/.uv.XXXXXXXX")"
  archive="$staging/uv.tar.gz"
  run /usr/bin/curl --disable --fail --location --silent --show-error --proto '=https' --proto-redir '=https' \
    --connect-timeout 15 --max-time 300 --output "$archive" \
    https://github.com/astral-sh/uv/releases/download/0.11.14/uv-aarch64-apple-darwin.tar.gz
  stage verifyUV 'Verifying the uv download checksum…'
  printf '%s  %s\n' 4333af5c0730d94323a7819bbdf87ce92dd07fc857d67fff0059e0fca31b5c02 "$archive" | /usr/bin/shasum -a 256 -c -
  stage unpackUV 'Unpacking uv into the private runtime…'
  /usr/bin/tar -xOzf "$archive" uv-aarch64-apple-darwin/uv > "$staging/uv"
  chmod 700 "$staging/uv"
  mv "$staging/uv" "$uv"
  cleanup
  staging=''
else
  echo 'Using the existing pinned uv executable.'
fi
if [[ ! -x "$root/venv/bin/python" ]]; then
  stage python 'Preparing managed Python 3.12 and creating the private environment (may download Python)…'
  run "$uv" venv --python 3.12 --managed-python "$root/venv"
else
  echo 'Using the existing private Python environment.'
fi
stage packages 'Resolving and installing MLX LM and dependencies (downloads may take a few minutes)…'
run "$uv" pip install --python "$root/venv/bin/python" --only-binary :all: \
  'mlx-lm==0.32.0' 'mlx==0.32.3' huggingface-hub
stage metal 'Checking MLX on Metal…'
exec "$root/venv/bin/python" -I -u "$here/local_ai.py" check
