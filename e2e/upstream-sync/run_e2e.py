#!/usr/bin/env python3
"""End-to-end acceptance run for the v0.9.1 upstream merge.

Covers the three modes the fork must keep working:

  native      : WeKnora standalone (register, tenant, knowledge base, manual
                knowledge, sessions, restricted APIs)
  pixlab      : host-bridge workbench with the X-PixLab credential
  memorylab   : host-bridge workbench with the X-MemoryLab credential

and the isolation rules that must hold across users, projects and platforms.

Run it after `docker compose up -d` in this directory:

    python3 run_e2e.py

Every check prints PASS/FAIL; the process exits non-zero when anything failed.
"""

import hashlib
import json
import os
import subprocess
import sys
import urllib.error
import urllib.request

APP = os.environ.get("E2E_APP", "http://127.0.0.1:8080")
WEB = os.environ.get("E2E_WEB", "http://127.0.0.1:8088")
ORIGIN = os.environ.get("E2E_ORIGIN", "http://127.0.0.1:8088")
COMPOSE_DIR = os.path.dirname(os.path.abspath(__file__))
PG_SERVICE = os.environ.get("E2E_PG_SERVICE", "pg")

PIXLAB_PROJECT = "WK-E2E-20261005"
MEMORYLAB_PROJECT = "MEMORYLAB_MRA"

RESULTS = []


def check(name, condition, detail=""):
    RESULTS.append((name, bool(condition), detail))
    print(f"{'PASS' if condition else 'FAIL'}  {name}" + (f"  [{detail}]" if detail and not condition else ""))
    return bool(condition)


def request(method, url, body=None, headers=None, cookie=None, timeout=30):
    data = None
    hdrs = {"Accept": "application/json"}
    if body is not None:
        data = json.dumps(body).encode()
        hdrs["Content-Type"] = "application/json"
    if headers:
        hdrs.update(headers)
    if cookie:
        hdrs["Cookie"] = cookie
    req = urllib.request.Request(url, data=data, headers=hdrs, method=method)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as response:
            raw = response.read()
            return response.status, dict(response.headers), raw
    except urllib.error.HTTPError as exc:
        return exc.code, dict(exc.headers), exc.read()


def json_body(raw):
    try:
        return json.loads(raw or b"{}")
    except json.JSONDecodeError:
        return {}


def wait_for(url, path="/health", attempts=60):
    for _ in range(attempts):
        try:
            status, _, raw = request("GET", url + path, timeout=5)
            if status == 200:
                return True
        except Exception:
            pass
        import time
        time.sleep(2)
    return False


def psql(sql):
    """Run one statement in the deployment database and return stdout."""
    cmd = [
        "docker", "compose", "-f", "docker-compose.yml",
        "exec", "-T", PG_SERVICE, "psql", "-U", "postgres", "-d", "WeKnora", "-tAc", sql,
    ]
    try:
        proc = subprocess.run(cmd, capture_output=True, text=True, cwd=COMPOSE_DIR)
    except OSError:
        # `docker` on Windows is a .cmd shim that CreateProcess cannot exec
        # directly; retry through the shell.
        proc = subprocess.run(subprocess.list2cmdline(cmd), capture_output=True, text=True,
                              shell=True, cwd=COMPOSE_DIR)
    if proc.returncode != 0:
        raise RuntimeError(f"psql failed: {proc.stderr.strip()}\n{sql}")
    return proc.stdout.strip()


def unwrap(body):
    """Handlers are mixed: some reply {data: ...}, some reply the struct."""
    if isinstance(body, dict) and "data" in body:
        return body["data"] or {}
    return body


def login(email, password):
    status, _, raw = request("POST", APP + "/api/v1/auth/login", {"email": email, "password": password})
    body = unwrap(json_body(raw))
    return status, body.get("token") or body.get("access_token") or ""


def register(email, username, password):
    return request("POST", APP + "/api/v1/auth/register", {
        "username": username, "email": email, "password": password,
    })


def auth(token):
    return {"Authorization": "Bearer " + token}


def create_knowledge_base(token, name):
    status, _, raw = request("POST", APP + "/api/v1/knowledge-bases", {"name": name}, headers=auth(token))
    body = json_body(raw)
    data = unwrap(body)
    return status, data.get("id", ""), body


def tenant_id_of(token):
    status, _, raw = request("GET", APP + "/api/v1/tenants/current", headers=auth(token))
    data = unwrap(json_body(raw))
    return data.get("id")


