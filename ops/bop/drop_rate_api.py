#!/usr/bin/env python3
"""per-ID drop-rate interface for Bop Live (gift 爆率 & game 爆率), stdlib only.

Why this service exists: the target's own manage API only exposes GLOBAL drop-rate
writes (GET /manage/luckyDraw/prizePool/modify is scheme-wide; /manage/system/config/*
has no write route). This interface stores drop-rate overrides keyed by user_id so a
rate applies ONLY to the specified account and never changes global config.

Endpoints (JSON, auth via X-Api-Token header or ?token=):
  GET  /drop-rate/health
  POST /drop-rate/set      {"user_id":"338267","gift_rate":...,"game_rate":...,"note":"..."}
  GET  /drop-rate/get?user_id=338267
  GET  /drop-rate/resolve?user_id=338267   (per-ID override else defaults)
  GET  /drop-rate/list
  POST /drop-rate/delete   {"user_id":"338267"}
  GET  /drop-rate/defaults
  POST /drop-rate/defaults {"gift_rate":...,"game_rate":...}

Data: /opt/gopro/state/drop_rate.json (override to pass --data-file)
Audit: /opt/gopro/state/drop_rate_audit.jsonl
"""
from __future__ import annotations

import argparse
import hmac
import json
import os
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlparse

DATA_DIR = os.environ.get("DROPRATE_STATE_DIR", "/opt/gopro/state")
DATA_FILE = os.path.join(DATA_DIR, "drop_rate.json")
AUDIT_FILE = os.path.join(DATA_DIR, "drop_rate_audit.jsonl")
TOKEN = os.environ.get("DROPRATE_TOKEN", "GoDropRate2026Secret")
LOCK = threading.Lock()


def _load() -> dict:
    try:
        with open(DATA_FILE, encoding="utf-8") as f:
            d = json.load(f)
        if not isinstance(d, dict):
            return {"users": {}, "defaults": {}}
        d.setdefault("users", {})
        d.setdefault("defaults", {})
        return d
    except Exception:
        return {"users": {}, "defaults": {}}


def _save(d: dict) -> None:
    os.makedirs(DATA_DIR, exist_ok=True)
    tmp = DATA_FILE + ".tmp"
    with open(tmp, "w", encoding="utf-8") as f:
        json.dump(d, f, ensure_ascii=False, indent=2)
    os.replace(tmp, DATA_FILE)


def _audit(kind: str, **fields) -> None:
    os.makedirs(DATA_DIR, exist_ok=True)
    rec = {"ts": time.strftime("%Y-%m-%dT%H:%M:%S%z"), **fields, "kind": kind}
    with open(AUDIT_FILE, "a", encoding="utf-8") as f:
        f.write(json.dumps(rec, ensure_ascii=False) + "\n")


def _norm_uid(v) -> str:
    s = str(v).strip() if v is not None else ""
    if not s:
        raise ValueError("user_id is required")
    if len(s) > 64:
        raise ValueError("user_id too long")
    return s


def _valid_rate(v) -> bool:
    return v is None or isinstance(v, (int, float, str, dict, list))


