"""Small single-model API using the public mlx_lm load/stream_generate APIs."""
import argparse
import json
import platform
import re
import threading
import time
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path


REPO = "mlx-community/Qwen3-0.6B-4bit"
REVISION = "73e3e38d981303bc594367cd910ea6eb48349da8"
READY = "OKBRAINCC_LOCAL_AI_READY"
MAX_BODY = 256 * 1024


def check_runtime():
    if platform.system() != "Darwin" or platform.machine() != "arm64":
        raise RuntimeError("Run the MLX runtime natively on the Apple silicon Mac host.")
    import mlx.core as mx
    from mlx_lm import load, stream_generate
    from huggingface_hub import snapshot_download

    if not mx.metal.is_available():
        raise RuntimeError("MLX Metal is not available on this host.")
    mx.eval(mx.array([1]) + 1)
    return load, stream_generate, snapshot_download


def model_folder(path):
    path = Path(path).expanduser().resolve()
    if not (path.is_dir() and (path / "config.json").is_file()
            and (path / "tokenizer_config.json").is_file()
            and any(p.is_file() for p in path.glob("model*.safetensors"))):
        raise ValueError("Choose an MLX LM chat folder with config.json, tokenizer_config.json and model*.safetensors weights.")
    return path


def download(destination):
    _, _, snapshot_download = check_runtime()
    print(f"Downloading {REPO} (about 350 MB); retry to resume if interrupted.", flush=True)
    snapshot_download(repo_id=REPO, revision=REVISION, local_dir=destination,
                      allow_patterns=["*.json", "*.txt", "*.jinja", "*.model", "model*.safetensors"],
                      token=False)
    model_folder(destination)
    (Path(destination) / ".okbraincc-download-complete").touch()
    print("Model files downloaded.", flush=True)


def inference(args):
    if args.runtime == "mock":
        return lambda messages, limit: iter([("Local AI mock reply.", "stop")])
    if not args.model_path:
        raise ValueError("Download or select a model first (or pass --chat-path).")
    path = model_folder(args.model_path)
    load, stream_generate, _ = check_runtime()
    print("Loading model and tokenizer…", flush=True)
    model, tokenizer = load(path, tokenizer_config={"trust_remote_code": False}, trust_remote_code=False)
    if not tokenizer.chat_template:
        raise ValueError("This model has no chat template; choose a chat/instruction model.")

    def generate(messages, limit):
        prompt = tokenizer.apply_chat_template(messages, add_generation_prompt=True)
        if len(prompt) > 8192:
            raise ValueError("Prompt exceeds 8192 tokens.")
        for output in stream_generate(model, tokenizer, prompt, max_tokens=limit):
            yield output.text, output.finish_reason

    return generate


