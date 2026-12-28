"""Check loopback and mocked network binds without launching the GUI or installing MLX."""
import contextlib
import errno
import http.client
import importlib.util
import io
import json
import os
import select
import socket
import subprocess
import sys
import tempfile
import time
from argparse import Namespace
from pathlib import Path
from unittest import mock


HOST = "127.0.0.1"


def available_port(host=HOST):
    with socket.socket(socket.AF_INET6 if host == "::1" else socket.AF_INET) as sock:
        sock.bind((host, 0))
        return sock.getsockname()[1]


def request(port, path, body=None, host=HOST, extra_headers=None):
    with contextlib.closing(http.client.HTTPConnection(host, port, timeout=10)) as connection:
        headers = {} if body is None else {"Content-Type": "application/json"}
        headers.update(extra_headers or {})
        connection.request("GET" if body is None else "POST", path,
                           None if body is None else json.dumps(body), headers)
        response = connection.getresponse()
        return response.status, response.read()


@contextlib.contextmanager
def serving(command, env, port, host=HOST, timeout=15):
    authority = f"[{host}]:{port}" if ":" in host else f"{host}:{port}"
    base_url = f"http://{authority}/v1"
    child = subprocess.Popen(command, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    output = b""
    try:
        deadline = time.monotonic() + timeout
        while f"OKBRAINCC_LOCAL_AI_READY {base_url}\n".encode() not in output:
            remaining = max(0, deadline - time.monotonic())
            assert remaining and select.select([child.stdout], [], [], remaining)[0], output
            chunk = os.read(child.stdout.fileno(), 4096)
            assert chunk, output
            output += chunk
        status, body = request(port, "/health", host=host)
        assert status == 200 and json.loads(body) == {"status": "ok", "base_url": base_url}, body
        yield child
    finally:
        if child.poll() is None:
            child.terminate()
        try:
            output += child.communicate(timeout=5)[0]
        except subprocess.TimeoutExpired:
            child.kill()
            child.communicate()
            raise
    assert f"Listening at {base_url}".encode() in output, output


def assert_closed(port, host=HOST):
    try:
        with socket.create_connection((host, port), timeout=2):
            raise AssertionError(f"Unexpected open listener on {host} port {port}")
    except ConnectionRefusedError:
        pass


def verify_mocked_binds(script):
    # The documentation-range addresses below are never used for real sockets.
    sys.dont_write_bytecode = True
    spec = importlib.util.spec_from_file_location("local_ai_under_test", script)
    runtime = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(runtime)
    args = Namespace(bind_ip="192.0.2.8", port=11535, allow_non_loopback=False,
                     model_id="mock", runtime="mock")
    with mock.patch.object(runtime, "LocalHTTPServer") as ipv4, mock.patch.object(runtime, "LocalIPv6HTTPServer") as ipv6:
        with contextlib.suppress(runtime.ServeFailure):
            runtime.serve(args)
            raise AssertionError("Allowed a non-loopback bind without approval")
        for invalid in ["0.0.0.0", "::", "0:0:0:0:0:0:0:0", "*", "localhost", "127.1", "127.0.0.1\0suffix",
                        "[::1]", "::ffff:0.0.0.0", "::ffff:127.0.0.1", "fe80::1%en0", "ff02::1", "255.255.255.255"]:
            with contextlib.suppress(runtime.ServeFailure):
                runtime.serve(Namespace(**dict(vars(args), bind_ip=invalid, allow_non_loopback=True)))
                raise AssertionError(f"Accepted invalid bind IP: {invalid!r}")
        ipv4.assert_not_called()
        ipv6.assert_not_called()

        for host, authority, cls in [("192.0.2.8", "192.0.2.8:11535", ipv4), ("2001:db8::8", "[2001:db8::8]:11535", ipv6)]:
            args.bind_ip = host
            args.allow_non_loopback = True
            url = f"http://{authority}/v1"
            server = cls.return_value
            server.server_name, server.server_port, server.base_url = host, args.port, url
            with mock.patch.object(runtime, "probe_health") as probe, contextlib.redirect_stdout(io.StringIO()) as output:
                runtime.serve(args)
                cls.assert_called_once_with((host, args.port), runtime.BaseHTTPRequestHandler, bind_and_activate=False)
                server.server_bind.assert_called_once_with()
                server.server_activate.assert_called_once_with()
                probe.assert_called_once_with(host, args.port, url)
                assert f"{runtime.READY} {url}" in output.getvalue()
            cls.reset_mock()

        args.bind_ip = "192.0.2.8"
        server = ipv4.return_value
        server.server_bind.side_effect = OSError(errno.EADDRNOTAVAIL, "address not available")
        with mock.patch.object(runtime, "inference") as inference, mock.patch.object(runtime, "probe_health") as probe:
            try:
                runtime.serve(args)
            except RuntimeError as error:
                assert "Could not bind http://192.0.2.8:11535/v1" in str(error)
            else:
                raise AssertionError("Unavailable address did not fail")
            ipv4.assert_called_once_with((args.bind_ip, args.port), runtime.BaseHTTPRequestHandler, bind_and_activate=False)
            server.server_activate.assert_not_called()
            inference.assert_not_called()
            probe.assert_not_called()
            server.__exit__.assert_called_once()
        server.server_bind.side_effect = None

        with mock.patch.object(runtime, "probe_health", side_effect=RuntimeError("health failure")), \
                contextlib.redirect_stdout(io.StringIO()) as output:
            try:
                runtime.serve(args)
            except RuntimeError as error:
                assert str(error) == f"Startup health check failed at {server.base_url}."
            else:
                raise AssertionError("Health failure did not abort startup")
            assert runtime.READY not in output.getvalue()
            server.shutdown.assert_called_once()

    with mock.patch.object(runtime, "HTTPConnection") as connection:
        response = connection.return_value.getresponse.return_value
        response.status = 302
        response.getheader.return_value = "http://example.invalid/health"
        try:
            runtime.probe_health("2001:db8::8", 11535, "http://[2001:db8::8]:11535/v1")
        except RuntimeError as error:
            assert "http://[2001:db8::8]:11535/health" in str(error) and "HTTP 302" in str(error)
        else:
            raise AssertionError("Accepted a redirect during health check")
        connection.assert_called_once_with("2001:db8::8", 11535, timeout=5)
        connection.return_value.request.assert_called_once_with("GET", "/health")
        connection.return_value.close.assert_called_once()
    print("Local AI mocked IPv4/IPv6: approval, exact bind, rejection, no fallback, startup health and redirect failure passed")


def verify_managed_console(script, env):
    # Make the real Python HTTP server use a noisy fake generator, never MLX.
    # Include direct fd writes to exercise native-library output suppression.
    runner = """
import os, runpy, sys
module = runpy.run_path(sys.argv.pop(1))
main = module['main']
def inference(args):
    print('private-dependency-stdout', flush=True)
    os.write(2, b'private-dependency-stderr\\n')
    def generate(messages, limit):
        if messages[0]['content'] == 'private-error-prompt':
            raise RuntimeError('private-exception-detail')
        yield 'private-completion', 'stop'
    return generate
main.__globals__['inference'] = inference
sys.exit(main())
"""
    port = available_port()
    command = [sys.executable, "-I", "-u", "-c", runner, str(script), "serve", "--port", str(port),
               "--model-id", "mock", "--runtime", "mock"]
    env = dict(env, OKBRAINCC_SERVER_CONSOLE="1")
    with subprocess.Popen(command, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT) as child:
        transcript = bytearray()

        def wait_for(line):
            marker = (line + "\n").encode()
            deadline = time.monotonic() + 8
            while marker not in transcript:
                remaining = max(0, deadline - time.monotonic())
                assert remaining and select.select([child.stdout], [], [], remaining)[0], transcript
                chunk = os.read(child.stdout.fileno(), 4096)
                assert chunk, transcript
                transcript.extend(chunk)

        try:
            wait_for(f"OKBRAINCC_LOCAL_AI_READY http://{HOST}:{port}/v1")
            startup = transcript.decode().splitlines()
            assert startup[:3] == ["OKBRAINCC_LOCAL_AI_EVENT " + stage for stage in ("binding", "loading", "health")], startup
            for _ in range(10):
                assert request(port, "/health")[0] == 200
            assert request(port, "/v1/models?token=private-query")[0] == 404
            wait_for("OKBRAINCC_LOCAL_AI_EVENT http Other request 404")
            headers = {"Authorization": "Bearer private-auth", "X-Test": "private-header"}
            assert request(port, "/v1/models", extra_headers=headers)[0] == 200
            wait_for("OKBRAINCC_LOCAL_AI_EVENT http GET /v1/models 200")
            body = {"model": "mock", "messages": [{"role": "user", "content": "private-prompt"}]}
            status, payload = request(port, "/v1/chat/completions", body, extra_headers=headers)
            assert status == 200 and b"private-completion" in payload
            wait_for("OKBRAINCC_LOCAL_AI_EVENT generating")
            wait_for("OKBRAINCC_LOCAL_AI_EVENT http POST /v1/chat/completions 200")
            body["messages"][0]["content"] = "private-error-prompt"
            assert request(port, "/v1/chat/completions", body)[0] == 500
            wait_for("OKBRAINCC_LOCAL_AI_EVENT chat-failed")
            wait_for("OKBRAINCC_LOCAL_AI_EVENT http POST /v1/chat/completions 500")
            conflict = subprocess.run(command, env=env, capture_output=True, text=True, timeout=8)
            assert conflict.returncode == 1 and conflict.stderr == "", conflict
            assert conflict.stdout.splitlines() == ["OKBRAINCC_LOCAL_AI_EVENT binding", "OKBRAINCC_LOCAL_AI_EVENT bind-in-use"], conflict
            assert child.poll() is None, "Expected all records while the server is still live"
            child.terminate()
            assert child.wait(timeout=6) == 0
            transcript.extend(child.stdout.read())
            assert b"private-" not in transcript and b"/health" not in transcript, transcript
            assert all(line.startswith((b"OKBRAINCC_LOCAL_AI_EVENT ", b"OKBRAINCC_LOCAL_AI_READY "))
                       for line in transcript.splitlines()), transcript
        finally:
            if child.poll() is None:
                child.kill()
                child.wait(timeout=5)
    assert_closed(port)
    print("Local AI managed loopback: live startup/HTTP/error events, bind conflict, quiet probes, and no bodies, headers, queries or dependency output")


def main():
    binary = str(Path(sys.argv[1]).resolve())
    script = Path(__file__).resolve().parent / "deploy/LocalAI/local_ai.py"
    verify_mocked_binds(script)
    cmd = [binary, "local-ai", "serve", "--runtime", "mock"]
    with tempfile.TemporaryDirectory(prefix="okbraincc-local-ai-test-") as folder, socket.socket() as proxy_blocker:
        proxy_blocker.bind((HOST, 0))  # Reserve an unused loopback port without listening.
        proxy = f"http://{HOST}:{proxy_blocker.getsockname()[1]}"
        env = dict(os.environ, HOME=folder, OKBRAINCC_ENV="dev", OKBRAINCC_LOCAL_AI_HOME=folder,
                   HTTP_PROXY=proxy, HTTPS_PROXY=proxy, ALL_PROXY=proxy, NO_PROXY="",
                   http_proxy=proxy, https_proxy=proxy, all_proxy=proxy, no_proxy="")
        port = available_port()
        settings = Path(folder, "settings.json")
        settings.write_text(json.dumps({"port": str(port), "modelID": "test"}))
        with serving(cmd, env, port) as child:
            sockets = subprocess.check_output(["/usr/sbin/lsof", "-nP", "-a", "-p", str(child.pid),
                                               "-iTCP", "-sTCP:LISTEN", "-Fn"], text=True, timeout=10)
            assert [line for line in sockets.splitlines() if line.startswith("n")] == [f"n{HOST}:{port}"], sockets
            status, models = request(port, "/v1/models")
            assert status == 200 and json.loads(models)["data"][0]["id"] == "mock"
            body = {"model": "mock", "messages": [{"role": "user", "content": "Hello"}]}
            status, reply = request(port, "/v1/chat/completions", body)
            assert status == 200 and json.loads(reply)["choices"][0]["message"]["content"] == "Local AI mock reply."
            status, events = request(port, "/v1/chat/completions", dict(body, stream=True))
            assert status == 200 and b"data: [DONE]" in events
            assert request(port, "/v1/chat/completions", dict(body, model="other"))[0] == 404
            assert request(port, "/v1/chat/completions", dict(body, max_tokens=0))[0] == 400
            conflict = subprocess.run(cmd, env=env, capture_output=True, text=True, timeout=10)
            assert conflict.returncode != 0 and f"Could not bind http://{HOST}:{port}/v1" in conflict.stderr, conflict.stderr
            assert "Address already in use" in conflict.stderr, conflict.stderr
        assert_closed(port)
        override = available_port()
        settings.write_text(json.dumps({"port": str(port), "modelID": "test", "bindIP": "::1"}))
        with serving(cmd + ["--port", str(override)], env, override):
            assert request(override, "/v1/models")[0] == 200
        assert_closed(override)

        v6_port = available_port("::1")
        with serving([sys.executable, "-I", "-u", str(script), "serve", "--runtime", "mock", "--model-id", "mock",
                      "--bind-ip", "0:0:0:0:0:0:0:1", "--port", str(v6_port)], env, v6_port, host="::1"):
            assert request(v6_port, "/v1/models", host="::1")[0] == 200
        assert_closed(v6_port, host="::1")
        for flags, error in [(["--port", "0"], "65535"), (["--port", "65536"], "65535"),
                             (["--host", "0.0.0.0"], "Usage:")]:
            result = subprocess.run(cmd + flags, env=env, capture_output=True, text=True, timeout=10)
            assert result.returncode != 0 and error in result.stderr, result.stderr
        verify_managed_console(script, env)
        print("Local AI real loopback mock runtime: IPv4/IPv6 health with unusable proxy settings, saved port/override, JSON/SSE, conflict and shutdown passed")


if __name__ == "__main__":
    main()
