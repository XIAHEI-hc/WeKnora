#!/usr/bin/env python3
"""Minimal OpenAI-compatible model server for the E2E run.

Serves what WeKnora's chat pipeline needs to produce a streamed answer and what
ingestion needs to index a manual document:

    POST /v1/chat/completions   (stream=true SSE and stream=false)
    POST /v1/embeddings
    GET  /v1/models

The answer echoes a marker so the test can prove the reply came from the model
under test rather than from a cached fixture.
"""

import argparse
import json
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

ANSWER = "E2E-ANSWER: the project knowledge base is reachable."
DIMENSION = 1024


def vector(text, dimension=DIMENSION):
    # Stable, cheap pseudo-embedding: enough for the pipeline to store a vector.
    seed = sum(ord(c) for c in text) or 1
    return [((seed + i) % 97) / 97.0 for i in range(dimension)]


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, fmt, *args):
        pass

    def do_GET(self):
        if self.path.startswith("/v1/models"):
            return self.json({"object": "list", "data": [{"id": "mock-chat", "object": "model"}]})
        self.send_error(404)

    def do_POST(self):
        length = int(self.headers.get("Content-Length") or 0)
        payload = json.loads(self.rfile.read(length) or b"{}")
        if self.path.startswith("/v1/embeddings"):
            inputs = payload.get("input")
            if isinstance(inputs, str):
                inputs = [inputs]
            data = [
                {"object": "embedding", "index": i, "embedding": vector(text or "")}
                for i, text in enumerate(inputs or [""])
            ]
            return self.json({"object": "list", "data": data, "model": payload.get("model", "mock-embed")})
        if self.path.startswith("/v1/chat/completions"):
            return self.chat(payload)
        self.send_error(404)

    def chat(self, payload):
        model = payload.get("model", "mock-chat")
        if not payload.get("stream"):
            return self.json({
                "id": "chatcmpl-e2e",
                "object": "chat.completion",
                "created": int(time.time()),
                "model": model,
                "choices": [{
                    "index": 0,
                    "message": {"role": "assistant", "content": ANSWER},
                    "finish_reason": "stop",
                }],
                "usage": {"prompt_tokens": 8, "completion_tokens": 12, "total_tokens": 20},
            })

        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.send_header("Cache-Control", "no-cache")
        self.send_header("Connection", "keep-alive")
        self.end_headers()
        for piece in ("E2E-ANSWER", ": the project", " knowledge base", " is reachable."):
            chunk = {
                "id": "chatcmpl-e2e",
                "object": "chat.completion.chunk",
                "created": int(time.time()),
                "model": model,
                "choices": [{"index": 0, "delta": {"content": piece}, "finish_reason": None}],
            }
            self.wfile.write(f"data: {json.dumps(chunk)}\n\n".encode())
            self.wfile.flush()
            time.sleep(0.01)
        done = {
            "id": "chatcmpl-e2e",
            "object": "chat.completion.chunk",
            "created": int(time.time()),
            "model": model,
            "choices": [{"index": 0, "delta": {}, "finish_reason": "stop"}],
        }
        self.wfile.write(f"data: {json.dumps(done)}\n\n".encode())
        self.wfile.write(b"data: [DONE]\n\n")
        self.wfile.flush()

    def json(self, payload, status=200):
        body = json.dumps(payload).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--port", type=int, default=8000)
    args = parser.parse_args()
    print(f"mock llm listening on {args.port}", flush=True)
    ThreadingHTTPServer(("0.0.0.0", args.port), Handler).serve_forever()


if __name__ == "__main__":
    main()
