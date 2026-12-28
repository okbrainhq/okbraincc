# OkBrainCC

macOS menu bar app (`LSUIElement`) for OKBrain workflows, serving its Control Center web UI from a bundled Go backend listening only on `127.0.0.1`.

- **Prod Control Center:** `http://127.0.0.1:4771/`
- **Dev Control Center:** `http://127.0.0.1:4772/`
- Override the loopback port with `--port <PORT>` or `OKBRAINCC_PORT`.
- Use the menu bar icon (`OkBrainCC`) to open the Control Center in your browser, retry a failed startup, or quit cleanly.

## Build and architecture

Build on macOS 14+ with the Swift toolchain (5.9+), command line developer tools and Go 1.22+. `./scripts/build.sh --dev` builds and ad-hoc signs the menu app in `dist/`; use `--prod` for production. This does not install or run it. Quit a running copy before launching a different build. The run script does not kill existing processes.

- `Contents/MacOS/OkBrainCC[-Dev]` is the native AppKit shell: menu bar icon, browser handoff, path panels, wake and shutdown UI. `Contents/MacOS/okbrainccd` is its Go child. They exchange events over private pipes. On quit or loss of the shell, the backend stops accepting requests and waits for its managed work to stop, including maintenance writer restoration. The shell waits for exit.
- The Go module at the repo root uses the standard library, embeds the browser assets, and owns HTTP, preferences, schedulers, service management, Local AI setup and CLI. The bundle still includes the backup/remote maintenance tools and the Python MLX runtime. `swift build` alone only compiles the shell; the build script also places `okbrainccd` beside the raw SwiftPM executable.
- The server accepts only its own port on `127.0.0.1` and `localhost`. It validates Host, Origin and Fetch Metadata, rejects chunked/oversize bodies and requires a per-launch `X-OkBrainCC-Token` on mutations. Assets are allowlisted, responses are not cached, and the server does not enable CORS. Do not forward the listener outside the Mac.

Run **only** the backend in mock mode for UI development:

```bash
go build -o .build/okbrainccd .
.build/okbrainccd --dev --mock-backups --port 0 --print-url
```

Open the printed `OKBRAINCC_URL` and stop with Ctrl-C. `--port=0` also requests an ephemeral port. The menu app supports `--open-ui` and `--print-url`. `--mock-backups` (or `OKBRAINCC_BACKUP_MOCK=1`) uses in-memory preferences, no scheduled remote actions, client installations, VM launch or native path selection. Without mock mode the configured services and schedulers are live, even if you never open the UI.

## Observability

Open **Observability** in the menu bar (⌘B) or Control Center (`#observability`). Reads are **off by default**. In `--mock-backups` mode, enable and save the prefilled `demo` alias for a synthetic hour in memory; no SSH or real preferences are used.

1. The server must run standalone Go on Linux (`OKBRAIN_FRONT=go`, `OKBRAIN_ROOT=/var/www/brain`, collector enabled). It publishes `/var/www/brain/.okbrain-observability/snapshot.json` every 10 seconds. Use the same Unix account as the service. Leave the private directory/file at `0700`/`0600`; never serve, sync or back them up. Node and hybrid modes do not produce this file.
2. Configure a **trusted direct** OpenSSH profile on the Mac with non-interactive key access. Verify its host key independently and provision known_hosts first. For example, in `~/.ssh/config` (replace the placeholders):

   ```sshconfig
   Host brain-monitor
       HostName brain.example.org
       User service-user
       IdentityFile ~/.ssh/brain-monitor
       IdentitiesOnly yes
   ```

   Use a simple alias or hostname (letters, digits, underscores, hyphens and dots), not `user@host`, a URL, password or command. Put custom ports and IPv6 destinations in the profile. Only use trusted local SSH configuration; avoid hooks, jumps and forwarding. For least privilege, restrict a dedicated key on the server to the exact command `/usr/bin/head -c 524289 -- /var/www/brain/.okbrain-observability/snapshot.json` with forwarding and PTY disabled.
