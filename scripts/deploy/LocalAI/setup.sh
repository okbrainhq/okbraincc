#!/bin/bash
# Install only into the Local AI state directory; no brew, shell profile, or system pip.
set -euo pipefail
umask 077
root="$1"
here="$(dirname "$0")"
[[ "$(/usr/bin/uname -m)" == arm64 ]] || { echo 'MLX needs native Apple silicon.' >&2; exit 1; }
mkdir -p "$root"
export UV_CACHE_DIR="$root/cache/uv" UV_PYTHON_INSTALL_DIR="$root/python"
export UV_NO_CONFIG=1 UV_NO_PROGRESS=1
uv="$root/uv-0.11.14"
child=''
staging=''
cleanup() { if [[ -n "$staging" ]]; then rm -rf "$staging"; fi; }
stop() { if [[ -n "$child" ]]; then kill "$child" 2>/dev/null || true; wait "$child" || true; fi; exit 1; }
trap cleanup EXIT
trap stop HUP INT TERM
run() { "$@" & child=$!; wait "$child"; child=''; }
if [[ ! -x "$uv" ]]; then
  echo 'Downloading the pinned Astral uv executable…'
  staging="$(mktemp -d "$root/.uv.XXXXXXXX")"
  archive="$staging/uv.tar.gz"
  run /usr/bin/curl --fail --location --silent --show-error --proto '=https' --proto-redir '=https' \
    --connect-timeout 15 --max-time 300 --output "$archive" \
    https://github.com/astral-sh/uv/releases/download/0.11.14/uv-aarch64-apple-darwin.tar.gz
  printf '%s  %s\n' 4333af5c0730d94323a7819bbdf87ce92dd07fc857d67fff0059e0fca31b5c02 "$archive" | /usr/bin/shasum -a 256 -c -
  /usr/bin/tar -xOzf "$archive" uv-aarch64-apple-darwin/uv > "$staging/uv"
  chmod 700 "$staging/uv"
  mv "$staging/uv" "$uv"
  cleanup
  staging=''
fi
echo 'Preparing private Python 3.12 and installing MLX LM…'
if [[ ! -x "$root/venv/bin/python" ]]; then
  run "$uv" venv --python 3.12 --managed-python "$root/venv"
fi
run "$uv" pip install --python "$root/venv/bin/python" --only-binary :all: \
  'mlx-lm==0.32.0' 'mlx==0.32.3' huggingface-hub
exec "$root/venv/bin/python" -I -u "$here/local_ai.py" check