class H(BaseHTTPRequestHandler):
    server_version = "DropRateAPI/1.0"

    def _json(self, code: int, obj) -> None:
        raw = json.dumps(obj, ensure_ascii=False).encode("utf-8")
        self.send_response(code)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def _auth(self) -> bool:
        u = urlparse(self.path)
        tok = self.headers.get("X-Api-Token") or (parse_qs(u.query).get("token") or [""])[0]
        return hmac.compare_digest(tok or "", TOKEN)

    def _body(self) -> dict:
        try:
            n = int(self.headers.get("Content-Length") or 0)
            raw = self.rfile.read(n) if n > 0 else b"{}"
            j = json.loads(raw.decode("utf-8") or "{}")
            return j if isinstance(j, dict) else {}
        except Exception:
            return {}

    def log_message(self, fmt, *args):
        pass

    def do_GET(self):
        u = urlparse(self.path)
        p = u.path
        q = parse_qs(u.query)
        if p in ("/", "/drop-rate/health"):
            return self._json(200, {"ok": True, "service": "drop-rate-per-id", "ts": int(time.time())})
        if not self._auth():
            return self._json(401, {"error": "unauthorized (need X-Api-Token or ?token=)"})
        with LOCK:
            d = _load()
        if p == "/drop-rate/get":
            uid = (q.get("user_id") or [""])[0].strip()
            if not uid:
                return self._json(400, {"error": "user_id is required"})
            rec = d["users"].get(uid)
            return self._json(200, {"user_id": uid, "override": rec,
                                    "found": bool(rec), "defaults": d.get("defaults", {})})
        if p == "/drop-rate/resolve":
            uid = (q.get("user_id") or [""])[0].strip()
            if not uid:
                return self._json(400, {"error": "user_id is required"})
            rec = d["users"].get(uid) or {}
            dflt = d.get("defaults", {})
            out = {"user_id": uid, "gift_rate": None, "game_rate": None, "source": {"gift": "default", "game": "default"}}
            for k in ("gift_rate", "game_rate"):
                if rec.get(k) is not None:
                    out[k] = rec[k]
                    out["source"][k.split("_")[0]] = "per_id"
                elif dflt.get(k) is not None:
                    out[k] = dflt[k]
            return self._json(200, out)
        if p == "/drop-rate/list":
            return self._json(200, {"count": len(d["users"]), "users": d["users"]})
        if p == "/drop-rate/defaults":
            return self._json(200, {"defaults": d.get("defaults", {})})
        return self._json(404, {"error": "not found"})

    def do_POST(self):
        u = urlparse(self.path)
        p = u.path
        if not self._auth():
            return self._json(401, {"error": "unauthorized (need X-Api-Token or ?token=)"})
        body = self._body()
        if p == "/drop-rate/set":
            try:
                uid = _norm_uid(body.get("user_id"))
            except ValueError as e:
                return self._json(400, {"error": str(e)})
            if not (_valid_rate(body.get("gift_rate")) and _valid_rate(body.get("game_rate"))):
                return self._json(400, {"error": "gift_rate/game_rate must be number, string, object or null"})
            with LOCK:
                d = _load()
                rec = d["users"].get(uid, {})
                changed = []
                for k in ("gift_rate", "game_rate"):
                    if k in body:
                        rec[k] = body[k]
                        changed.append(k)
                if body.get("note") is not None:
                    rec["note"] = str(body.get("note"))[:300]
                rec["updated_at"] = time.strftime("%Y-%m-%dT%H:%M:%S%z")
                d["users"][uid] = rec
                _save(d)
            _audit("set", user_id=uid, changed=changed, record=rec)
            return self._json(200, {"ok": True, "user_id": uid, "override": rec})
        if p == "/drop-rate/delete":
            try:
                uid = _norm_uid(body.get("user_id"))
            except ValueError as e:
                return self._json(400, {"error": str(e)})
            with LOCK:
                d = _load()
                old = d["users"].pop(uid, None)
                _save(d)
            _audit("delete", user_id=uid, old=old)
            return self._json(200, {"ok": True, "user_id": uid, "deleted": old is not None})
        if p == "/drop-rate/defaults":
            with LOCK:
                d = _load()
                dflt = d.get("defaults", {})
                for k in ("gift_rate", "game_rate"):
                    if k in body:
                        dflt[k] = body[k]
                d["defaults"] = dflt
                _save(d)
            _audit("defaults", defaults=dflt)
            return self._json(200, {"ok": True, "defaults": dflt})
        return self._json(404, {"error": "not found"})


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--host", default="0.0.0.0")
    ap.add_argument("--port", type=int, default=8792)
    args = ap.parse_args()
    srv = ThreadingHTTPServer((args.host, args.port), H)
    print(f"drop-rate api listening on {args.host}:{args.port}", flush=True)
    srv.serve_forever()


if __name__ == "__main__":
    main()