3. Under **Snapshot connection**, enter the alias, check **Enable snapshot reads** and **Save settings**. Uncheck and save to opt out; also clear the field to forget the alias. The `observability.ssh.v1` preference is separate from maintenance and backups. Only a visible Observability panel requests snapshots, on entry, manual refresh and about every 10 seconds. `/api/state` never fetches or returns them. No remote changes, HTTP diagnostics endpoint or background CC collector.

The loopback API reads settings with `GET ./api/observability/settings`. Token-protected POSTs save `{host, enabled}` to that path or read `./api/observability/snapshot` with the returned `{revision}`. No per-read destination or path overrides. Reads use batch mode, strict host keys, no forwarding, a 7-second deadline and a 512 KiB limit (one extra byte detects overflow). CC discards stderr and rejects invalid schemas. If **Offline**, check the profile, host key and file access. If **Stale**, check clock skew, collector activity and `okbrain.observability private_directory_unavailable`. Turning off the producer (`OKBRAIN_OBSERVABILITY=0` at next server start) can leave an old file behind.

History is the last 5–60 minutes ending at snapshot time, at most 360 measurements since restart. Use **Inspect sample** or the arrow keys for exact UTC readings. Missing data is unknown, not zero. Host CPU is aggregate and network may count virtual interfaces twice. App CPU can exceed 100%; network is bytes/s on accepted HTTP sockets only, not outgoing provider calls. Disk is the checkout filesystem. Jobs are independent counts (claimed, queued, profiles scheduled, active runs and pending wakes), not payloads. Application logs show up to 100 structured events, not exhaustive logs. **Copy diagnostics** copies only the preview (latest/peak measurements, time, state and aggregate counts), independent of log filters and pinned sample. Review before sharing; nothing goes to an agent automatically.

## OKProxy Client

The **OKProxy Client** section can clone/update OKProxy, manage Node.js, and run the local client.

### Client Configuration

Configure the server host, target host, client certificate, client key, CA certificate, and whether multipath is enabled. Turning off **Enable multipath** starts the client without the `--multipath` flag.

## Local AI