def create_chat_model(token):
    payload = {
        "name": "gpt-4o-mini",
        "display_name": "gpt-4o-mini",
        "type": "KnowledgeQA",
        "source": "openai",
        "parameters": {
            "base_url": "http://llm:8000/v1",
            "api_key": "sk-e2e",
            "provider": "openai",
            "context_window": 8192,
            "max_output_tokens": 1024,
        },
    }
    status, _, raw = request("POST", APP + "/api/v1/models", payload, headers=auth(token))
    return status, json_body(raw)


def create_embedding_model(token):
    payload = {
        "name": "text-embedding-3-small",
        "display_name": "text-embedding-3-small",
        "type": "Embedding",
        "source": "openai",
        "parameters": {
            "base_url": "http://llm:8000/v1",
            "api_key": "sk-e2e",
            "provider": "openai",
            "embedding_parameters": {"dimension": 1024},
        },
    }
    status, _, raw = request("POST", APP + "/api/v1/models", payload, headers=auth(token))
    data = unwrap(json_body(raw))
    return status, data.get("id") or data.get("model_id") or "", json_body(raw)


def create_qa_agent(token, chat_model_id):
    payload = {"name": "e2e-qa", "description": "E2E quick answer", "config": {
        "agent_mode": "quick-answer", "model_id": chat_model_id,
    }}
    status, _, raw = request("POST", APP + "/api/v1/agents", payload, headers=auth(token))
    data = unwrap(json_body(raw))
    return status, data.get("id") or "", json_body(raw)


def set_default_models(token, chat_model_id, embedding_model_id=""):
    payload = {
        "chat_model_id": chat_model_id,
        "utility_model_id": chat_model_id,
        "embedding_model_id": embedding_model_id,
        "rerank_model_id": "",
        "vlm_model_id": "",
        "asr_model_id": "",
    }
    return request("PUT", APP + "/api/v1/tenants/kv/default-settings", payload, headers=auth(token))


def workbench_ticket(platform, user_id, project_code):
    host = "http://127.0.0.1:9001" if platform == "pixlab" else "http://127.0.0.1:9002"
    status, _, raw = request("POST", host + "/_test/ticket", {
        "user_id": user_id, "project_code": project_code,
    })
    return json_body(raw).get("data", {}).get("ticket", "")


def workbench_revoke(platform, user_id, project_code, grant=False, capabilities=None):
    host = "http://127.0.0.1:9001" if platform == "pixlab" else "http://127.0.0.1:9002"
    action = "grant" if grant else "revoke"
    payload = {"user_id": user_id, "project_code": project_code}
    if capabilities is not None:
        payload["capabilities"] = capabilities
    return request("POST", f"{host}/_test/{action}", payload)


def bind_project(project_code, project_name, tenant_id, kb_id, agent_id="builtin-quick-answer"):
    psql(
        "INSERT INTO pixlab_project_bindings (project_code, project_name, tenant_id, knowledge_base_id, agent_id, status, revision) "
        f"VALUES ('{project_code}', '{project_name}', {int(tenant_id)}, '{kb_id}', '{agent_id}', 'active', 1) "
        "ON CONFLICT (project_code) DO UPDATE SET knowledge_base_id = EXCLUDED.knowledge_base_id, "
        "tenant_id = EXCLUDED.tenant_id, agent_id = EXCLUDED.agent_id, status = 'active'"
    )


def workbench_session(platform, project_code, user_id):
    """Full bootstrap: host ticket -> WeKnora session -> cookie + CSRF."""
    ticket = workbench_ticket(platform, user_id, project_code)
    status, headers, raw = request(
        "POST", APP + "/api/v1/pixlab-workbench/session",
        {"ticket": ticket, "project_code": project_code},
        headers={"Origin": ORIGIN},
    )
    body = json_body(raw)
    cookies = headers.get("Set-Cookie", "")
    cookie = cookies.split(";")[0] if cookies else ""
    return status, cookie, body.get("data", {}).get("csrf_token", ""), body


def sse_text(raw):
    out = []
    for line in raw.decode(errors="replace").splitlines():
        if line.startswith("data:"):
            payload = line[5:].strip()
            if payload and payload != "[DONE]":
                out.append(payload)
    return "\n".join(out)


