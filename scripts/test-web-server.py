#!/usr/bin/env python3
import http.client
import json
import os
import re
import signal
import subprocess
import sys
import tempfile
import time
import urllib.parse


def raw_request(port, method, path, headers=None, body=None):
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=5)
    req_headers = dict(headers or {})
    if "Host" not in req_headers and "host" not in req_headers:
        req_headers["Host"] = f"127.0.0.1:{port}"
    payload = None
    if body is not None:
        if isinstance(body, (dict, list)):
            payload = json.dumps(body).encode("utf-8")
            req_headers.setdefault("Content-Type", "application/json")
        elif isinstance(body, str):
            payload = body.encode("utf-8")
        else:
            payload = body
    conn.request(method, path, body=payload, headers=req_headers)
    resp = conn.getresponse()
    data = resp.read()
    resp_headers = {k.lower(): v for k, v in resp.getheaders()}
    conn.close()
    return resp.status, resp_headers, data


def assert_eq(actual, expected, msg):
    if actual != expected:
        raise AssertionError(f"{msg}: expected {expected!r}, got {actual!r}")


def main():
    if len(sys.argv) != 2:
        print(f"usage: {sys.argv[0]} <path-to-OkBrainCC-binary>", file=sys.stderr)
        sys.exit(2)

    binary = sys.argv[1]
    with tempfile.TemporaryDirectory(prefix="okbraincc-web-test-") as tmp_home:
        env = os.environ.copy()
        env["HOME"] = tmp_home
        env["OKBRAINCC_ENV"] = "dev"
        env["OKBRAINCC_BACKUP_MOCK"] = "1"

        proc = subprocess.Popen(
            [binary, "--dev", "--mock-backups", "--port", "0", "--print-url"],
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            env=env,
            text=True,
        )
        try:
            url_line = ""
            deadline = time.time() + 10.0
            while time.time() < deadline:
                line = proc.stdout.readline()
                if line.startswith("OKBRAINCC_URL="):
                    url_line = line.strip()
                    break
                if proc.poll() is not None:
                    err = proc.stderr.read()
                    raise RuntimeError(f"Process exited early ({proc.returncode}): {err}")

            if not url_line:
                raise RuntimeError("Timed out waiting for OKBRAINCC_URL")

            url = url_line.split("=", 1)[1]
            parsed = urllib.parse.urlparse(url)
            assert_eq(parsed.hostname, "127.0.0.1", "Bind host must be 127.0.0.1")
            port = parsed.port
            assert port and port > 0, f"Invalid bound port: {port}"

            # 1. Static HTML + injected CSRF token + security headers
            status, headers, body = raw_request(port, "GET", "/")
            assert_eq(status, 200, "GET / status")
            assert "text/html" in headers.get("content-type", ""), "GET / content-type"
            assert_eq(headers.get("cache-control"), "no-store", "Cache-Control")
            assert_eq(headers.get("x-frame-options"), "DENY", "X-Frame-Options")
            assert_eq(headers.get("x-content-type-options"), "nosniff", "X-Content-Type-Options")
            assert "access-control-allow-origin" not in headers, "No CORS header allowed"
            html = body.decode("utf-8")
            m = re.search(r'<meta name="okbraincc-token" content="([0-9a-f]{64})">', html)
            assert m, "CSRF token meta tag not found in index.html"
            token = m.group(1)

            # 2. Static assets + path traversal blocked
            for asset_path, expected_ct in [
                ("/style.css", "text/css"),
                ("/app.js", "application/javascript"),
                ("/assets/jetbrains-mono.woff2", "font/woff2"),
            ]:
                st, hdrs, data = raw_request(port, "GET", asset_path)
                assert_eq(st, 200, f"GET {asset_path}")
                assert expected_ct in hdrs.get("content-type", ""), f"Content-Type for {asset_path}"
                assert len(data) > 0, f"Empty asset {asset_path}"

            for bad_path in ["/../Info.plist", "/assets/../../Package.swift", "/nonexistent.js"]:
                st, _, _ = raw_request(port, "GET", bad_path)
                assert_eq(st, 404, f"GET {bad_path} should be 404")

            # 3. Loopback security guards
            st, _, _ = raw_request(port, "GET", "/api/health", headers={"Host": f"evil.example:{port}"})
            assert_eq(st, 403, "Invalid Host rejected (DNS rebinding guard)")

            st, _, _ = raw_request(
                port,
                "GET",
                "/api/health",
                headers={"Origin": "http://evil.example"},
            )
            assert_eq(st, 403, "Cross-origin GET rejected")

            st, _, _ = raw_request(
                port,
                "GET",
                "/api/state",
                headers={"Sec-Fetch-Site": "cross-site"},
            )
            assert_eq(st, 403, "Cross-site Sec-Fetch-Site rejected on API")

            st, _, _ = raw_request(
                port,
                "POST",
                "/api/okrun/settings",
                body={"autorunEnabled": False},
            )
            assert_eq(st, 403, "POST without CSRF token rejected")

            st, _, _ = raw_request(
                port,
                "POST",
                "/api/okrun/settings",
                headers={"X-OkBrainCC-Token": "0" * 64},
                body={"autorunEnabled": False},
            )
            assert_eq(st, 403, "POST with wrong CSRF token rejected")

            # 4. Health & State snapshot
            st, _, data = raw_request(port, "GET", "/api/health")
            assert_eq(st, 200, "GET /api/health")
            health = json.loads(data)
            assert_eq(health["ok"], True, "health.ok")
            assert_eq(health["env"], "dev", "health.env")
            assert_eq(health["mockMode"], True, "health.mockMode")

            st, _, data = raw_request(port, "GET", "/api/state")
            assert_eq(st, 200, "GET /api/state")
            state = json.loads(data)
            for key in ["app", "okrun", "okproxy", "localSwitch", "backups", "dbMaintenance", "localAI"]:
                assert key in state, f"Missing state key {key}"
            assert "prodbox" in state["backups"] and "prodboxSandbox" in state["backups"]

            # 5. Mutations with valid CSRF token
            auth = {
                "X-OkBrainCC-Token": token,
                "Origin": f"http://127.0.0.1:{port}",
                "Sec-Fetch-Site": "same-origin",
            }

            st, _, data = raw_request(
                port,
                "POST",
                "/api/okrun/settings",
                headers=auth,
                body={"autorunEnabled": True, "appPath": "/Applications/TestOkrun.app"},
            )
            assert_eq(st, 200, "POST /api/okrun/settings")
            res = json.loads(data)
            assert_eq(res["okrun"]["autorunEnabled"], True, "okrun.autorunEnabled updated")
            assert_eq(res["okrun"]["appPath"], "/Applications/TestOkrun.app", "okrun.appPath updated")

            # Backup mock run + item detail fetch
            st, _, data = raw_request(port, "POST", "/api/backups/prodbox/run", headers=auth)
            assert_eq(st, 200, "POST /api/backups/prodbox/run")
            b_res = json.loads(data)
            assert b_res["itemId"], "Expected backup itemId"

            st, _, data = raw_request(
                port,
                "GET",
                f"/api/backups/prodbox/item?itemId={urllib.parse.quote(b_res['itemId'])}",
            )
            assert_eq(st, 200, "GET /api/backups/prodbox/item")
            item_detail = json.loads(data)
            assert "log" in item_detail and len(item_detail["log"]) > 0, "Expected backup log"

            # DB maintenance validation & vacuum confirmation guard
            st, _, _ = raw_request(
                port,
                "POST",
                "/api/db-maintenance/settings",
                headers=auth,
                body={"remoteHost": "bad; host"},
            )
            assert_eq(st, 400, "Invalid DB maintenance SSH host rejected")

            st, _, _ = raw_request(
                port,
                "POST",
                "/api/db-maintenance/vacuum",
                headers=auth,
                body={"confirmed": False},
            )
            assert_eq(st, 400, "Unconfirmed Vacuum rejected")

            # Local AI non-loopback confirmation guard
            st, _, data = raw_request(
                port,
                "POST",
                "/api/local-ai/start",
                headers=auth,
                body={"bindIP": "192.168.1.50", "port": "11535"},
            )
            assert_eq(st, 409, "Non-loopback Local AI requires confirmation")
            ai_res = json.loads(data)
            assert_eq(ai_res["requiresConfirmation"], True, "requiresConfirmation flag")

            # Open-dir allowlist guard
            st, _, _ = raw_request(
                port,
                "POST",
                "/api/system/open-dir",
                headers=auth,
                body={"target": "/etc"},
            )
            assert_eq(st, 400, "Arbitrary open-dir target rejected")

            # 6. Graceful SIGTERM exit
            proc.send_signal(signal.SIGTERM)
            ret = proc.wait(timeout=10)
            assert_eq(ret, 0, "Clean SIGTERM exit code")
            print("Web server & loopback security checks passed.")
        finally:
            if proc.poll() is None:
                proc.kill()
                proc.wait(timeout=5)


if __name__ == "__main__":
    main()
