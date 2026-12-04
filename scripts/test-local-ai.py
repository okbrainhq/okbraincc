"""Check the loopback API without launching the GUI or installing/downloading MLX."""
import contextlib
import http.client
import json
import os
import socket
import subprocess
import sys
import tempfile
import time
from pathlib import Path


HOST = "127.0.0.1"


def available_port():
    with socket.socket() as sock:
        sock.bind((HOST, 0))
        return sock.getsockname()[1]


def request(port, path, body=None):
    with contextlib.closing(http.client.HTTPConnection(HOST, port, timeout=10)) as connection:
        headers = {} if body is None else {"Content-Type": "application/json"}
        connection.request("GET" if body is None else "POST", path,
                           None if body is None else json.dumps(body), headers)
        response = connection.getresponse()
        return response.status, response.read()


@contextlib.contextmanager
def serving(command, env, port, timeout=15):
    child = subprocess.Popen(command, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    try:
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if child.poll() is not None:
                raise AssertionError(child.communicate()[0])
            try:
                if request(port, "/health")[0] == 200:
                    break
            except OSError:
                pass
            time.sleep(0.05)
        else:
            raise AssertionError("Local AI did not become ready")
        yield child
    finally:
        if child.poll() is None:
            child.terminate()
        try:
            child.communicate(timeout=5)
        except subprocess.TimeoutExpired:
            child.kill()
            child.communicate()
            raise


def assert_closed(port):
    try:
        with socket.create_connection((HOST, port), timeout=2):
            raise AssertionError(f"Unexpected open listener on port {port}")
    except ConnectionRefusedError:
        pass


def main():
    binary = str(Path(sys.argv[1]).resolve())
    cmd = [binary, "local-ai", "serve", "--runtime", "mock"]
    with tempfile.TemporaryDirectory(prefix="okbraincc-local-ai-test-") as folder:
        env = dict(os.environ, OKBRAINCC_ENV="dev", OKBRAINCC_LOCAL_AI_HOME=folder)
        port = available_port()
        Path(folder, "settings.json").write_text(json.dumps({"port": str(port), "modelID": "test"}))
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
            assert conflict.returncode != 0 and "Address already in use" in conflict.stderr, conflict.stderr
        assert_closed(port)
        override = available_port()
        with serving(cmd + ["--port", str(override)], env, override):
            assert request(override, "/v1/models")[0] == 200
        assert_closed(override)
        for flags, error in [(["--port", "0"], "65535"), (["--port", "65536"], "65535"),
                             (["--host", "0.0.0.0"], "Usage:")]:
            result = subprocess.run(cmd + flags, env=env, capture_output=True, text=True, timeout=10)
            assert result.returncode != 0 and error in result.stderr, result.stderr
        print("Local AI loopback-only socket, saved port/override, JSON and SSE, port conflict and shutdown: passed")


if __name__ == "__main__":
    main()