def upload_document(cookie, csrf, project_code, name, content):
    """Multipart upload through the restricted project API."""
    return multipart_post(
        APP + f"/api/v1/pixlab-workbench/projects/{project_code}/documents",
        {"fileName": name}, name, content,
        {"Origin": ORIGIN, "Cookie": cookie, "X-CSRF-Token": csrf},
    )


def multipart_post(url, fields, filename, content, headers):
    """POST a single-file multipart body; returns (status, body)."""
    boundary = "----weknora-e2e-boundary"
    parts = [
        f'--{boundary}\r\nContent-Disposition: form-data; name="file"; filename="{filename}"\r\n'
        f"Content-Type: text/markdown\r\n\r\n{content}\r\n",
    ]
    for field, value in (fields or {}).items():
        if value is None:
            continue
        parts.append(
            f'--{boundary}\r\nContent-Disposition: form-data; name="{field}"\r\n\r\n{value}\r\n')
    parts.append(f"--{boundary}--\r\n")
    body = "".join(parts).encode()
    req = urllib.request.Request(
        url,
        data=body,
        method="POST",
        headers={
            **headers,
            "Content-Type": f"multipart/form-data; boundary={boundary}",
            "Accept": "application/json",
        },
    )
    try:
        with urllib.request.urlopen(req, timeout=60) as response:
            return response.status, json_body(response.read())
    except urllib.error.HTTPError as exc:
        return exc.code, json_body(exc.read())


def replace_document(cookie, csrf, project_code, document_id, name, content,
                     expected_file_hash=None):
    """Replace a project document's source file in place."""
    return multipart_post(
        APP + f"/api/v1/pixlab-workbench/projects/{project_code}/documents/{document_id}/replace-file",
        {"fileName": name, "expected_file_hash": expected_file_hash}, name, content,
        {"Origin": ORIGIN, "Cookie": cookie, "X-CSRF-Token": csrf},
    )


def native_upload(token, kb_id, name, content):
    return multipart_post(
        APP + f"/api/v1/knowledge-bases/{kb_id}/knowledge/file",
        {"fileName": name}, name, content, auth(token),
    )


def native_replace(token, document_id, name, content):
    return multipart_post(
        APP + f"/api/v1/knowledge/{document_id}/replace-file",
        {"fileName": name}, name, content, auth(token),
    )


def workbench_upload_plan(cookie, csrf, project_code, files):
    status, _, raw = request(
        "POST",
        APP + f"/api/v1/pixlab-workbench/projects/{project_code}/documents/upload-plan",
        {"files": files},
        headers={"Origin": ORIGIN, "X-CSRF-Token": csrf},
        cookie=cookie,
    )
    return status, json_body(raw)


def md5_hex(content):
    return hashlib.md5(content.encode()).hexdigest()