def request_handler(model_id, generate):
    lock = threading.Lock()

    class Handler(BaseHTTPRequestHandler):
        timeout = 15

        def log_message(self, fmt, *args):
            # Keep request details out of app logs.
            pass

        def reply(self, status, body):
            data = json.dumps(body).encode()
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)

        def error(self, status, message):
            self.reply(status, {"error": {"message": message}})

        def do_GET(self):
            if self.path == "/health":
                self.reply(200, {"status": "ok"})
            elif self.path == "/v1/models":
                self.reply(200, {"object": "list", "data": [
                    {"id": model_id, "object": "model", "created": 0, "owned_by": "local"}]})
            else:
                self.error(404, "Unknown route.")

        def do_POST(self):
            if self.path != "/v1/chat/completions":
                self.error(404, "Unknown route.")
                return
            if self.headers.get_content_type() != "application/json":
                self.error(415, "Send application/json.")
                return
            lengths = self.headers.get_all("Content-Length", [])
            if (self.headers.get("Transfer-Encoding") is not None or len(lengths) != 1
                    or not re.fullmatch(r"[0-9]{1,9}", lengths[0])):
                self.error(400, "Send JSON with a Content-Length header.")
                return
            size = int(lengths[0])
            if size > MAX_BODY:
                self.error(413, "Request too large.")
                return
            try:
                body = json.loads(self.rfile.read(size))
                messages = body["messages"]
                limit = body.get("max_completion_tokens", body.get("max_tokens", 512))
                stream = body.get("stream", False)
                if (not isinstance(messages, list) or not messages or len(messages) > 128
                        or any(not isinstance(m, dict) or m.get("role") not in ("system", "user", "assistant")
                               or not isinstance(m.get("content"), str) for m in messages)
                        or type(limit) is not int or not 1 <= limit <= 4096 or type(stream) is not bool
                        or body.get("n", 1) != 1 or body.get("tools")):
                    raise ValueError
            except (ValueError, KeyError, TypeError, RecursionError):
                self.error(400, "Send text messages, stream true/false and 1–4096 completion tokens; tools and multiple choices are not supported.")
                return
            if body.get("model") != model_id:
                self.error(404, "Model not found. Use the id returned by /v1/models.")
                return
            if not lock.acquire(blocking=False):
                self.error(429, "Model is busy. Retry after the current response finishes.")
                return
            try:
                clean_messages = [{"role": m["role"], "content": m["content"]} for m in messages]
                self.complete(generate(clean_messages, limit), stream)
            finally:
                lock.release()

        def complete(self, outputs, stream):
            meta = {"id": "chatcmpl-" + uuid.uuid4().hex, "model": model_id, "created": int(time.time())}
            started = False
            finish = "stop"
            text = []

            def send_chunk(delta, reason=None):
                payload = dict(meta, object="chat.completion.chunk",
                               choices=[{"index": 0, "delta": delta, "finish_reason": reason}])
                self.wfile.write(b"data: " + json.dumps(payload).encode() + b"\n\n")

            try:
                for part, reason in outputs:
                    if reason:
                        finish = reason
                    if stream:
                        if not started:
                            self.send_response(200)
                            self.send_header("Content-Type", "text/event-stream")
                            self.send_header("Cache-Control", "no-cache")
                            self.end_headers()
                            started = True
                            send_chunk({"role": "assistant"})
                        if part:
                            send_chunk({"content": part})
                    else:
                        text.append(part)
                if stream and started:
                    send_chunk({}, finish)
                    self.wfile.write(b"data: [DONE]\n\n")
                else:
                    self.reply(200, dict(meta, object="chat.completion", choices=[{
                        "index": 0, "message": {"role": "assistant", "content": "".join(text)},
                        "finish_reason": finish}]))
            except (ConnectionError, TimeoutError):
                pass
            except Exception as error:
                print(f"Inference failed ({type(error).__name__}).", flush=True)
                if not started:
                    self.error(400 if isinstance(error, ValueError) else 500, "Generation failed. Check the model and prompt size.")
            finally:
                close = getattr(outputs, "close", None)
                if close:
                    close()

    return Handler


def serve(args):
    if not 1 <= args.port <= 65535:
        raise ValueError("Port must be 1–65535.")
    address = ("127.0.0.1", args.port)
    if not re.fullmatch(r"[A-Za-z0-9._:/-]{1,128}", args.model_id):
        raise ValueError("Invalid model id.")
    # Verify bind/port before loading weights, but don't listen until model load succeeds.
    with ThreadingHTTPServer(address, BaseHTTPRequestHandler, bind_and_activate=False) as server:
        server.server_bind()
        server.RequestHandlerClass = request_handler(args.model_id, inference(args))
        server.server_activate()
        print(READY, flush=True)
        print(f"Listening at http://{address[0]}:{address[1]}/v1", flush=True)
        server.serve_forever()


def main():
    parser = argparse.ArgumentParser()
    actions = parser.add_subparsers(dest="action", required=True)
    actions.add_parser("check")
    fetch = actions.add_parser("download")
    fetch.add_argument("destination")
    api = actions.add_parser("serve")
    api.add_argument("--port", default=11535, type=int)
    api.add_argument("--runtime", choices=["mlx-python", "mock"], default="mlx-python")
    api.add_argument("--model-path")
    api.add_argument("--model-id", required=True)
    args = parser.parse_args()
    try:
        if args.action == "check":
            check_runtime()
            print("MLX runtime ready.", flush=True)
        elif args.action == "download":
            download(args.destination)
        else:
            serve(args)
    except KeyboardInterrupt:
        return 0
    except Exception as error:
        parser.exit(1, f"Local AI: {error}\n")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
