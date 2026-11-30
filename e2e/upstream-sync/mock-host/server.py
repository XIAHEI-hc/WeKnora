#!/usr/bin/env python3
"""Mock embedding host for the WeKnora workbench E2E run.

It implements the two backchannel endpoints WeKnora calls for a registered host
platform, and verifies the HMAC envelope exactly as the Go client signs it:

    canonical = timestamp \\n nonce \\n POST \\n path \\n hex(sha256(body))
    signature = hex(hmac_sha256(secret, canonical))

One process serves one platform (its header prefix and secret), so a ticket
issued for PixLab can never be redeemed with the MemoryLab credential.

Test-only control endpoints (never part of the host contract):

    POST /_test/ticket   {"user_id": "...", "project_code": "...", ...}
    POST /_test/revoke   {"user_id": "...", "project_code": "..."}
    POST /_test/grant    {"user_id": "...", "project_code": "..."}
"""

import argparse
import hashlib
import hmac
import json
import os
import secrets
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

REDEEM_PATH = "/api/v1/internal/weknora/tickets/redeem"
VALIDATE_PATH = "/api/v1/internal/weknora/principals/validate"

LOCK = threading.Lock()
# ticket -> snapshot dict
TICKETS = {}
# (user_id, project_code) -> {allowed, capabilities, permission_version, binding_revision}
MEMBERSHIPS = {}
SEEN_NONCES = {}


def now():
    return int(time.time())


class Config:
    platform = "pixlab"
    header_prefix = "X-PixLab"
    secret = ""
    key_id = "e2e-key"
    user_prefix = "pixlab:"
    replay_window = 300


def sign(secret, canonical):
    return hmac.new(secret.encode(), canonical.encode(), hashlib.sha256).hexdigest()


def fail(handler, status, code, message):
    body = json.dumps({"error": {"code": code, "message": message}}).encode()
    handler.send_response(status)
    handler.send_header("Content-Type", "application/json")
    handler.send_header("Content-Length", str(len(body)))
    handler.end_headers()
    handler.wfile.write(body)


def ok(handler, data):
    body = json.dumps({"data": data}).encode()
    handler.send_response(200)
    handler.send_header("Content-Type", "application/json")
    handler.send_header("Content-Length", str(len(body)))
    handler.end_headers()
    handler.wfile.write(body)