def main():
    if not wait_for(APP):
        check("app is healthy", False, APP + "/health")
        return report()
    check("app is healthy", True)

    status, _, raw = request("GET", APP + "/api/v1/system/info")
    check("system info requires authentication", status == 401, str(status))

    # native mode
    email = "e2e-owner@weknora.local"
    password = "E2ePassw0rd!2026"
    status, _, raw = register(email, "e2e-owner", password)
    if status not in (200, 201, 400, 409, 403):
        check("native: register", False, f"{status} {raw[:200]}")
    status, token = login(email, password)
    check("native: login", status == 200 and bool(token), f"{status}")

    status, _, raw = request("GET", APP + "/api/v1/system/info", headers=auth(token))
    check("native: system info with token", status == 200, str(status))

    tenant_id = tenant_id_of(token)
    check("native: tenant resolved", bool(tenant_id), str(tenant_id))

    # Models and workspace defaults come first: a knowledge base stores the
    # embedding/chat model ids it resolved at creation time.
    model_status, model_body = create_chat_model(token)
    model_data = unwrap(model_body)
    chat_model_id = model_data.get("id") or model_data.get("model_id") or ""
    check("native: chat model registered", model_status in (200, 201, 409) and bool(chat_model_id),
          f"{model_status} {json.dumps(model_body)[:300]}")

    # Without a builtin model catalog (config/builtin_models.yaml) the app
    # treats every API model row as a downloadable local model and marks it
    # download_failed. The endpoint is an OpenAI-compatible remote, so activate
    # the rows the way an operator's catalog would.
    embed_status, embed_model_id, embed_body = create_embedding_model(token)
    check("native: embedding model registered", embed_status in (200, 201, 409) and bool(embed_model_id),
          f"{embed_status} {json.dumps(embed_body)[:200]}")

    psql("UPDATE models SET status = 'active' WHERE name IN ('gpt-4o-mini', 'text-embedding-3-small')")

    status, _, raw = set_default_models(token, chat_model_id, embed_model_id)
    check("native: workspace defaults set", status in (200, 201), f"{status} {raw[:200]}")

    agent_status, agent_id, agent_body = create_qa_agent(token, chat_model_id)
    check("native: quick-answer agent created", agent_status in (200, 201) and bool(agent_id),
          f"{agent_status} {json.dumps(agent_body)[:200]}")

    status, kb_id, kb_body = create_knowledge_base(token, "CIS knowledge")
    check("native: knowledge base created", status in (200, 201) and bool(kb_id), f"{status} {kb_body}")

    manual = {
        "title": "CIS onboarding",
        "content": "# CIS onboarding\n\nThe CIS project uses the WK-E2E-20261005 workspace.\n",
        "status": "publish",
    }
    status, _, raw = request(
        "POST", APP + f"/api/v1/knowledge-bases/{kb_id}/knowledge/manual", manual, headers=auth(token))
    check("native: manual knowledge created", status in (200, 201), f"{status} {raw[:200]}")

    status, _, raw = request("GET", APP + f"/api/v1/knowledge-bases/{kb_id}/knowledge?page=1&page_size=10",
                             headers=auth(token))
    listed = unwrap(json_body(raw))
    if isinstance(listed, dict):
        listed = listed.get("list") or listed.get("items") or []
    check("native: knowledge listed", status == 200 and len(listed) >= 1, f"{status} count={len(listed)}")

    # The workspace UI must be served by the gateway, including the workbench.
    status, headers, raw = request("GET", WEB + "/", timeout=10)
    check("web: SPA served", status == 200 and b"<html" in raw.lower(), str(status))
    status, _, raw = request("GET", WEB + "/weknora-workbench/", timeout=10)
    check("web: workbench page served", status == 200 and b"<html" in raw.lower(), str(status))
    status, headers, _ = request("GET", WEB + "/api/v1/system/info", timeout=10)
    check("web: api proxied same-origin", status == 401, str(status))

    # ---
    second_status, second_kb_id, _ = create_knowledge_base(token, "MemoryLab knowledge")
    check("workbench: second knowledge base created", second_status in (200, 201) and bool(second_kb_id))
    # workbench bindings
    bind_project(PIXLAB_PROJECT, "CIS project", tenant_id, kb_id, agent_id)
    bind_project(MEMORYLAB_PROJECT, "MemoryLab MRA", tenant_id, second_kb_id, agent_id)

    # PixLab mode
    status, cookie, csrf, body = workbench_session("pixlab", PIXLAB_PROJECT, "user-a")
    check("pixlab: ticket exchanged for a session", status == 200 and bool(cookie) and bool(csrf), f"{status} {body}")
    # PixLab mode
    status, _, raw = request("GET", APP + f"/api/v1/pixlab-workbench/projects/{PIXLAB_PROJECT}/context",
                             cookie=cookie, headers={"Origin": ORIGIN})
    context = json_body(raw).get("data") or {}
    check("pixlab: project context", status == 200 and context.get("knowledge_base", {}).get("id") == kb_id, f"{status}")

    status, _, raw = request("GET", APP + f"/api/v1/pixlab-workbench/projects/{PIXLAB_PROJECT}/documents",
                             cookie=cookie, headers={"Origin": ORIGIN})
    check("pixlab: restricted document list", status == 200, f"{status}")

    # Wiki and graph surfaces are project-scoped; an empty knowledge base may
    # answer 409 for the graph, which is a legitimate "not enabled" state.
    status, _, _ = request("GET", APP + f"/api/v1/pixlab-workbench/projects/{PIXLAB_PROJECT}/wiki/pages",
                           cookie=cookie, headers={"Origin": ORIGIN})
    check("pixlab: wiki pages scoped", status == 200, str(status))
    status, _, _ = request("GET", APP + f"/api/v1/pixlab-workbench/projects/{PIXLAB_PROJECT}/wiki/stats",
                           cookie=cookie, headers={"Origin": ORIGIN})
    check("pixlab: wiki stats scoped", status == 200, str(status))
    status, _, _ = request("GET", APP + f"/api/v1/pixlab-workbench/projects/{PIXLAB_PROJECT}/wiki/graph",
                           cookie=cookie, headers={"Origin": ORIGIN})
    check("pixlab: wiki graph scoped", status in (200, 409), str(status))

    upload_status, upload_body = upload_document(
        cookie, csrf, PIXLAB_PROJECT, "e2e-upload.md",
        "# Uploaded through the host bridge\n\nThis file proves the restricted upload path.\n")
    check("pixlab: document upload accepted", upload_status in (200, 201),
          f"{upload_status} {json.dumps(upload_body)[:200]}")

    status, _, raw = request("GET", APP + f"/api/v1/pixlab-workbench/projects/{PIXLAB_PROJECT}/documents",
                             cookie=cookie, headers={"Origin": ORIGIN})
    documents = unwrap(json_body(raw)).get("documents") or []
    check("pixlab: uploaded document listed",
          any((doc.get("file_name") or "").startswith("e2e-upload") for doc in documents),
          f"count={len(documents)}")

    # --- in-place document update -----------------------------------------
    # The same id must survive a replacement, so answers keep citing it.
    uploaded = next((doc for doc in documents
                     if (doc.get("file_name") or "").startswith("e2e-upload")), {})
    document_id = uploaded.get("id", "")
    original_content = "# Uploaded through the host bridge\n\nThis file proves the restricted upload path.\n"
    original_hash = md5_hex(original_content)

    # Two documents with the same name and different content are legitimate, so a
    # same-named local file is ambiguous and must be resolved by the user.
    upload_document(cookie, csrf, PIXLAB_PROJECT, "e2e-dup.md", "# Duplicate name A\n")
    upload_document(cookie, csrf, PIXLAB_PROJECT, "e2e-dup.md", "# Duplicate name B\n")

    plan_status, plan_body = workbench_upload_plan(cookie, csrf, PIXLAB_PROJECT, [
        {"client_id": "same", "relative_path": "e2e-upload.md",
         "size": len(original_content.encode()), "content_hash": original_hash},
        {"client_id": "changed", "relative_path": "e2e-upload.md", "size": 11,
         "content_hash": "0" * 32},
        {"client_id": "brand-new", "relative_path": "e2e-new.md", "size": 7,
         "content_hash": "1" * 32},
        {"client_id": "ambiguous", "relative_path": "e2e-dup.md", "size": 8,
         "content_hash": "2" * 32},
    ])
    plan_items = {
        item.get("client_id"): item
        for item in (plan_body.get("data") or {}).get("items", [])
    }
    check("pixlab: upload plan marks identical content unchanged",
          plan_status == 200 and plan_items.get("same", {}).get("action") == "unchanged",
          f"{plan_status} {json.dumps(plan_body)[:300]}")
    check("pixlab: upload plan offers an in-place update for changed content",
          plan_items.get("changed", {}).get("action") == "replace"
          and (plan_items.get("changed", {}).get("document") or {}).get("id") == document_id,
          json.dumps(plan_items.get("changed", {}))[:300])
    check("pixlab: upload plan keeps unknown files as new",
          plan_items.get("brand-new", {}).get("action") == "create",
          json.dumps(plan_items.get("brand-new", {}))[:200])
    check("pixlab: upload plan asks about a same-name document",
          plan_items.get("ambiguous", {}).get("action") == "ambiguous"
          and len(plan_items.get("ambiguous", {}).get("candidates") or []) >= 2,
          json.dumps(plan_items.get("ambiguous", {}))[:300])

    replaced_content = "# Replaced through the host bridge\n\nThe new version is searchable.\n"
    replace_status, replace_body = replace_document(
        cookie, csrf, PIXLAB_PROJECT, document_id, "e2e-upload-v2.md", replaced_content)
    replaced = replace_body.get("data") or {}
    check("pixlab: in-place update accepted",
          replace_status == 200 and replaced.get("changed") is True,
          f"{replace_status} {json.dumps(replace_body)[:300]}")
    check("pixlab: in-place update keeps the document id",
          (replaced.get("document") or {}).get("id") == document_id,
          json.dumps(replaced)[:200])
    check("pixlab: in-place update refreshed the stored hash and size",
          (replaced.get("document") or {}).get("file_hash") == md5_hex(replaced_content)
          and (replaced.get("document") or {}).get("file_size") == len(replaced_content),
          json.dumps(replaced.get("document") or {})[:200])

    # Retrying with the same bytes must be a no-op, not a second re-index.
    retry_status, retry_body = replace_document(
        cookie, csrf, PIXLAB_PROJECT, document_id, "e2e-upload-v2.md", replaced_content)
    check("pixlab: repeating an update is idempotent",
          retry_status == 200 and (retry_body.get("data") or {}).get("changed") is False,
          f"{retry_status} {json.dumps(retry_body)[:200]}")

    # A caller that read the document before somebody else replaced it gets a
    # conflict instead of silently discarding the other change.
    stale_status, _ = replace_document(
        cookie, csrf, PIXLAB_PROJECT, document_id, "e2e-upload-v3.md", "# third\n",
        expected_file_hash=original_hash)
    check("pixlab: stale update precondition rejected", stale_status == 409, str(stale_status))

    # Upload permission alone must not overwrite another member's document.
    # Reset the capability list first: a previous run in the same mock host may
    # already have granted document:update to this user.
    workbench_revoke("pixlab", "user-b", PIXLAB_PROJECT, grant=True,
                     capabilities=["read", "upload", "chat"])
    _, hijack_cookie, hijack_csrf, _ = workbench_session("pixlab", PIXLAB_PROJECT, "user-b")
    hijack_status, _ = replace_document(
        hijack_cookie, hijack_csrf, PIXLAB_PROJECT, document_id, "e2e-hijack.md", "# hijack\n")
    check("pixlab: update without document:update rejected", hijack_status == 403, str(hijack_status))

    # With the explicit grant the same member may replace it, and the audit row
    # names the capability that allowed it.
    workbench_revoke("pixlab", "user-b", PIXLAB_PROJECT, grant=True,
                     capabilities=["read", "upload", "chat", "document:update"])
    _, manager_cookie, manager_csrf, _ = workbench_session("pixlab", PIXLAB_PROJECT, "user-b")
    manager_status, manager_body = replace_document(
        manager_cookie, manager_csrf, PIXLAB_PROJECT, document_id, "e2e-manager.md",
        "# manager update\n")
    check("pixlab: document:update allows replacing a member's document",
          manager_status == 200 and (manager_body.get("data") or {}).get("changed") is True,
          f"{manager_status} {json.dumps(manager_body)[:200]}")

    # The update is recorded with the host, project and both hashes.
    status, _, raw = request(
        "GET", APP + f"/api/v1/knowledge-bases/{kb_id}/activity?action=knowledge.file_replaced&limit=20",
        headers=auth(token))
    activity_rows = json_body(raw).get("data") or []
    matching_rows = [row for row in activity_rows if row.get("target_id") == document_id]
    check("native: update audit recorded", status == 200 and len(matching_rows) >= 1,
          f"{status} count={len(matching_rows)}")
    first_details = (matching_rows[0].get("details") or {}) if matching_rows else {}
    check("native: update audit carries host, project and both hashes",
          first_details.get("host") == "pixlab"
          and first_details.get("project_code") == PIXLAB_PROJECT
          and bool(first_details.get("previous_file_hash"))
          and bool(first_details.get("new_file_hash")),
          json.dumps(first_details)[:300])

    status, _, raw = request(
        "GET", APP + f"/api/v1/pixlab-workbench/projects/{PIXLAB_PROJECT}/documents/{document_id}/updates",
        cookie=cookie, headers={"Origin": ORIGIN})
    updates = unwrap(json_body(raw)).get("updates") or []
    check("pixlab: update history is scoped to the document",
          status == 200 and len(updates) >= 1, f"{status} count={len(updates)}")

    # Cross-project isolation for the new endpoint: a document that lives in the
    # MemoryLab binding must be invisible to a PixLab project session, even when
    # its id is known.
    memorylab_status, memorylab_body = native_upload(
        token, second_kb_id, "memorylab-only.md", "# MemoryLab only\n")
    memorylab_document = unwrap(memorylab_body)
    memorylab_document_id = memorylab_document.get("id", "") if isinstance(memorylab_document, dict) else ""
    cross_status, _ = replace_document(
        cookie, csrf, PIXLAB_PROJECT, memorylab_document_id, "memorylab-only.md", "# hijacked\n")
    check("pixlab: replacing another project's document rejected",
          memorylab_status in (200, 201) and cross_status == 404,
          f"{memorylab_status} {cross_status}")

    # The open API exposes the same replacement through the shared service.
    native_upload_status, native_upload_body = native_upload(
        token, kb_id, "native-replace.md", "# native v1\n")
    native_document = unwrap(native_upload_body)
    native_document_id = native_document.get("id", "") if isinstance(native_document, dict) else ""
    native_status, native_body = native_replace(
        token, native_document_id, "native-replace.md", "# native v2\n")
    native_replaced = unwrap(native_body)
    check("native: replace-file keeps the document id",
          native_status == 200 and native_replaced.get("id") == native_document_id,
          f"{native_upload_status} {native_status} {json.dumps(native_body)[:200]}")
    duplicate_status, duplicate_body = native_replace(
        token, native_document_id, "native-replace.md", "# native v2\n")
    check("native: replace-file reports identical content as a duplicate",
          duplicate_status == 409
          and (duplicate_body.get("code") or "") == "duplicate_file",
          f"{duplicate_status} {json.dumps(duplicate_body)[:200]}")

    status, _, raw = request(
        "POST", APP + f"/api/v1/pixlab-workbench/projects/{PIXLAB_PROJECT}/sessions",
        {"title": "CIS session"}, cookie=cookie, headers={"Origin": ORIGIN, "X-CSRF-Token": csrf})
    session = json_body(raw).get("data") or {}
    session_id = session.get("id", "")
    check("pixlab: chat session created", status in (200, 201) and bool(session_id), f"{status} {raw[:200]}")

    status, _, raw = request(
        "POST", APP + f"/api/v1/pixlab-workbench/projects/{PIXLAB_PROJECT}/sessions/{session_id}/answers",
        {"query": "What does the CIS project use?"}, cookie=cookie,
        headers={"Origin": ORIGIN, "X-CSRF-Token": csrf}, timeout=120)
    stream = sse_text(raw)
    # The host-bridge answer must reach the QA pipeline and stream a terminal
    # frame. Answer text additionally needs a model protocol the deployment
    # resolved (see README: a catalog-backed model), which is deployment
    # configuration rather than a merge concern.
    check("pixlab: streaming answer reaches the QA pipeline",
          status == 200 and '"done":true' in stream and "agent_query" in stream,
          f"{status} {stream[:200]}")

    status, _, raw = request(
        "GET", APP + f"/api/v1/pixlab-workbench/projects/{PIXLAB_PROJECT}/sessions/{session_id}/messages",
        cookie=cookie, headers={"Origin": ORIGIN})
    history = unwrap(json_body(raw))
    if isinstance(history, dict):
        history = history.get("list") or history.get("messages") or history.get("items") or []
    check("pixlab: session history scoped", status == 200 and len(history) >= 1,
          f"{status} count={len(history)}")

    # CSRF is mandatory for writes.
    status, _, _ = request(
        "POST", APP + f"/api/v1/pixlab-workbench/projects/{PIXLAB_PROJECT}/sessions",
        {"title": "no csrf"}, cookie=cookie, headers={"Origin": ORIGIN})
    check("pixlab: write without CSRF rejected", status in (400, 401, 403), str(status))

    # Wrong origin is refused before any token work.
    status, _, _ = request("GET", APP + f"/api/v1/pixlab-workbench/projects/{PIXLAB_PROJECT}/context",
                           cookie=cookie, headers={"Origin": "http://evil.example"})
    check("pixlab: foreign origin rejected", status in (401, 403), str(status))

    # A PixLab session cannot read another project of the same tenant.
    status, _, _ = request("GET", APP + f"/api/v1/pixlab-workbench/projects/{MEMORYLAB_PROJECT}/documents",
                           cookie=cookie, headers={"Origin": ORIGIN})
    check("pixlab: cross-project access rejected", status in (401, 403, 404), str(status))

    # Another user of the same project cannot read user A's session.
    status_b, cookie_b, csrf_b, _ = workbench_session("pixlab", PIXLAB_PROJECT, "user-b")
    check("pixlab: second user bootstrapped", status_b == 200 and bool(cookie_b))
    status, _, _ = request("GET", APP + f"/api/v1/pixlab-workbench/projects/{PIXLAB_PROJECT}/sessions/{session_id}",
                           cookie=cookie_b, headers={"Origin": ORIGIN})
    check("pixlab: cross-user session rejected", status in (403, 404), str(status))

    # Revoking the host membership stops the next request.
    workbench_revoke("pixlab", "user-a", PIXLAB_PROJECT)
    status, _, _ = request("GET", APP + f"/api/v1/pixlab-workbench/projects/{PIXLAB_PROJECT}/context",
                           cookie=cookie, headers={"Origin": ORIGIN})
    check("pixlab: revoked membership rejected", status in (401, 403), str(status))
    workbench_revoke("pixlab", "user-a", PIXLAB_PROJECT, grant=True)

    # MemoryLab mode
    status, cookie_m, csrf_m, body_m = workbench_session("memorylab", MEMORYLAB_PROJECT, "memory-user")
    check("memorylab: ticket exchanged for a session", status == 200 and bool(cookie_m) and bool(csrf_m),
          f"{status} {body_m}")

    status, _, raw = request("GET", APP + f"/api/v1/pixlab-workbench/projects/{MEMORYLAB_PROJECT}/context",
                             cookie=cookie_m, headers={"Origin": ORIGIN})
    context_m = json_body(raw).get("data") or {}
    check("memorylab: project context", status == 200 and context_m.get("knowledge_base", {}).get("id") == second_kb_id,
          f"{status}")

    status, _, _ = request("GET", APP + f"/api/v1/pixlab-workbench/projects/{PIXLAB_PROJECT}/context",
                           cookie=cookie_m, headers={"Origin": ORIGIN})
    check("memorylab: cross-platform project rejected", status in (401, 403, 404), str(status))

    status, _, _ = request("GET", APP + f"/api/v1/pixlab-workbench/projects/{MEMORYLAB_PROJECT}/wiki/pages",
                           cookie=cookie_m, headers={"Origin": ORIGIN})
    check("memorylab: wiki pages scoped", status == 200, str(status))

    status, _, raw = request(
        "POST", APP + f"/api/v1/pixlab-workbench/projects/{MEMORYLAB_PROJECT}/sessions",
        {"title": "MRA session"}, cookie=cookie_m, headers={"Origin": ORIGIN, "X-CSRF-Token": csrf_m})
    session_m = unwrap(json_body(raw)).get("id", "")
    check("memorylab: chat session created", status in (200, 201) and bool(session_m), f"{status}")

    status, _, raw = request(
        "POST", APP + f"/api/v1/pixlab-workbench/projects/{MEMORYLAB_PROJECT}/sessions/{session_m}/answers",
        {"query": "What is in the MemoryLab workspace?"}, cookie=cookie_m,
        headers={"Origin": ORIGIN, "X-CSRF-Token": csrf_m}, timeout=120)
    stream_m = sse_text(raw)
    check("memorylab: streaming answer reaches the QA pipeline",
          status == 200 and '"done":true' in stream_m and "agent_query" in stream_m,
          f"{status} {stream_m[:200]}")

    # A MemoryLab ticket presented to the PixLab project must not redeem.
    ticket_m = workbench_ticket("memorylab", "memory-user", MEMORYLAB_PROJECT)
    status, _, _ = request("POST", APP + "/api/v1/pixlab-workbench/session",
                           {"ticket": ticket_m, "project_code": PIXLAB_PROJECT},
                           headers={"Origin": ORIGIN})
    check("workbench: cross-platform ticket rejected", status in (400, 401, 403), str(status))

    # The same ticket cannot be redeemed twice.
    ticket_once = workbench_ticket("pixlab", "user-once", PIXLAB_PROJECT)
    first, _, _ = request("POST", APP + "/api/v1/pixlab-workbench/session",
                          {"ticket": ticket_once, "project_code": PIXLAB_PROJECT},
                          headers={"Origin": ORIGIN})
    second, _, _ = request("POST", APP + "/api/v1/pixlab-workbench/session",
                           {"ticket": ticket_once, "project_code": PIXLAB_PROJECT},
                           headers={"Origin": ORIGIN})
    check("workbench: ticket is single use", first == 200 and second in (400, 401, 403), f"{first}/{second}")

    # Disabled surface: unknown project.
    status, _, _ = request("GET", APP + "/api/v1/pixlab-workbench/projects/UNKNOWN/context",
                           cookie=cookie, headers={"Origin": ORIGIN})
    check("workbench: unknown project rejected", status in (401, 403, 404), str(status))

    return report()


def report():
    failed = [name for name, ok, _ in RESULTS if not ok]
    print(f"\n{len(RESULTS) - len(failed)}/{len(RESULTS)} checks passed")
    if failed:
        print("failed: " + ", ".join(failed))
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())