Run one text chat model on an Apple silicon Mac with the open-source [Apple MLX framework](https://github.com/ml-explore/mlx) and [MLX LM](https://github.com/ml-explore/mlx-lm). This is not Apple Intelligence. The starter is a [community MLX conversion of Qwen3 0.6B](https://huggingface.co/mlx-community/Qwen3-0.6B-4bit), not an Apple model or endorsement.

### GUI: set up, download, serve

1. Open **Local AI → Set Up MLX**. The app downloads a checksum-verified [Astral uv release](https://github.com/astral-sh/uv/releases/tag/0.11.14), installs private Python 3.12 and MLX LM wheels, then checks that MLX can run on Metal. Use a native Apple silicon build on macOS 14 or later. No Homebrew, system Python, administrator access, or global package install is needed. Setup needs Internet access to GitHub and PyPI.
2. Click **Download Qwen3 0.6B (4-bit)** (~350 MB, pinned revision via [Hugging Face Hub](https://huggingface.co/docs/huggingface_hub/en/guides/download)). Retry to resume an interrupted download. Alternatively, choose a trusted MLX LM text-chat folder with safetensors, tokenizer, and config files. The app does not enable remote model code. The chosen **API model ID** is what clients send as `model`.
3. Under **Configuration → Network**, set **Bind IP** and **Port**, then click **Start Server**. The default `http://127.0.0.1:11535/v1` remains loopback-only, including for settings saved before Bind IP was added. The GUI saves the bind IP with the port. Wait for **Running**, then use **Copy URL** for the API base URL. **Stop Server** closes the listener and unloads the model; quitting the app also stops it. Closing the window does not quit the menu-bar app.

The read-only **Server Console** shows listener setup, model loading, readiness, request status, and stop or failure messages. It records known API routes and HTTP statuses (other routes are grouped), never prompt/completion text, raw URLs or query strings from requests, client addresses, or headers. Successful health probes are quiet. **Follow** tracks the end while you’re at the bottom; scroll up or turn it off to review older lines. **Copy Output** copies the retained transcript, not just the visible lines.

The app keeps the latest 300 lines in memory through a server stop/start and while its window is closed. Quitting clears them. The GUI reads the output of the server it starts directly; it does not attach to a separate CLI or detached process. The CLI writes its own sanitized events to standard output and failures to standard error. The GUI creates no server log file, so there is nothing to rotate or replay.

Enter a single numeric IPv4 or unscoped IPv6 address assigned to this Mac, for example `127.0.0.1` or `::1`. Enter IPv6 without brackets; the copied URL will add them (`http://[::1]:11535/v1`). Wildcards such as `0.0.0.0` and `::`, hostnames, broadcasts (`255.255.255.255`), multicast, IPv4-mapped IPv6, and scoped/link-local IPv6 aren't supported. An unavailable address or occupied port fails at the requested endpoint; there is no fallback. The app doesn't change VM settings, interfaces, routing, or firewall rules.

Each non-loopback start requires confirmation. Use it **only on a trusted network, never exposed to the internet**: anyone who can reach the address can call the API, with no authentication or HTTPS. Prompts and responses travel in cleartext. A placeholder API key some clients require isn't authentication. Local startup health is checked directly against the bound address without system or environment proxies; this does not verify reachability from other devices.

**Set Up MLX** does not request Touch ID, Keychain access, administrator privileges, or macOS permissions. If a prompt appears, cancel it and check which app is asking. The **Setup Console** in **Runtime** shows stdout and stderr together, with messages before quiet steps. These are stage messages, not a download percentage. Setup has no fixed time limit; use **Cancel Setup** to stop and retry. The automatic runtime check when you open Local AI still times out after 60 seconds.

If setup fails, a callout above the console names the failed step and shows a sanitized diagnostic from that step, or the exit code when there is no clear diagnostic. Scroll and select text in the console, or click **Copy Output** to copy the retained transcript. It keeps the most recent 64 KiB (with a notice if older output was trimmed) until the next setup attempt or app quit. Complete URLs are replaced with `[URL redacted]` before display or copying, including credentials or tokens in package-index URLs. This is URL redaction, not a general secret detector. Very long output lines are omitted. The setup console is separate from the download/server log.

The API supports `GET /health` (returns `status` and the bound `base_url`), `GET /v1/models`, and `POST /v1/chat/completions` (plain text messages, one choice, JSON or SSE streaming). It does not provide embeddings, tools, sampling controls, or Ollama endpoints. Only one generation runs at a time; a concurrent request gets `429`.

### Headless CLI and tests

The CLI uses the same setup, model files, and server implementation as the GUI. Runtime, caches, and settings live in `~/Library/Application Support/OkBrainCC/LocalAI` (dev: `OkBrainCC-dev/LocalAI`). Unbundled binaries default to prod; use `OKBRAINCC_ENV=dev` for dev. Optionally set `OKBRAINCC_LOCAL_AI_HOME` to a dedicated test directory. CLI `serve` shares the saved model and port but deliberately always binds to `127.0.0.1`, independently of the GUI's bind IP. Stop it with Ctrl-C.

```bash
go build -o .build/okbrainccd .
export OKBRAINCC_ENV=dev
.build/okbrainccd local-ai setup
.build/okbrainccd local-ai check
.build/okbrainccd local-ai download
.build/okbrainccd local-ai serve --port 11535
# Optional overrides: --chat-path /path/to/mlx-model --chat-alias my-model
```

Safe checks (no GUI launch, model download, or MLX install):

```bash
bash scripts/test.sh --no-launch
```

The setup-console check uses fake commands and temporary state. It verifies live output, bounded buffering, sanitized diagnostics, completion when a descendant keeps the pipe open, timeout and cancellation, retry, and recovery from a stalled runtime check. Server checks cover live output, startup and request failures, stop/restart, bounded retention, and privacy even when a fake model writes to stdout or stderr. Bind tests cover settings migration, validation, approval, and failures. Non-loopback addresses are mocked; only IPv4 and IPv6 loopback sockets are opened, with a fake model and unusable proxy settings. The suite builds and checks dev/prod bundles under `dist/` without installing or launching them.

## Backups (Local and OkDisk)

**Prodbox** (`prodbox`) and **Prodbox Sandbox** (`prodboxSandbox`) each store their own backup storage choice independently in preferences, supporting both manual and scheduled runs. **Local** storage (`~/okbraincc-backups[-dev]/prodbox` and `prodbox-sandbox`) remains the default and is preserved untouched when switching to or from OkDisk.

To back up to an **OkDisk** network share on a **trusted LAN**, select a share or subfolder via `okdisk://host[:port]/Share[/folder]` (default port `8773`, plain HTTP WebDAV without authentication, redirects, or proxy env vars—do not expose OkDisk to untrusted networks). OkBrainCC scopes remote backups under `<selected>/okbraincc-backups[-dev]/prodbox/runs` or `prodbox-sandbox/runs` so dev, prod, both systems, and unrelated share files stay isolated.

- **Staging, streaming upload, and sidecar manifest:** Each OkDisk backup runs the existing backup script against a private `0700` temporary staging root, validates the completed ZIP, and streams `<run-id>.zip` via WebDAV `PUT` (`201`/`204`) with `If-None-Match: *` and preflight `HEAD` so existing snapshots are never overwritten, then verifies remote `Content-Length` and strong SHA-256 `ETag` via `HEAD`. Failed or canceled runs are never uploaded, and failed/timed-out/canceled `PUT`s never issue unconditional `DELETE`s (OkDisk commits `PUT` atomically). Because the backup scripts write `<run-id>.manifest.json` as a sidecar *after* zipping (it is not inside `<run-id>.zip`), OkBrainCC also uploads `<run-id>.manifest.json` as an optional metadata sidecar after the ZIP is verified so fresh machines can display status, component sizes, and logs without downloading full archives; if the optional manifest upload fails, the verified ZIP is kept intact and restorable, retention is skipped, and the warning is surfaced in logs and `status.recentErrors`.
- **Scoped retention:** Remote discovery and retention only match strict timestamp-style generated snapshot IDs (`YYYY-MM-DD-HHMM[-SS...]`) inside `<selected>/okbraincc-backups[-dev]/<system>/runs/`. Old excess ZIP snapshots (and their paired `.manifest.json` sidecars) beyond `retentionCount` are pruned via `DELETE` only after upload and verification succeed; orphan manifests without a ZIP never count against the retained ZIP count or trigger deletions, and unrelated files or subfolders are left untouched.
- **Discovery and fresh-machine restore:** Switching to an OkDisk folder (including on a fresh Mac with no local history) discovers snapshots via `PROPFIND` (`Depth: 1`) and reads sidecar manifests for status, components, errors, and logs (zip-only snapshots remain restorable). Confirmed restores download the ZIP with `HEAD`/`GET` size and SHA-256 `ETag` verification, validate and extract it safely in Go (rejecting path traversal, absolute/backslash paths, symlinks, special files, and duplicate entries), remove the raw ZIP, and invoke the existing restore scripts on the extracted directory before deleting the temporary staging root.
- **Loopback API & mock mode:** Backup state and `POST /api/backups/{system}/settings` expose top-level `storageType` (`"local"` | `"okdisk"`), `okDiskURL` (selected folder), and effective `backupDirectoryPath`. `POST /api/backups/{system}/browse` accepts `{"url":"okdisk://host[:port][/Share/path]"}` and returns `{"url","parentURL","folders":[{"name","url"}],"selectable"}` (host-only lists shares with `selectable: false`). Storage cannot be changed while a run is active (`409`). In `--mock-backups` mode, browse, settings, and runs are fully synthetic with no network or disk writes.
- **Limitations:** Plain HTTP on trusted LAN only (no TLS/credentials/redirects/proxies); OkDisk's default server `PUT` limit (1 GiB unless raised on the server) bounds single-archive uploads; OkDisk restore run logs stay in memory for the current session rather than writing into the local backup folder or uploading extra files to the share.

## DB Maintenance

Backup-style run history, live logs, status and duration, with only **Settings**, **Start Manually / Stop**, and **Vacuum / Stop**. Settings contains the **SSH hostname**, **daily on/off**, and **retention days** (default **10**). Daily maintenance checks the DB, expires Code Project tool logs/images and web-search tool logs, optimizes, and checkpoints online. **All chat text is retained permanently.** Full Vacuum is manual only, with one downtime confirmation.

The retention engine is bundled with CC, so no separate Brain cleanup-script deployment is needed. It sweeps the complete eligible image inventory, handles attributable user/legacy project images, and no longer lets unrelated idle jobs block every image. Pins, non-project references and unproven ownership remain protected. Keep CC running: missed daily runs catch up on launch/wake, and failed runs retry hourly. Existing disabled schedules and custom paths are preserved.

See the [DB Maintenance policy, safety and logging guide](docs/db-maintenance.md) for exact scope, concurrency protections, production findings and deployment requirements.

Safe focused validation (no GUI launch, real SSH or CC process kills):

```bash
bash scripts/test-db-maintenance.sh
```

Use `bash scripts/test.sh --no-launch` for the complete maintenance, scheduler and dev/prod bundle checks without killing or launching apps. The default `scripts/test.sh` is equally isolated: no GUI or process-name cleanup. The packaged menu executable forwards `local-ai` directly to Go without starting the GUI or schedulers.

## Development vs Production

The app supports two isolated environments so local development never touches production state.

| Mode | Command | Bundle | Bundle ID | State directories |
|------|---------|--------|-----------|-------------------|
| Dev (default) | `./scripts/build.sh` | `dist/OkBrainCC-Dev.app` | `com.okbraincc.app.dev` | `~/okproxy-dev` (install), `~/.okproxy-dev` (logs), `~/okrun-switch-dev` (install), `~/.okrun-switch-dev` (logs), `~/okbraincc-backups-dev` |
| Prod | `./scripts/build.sh --prod` | `dist/OkBrainCC.app` | `com.okbraincc.app` | `~/okproxy` (install), `~/.okproxy` (logs), `~/okrun-switch` (install), `~/.okrun-switch` (logs), `~/okbraincc-backups` |

Build and run the dev app:

```bash
./scripts/run.sh
./scripts/run.sh --dev
```

Build and run the production app:

```bash
./scripts/run.sh --prod
```

Run the full test pass:

```bash
./scripts/test.sh
```

Dev/prod isolation covers:

- The Go backend reads legacy Swift preferences from `~/Library/Preferences/com.okbraincc.app[.dev].plist` (binary or XML), including disabled schedules, dates and encoded settings. It leaves that file intact. Changes are stored atomically as overrides in `~/Library/Application Support/OkBrainCC[-dev]/Preferences.plist`. An older Swift build will not see these overrides. Unreadable preferences block startup rather than silently enabling jobs. A per-environment lock prevents two backends from running the same schedulers.
- Separate on-disk install/log/backup directories
- Separate bundle IDs, so dev and prod apps can run side by side
- `NODE_ENV=development` for dev services, `NODE_ENV=production` for prod services
- Dev builds default to not auto-launching the configured OKRun VM app

You can override the environment at runtime with `--dev`/`--prod` launch arguments or the `OKBRAINCC_ENV` environment variable.
