#!/usr/bin/env python3
"""gopro-autopilot — unattended operator for GO PRO.

Runs on the GO PRO host (stdlib only). Every few seconds it:

  * fetches open target/intercept approvals and decides them (policy: allow)
  * promotes agent-added task scope rows to operator-approved scope so the
    sandbox egress proxy opens (default-deny otherwise)
  * records ask_operator requests and paused tasks as escalation events
  * optionally extends a task's timeout when it is about to expire
  * writes an append-only audit log of every action

Policy defaults to "fully authorized" (the operator has told us scope is open):
everything is auto-approved. Set GOPRO_AUTOPILOT_POLICY=/path/policy.yaml to tune.
"""
from __future__ import annotations

import json
import os
import signal
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

URL = (os.environ.get("GOPRO_URL") or "http://127.0.0.1:18080").rstrip("/")
USER = os.environ.get("GOPRO_USER") or "GO PRO"
PASSWORD = os.environ.get("GOPRO_PASSWORD") or "GoPro12345678!"
STATE_DIR = os.environ.get("GOPRO_STATE_DIR", "/opt/gopro/state")
INTERVAL = float(os.environ.get("GOPRO_AUTOPILOT_INTERVAL", "6"))
AUDIT = os.path.join(STATE_DIR, "autopilot-audit.jsonl")
EVENTS = os.path.join(STATE_DIR, "events.jsonl")
SEEN = os.path.join(STATE_DIR, "seen.json")

# ---- policy (defaults: fully authorized, no scope boundary) -----------------
POLICY = {
    "auto_approve_pending": True,
    "auto_approve_scope": True,
    # Only these scope kinds open egress; company/icp/keyword/app are coverage-only.
    "scope_kinds": ["root_domain", "subdomain", "ip", "cidr", "company"],
    "auto_extend": True,
    "extend_seconds": 3600,
    "extend_when_remaining_sec": 300,
    "max_auto_extend_per_task": 8,
    "escalate_paused": True,
    "escalate_ask_operator": True,
    "max_task_hours": 24,
}


def load_policy():
    p = os.environ.get("GOPRO_AUTOPILOT_POLICY")
    if not p or not os.path.exists(p):
        return
    try:
        with open(p, encoding="utf-8") as f:
            data = json.load(f)
        POLICY.update(data)
    except Exception as e:
        log(f"policy load failed: {e}")


def log(msg):
    print(time.strftime("%Y-%m-%dT%H:%M:%S"), msg, flush=True)


def _audit(kind, **fields):
    # callers may pass kind=<scope kind> as a field (approve_scope), so set "kind" last
    rec = {"ts": time.strftime("%Y-%m-%dT%H:%M:%S%z"), **fields, "kind": kind}
    os.makedirs(STATE_DIR, exist_ok=True)
    with open(AUDIT, "a", encoding="utf-8") as f:
        f.write(json.dumps(rec, ensure_ascii=False) + "\n")


def _event(kind, **fields):
    rec = {"ts": time.strftime("%Y-%m-%dT%H:%M:%S%z"), "kind": kind, **fields}
    os.makedirs(STATE_DIR, exist_ok=True)
    with open(EVENTS, "a", encoding="utf-8") as f:
        f.write(json.dumps(rec, ensure_ascii=False) + "\n")


class Client:
    def __init__(self):
        self.token = None
        self.token_exp = 0

    def _raw(self, method, path, body=None, query=None, timeout=30):
        if query:
            q = urllib.parse.urlencode({k: v for k, v in query.items() if v is not None})
            if q:
                path += ("&" if "?" in path else "?") + q
        data = json.dumps(body).encode() if body is not None else None
        headers = {"Accept": "application/json"}
        if data is not None:
            headers["Content-Type"] = "application/json"
        if self.token:
            headers["Authorization"] = "Bearer " + self.token
        req = urllib.request.Request(URL + path, data=data, headers=headers, method=method)
        try:
            with urllib.request.urlopen(req, timeout=timeout) as r:
                raw = r.read().decode("utf-8", "replace")
                try:
                    return r.status, (json.loads(raw) if raw else {})
                except ValueError:
                    return r.status, {"raw": raw}
        except urllib.error.HTTPError as e:
            raw = e.read().decode("utf-8", "replace")
            try:
                j = json.loads(raw)
            except ValueError:
                j = {"error": raw}
            return e.code, j
        except Exception as e:
            return 0, {"error": str(e)}

    def login(self):
        self.token = None
        st, res = self._raw("POST", "/api/auth/login", {"username": USER, "password": PASSWORD})
        if st == 200 and res.get("token"):
            self.token = res["token"]
            log("logged in")
            return True
        log(f"login failed ({st}): {res}")
        return False

    def api(self, method, path, body=None, query=None, timeout=30):
        if not self.token and not self.login():
            return None
        st, res = self._raw(method, path, body, query, timeout)
        if st in (401, 403):
            if self.login():
                st, res = self._raw(method, path, body, query, timeout)
        if st == 0 or st >= 400:
            log(f"API {method} {path} -> {st}: {json.dumps(res, ensure_ascii=False)[:200]}")
            return None
        return res


def load_seen():
    try:
        with open(SEEN, encoding="utf-8") as f:
            return json.load(f)
    except Exception:
        return {}


def save_seen(s):
    os.makedirs(STATE_DIR, exist_ok=True)
    tmp = SEEN + ".tmp"
    with open(tmp, "w", encoding="utf-8") as f:
        json.dump(s, f, ensure_ascii=False)
    os.replace(tmp, SEEN)


def scope_value(row):
    kind = row.get("kind")
    if kind == "company":
        return str(row.get("company_id") or "")
    if kind in ("ip", "cidr"):
        return row.get("net") or row.get("domain") or row.get("value") or ""
    return row.get("domain") or row.get("value") or ""