def membership_state(user_id, project_code):
    state = MEMBERSHIPS.get((user_id, project_code))
    if state is None:
        return {
            "allowed": True,
            "capabilities": ["read", "upload", "chat"],
            "permission_version": 1,
            "binding_revision": 1,
        }
    return state


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, fmt, *args):  # keep the E2E log readable
        if os.environ.get("MOCK_HOST_VERBOSE"):
            super().log_message(fmt, *args)

    def do_POST(self):
        length = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(length) if length else b""
        if self.path.startswith("/_test/"):
            return self.control(raw)
        if self.path not in (REDEEM_PATH, VALIDATE_PATH):
            return fail(self, 404, "not_found", self.path)

        prefix = Config.header_prefix
        key_id = self.headers.get(prefix + "-Key-Id", "")
        timestamp = self.headers.get(prefix + "-Timestamp", "")
        nonce = self.headers.get(prefix + "-Nonce", "")
        signature = self.headers.get(prefix + "-Signature", "")
        if not (key_id and timestamp and nonce and signature):
            return fail(self, 401, "missing_signature", "signature headers are missing")
        if key_id != Config.key_id:
            return fail(self, 401, "unknown_key", "unknown key id")
        try:
            skew = abs(now() - int(timestamp))
        except ValueError:
            return fail(self, 401, "bad_timestamp", "timestamp is not an integer")
        if skew > Config.replay_window:
            return fail(self, 401, "stale_timestamp", "timestamp outside the replay window")

        canonical = "\n".join([
            timestamp, nonce, "POST", self.path, hashlib.sha256(raw).hexdigest(),
        ])
        expected = sign(Config.secret, canonical)
        if not hmac.compare_digest(expected, signature):
            return fail(self, 401, "bad_signature", "signature mismatch")

        with LOCK:
            if nonce in SEEN_NONCES:
                return fail(self, 409, "replayed_nonce", "nonce already used")
            SEEN_NONCES[nonce] = now()
            for stale in [n for n, ts in SEEN_NONCES.items() if now() - ts > Config.replay_window * 2]:
                SEEN_NONCES.pop(stale, None)

        try:
            payload = json.loads(raw or b"{}")
        except json.JSONDecodeError:
            return fail(self, 400, "bad_json", "body is not JSON")

        if self.path == REDEEM_PATH:
            return self.redeem(payload)
        return self.validate(payload)

    def redeem(self, payload):
        ticket = payload.get("ticket", "")
        project_code = payload.get("project_code", "")
        with LOCK:
            snapshot = TICKETS.pop(ticket, None)
        if not snapshot:
            return fail(self, 403, "invalid_ticket", "ticket is unknown or already used")
        if snapshot["project_code"] != project_code:
            return fail(self, 403, "project_mismatch", "ticket was issued for another project")
        if snapshot["expires_at"] < now():
            return fail(self, 403, "expired_ticket", "ticket expired")
        principal = self.principal(
            snapshot["user_id"], project_code, snapshot["session_id"],
            snapshot.get("display_name", ""), issued=True,
        )
        if principal is None:
            return fail(self, 403, "forbidden", "no active membership")
        return ok(self, principal)

    def validate(self, payload):
        user_id = payload.get("user_id", "")
        project_code = payload.get("project_code", "")
        principal = self.principal(
            user_id, project_code, payload.get("pixlab_session_id", ""), "", issued=False,
        )
        if principal is None:
            return fail(self, 403, "forbidden", "membership revoked")
        # A permission change must invalidate the caller's cached snapshot.
        if payload.get("permission_version") != principal["permission_version"]:
            return fail(self, 403, "permission_changed", "permission version changed")
        return ok(self, principal)

    def principal(self, user_id, project_code, session_id, display_name, issued):
        state = membership_state(user_id, project_code)
        if not state["allowed"]:
            return None
        return {
            "user_id": user_id,
            "uid": user_id,
            "display_name": display_name or user_id,
            "project_code": project_code,
            "project_name": project_code,
            "pixlab_session_id": session_id or ("sess-" + secrets.token_hex(6)),
            "permission_version": state["permission_version"],
            "binding_revision": state["binding_revision"],
            "capabilities": state["capabilities"],
        }

    def control(self, raw):
        payload = json.loads(raw or b"{}")
        action = self.path[len("/_test/"):]
        if action == "ticket":
            ticket = secrets.token_urlsafe(24)
            with LOCK:
                TICKETS[ticket] = {
                    "user_id": payload["user_id"],
                    "project_code": payload["project_code"],
                    "session_id": payload.get("session_id") or secrets.token_hex(8),
                    "display_name": payload.get("display_name", ""),
                    "expires_at": now() + int(payload.get("ttl", 60)),
                }
            return ok(self, {"ticket": ticket})
        if action in ("revoke", "grant"):
            key = (payload["user_id"], payload["project_code"])
            state = membership_state(*key)
            with LOCK:
                if action == "revoke":
                    state = dict(state, allowed=False, permission_version=state["permission_version"] + 1)
                else:
                    state = dict(state, allowed=True, permission_version=state["permission_version"] + 1)
                if "capabilities" in payload:
                    state["capabilities"] = payload["capabilities"]
                if "binding_revision" in payload:
                    state["binding_revision"] = payload["binding_revision"]
                MEMBERSHIPS[key] = state
            return ok(self, state)
        return fail(self, 404, "not_found", action)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--port", type=int, default=9000)
    parser.add_argument("--platform", default="pixlab")
    parser.add_argument("--header-prefix", default="X-PixLab")
    parser.add_argument("--secret", default="")
    parser.add_argument("--key-id", default="e2e-key")
    args = parser.parse_args()
    Config.platform = args.platform
    Config.header_prefix = args.header_prefix
    Config.key_id = args.key_id
    Config.secret = args.secret
    server = ThreadingHTTPServer(("0.0.0.0", args.port), Handler)
    print(f"mock host {args.platform} listening on {args.port} prefix={args.header_prefix}", flush=True)
    server.serve_forever()


if __name__ == "__main__":
    main()
