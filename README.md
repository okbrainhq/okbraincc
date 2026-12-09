# OkBrainCC

macOS menu bar app (`LSUIElement`) for OKBrain workflows, serving its Control Center web UI from an embedded `127.0.0.1` loopback HTTP server.

- **Prod Control Center:** `http://127.0.0.1:4771/`
- **Dev Control Center:** `http://127.0.0.1:4772/`
- Override the loopback port with `--port <PORT>` or `OKBRAINCC_PORT`.
- Use the menu bar icon (`OkBrainCC`) to open the Control Center in your browser, jump to a section, copy the URL, or quit cleanly.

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

The CLI uses the same setup, model files, and server implementation as the GUI. Runtime, caches, and settings live in `~/Library/Application Support/OkBrainCC/LocalAI` (dev: `OkBrainCC-dev/LocalAI`). A raw SwiftPM binary defaults to prod; use `OKBRAINCC_ENV=dev` for dev. Optionally set `OKBRAINCC_LOCAL_AI_HOME` to a dedicated test directory. CLI `serve` shares the saved model and port but deliberately always binds to `127.0.0.1`, independently of the GUI's bind IP. Stop it with Ctrl-C.

```bash
swift build --disable-sandbox
export OKBRAINCC_ENV=dev
.build/debug/OkBrainCC local-ai setup
.build/debug/OkBrainCC local-ai check
.build/debug/OkBrainCC local-ai download
.build/debug/OkBrainCC local-ai serve --port 11535
# Optional overrides: --chat-path /path/to/mlx-model --chat-alias my-model
```

Safe checks (no GUI launch, model download, or MLX install):

```bash
bash scripts/test.sh --no-launch
```

The setup-console check uses fake commands and temporary state. It verifies live output, bounded buffering, sanitized diagnostics, completion when a descendant keeps the pipe open, timeout and cancellation, retry, and recovery from a stalled runtime check. Server checks cover live output, startup and request failures, stop/restart, bounded retention, and privacy even when a fake model writes to stdout or stderr. Bind tests cover settings migration, validation, approval, and failures. Non-loopback addresses are mocked; only IPv4 and IPv6 loopback sockets are opened, with a fake model and unusable proxy settings. The suite builds and checks dev/prod bundles under `dist/` without installing or launching them.

## DB Maintenance

Backup-style run history, live logs, status and duration, with only **Settings**, **Start Manually / Stop**, and **Vacuum / Stop**. Settings contains the **SSH hostname**, **daily on/off**, and **retention days** (default **10**). Daily maintenance checks the DB, expires Code Project tool logs/images and web-search tool logs, optimizes, and checkpoints online. **All chat text is retained permanently.** Full Vacuum is manual only, with one downtime confirmation.

The retention engine is bundled with CC, so no separate Brain cleanup-script deployment is needed. It sweeps the complete eligible image inventory, handles attributable user/legacy project images, and no longer lets unrelated idle jobs block every image. Pins, non-project references and unproven ownership remain protected. Keep CC running: missed daily runs catch up on launch/wake, and failed runs retry hourly. Existing disabled schedules and custom paths are preserved.

See the [DB Maintenance policy, safety and logging guide](docs/db-maintenance.md) for exact scope, concurrency protections, production findings and deployment requirements.

Safe focused validation (no GUI launch, real SSH or CC process kills):

```bash
bash scripts/test-db-maintenance.sh
swift build --disable-sandbox --cache-path .build/swiftpm-cache
```

Use `bash scripts/test.sh --no-launch` for the complete maintenance, scheduler and dev/prod bundle checks without killing or launching apps. The default `scripts/test.sh` also performs mock app launches and process-name cleanup.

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

- Separate UserDefaults suites (dev uses `com.okbraincc.app.dev`)
- Separate on-disk install/log/backup directories
- Separate bundle IDs, so dev and prod apps can run side by side
- `NODE_ENV=development` for dev services, `NODE_ENV=production` for prod services
- Dev builds default to not auto-launching the configured OKRun VM app

You can override the environment at runtime with `--dev`/`--prod` launch arguments or the `OKBRAINCC_ENV` environment variable.