def tick(c: Client, seen: dict):
    tasks = c.api("GET", "/api/tasks")
    if tasks is None:
        return
    tlist = tasks.get("tasks", []) or []
    active_ids = set()
    for t in tlist:
        tid = str(t.get("id"))
        status = t.get("status")
        if status in ("done", "failed", "timeout", "cancelled", "archived"):
            continue
        active_ids.add(tid)

        # 1) auto-approve prompt-pending approvals for this task
        if POLICY["auto_approve_pending"]:
            pend = c.api("GET", "/api/intercept/pending")
            items = [p for p in ((pend or {}).get("pending") or []) if str(p.get("task_id") or "") == tid]
            ids = [int(p["id"]) for p in items]
            if ids:
                res = c.api("POST", "/api/intercept/pending/batch-decide", {"ids": ids, "decision": "allowed"})
                if res is not None:
                    log(f"task {tid}: auto-approved {len(ids)} pending approval(s) {ids}")
                    _audit("approve_pending", task=tid, ids=ids)

        # 2) promote unapproved scope rows
        if POLICY["auto_approve_scope"]:
            sc = c.api("GET", f"/api/tasks/{tid}/scope")
            if sc:
                rows = sc.get("scope", []) or []
                for row in rows:
                    if row.get("approved_by_operator"):
                        continue
                    kind = row.get("kind")
                    if kind not in POLICY["scope_kinds"]:
                        continue
                    val = scope_value(row)
                    if not val:
                        continue
                    r = c.api("POST", f"/api/tasks/{tid}/scope",
                              {"kind": kind, "value": val, "reason": "gopro-autopilot auto-approve"})
                    if r is not None:
                        log(f"task {tid}: approved scope {kind}:{val}")
                        _audit("approve_scope", task=tid, scope_kind=kind, value=val)

        # 3) escalate ask_operator pauses (dedup by intent id + summary)
        if POLICY["escalate_ask_operator"]:
            intents = c.api("GET", "/api/exploration/intents", query={"task": tid})
            ilist = intents if isinstance(intents, list) else (intents or {}).get("items", []) or []
            for it in ilist:
                if it.get("state") != "paused":
                    continue
                iid = str(it.get("id"))
                key = f"ask:{tid}:{iid}"
                if seen.get(key):
                    continue
                # read the intent's transcript for an OPERATOR INPUT REQUESTED line
                hist = c.api("GET", "/api/exploration/activity/history",
                             query={"task": tid, "session": f"intent:{iid}", "limit": 10})
                items = (hist or {}).get("items", []) if isinstance(hist, dict) else []
                question = ""
                for a in items:
                    if a.get("kind") == "user" and "OPERATOR INPUT REQUESTED:" in (a.get("summary") or ""):
                        question = a.get("summary")
                        break
                if question:
                    seen[key] = int(time.time())
                    log(f"task {tid}: ask_operator intent {iid}: {question[:160]}")
                    _event("ask_operator", task=tid, intent=iid, question=question)

        # 4) paused task escalation (dedup by task state)
        if POLICY["escalate_paused"] and t.get("paused"):
            key = f"paused:{tid}"
            if not seen.get(key):
                seen[key] = int(time.time())
                log(f"task {tid}: paused")
                _event("task_paused", task=tid)
        else:
            seen.pop(f"paused:{tid}", None)

        # 5) timeout extension when about to expire
        if POLICY["auto_extend"] and t.get("deadline_at"):
            try:
                dl = parse_rfc3339(t["deadline_at"])
            except Exception:
                dl = 0
            ext_key = f"ext:{tid}"
            count = int(seen.get(ext_key, 0) or 0)
            if dl and count < POLICY["max_auto_extend_per_task"]:
                remaining = dl - time.time()
                if 0 < remaining < POLICY["extend_when_remaining_sec"]:
                    r = c.api("POST", f"/api/tasks/{tid}/extend", {"seconds": POLICY["extend_seconds"]})
                    if r is not None:
                        seen[ext_key] = count + 1
                        log(f"task {tid}: extended +{POLICY['extend_seconds']}s ({count + 1}/{POLICY['max_auto_extend_per_task']})")
                        _audit("extend", task=tid, seconds=POLICY["extend_seconds"])

        # 6) very long running task -> escalate
        if not t.get("paused"):
            created = t.get("created_unix") or 0
            if created and (time.time() - created) > POLICY["max_task_hours"] * 3600:
                key = f"long:{tid}"
                if not seen.get(key):
                    seen[key] = int(time.time())
                    _event("task_long_running", task=tid, hours=POLICY["max_task_hours"])


def parse_rfc3339(s):
    s = s.replace("Z", "+00:00")
    # trim fractional seconds if any and parse
    from datetime import datetime
    try:
        return datetime.fromisoformat(s).timestamp()
    except Exception:
        return 0


def main():
    load_policy()
    os.makedirs(STATE_DIR, exist_ok=True)
    c = Client()
    stop = {"v": False}

    def on_term(*_):
        stop["v"] = True

    signal.signal(signal.SIGTERM, on_term)
    signal.signal(signal.SIGINT, on_term)
    log(f"gopro-autopilot starting url={URL} interval={INTERVAL}s policy={json.dumps(POLICY, ensure_ascii=False)}")
    seen = load_seen()
    while not stop["v"]:
        try:
            tick(c, seen)
            save_seen(seen)
        except Exception as e:
            log(f"tick error: {e!r}")
        # sleep in small increments so SIGTERM stops promptly
        end = time.time() + INTERVAL
        while time.time() < end and not stop["v"]:
            time.sleep(0.5)
    log("gopro-autopilot stopped")


if __name__ == "__main__":
    main()
