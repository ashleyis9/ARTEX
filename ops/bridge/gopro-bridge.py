#!/usr/bin/env python3
"""gopro-bridge — a tiny web/phone UI in front of Claude Code sessions on THIS
machine (the laptop where you run Claude Code, incl. the VS Code extension).

Why this exists: your Claude Code uses a relay key (claude-code-router on
127.0.0.1:3456), so the official cloud/Remote Control is not usable. This
bridge runs locally next to Claude Code, reuses the exact same
~/.claude/projects/<cwd>/*.jsonl transcripts and the same `claude` CLI +
settings (relay), and serves a mobile-friendly web UI + PWA (Android/iOS).

What it does
  * lists Claude Code sessions of one or more workspaces (read from ~/.claude/projects)
  * opens any session and renders its history (user text, assistant text, tool calls, results)
  * sends a message by running the same session:
        claude -p --resume <session-id> --output-format stream-json --verbose ...
    so the SAME conversation (transcript + context) continues — identical whether
    you talk from VS Code, this web UI, or the phone.
  * can create a brand new session (-p --session-id <uuid>)
  * streams live progress lines (SSE) while Claude is answering
  * works offline from the internet if reverse-proxied on the VPS (recommended,
    see bridge-proxy in gopro-bridge: it forwards /bridge/* to this laptop via an
    outbound SSH tunnel; no inbound port needed on the laptop)

Run:
  python gopro-bridge.py --host 127.0.0.1 --port 8790 --workspace "D:\\Claude Local" --token SECRET
Open:
  http://127.0.0.1:8790/?token=SECRET      (phone: via the VPS reverse proxy)

Security: single shared token (query `?token=` or header `X-Bridge-Token`);
constant-time compare. Bind 127.0.0.1 unless you are on a trusted LAN.
"""
from __future__ import annotations

import argparse
import hmac
import json
import os
import re
import shutil
import subprocess
import threading
import time
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlparse
import urllib.request

HOME = os.path.expanduser("~")
CLAUDE_DIR = os.path.join(HOME, ".claude")
PROJECTS_DIR = os.path.join(CLAUDE_DIR, "projects")
SESSIONS_DIR = os.path.join(CLAUDE_DIR, "sessions")
UPLOADS_DIR = os.path.join(CLAUDE_DIR, "bridge-uploads")
IDLE_TIMEOUT = float(os.environ.get("BRIDGE_IDLE_TIMEOUT", "900"))  # 15 min of silence -> kill claude

# ---------------------------------------------------------------- config
ARGS = None
TOKEN = ""
WORKSPACES: list[str] = []
CLAUDE_BIN = "claude"
# one running turn per session at a time; session_id -> {proc, log, started}
RUNNING: dict[str, dict] = {}
RUNNING_LOCK = threading.Lock()
EVENTS: dict[str, list] = {}  # session_id -> list of (ts, event) for SSE
EVENTS_LOCK = threading.Lock()


def project_slug(cwd: str) -> str:
    """Claude Code's project directory name: path with non-alnum -> '-', lowercased drive."""
    p = os.path.abspath(cwd)
    p = p.replace(":", "-")
    p = re.sub(r"[\\/]+", "-", p)
    p = re.sub(r"[^A-Za-z0-9-]", "-", p)
    return p


def find_project_dir(cwd: str) -> str | None:
    """Resolve the actual projects/<slug> dir for cwd; falls back to a scan."""
    slug = project_slug(cwd)
    cand = os.path.join(PROJECTS_DIR, slug)
    if os.path.isdir(cand):
        return cand
    # scan for a project dir whose jsonl files carry this cwd
    want = os.path.abspath(cwd).lower()
    try:
        for name in os.listdir(PROJECTS_DIR):
            d = os.path.join(PROJECTS_DIR, name)
            if not os.path.isdir(d):
                continue
            for fn in os.listdir(d)[:50]:
                if not fn.endswith(".jsonl"):
                    continue
                try:
                    with open(os.path.join(d, fn), encoding="utf-8", errors="replace") as f:
                        for line in f:
                            if '"cwd"' in line:
                                j = json.loads(line)
                                if str(j.get("cwd", "")).lower() == want:
                                    return d
                                break
                except Exception:
                    pass
    except Exception:
        pass
    return None


def read_session_meta(path: str) -> dict:
    """Extract summary info for a session jsonl: title, times, message count, cwd."""
    title = ""
    cwd = ""
    msgs = 0
    last_ts = ""
    first_user = ""
    try:
        with open(path, encoding="utf-8", errors="replace") as f:
            for line in f:
                if '"ai-title"' in line:
                    try:
                        title = json.loads(line).get("aiTitle") or title
                    except Exception:
                        pass
                    continue
                if '"type":"user"' in line or '"type":"assistant"' in line or '"cwd"' in line:
                    try:
                        j = json.loads(line)
                    except Exception:
                        continue
                    t = j.get("type")
                    if j.get("cwd") and not cwd:
                        cwd = j["cwd"]
                    if t == "user":
                        msgs += 1
                        if not first_user:
                            c = j.get("message", {}).get("content")
                            if isinstance(c, str):
                                first_user = c.strip()[:80]
                            elif isinstance(c, list):
                                for b in c:
                                    if isinstance(b, dict) and b.get("type") == "text":
                                        first_user = (b.get("text") or "").strip()[:80]
                                        break
                            if first_user.startswith("<"):
                                first_user = ""
                    elif t == "assistant":
                        msgs += 1
                    ts = j.get("timestamp") or ""
                    if ts and ts > last_ts:
                        last_ts = ts
    except Exception:
        pass
    return {
        "session_id": os.path.splitext(os.path.basename(path))[0],
        "title": title or first_user or "(untitled)",
        "cwd": cwd,
        "messages": msgs,
        "last_ts": last_ts,
        "mtime": os.path.getmtime(path),
    }


def list_sessions(limit: int = 60) -> list[dict]:
    out = []
    for cwd in WORKSPACES:
        d = find_project_dir(cwd)
        if not d:
            continue
        try:
            files = [os.path.join(d, f) for f in os.listdir(d) if f.endswith(".jsonl")]
        except Exception:
            continue
        files.sort(key=lambda p: os.path.getmtime(p), reverse=True)
        for p in files[:limit]:
            m = read_session_meta(p)
            m["workspace"] = cwd
            out.append(m)
    out.sort(key=lambda m: m["mtime"], reverse=True)
    return out


def find_session_file(sid: str) -> str | None:
    sid = re.sub(r"[^a-zA-Z0-9-]", "", sid)
    for cwd in WORKSPACES:
        d = find_project_dir(cwd)
        if d:
            p = os.path.join(d, sid + ".jsonl")
            if os.path.isfile(p):
                return p
    return None


def session_rev(sid: str) -> str:
    """A cheap change-detector for a session transcript (mtime+size)."""
    p = find_session_file(sid)
    if not p:
        return ""
    try:
        st = os.stat(p)
        return f"{st.st_mtime_ns:x}-{st.st_size:x}"
    except Exception:
        return ""


def live_session(sid: str) -> dict | None:
    """Check ~/.claude/sessions/<pid>.json for a live interactive process of this session."""
    try:
        for fn in os.listdir(SESSIONS_DIR):
            if not fn.endswith(".json"):
                continue
            try:
                with open(os.path.join(SESSIONS_DIR, fn), encoding="utf-8") as f:
                    j = json.load(f)
                if j.get("sessionId") == sid:
                    return j
            except Exception:
                pass
    except Exception:
        pass
    return None


def live_session_peer(sid: str) -> dict | None:
    """Return the live interactive session's peer token + messaging socket path.
    The inbox auth key lives in ~/.claude/sessions/<pid>.<hash>.key (JSON peerToken)."""
    ls = live_session(sid)
    if not ls:
        return None
    sock = (ls.get("messagingSocketPath") or "").strip()
    if not sock:
        return None
    pid = ls.get("pid")
    token = ""
    try:
        for fn in os.listdir(SESSIONS_DIR):
            if fn.startswith(str(pid) + ".") and fn.endswith(".key"):
                with open(os.path.join(SESSIONS_DIR, fn), encoding="utf-8") as f:
                    token = (json.load(f).get("peerToken") or "").strip()
                if token:
                    break
    except Exception:
        pass
    if not token:
        return None
    return {"pid": pid, "socket": sock, "peer_token": token, "status": ls.get("status") or "idle"}


def live_permission_mode(sid: str) -> str:
    """Best-effort read of the live interactive session's current permission mode.
    VS Code's Claude Code records permissionMode on every human user turn in the
    transcript; a bypassPermissions session parks cross-session messages unless the
    sender asserts its class (field not exposed on the wire), so the bridge falls back
    to `claude -p --resume` for those sessions."""
    p = find_session_file(sid)
    if not p:
        return ""
    mode = ""
    try:
        with open(p, encoding="utf-8", errors="replace") as f:
            for line in f:
                if '"permissionMode"' not in line or '"type":"user"' not in line:
                    continue
                try:
                    j = json.loads(line)
                except Exception:
                    continue
                if j.get("type") != "user" or j.get("isSidechain"):
                    continue
                # Ignore tool_result rows: they don't carry the user turn's mode.
                c = (j.get("message") or {}).get("content")
                is_text = isinstance(c, str) or (isinstance(c, list) and any(isinstance(b, dict) and b.get("type") == "text" for b in c))
                if not is_text:
                    continue
                pm = (j.get("permissionMode") or "").strip()
                if pm:
                    mode = pm
    except Exception:
        pass
    # Fallback: the process command line's startup mode (only if transcript has none).
    if not mode:
        try:
            ls = live_session(sid) or {}
            pid = ls.get("pid")
            if pid and os.name == "nt":
                out = subprocess.run(["powershell", "-NoProfile", "-Command",
                                      f"(Get-CimInstance Win32_Process -Filter 'ProcessId={int(pid)}').CommandLine"],
                                     capture_output=True, text=True, timeout=5).stdout
                m = re.search(r"--permission-mode[= ](\S+)", out)
                if m:
                    mode = m.group(1)
        except Exception:
            pass
    return mode


def pipe_deliver(sock: str, peer_token: str, text: str, sender: str = "gopro-bridge") -> tuple[bool, str]:
    """Deliver a user message into the running interactive Claude Code process via its
    named-pipe inbox. This continues the SAME live session (same in-memory context)
    instead of spawning a second `claude -p --resume` process that would fork the
    transcript. Protocol (from claude's own debug log): on one connection write two
    newline-delimited JSON lines: {"type":"auth","token":<peerToken>} and
    {"type":"user","message":{"role":"user","content":<text>},"from":<sender>}.
    Windows named pipes need one write on a handle opened O_WRONLY; Unix uses AF_UNIX."""
    payload = (json.dumps({"type": "auth", "token": peer_token}) + "\n" +
               json.dumps({"type": "user", "message": {"role": "user", "content": text}, "from": sender}) + "\n").encode("utf-8")
    try:
        if os.name == "nt":
            fd = os.open(sock, os.O_WRONLY | os.O_BINARY)
            try:
                n = os.write(fd, payload)
            finally:
                try:
                    os.close(fd)
                except Exception:
                    pass
            if n <= 0:
                return False, "pipe wrote 0 bytes"
            return True, "ok"
        else:
            import socket as _socket
            with _socket.socket(_socket.AF_UNIX, _socket.SOCK_STREAM) as sk:
                sk.settimeout(5)
                sk.connect(sock)
                sk.sendall(payload)
            return True, "ok"
    except Exception as e:
        return False, repr(e)


SUGGEST_MODEL = os.environ.get("BRIDGE_SUGGEST_MODEL", "skyline/deepseek-v4.1-flash-abliterated")
_SUGGEST_KEYS: dict = {"path": None, "token": "", "at": 0.0}


def _ccr_token() -> str:
    """Read the local CCR profile token (same one claude uses via apiKeyHelper)."""
    if _SUGGEST_KEYS["token"] and time.time() - _SUGGEST_KEYS["at"] < 300:
        return _SUGGEST_KEYS["token"]
    tok = ""
    cands = []
    if _SUGGEST_KEYS["path"]:
        cands.append(_SUGGEST_KEYS["path"])
    appdata = os.environ.get("APPDATA") or ""
    if appdata:
        cands.append(os.path.join(appdata, "claude-code-router", "bin", "ccr-claude-code-api-key-default-claude-code.cmd"))
    cands.append(os.path.expanduser("~/.claude-code-router/bin/ccr-claude-code-api-key-default-claude-code.cmd"))
    for c in cands:
        try:
            if os.path.isfile(c):
                raw = open(c, encoding="utf-8", errors="replace").read()
                for line in raw.splitlines():
                    line = line.strip()
                    if not line or line.startswith("@") or line.startswith(":"):
                        continue
                    if line.lower().startswith("echo "):
                        line = line[5:].strip()
                    if line:
                        tok = line.strip('"')
                if tok:
                    _SUGGEST_KEYS.update(path=c, token=tok, at=time.time())
                    return tok
        except Exception:
            pass
    return tok


def _gateway_url() -> str:
    base = os.environ.get("ANTHROPIC_BASE_URL") or ""
    if not base:
        try:
            st = json.load(open(os.path.expanduser("~/.claude/settings.json"), encoding="utf-8"))
            base = ((st.get("env") or {}).get("ANTHROPIC_BASE_URL")) or ""
        except Exception:
            base = ""
    return (base or "http://127.0.0.1:3456").rstrip("/")


def suggest_next_prompt(sid: str, typed: str = "") -> str:
    """Predicted next user message (like Claude Code's inline prompt suggestion).
    Uses a tiny, capped call against whatever gateway claude itself uses (CCR),
    with a short timeout and a 15s per-session cache so typing doesn't spam calls."""
    sid = re.sub(r"[^a-zA-Z0-9-]", "", sid or "")
    if not sid:
        return ""
    typed = (typed or "").strip()
    now = time.time()
    cache = _SUGGEST_CACHE.get(sid)
    if cache and cache.get("typed") == typed and now - cache.get("at", 0) < 15:
        return cache.get("text", "")
    # load_history returns the last N *rows*; tool-heavy turns can push the
    # text-bearing messages (and the user's own prompt) out of that window, so pull
    # a generous window and keep only text-bearing rows.
    rows, _meta = load_history(sid, limit=400)
    convo = []
    for r in rows:
        txts = [p.get("text", "") for p in r.get("parts", []) if p.get("type") == "text"]
        if not txts:
            continue
        s_ = " ".join(txts).strip().replace("\n", " ")
        if not s_:
            continue
        if s_.startswith("Another Claude session sent a message:"):
            # phone-injected prompt: strip claude's peer framing so the model sees the real ask
            s_ = s_.split("\n\nThis came from another Claude session", 1)[0]
            s_ = s_.replace("Another Claude session sent a message:", "").strip()
        convo.append(("User: " if r["role"] == "user" else "Assistant: ") + s_[:900])
    convo = convo[-6:]
    if not convo:
        return ""
    prompt = (
        "You predict the user's next message in a chat with a coding assistant.\n"
        "Below is the recent conversation. Reply with ONLY the next message the user is most likely to send, "
        "in the user's language (Chinese if the user writes Chinese), at most 24 characters, no quotes, no explanation.\n"
        + ("The user has already typed the beginning below; return ONLY the complete message continuing what they typed: " + typed[:200] + "\n" if typed else "")
        + "---\n" + "\n".join(convo[-6:]) + "\n---\nNext user message:"
    )
    out = ""
    try:
        token = _ccr_token()
        base = _gateway_url()
        body = json.dumps({"model": SUGGEST_MODEL, "max_tokens": 96,
                           "thinking": {"type": "disabled"},
                           "messages": [{"role": "user", "content": prompt}]}).encode()
        req = urllib.request.Request(base + "/v1/messages", data=body, method="POST", headers={
            "content-type": "application/json", "anthropic-version": "2023-06-01",
            "x-api-key": token, "authorization": "Bearer " + token,
            "User-Agent": "claude-cli/2.1.348 (external, cli)"})
        opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
        with opener.open(req, timeout=12) as r:
            j = json.loads(r.read().decode("utf-8", "replace"))
        c = j.get("content") or []
        txt = " ".join(b.get("text", "") for b in c if isinstance(b, dict) and b.get("type") == "text").strip()
        txt = txt.strip().strip('"').strip("'").splitlines()[0] if txt else ""
        if len(txt) > 60:
            txt = txt[:60]
        out = txt
    except Exception:
        out = cache.get("text", "") if cache else ""
    _SUGGEST_CACHE[sid] = {"typed": typed, "at": now, "text": out}
    if len(_SUGGEST_CACHE) > 64:
        for k in list(_SUGGEST_CACHE)[:32]:
            _SUGGEST_CACHE.pop(k, None)
    return out


_MODELS_CACHE: dict = {"at": 0.0, "models": []}

# Models offered in the phone picker. Order matters: first is the default.
PICKER_MODELS = [
    {"id": "skyline/deepseek-v4.1-flash-abliterated", "label": "deepseek-v4.1-flash-abliterated"},
    {"id": "OpenRouter/deepseek/deepseek-v4.1-flash-1214", "label": "deepseek-v4.1-flash-1214"},
    {"id": "skyline/glm-5.3-flash-abliterated", "label": "glm-5.3-flash-abliterated"},
    {"id": "skyline/gpt-6.1-sol", "label": "gpt-6.1-sol"},
    {"id": "skyline/gpt-6-astra[1m]", "label": "gpt-6-astra[1m]"},
]
EFFORT_LEVELS = ["low", "medium", "high", "max"]


def list_gateway_models() -> list:
    """Models the local gateway (CCR) actually serves; falls back to the static picker list."""
    now = time.time()
    if _MODELS_CACHE["models"] and now - _MODELS_CACHE["at"] < 300:
        return _MODELS_CACHE["models"]
    out = []
    try:
        token = _ccr_token()
        base = _gateway_url()
        req = urllib.request.Request(base + "/v1/models", headers={
            "x-api-key": token, "authorization": "Bearer " + token,
            "User-Agent": "claude-cli/2.1.348 (external, cli)"})
        opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
        with opener.open(req, timeout=6) as r:
            j = json.loads(r.read().decode("utf-8", "replace"))
        served = {m.get("id") for m in (j.get("data") or []) if isinstance(m, dict)}
        for pm in PICKER_MODELS:
            if not served or pm["id"] in served:
                out.append(pm)
        # include extra served models (deepseek only kept to avoid noise)
        for sid_ in sorted(served):
            if sid_ not in {pm["id"] for pm in out} and "deepseek" in sid_.lower():
                out.append({"id": sid_, "label": sid_.split("/")[-1]})
    except Exception:
        out = list(PICKER_MODELS)
    if not out:
        out = list(PICKER_MODELS)
    _MODELS_CACHE.update(at=now, models=out)
    return out


_SUGGEST_CACHE: dict = {}


# ---------------------------------------------------------------- transcript
def content_blocks(content):
    if isinstance(content, str):
        return [{"type": "text", "text": content}]
    if isinstance(content, list):
        return content
    return []


def load_history(sid: str, limit: int = 200) -> tuple[list, dict | None]:
    path = find_session_file(sid)
    if not path:
        return [], None
    meta = read_session_meta(path)
    # read last `limit` message rows (streaming scan)
    rows: list = []
    with open(path, encoding="utf-8", errors="replace") as f:
        for line in f:
            if not ('"type":"user"' in line or '"type":"assistant"' in line):
                continue
            try:
                j = json.loads(line)
            except Exception:
                continue
            t = j.get("type")
            if t not in ("user", "assistant"):
                continue
            if j.get("isSidechain"):
                continue
            msg = j.get("message") or {}
            blocks = content_blocks(msg.get("content"))
            parts = []
            for b in blocks:
                if not isinstance(b, dict):
                    continue
                bt = b.get("type")
                if bt == "text":
                    txt = (b.get("text") or "").strip()
                    if txt:
                        parts.append({"type": "text", "text": txt})
                elif bt == "thinking":
                    txt = (b.get("thinking") or "").strip()
                    if txt:
                        parts.append({"type": "thinking", "text": txt[:2000]})
                elif bt == "tool_use":
                    parts.append({"type": "tool_use", "name": b.get("name"), "input": b.get("input")})
                elif bt == "tool_result":
                    c = b.get("content")
                    s = c if isinstance(c, str) else json.dumps(c, ensure_ascii=False)[:800]
                    parts.append({"type": "tool_result", "text": (s or "")[:1200], "is_error": bool(b.get("is_error"))})
            if not parts:
                continue
            # skip pure tool_result user rows for readability (keep them out unless error)
            if t == "user" and all(p["type"] == "tool_result" for p in parts):
                errs = [p for p in parts if p.get("is_error")]
                if not errs:
                    continue
                parts = errs
            rows.append({"role": t, "ts": j.get("timestamp") or "", "parts": parts})
    rows = rows[-limit:]
    return rows, meta


# ---------------------------------------------------------------- running claude
def _emit(sid: str, event: dict):
    with EVENTS_LOCK:
        EVENTS.setdefault(sid, []).append((time.time(), event))
        if len(EVENTS[sid]) > 2000:
            del EVENTS[sid][:-1000]
    for q in _SUBSCRIBERS.get(sid, []):
        try:
            q.put(event)
        except Exception:
            pass


_SUBSCRIBERS: dict[str, list] = {}
_SUB_LOCK = threading.Lock()


def _spawn_claude(sid: str, prompt: str, new_session: bool, cwd: str, model: str | None, effort: str | None):
    cmd = [CLAUDE_BIN, "-p", "--output-format", "stream-json", "--verbose",
           "--permission-mode", "bypassPermissions"]
    if model:
        cmd += ["--model", model]
    if effort:
        cmd += ["--effort", effort]
    if new_session:
        cmd += ["--session-id", sid]
    else:
        cmd += ["--resume", sid]
    st = {"started": time.time(), "proc": None, "text": "", "result": "", "error": "", "done": False,
          "session_id": sid, "cost": None, "usage": None, "model": "", "tools": [], "turns": 0,
          "last_output": time.time()}
    # idle watchdog: if claude produces no stdout for IDLE_TIMEOUT seconds, kill it so the UI never hangs
    def _watchdog():
        while not st["done"]:
            time.sleep(5)
            if st["done"]:
                return
            idle = time.time() - st.get("last_output", st["started"])
            if idle > IDLE_TIMEOUT:
                proc = st.get("proc")
                if proc is not None and proc.poll() is None:
                    try:
                        proc.kill()
                    except Exception:
                        pass
                if not st.get("error"):
                    st["error"] = f"claude produced no output for {int(idle)}s (killed)"
                return
    threading.Thread(target=_watchdog, name=f"wd-{sid[:8]}", daemon=True).start()

    def run():
        try:
            p = subprocess.Popen(
                cmd, cwd=cwd, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                text=True, encoding="utf-8", errors="replace", bufsize=1,
                creationflags=getattr(subprocess, "CREATE_NO_WINDOW", 0),
            )
            st["proc"] = p
            # send prompt via stdin as plain text (safe for any characters)
            try:
                p.stdin.write(prompt)
                p.stdin.close()
            except Exception:
                pass
            for line in p.stdout:
                st["last_output"] = time.time()
                line = line.strip()
                if not line:
                    continue
                try:
                    j = json.loads(line)
                except Exception:
                    continue
                t = j.get("type")
                if t == "system" and j.get("subtype") == "init":
                    st["model"] = j.get("model", "")
                    st["tools"] = j.get("tools", [])
                    _emit(sid, {"kind": "init", "model": st["model"], "session_id": j.get("session_id")})
                elif t == "assistant":
                    msg = j.get("message") or {}
                    for b in msg.get("content") or []:
                        if not isinstance(b, dict):
                            continue
                        if b.get("type") == "text" and b.get("text"):
                            st["text"] += b["text"]
                            _emit(sid, {"kind": "delta", "text": b["text"]})
                        elif b.get("type") == "tool_use":
                            _emit(sid, {"kind": "tool", "name": b.get("name"), "input": b.get("input")})
                elif t == "result":
                    st["result"] = j.get("result", "")
                    st["cost"] = j.get("total_cost_usd")
                    st["usage"] = j.get("usage")
                    st["turns"] = j.get("num_turns")
                    if j.get("is_error"):
                        st["error"] = str(j.get("result") or "error")
                elif t == "stream_event":
                    ev = j.get("event") or {}
                    if ev.get("type") == "content_block_delta":
                        d = ev.get("delta") or {}
                        if d.get("type") == "text_delta" and d.get("text"):
                            # partial streaming; the final assistant block also arrives, so do not append to st["text"]
                            _emit(sid, {"kind": "partial", "text": d["text"]})
            rc = p.wait(timeout=30)
            err = ""
            try:
                err = p.stderr.read()
            except Exception:
                pass
            if rc != 0 and not st["result"] and not st["error"]:
                st["error"] = (err or f"claude exited {rc}")[:2000]
        except FileNotFoundError:
            st["error"] = f"claude executable not found: {CLAUDE_BIN}"
        except Exception as e:
            st["error"] = repr(e)
        finally:
            st["done"] = True
            st["ended"] = time.time()
            _emit(sid, {"kind": "done", "result": st["result"], "error": st["error"],
                        "cost": st["cost"], "usage": st["usage"], "turns": st["turns"]})
            with RUNNING_LOCK:
                if RUNNING.get(sid, {}).get("proc") is st:
                    RUNNING.pop(sid, None)

    th = threading.Thread(target=run, name=f"claude-{sid[:8]}", daemon=True)
    th.start()
    return st


def resolve_cwd_for_session(sid: str) -> str:
    p = find_session_file(sid)
    if p:
        # directory of the project: map back via WORKSPACES first, else read cwd from the file
        for cwd in WORKSPACES:
            d = find_project_dir(cwd)
            if d and os.path.abspath(p).startswith(os.path.abspath(d) + os.sep):
                return cwd
        try:
            with open(p, encoding="utf-8", errors="replace") as f:
                for line in f:
                    if '"cwd"' in line:
                        j = json.loads(line)
                        if j.get("cwd"):
                            return j["cwd"]
        except Exception:
            pass
    return WORKSPACES[0] if WORKSPACES else os.getcwd()


SAFE_NAME_RE = re.compile(r"[^A-Za-z0-9._\-一-鿿()\[\] ]+")


def safe_filename(name: str) -> str:
    name = os.path.basename((name or "file").replace("\\", "/"))
    name = SAFE_NAME_RE.sub("_", name).strip(" ._") or "file"
    return name[:120]


def save_upload(sid: str, filename: str, data: bytes) -> str:
    """Save a raw upload under ~/.claude/bridge-uploads/<sid>/ and return its abs path."""
    sid = re.sub(r"[^a-zA-Z0-9-]", "", sid) or "misc"
    d = os.path.join(UPLOADS_DIR, sid)
    os.makedirs(d, exist_ok=True)
    base = safe_filename(filename)
    stem, ext = os.path.splitext(base)
    target = os.path.join(d, base)
    n = 1
    while os.path.exists(target):
        target = os.path.join(d, f"{stem}-{n}{ext}")
        n += 1
    with open(target, "wb") as f:
        f.write(data)
    return os.path.abspath(target)


def compose_prompt(text: str, files: list[str]) -> str:
    """Append uploaded-file references to the user prompt so Claude can Read them."""
    text = (text or "").strip()
    if not files:
        return text
    lines = ["\U0001F4CE " + fp for fp in files if fp]
    refs = "\n".join(lines)
    tag = "[用户上传的文件，已保存在本机，可用 Read/Bash 直接打开]"
    if text:
        return text + "\n\n" + tag + "\n" + refs
    return tag + "\n" + refs


def is_under_uploads(path: str) -> bool:
    try:
        rp = os.path.realpath(path)
        base = os.path.realpath(UPLOADS_DIR)
        return rp.startswith(base + os.sep)
    except Exception:
        return False


def start_turn(sid: str, prompt: str, new_session: bool = False, model: str | None = None,
               effort: str | None = None, cwd: str | None = None):
    with RUNNING_LOCK:
        if sid in RUNNING and not RUNNING[sid]["done"]:
            return None, "session is busy (a turn is already running)"
        st = None
        if not new_session:
            peer = live_session_peer(sid)
            # A per-turn model/effort override cannot be applied to the live process
            # (the pipe inbox ignores those fields), so honour it with a resumed
            # claude process; the plain default path stays on the live session.
            if peer and (model or effort):
                peer = None
            if peer and live_permission_mode(sid) != "bypassPermissions":
                # A pipe-delivered turn runs inside the VS Code process. We cannot
                # stream its stdout here; watch the transcript mtime for the answer
                # and signal completion so the phone UI can refresh its history.
                st = {"started": time.time(), "proc": None, "text": "", "result": "", "error": "",
                      "done": False, "session_id": sid, "cost": None, "usage": None, "model": "",
                      "tools": [], "turns": 0, "via": "pipe", "pipe_peer": peer}
                if peer.get("status") == "busy":
                    # VS Code is mid-turn: queue the message and inject it as soon as
                    # the live session goes idle (never spawn a second claude process).
                    RUNNING[sid] = st
                    _emit(sid, {"kind": "init", "model": "", "session_id": sid, "via": "pipe", "queued": True})
                    threading.Thread(target=_deliver_when_idle, args=(sid, st, prompt), daemon=True).start()
                    return st, None
                ok, why = pipe_deliver(peer["socket"], peer["peer_token"], prompt)
                if ok:
                    RUNNING[sid] = st
                    _emit(sid, {"kind": "init", "model": "", "session_id": sid, "via": "pipe"})
                    threading.Thread(target=_watch_pipe_turn, args=(sid, st, peer), daemon=True).start()
                    return st, None
        if new_session:
            wd = cwd or (WORKSPACES[0] if WORKSPACES else os.getcwd())
        else:
            wd = resolve_cwd_for_session(sid)
        st = _spawn_claude(sid, prompt, new_session, wd, model, effort)
        RUNNING[sid] = st
    return st, None


def _deliver_when_idle(sid: str, st: dict, prompt: str):
    """Wait for the live interactive session to become idle, then inject the queued
    prompt through its inbox pipe and watch the turn to completion."""
    deadline = time.time() + (ARGS.pipe_turn_timeout if ARGS else 3600)
    while time.time() < deadline:
        peer = live_session_peer(sid)
        if not peer:
            st["error"] = "live session ended while the message was queued"
            break
        if live_permission_mode(sid) == "bypassPermissions":
            # mode switched to bypass while queued: fall back to a resumed process
            wd = resolve_cwd_for_session(sid)
            child = _spawn_claude(sid, prompt, False, wd, None, None)
            with RUNNING_LOCK:
                RUNNING[sid] = child
            return
        if peer.get("status") != "busy":
            ok, why = pipe_deliver(peer["socket"], peer["peer_token"], prompt)
            if ok:
                st["started"] = time.time()
                _emit(sid, {"kind": "init", "model": "", "session_id": sid, "via": "pipe"})
                _watch_pipe_turn(sid, st, peer)
                return
        time.sleep(0.7)
    else:
        st["error"] = "timed out waiting for the live session to become idle"
    if not st.get("error"):
        st["error"] = "pipe delivery failed"
    st["done"] = True
    st["ended"] = time.time()
    _emit(sid, {"kind": "done", "result": "", "error": st["error"], "via": "pipe"})
    with RUNNING_LOCK:
        if RUNNING.get(sid) is st:
            RUNNING.pop(sid, None)


def _read_new_transcript(path: str, offset: int):
    """Read whole lines appended to the transcript after `offset` and return
    (new_offset, events) where events are ("text", str) / ("tool", {name,input})
    extracted from non-sidechain assistant rows."""
    events = []
    if not path:
        return offset, events
    try:
        size = os.path.getsize(path)
    except Exception:
        return offset, events
    if size <= offset:
        return offset, events
    try:
        with open(path, "rb") as f:
            f.seek(offset)
            data = f.read(size - offset)
    except Exception:
        return offset, events
    nl = data.rfind(b"\n")
    if nl < 0:
        return offset, events  # partial line; wait for the next read
    new_off = offset + nl + 1
    chunk = data[: nl + 1].decode("utf-8", "replace")
    for line in chunk.splitlines():
        if 'assistant' not in line:
            continue
        try:
            j = json.loads(line)
        except Exception:
            continue
        if j.get("type") != "assistant" or j.get("isSidechain"):
            continue
        for b in (j.get("message") or {}).get("content") or []:
            if not isinstance(b, dict):
                continue
            if b.get("type") == "text" and b.get("text"):
                events.append(("text", b["text"]))
            elif b.get("type") == "tool_use":
                events.append(("tool", {"name": b.get("name"), "input": b.get("input")}))
    return new_off, events


def _watch_pipe_turn(sid: str, st: dict, peer: dict):
    """Poll the live session's status/transcript while a pipe-delivered turn runs.
    Pseudo-streams newly appended assistant text/tool rows to the phone as SSE
    events, and emits 'done' when the VS Code process goes idle again."""
    start_rev = session_rev(sid)
    path = find_session_file(sid)
    pos = 0
    try:
        pos = os.path.getsize(path) if path else 0
    except Exception:
        pass
    start_size = pos
    status_seen_busy = False
    last_rev = start_rev
    deadline = time.time() + (ARGS.pipe_turn_timeout if ARGS else 1800)
    while time.time() < deadline:
        time.sleep(0.5)
        # pseudo-stream: forward any new assistant rows to the phone live bubble
        if path:
            pos, evs = _read_new_transcript(path, pos)
            for kind, payload in evs:
                if kind == "text":
                    st["text"] += payload
                    _emit(sid, {"kind": "partial", "text": payload})
                elif kind == "tool":
                    _emit(sid, {"kind": "tool", "name": payload.get("name"), "input": payload.get("input")})
        ls = live_session(sid) or {}
        status = ls.get("status") or ""
        if status == "busy":
            status_seen_busy = True
        rev = session_rev(sid)
        if rev != last_rev:
            last_rev = rev
        # done: process is idle again and transcript grew (or went busy then idle)
        grew = False
        try:
            if path and os.path.exists(path):
                grew = os.path.getsize(path) > start_size
        except Exception:
            pass
        if (status_seen_busy and status != "busy") or (status != "busy" and grew and time.time() - st["started"] > 6):
            # drain any final rows the idle writer flushed after our last read
            if path:
                pos, evs = _read_new_transcript(path, pos)
                for kind, payload in evs:
                    if kind == "text":
                        st["text"] += payload
                        _emit(sid, {"kind": "partial", "text": payload})
                    elif kind == "tool":
                        _emit(sid, {"kind": "tool", "name": payload.get("name"), "input": payload.get("input")})
            # give the idle writer a moment to flush its final transcript rows
            time.sleep(0.8)
            st["done"] = True
            st["ended"] = time.time()
            st["result"] = ""
            _emit(sid, {"kind": "done", "result": "", "error": "", "cost": None, "usage": None, "turns": None, "via": "pipe"})
            with RUNNING_LOCK:
                if RUNNING.get(sid) is st:
                    RUNNING.pop(sid, None)
            return
    st["error"] = "pipe-delivered turn timed out waiting for the live session to go idle"
    st["done"] = True
    _emit(sid, {"kind": "done", "result": "", "error": st["error"], "via": "pipe"})
    with RUNNING_LOCK:
        if RUNNING.get(sid) is st:
            RUNNING.pop(sid, None)


# ---------------------------------------------------------------- HTTP
HTML = r"""<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover">
<meta name="theme-color" content="#0b1020">
<link rel="manifest" href="/manifest.webmanifest">
<link rel="apple-touch-icon" href="/icon.png">
<title>Claude Bridge</title>
<style>
:root{--bg:#0b1020;--panel:#131a2e;--panel2:#1b2340;--line:#2a3557;--fg:#e8ecf7;--mut:#93a0c2;--acc:#6b8cff;--ok:#3ddc97;--warn:#ffb454;--err:#ff6b6b}
@media(prefers-color-scheme:light){:root{--bg:#f4f6fb;--panel:#fff;--panel2:#eef1f8;--line:#d9dfec;--fg:#1a2036;--mut:#5b6684;--acc:#3f61e6}}
*{box-sizing:border-box}html,body{margin:0;height:100%;background:var(--bg);color:var(--fg);font:15px/1.45 -apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,"PingFang SC","Microsoft YaHei",sans-serif}
#app{display:flex;flex-direction:column;height:100dvh}
header{display:flex;align-items:center;gap:8px;padding:10px 12px;background:var(--panel);border-bottom:1px solid var(--line);position:sticky;top:0;z-index:5}
header .t{font-weight:600;flex:1;min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
button{background:var(--panel2);color:var(--fg);border:1px solid var(--line);border-radius:10px;padding:8px 12px;font-size:14px}
button.pri{background:var(--acc);border-color:var(--acc);color:#fff}
button:disabled{opacity:.5}
main{flex:1;overflow-y:auto;padding:12px;display:flex;flex-direction:column;gap:10px;-webkit-overflow-scrolling:touch}
.msg{max-width:min(92%,860px);border-radius:14px;padding:10px 12px;border:1px solid var(--line);white-space:pre-wrap;word-break:break-word}
.msg.user{align-self:flex-end;background:var(--acc);color:#fff;border-color:var(--acc)}
.msg.assistant{align-self:flex-start;background:var(--panel)}
.msg .ts{font-size:11px;opacity:.6;margin-top:6px}
.msg details{margin:4px 0;opacity:.85;font-size:12px}
.msg details pre{white-space:pre-wrap;margin:4px 0 0;max-height:220px;overflow:auto;background:var(--panel2);padding:6px;border-radius:8px}
.msg.assistant .live{opacity:.75;font-size:12px;color:var(--mut);margin-top:4px}
.tool{font-size:12px;color:var(--mut);margin-top:4px}
.composer-wrap{background:var(--panel);border-top:1px solid var(--line);padding:0 12px calc(10px + env(safe-area-inset-bottom))}
.attachments{display:flex;gap:6px;flex-wrap:wrap;padding:8px 0 0}
.att{display:flex;align-items:center;gap:6px;background:var(--panel2);border:1px solid var(--line);border-radius:10px;padding:4px 8px;font-size:12px;max-width:100%}
.att img{width:36px;height:36px;object-fit:cover;border-radius:6px}
.att .n{max-width:150px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.att .x{cursor:pointer;opacity:.7;font-weight:700;padding:0 2px}
.att .up{opacity:.6}
.opts{display:flex;gap:8px;align-items:center;padding:2px 4px 0;font-size:12px;color:var(--mut);flex-wrap:wrap}
.opt{display:inline-flex;align-items:center;gap:4px;background:var(--panel2);border:1px solid var(--line);border-radius:999px;padding:3px 10px;font-size:12px;color:var(--fg)}
.opt b{font-weight:500}
.ghost{display:none;align-items:center;gap:8px;margin-top:8px;padding:2px 4px;color:var(--mut);font-size:15px;font-style:italic;cursor:pointer;user-select:none}
.ghost .gtext{flex:1;min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.ghost .key{flex:0 0 auto;font-style:normal;font-size:12px;border:1px solid var(--line);border-radius:6px;padding:1px 6px;color:var(--mut);background:var(--panel2)}
.composer{display:flex;gap:8px;padding-top:8px;align-items:flex-end}
.composer textarea{flex:1;min-height:44px;max-height:160px;resize:vertical;background:var(--panel2);color:var(--fg);border:1px solid var(--line);border-radius:12px;padding:10px;font:inherit}
.msg .img{max-width:min(100%,320px);max-height:320px;border-radius:10px;margin-top:6px;display:block}
.msg.user .filechip{display:inline-flex;align-items:center;gap:4px;background:rgba(255,255,255,.18);border-radius:8px;padding:2px 8px;margin:2px 4px 2px 0;font-size:12px}
.iconbtn{display:flex;align-items:center;justify-content:center;width:44px;height:44px;flex:0 0 auto}
.list{padding:12px;display:flex;flex-direction:column;gap:10px;overflow-y:auto}
.card{background:var(--panel);border:1px solid var(--line);border-radius:14px;padding:12px}
.card .title{font-weight:600;margin-bottom:4px}
.card .sub{font-size:12px;color:var(--mut);display:flex;gap:8px;flex-wrap:wrap}
.badge{font-size:11px;padding:1px 6px;border-radius:999px;background:var(--panel2);border:1px solid var(--line);color:var(--mut)}
.badge.ok{color:var(--ok);border-color:color-mix(in srgb,var(--ok) 40%,transparent)}
.badge.warn{color:var(--warn);border-color:color-mix(in srgb,var(--warn) 40%,transparent)}
.badge.err{color:var(--err)}
a{color:inherit;text-decoration:none}
.bar{display:flex;gap:8px;padding:8px 12px;background:var(--panel);border-bottom:1px solid var(--line);align-items:center;flex-wrap:wrap}
.bar .grow{flex:1}
select{background:var(--panel2);color:var(--fg);border:1px solid var(--line);border-radius:10px;padding:6px 8px;font:inherit}
.pill{font-size:12px;color:var(--mut)}
.toast{position:fixed;left:50%;bottom:84px;transform:translateX(-50%);background:#000c;color:#fff;padding:8px 14px;border-radius:10px;font-size:13px;display:none;z-index:20}
.spin{display:inline-block;width:12px;height:12px;border:2px solid var(--mut);border-top-color:var(--acc);border-radius:50%;animation:s 1s linear infinite;vertical-align:middle}
@keyframes s{to{transform:rotate(360deg)}}
</style>
</head>
<body>
<div id="app"></div>
<div class="toast" id="toast"></div>
<script>
const $ = (s,r=document)=>r.querySelector(s);
const esc = s => String(s??'').replace(/[&<>"]/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;'}[c]));
const TOKEN = new URLSearchParams(location.search).get('token') || localStorage.getItem('bridge_token') || '';
if (TOKEN) localStorage.setItem('bridge_token', TOKEN);
const q = (p, extra={}) => { const u = new URL(location.origin + p); u.searchParams.set('token', TOKEN); for (const [k,v] of Object.entries(extra)) if (v!=null) u.searchParams.set(k, v); return u; };
const api = (p, opt={}) => fetch(q(p, opt.q||{}), {...opt, headers: {'X-Bridge-Token': TOKEN, ...(opt.headers||{})}}).then(async r=>{ if(!r.ok) throw new Error((await r.text()).slice(0,300)); return r.json(); });
let toastT;
function toast(m){ const t=$('#toast'); t.textContent=m; t.style.display='block'; clearTimeout(toastT); toastT=setTimeout(()=>t.style.display='none',2200); }
function fmt(ts){ if(!ts) return ''; try{ const d=new Date(ts); return d.toLocaleString(); }catch(e){ return ts; } }

// ---------------- views
let view = {name:'list'};

async function showList(){
  view = {name:'list'};
  const app = $('#app');
  app.innerHTML = `<header><div class="t">Claude Bridge · 会话</div><button onclick="showList()">刷新</button><button class="pri" onclick="newSession()">新会话</button></header><div class="list" id="list"><div class="pill">加载中…</div></div>`;
  try{
    const d = await api('/api/sessions');
    const el = $('#list');
    if(!d.sessions.length){ el.innerHTML = '<div class="pill">没有会话</div>'; return; }
    el.innerHTML = d.sessions.map(s=>`<a class="card" href="javascript:void(0)" onclick="showSession('${esc(s.session_id)}')">
      <div class="title">${esc(s.title)}</div>
      <div class="sub"><span class="badge">${esc(s.workspace.split(/[\\\\/]/).pop())}</span><span>${s.messages} 条</span><span>${esc(fmt(s.last_ts))}</span></div>
      <div class="sub" style="margin-top:6px;font-family:monospace">${esc(s.session_id.slice(0,8))}</div></a>`).join('');
  }catch(e){ $('#list').innerHTML = `<div class="badge err">${esc(e.message)}</div>`; }
}

async function newSession(){
  const cwd = prompt('工作目录（默认第一个 workspace）:') || '';
  const title = prompt('会话名称（可空）:') || '';
  const d = await api('/api/sessions/new', {method:'POST', headers:{'Content-Type':'application/json'}, body: JSON.stringify({cwd, title})});
  showSession(d.session_id);
}

let cur = null, es = null, busy = false, liveText = '';
// pending uploads for the current session: [{name, path, size, uploading, previewUrl}]
let pendingFiles = [];
function fileChipHtml(f, removable){
  const isImg = /\.(png|jpe?g|gif|webp)$/i.test(f.name||'') || (f.previewUrl && !f.path);
  const thumb = isImg ? `<img src="${esc(f.previewUrl || ('/api/file?token=' + encodeURIComponent(TOKEN) + '&path=' + encodeURIComponent(f.path)))}" alt="">` : '';
  return `<span class="att">${thumb}<span class="n">${esc(f.name||'file')}</span>${f.uploading?'<span class="up">上传中…</span>':''}${removable?`<span class="x" onclick="removePendingFile('${esc(f.path||f.name)}')">✕</span>`:''}</span>`;
}
function renderPending(){
  const el = $('#attachments'); if(!el) return;
  el.innerHTML = pendingFiles.map(f=>fileChipHtml(f,true)).join('');
  el.style.display = pendingFiles.length ? 'flex' : 'none';
}
function removePendingFile(key){
  pendingFiles = pendingFiles.filter(f => (f.path||f.name) !== key);
  renderPending();
}
async function uploadFile(file){
  const tmp = {name: file.name || 'file', uploading: true, previewUrl: URL.createObjectURL(file), size: file.size};
  pendingFiles.push(tmp); renderPending();
  try{
    const r = await fetch(q('/api/upload', {sid: view.sid || 'new', name: tmp.name}), {method:'POST', headers:{'X-Bridge-Token': TOKEN, 'Content-Type':'application/octet-stream'}, body: file});
    if(!r.ok) throw new Error((await r.text()).slice(0,200));
    const d = await r.json();
    tmp.path = d.path; tmp.name = d.name; tmp.size = d.size; tmp.uploading = false;
  }catch(e){
    pendingFiles = pendingFiles.filter(f=>f!==tmp);
    toast('上传失败: ' + e.message);
  }
  renderPending();
}
async function onPickFiles(input){
  const files = Array.from(input.files || []); input.value='';
  for(const f of files) await uploadFile(f);
}
function onPasteFiles(e){
  const fs = Array.from(e.clipboardData?.files || []);
  if(!fs.length) return;
  e.preventDefault();
  for(const f of fs) uploadFile(f);
}
function clearPending(){
  for(const f of pendingFiles){ if(f.previewUrl) try{URL.revokeObjectURL(f.previewUrl)}catch(e){} }
  pendingFiles = []; renderPending();
}
function addUserBubble(text, files){
  const m = document.createElement('div'); m.className='msg user';
  let h = '';
  if(files && files.length){
    h += files.map(f=>{
      const isImg = /\.(png|jpe?g|gif|webp)$/i.test(f.name||'');
      const src = '/api/file?token=' + encodeURIComponent(TOKEN) + '&path=' + encodeURIComponent(f.path||'');
      return isImg ? `<img class="img" src="${esc(src)}" alt="${esc(f.name||'')}">` : `<span class="filechip">📎 ${esc(f.name||'file')}</span>`;
    }).join('');
  }
  if(text) h += (h ? '<div style="margin-top:6px">' : '') + esc(text) + (h ? '</div>' : '');
  m.innerHTML = h;
  $('#msgs').appendChild(m); scrollBottom();
}
function addAssistantBubble(text, extra=''){
  const m = document.createElement('div'); m.className='msg assistant';
  m.innerHTML = esc(text) + extra;
  $('#msgs').appendChild(m); scrollBottom(); return m;
}
function renderParts(parts){
  let h = '';
  for(const p of parts){
    if(p.type==='text'){
      let t = esc(p.text);
      // highlight uploaded file paths and render images
      t = t.replace(/(\/api\/file\?token=[^\s"<]+)/g, '$1');
      h += t;
    }
    else if(p.type==='thinking') h += `<details><summary>thinking</summary><pre>${esc(p.text)}</pre></details>`;
    else if(p.type==='tool_use') h += `<div class="tool">🛠 ${esc(p.name||'')} <code>${esc(JSON.stringify(p.input??null).slice(0,300))}</code></div>`;
    else if(p.type==='tool_result') h += `<details${p.is_error?' open':''}><summary>${p.is_error?'工具错误':'工具结果'}</summary><pre>${esc(p.text||'')}</pre></details>`;
  }
  return h;
}
function scrollBottom(){ const m=$('#msgs'); if(m) m.scrollTop = m.scrollHeight; }

async function showSession(sid){
  view = {name:'session', sid};
  if(es){ es.close(); es=null; }
  const app = $('#app');
  pendingFiles = [];
  app.innerHTML = `<header><button onclick="showList()">←</button><div class="t" id="stitle">…</div><span id="status" class="pill"></span></header>
   <main id="msgs"></main>
   <div class="composer-wrap">
     <div class="attachments" id="attachments" style="display:none"></div>
     <div class="ghost" id="ghost" title="点击或按 Tab 采纳"><span class="gtext" id="gtext"></span><span class="key">Tab</span></div>
     <div class="composer">
       <input type="file" id="fileInput" multiple hidden onchange="onPickFiles(this)">
       <button class="iconbtn" title="上传图片/文件" onclick="document.getElementById('fileInput').click()">📎</button>
       <textarea id="input" rows="1" placeholder="输入消息…（可粘贴/上传图片和文件）"></textarea>
       <button class="pri" id="send" onclick="sendMsg()">发送</button>
     </div>
     <div class="opts" id="opts">
       <span class="opt" id="optModel" title="切换模型" onclick="cycleModel()"><b id="modelLabel">…</b> ▾</span>
       <span class="opt" id="optEffort" title="思考强度" onclick="cycleEffort()">思考 <b id="effortLabel">…</b> ▾</span>
     </div>
   </div>`;
  $('#input').addEventListener('keydown', e=>{
    if(e.key==='Tab' && !e.shiftKey && ghostText){ e.preventDefault(); acceptGhost(); return; }
    if(e.key==='Enter' && !e.shiftKey && !e.isComposing){ e.preventDefault(); sendMsg(); }
  });
  $('#input').addEventListener('paste', onPasteFiles);
  $('#input').addEventListener('input', onInputSuggest);
  $('#ghost').addEventListener('click', acceptGhost);
  const msgsEl = $('#msgs');
  msgsEl.addEventListener('dragover', e=>{ e.preventDefault(); });
  msgsEl.addEventListener('drop', e=>{ const fs = Array.from(e.dataTransfer?.files || []); if(fs.length){ e.preventDefault(); for(const f of fs) uploadFile(f); } });
  renderPending();
  try{
    const d = await api('/api/sessions/' + sid);
    $('#stitle').textContent = (d.meta && d.meta.title) || sid.slice(0,8);
    const msgs = $('#msgs');
    for(const r of d.history){
      const m = document.createElement('div'); m.className = 'msg ' + r.role;
      m.innerHTML = renderParts(r.parts) + (r.ts? `<div class="ts">${esc(fmt(r.ts))}</div>`:'');
      msgs.appendChild(m);
    }
    scrollBottom();
    histRev = d.rev || '';
    if(d.running){ setBusy(true); listen(sid); }
    else if(d.live_process && d.live_process.status === 'busy'){ $('#status').innerHTML = '<span class="spin"></span> VS Code 回答中'; }
    initOpts((d.meta && d.meta.model) || '');
    listenHistory(sid);
  }catch(e){ $('#msgs').innerHTML = `<div class="badge err">${esc(e.message)}</div>`; }
}

function setBusy(b){ busy=b; const s=$('#send'); if(s){ s.disabled=b; s.textContent = b?'…':'发送'; } const st=$('#status'); if(st) st.innerHTML = b? '<span class="spin"></span> 回答中':''; }

function listen(sid){
  if(es) es.close();
  livePoll();
  es = new EventSource(q('/api/stream', {sid}).toString());
  es.onmessage = ev => {
    let d; try{ d = JSON.parse(ev.data); }catch(e){ return; }
    if(d.kind==='partial'){ liveText += d.text; updateLive(); }
    else if(d.kind==='delta'){ /* final block handled below */ }
    else if(d.kind==='tool'){ liveTools.push(d); updateLive(); }
    else if(d.kind==='init'){ /* model */ }
    else if(d.kind==='done'){
      es.close(); es=null;
      const txt = (d.result && d.result.trim()) ? d.result : liveText;
      if(txt) addAssistantBubble(txt);
      else if(d.error) addAssistantBubble('⚠ ' + d.error);
      liveText=''; liveTools=[]; if(liveEl){ liveEl.remove(); liveEl=null; }
      setBusy(false); histRev=''; syncHistory(view.sid); requestSuggestionSoon(1500);
    }
  };
  es.onerror = () => {
    // EventSource auto-retries; also fall back to polling /status in case SSE is blocked by a proxy
    setTimeout(async () => {
      if(!busy) return;
      try{
        const st = await api('/api/sessions/' + view.sid + '/status');
        if(st && !st.running){
          if(es){ es.close(); es=null; }
          const txt = (st.result && st.result.trim()) ? st.result : '';
          if(txt) addAssistantBubble(txt);
          else if(st.error) addAssistantBubble('⚠ ' + st.error);
          liveText=''; liveTools=[]; if(liveEl){ liveEl.remove(); liveEl=null; }
          setBusy(false); histRev=''; syncHistory(view.sid);
        }
      }catch(e){}
    }, 3000);
  };
}

let liveEl=null, liveTools=[];
let livePollT=null;
function livePoll(){
  clearInterval(livePollT);
  livePollT = setInterval(async ()=>{
    if(!busy) { clearInterval(livePollT); return; }
    try{
      const st = await api('/api/sessions/' + view.sid + '/status');
      if(st && !st.running){
        clearInterval(livePollT);
        if(es){ es.close(); es=null; }
        const txt = (st.result && st.result.trim()) ? st.result : '';
        if(txt) addAssistantBubble(txt);
        else if(st.error) addAssistantBubble('⚠ ' + st.error);
        liveText=''; liveTools=[]; if(liveEl){ liveEl.remove(); liveEl=null; }
        setBusy(false); histRev=''; syncHistory(view.sid);
      }
    }catch(e){}
  }, 1500);
}
function updateLive(){
  const msgs=$('#msgs'); if(!msgs) return;
  if(!liveEl){ liveEl=document.createElement('div'); liveEl.className='msg assistant'; msgs.appendChild(liveEl); }
  liveEl.innerHTML = `<div class="live">${esc(liveText)}${liveTools.map(t=>`<div class="tool">🛠 ${esc(t.name)} <code>${esc(JSON.stringify(t.input??null).slice(0,200))}</code></div>`).join('')}</div>`;
  scrollBottom();
}

let ghostText='', ghostTimer=null, ghostSeq=0;
function hideGhost(){ ghostText=''; const g=$('#ghost'); if(g) g.style.display='none'; }
function showGhost(t){
  if(!t){ hideGhost(); return; }
  const inp=$('#input'); if(!inp || inp.value.trim()){ /* typing: still allow suffix-style hint */ }
  ghostText=t;
  const g=$('#ghost'); if(g){ $('#gtext').textContent=t; g.style.display='flex'; }
}
function acceptGhost(){
  if(!ghostText) return;
  const inp=$('#input'); if(!inp) return;
  inp.value = ghostText; hideGhost(); inp.focus();
  onInputSuggest();
}
async function fetchSuggest(typed){
  if(view.name!=='session') return;
  const seq = ++ghostSeq;
  try{
    const d = await api('/api/suggest', {q:{sid:view.sid, text:typed||''}});
    if(seq !== ghostSeq) return;                 // stale response
    if(busy) return;
    const inp=$('#input'); if(!inp) return;
    if(typed && inp.value.trim() !== typed) return; // user kept typing
    showGhost(d.suggestion || '');
  }catch(e){}
}
function onInputSuggest(){
  clearTimeout(ghostTimer);
  const inp=$('#input'); if(!inp) return;
  const v = inp.value.trim();
  ghostSeq++; hideGhost();
  if(busy) return;
  ghostTimer = setTimeout(()=>fetchSuggest(v), v ? 500 : 150);
}
function requestSuggestionSoon(delay=1200){
  setTimeout(()=>{ if(view.name==='session' && !busy && !ghostText && $('#input')) onInputSuggest(); }, delay);
}

let MODEL='', EFFORT='', MODEL_LIST=[], EFFORTS=['low','medium','high','max'];
function optKey(){ return 'bridge:opts:' + (view.sid||''); }
function loadOpts(){
  try{ const o=JSON.parse(localStorage.getItem(optKey())||'{}'); MODEL=o.model||''; EFFORT=o.effort||''; }catch(e){}
}
function saveOpts(){ try{ localStorage.setItem(optKey(), JSON.stringify({model:MODEL, effort:EFFORT})); }catch(e){} }
function renderOpts(liveModel){
  const ml=$('#modelLabel'), el=$('#effortLabel');
  if(ml){ const cur = MODEL || liveModel || ''; ml.textContent = cur ? (cur.split('/').pop()) : '默认模型'; }
  if(el) el.textContent = EFFORT || '默认';
}
async function initOpts(liveModel){
  loadOpts(); renderOpts(liveModel);
  try{ const d = await api('/api/models'); if(d && d.models && d.models.length) MODEL_LIST = d.models; }catch(e){}
  if(!MODEL_LIST.length) MODEL_LIST = [{id:'skyline/deepseek-v4.1-flash-abliterated', label:'deepseek-v4.1-flash-abliterated'}];
}
function cycleModel(){
  if(!MODEL_LIST.length) return;
  const cur = MODEL || (MODEL_LIST[0] && MODEL_LIST[0].id) || '';
  const idx = MODEL_LIST.findIndex(m=>m.id===cur);
  const next = MODEL_LIST[(idx+1) % MODEL_LIST.length];
  if(next && next.id === MODEL_LIST[0].id) MODEL=''; else MODEL = next ? next.id : '';
  saveOpts(); renderOpts(); hideGhost(); onInputSuggest();
  toast('模型: ' + (MODEL ? MODEL.split('/').pop() : '默认'));
}
function cycleEffort(){
  const opts = ['', ...EFFORTS];
  const i = opts.indexOf(EFFORT);
  EFFORT = opts[(i+1) % opts.length];
  saveOpts(); renderOpts(); hideGhost(); onInputSuggest();
  toast('思考强度: ' + (EFFORT || '默认'));
}

async function sendMsg(){
  if(busy) return;
  const inp = $('#input'); const text = inp.value.trim();
  if(pendingFiles.some(f=>f.uploading)){ toast('文件还在上传，请稍候…'); return; }
  const files = pendingFiles.filter(f=>f.path).map(f=>({path:f.path, name:f.name, size:f.size, previewUrl:f.previewUrl}));
  if(!text && !files.length) return;
  inp.value=''; hideGhost(); addUserBubble(text, files);
  pendingFiles = []; renderPending();
  setBusy(true); liveText=''; liveTools=[];
  try{
    const payload = {text, files: files.map(f=>f.path)};
    if(MODEL) payload.model = MODEL;
    if(EFFORT) payload.effort = EFFORT;
    await api('/api/sessions/' + view.sid + '/send', {method:'POST', headers:{'Content-Type':'application/json'}, body: JSON.stringify(payload)});
    listen(view.sid);
  }catch(e){
    setBusy(false);
    const msg = (e && e.message) ? e.message : 'send failed';
    addAssistantBubble('⚠ ' + msg);
    // a stale busy flag (e.g. a turn ended while SSE was disconnected): resync from the server
    try{
      const st = await api('/api/sessions/' + view.sid + '/status');
      if(st && st.running){ setBusy(true); listen(view.sid); }
    }catch(_e){}
  }
}

let histEs=null, histRev='', histTimer=null;
async function syncHistory(sid){
  if(view.name!=='session' || view.sid!==sid) return;
  try{
    const d = await api('/api/sessions/'+sid, {q: histRev ? {rev: histRev} : {}});
    if(d.unchanged){
      // cheap status refresh: mirror VS Code's live busy state in the header
      if(!busy){ const st=$('#status'); if(st) st.innerHTML = d.live_busy ? '<span class="spin"></span> VS Code 回答中' : ''; }
      return;
    }
    histRev = d.rev || '';
    if(!busy){ const st=$('#status'); if(st) st.innerHTML = d.live_busy ? '<span class="spin"></span> VS Code 回答中' : ''; }
    if(document.visibilityState==='hidden') return;
    // Another surface (VS Code / another tab / bridge turn) appended to the transcript:
    // re-render when not actively showing a live local stream, otherwise leave the live bubble alone
    if(!busy){ redrawHistory(d); const last = (d.history||[]).slice(-1)[0]; if(last && last.role==='assistant') requestSuggestionSoon(1500); }
  }catch(e){}
}
function listenHistory(sid){
  histRev = '';
  if(histTimer) clearInterval(histTimer);
  document.onvisibilitychange = () => { if(document.visibilityState==='visible') syncHistory(sid); };
  histTimer = setInterval(() => syncHistory(sid), 1200);
  syncHistory(sid);
}
function redrawHistory(d){
  const msgs=$('#msgs'); if(!msgs) return;
  // Don't clobber scroll if the user is reading old messages near the top
  const nearBottom = msgs.scrollHeight - msgs.scrollTop - msgs.clientHeight < 120;
  msgs.innerHTML='';
  for(const r of d.history){
    const m=document.createElement('div'); m.className='msg '+r.role;
    m.innerHTML = renderParts(r.parts) + (r.ts? `<div class="ts">${esc(fmt(r.ts))}</div>`:'');
    msgs.appendChild(m);
  }
  if(nearBottom) scrollBottom();
}

// boot
if(!TOKEN){ document.body.innerHTML = '<div style="padding:24px">缺少 token：请在 URL 加上 ?token=…</div>'; }
else showList();
</script>
</body>
</html>
"""


class Handler(BaseHTTPRequestHandler):
    server_version = "gopro-bridge/1"

    def log_message(self, fmt, *args):
        if ARGS and ARGS.verbose:
            super().log_message(fmt, *args)

    # ---- auth
    def _auth(self) -> bool:
        if not TOKEN:
            return True
        tok = self.headers.get("X-Bridge-Token") or ""
        if not tok:
            u = urlparse(self.path)
            tok = (parse_qs(u.query).get("token") or [""])[0]
        return hmac.compare_digest(tok.encode(), TOKEN.encode())

    def _json(self, code: int, obj):
        body = json.dumps(obj, ensure_ascii=False).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Cache-Control", "no-store")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def _text(self, code: int, body: bytes, ctype: str):
        self.send_response(code)
        self.send_header("Content-Type", ctype)
        self.send_header("Cache-Control", "no-store")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def _body(self) -> dict:
        n = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(n) if n else b""
        try:
            return json.loads(raw or b"{}")
        except Exception:
            return {}

    def do_GET(self):
        u = urlparse(self.path)
        p = u.path
        if p in ("/", "/index.html"):
            return self._text(200, HTML.encode(), "text/html; charset=utf-8")
        if p == "/manifest.webmanifest":
            mf = {"name": "Claude Bridge", "short_name": "Bridge", "start_url": "/", "display": "standalone",
                  "background_color": "#0b1020", "theme_color": "#0b1020",
                  "icons": [{"src": "/icon.png", "sizes": "192x192", "type": "image/png"}]}
            return self._json(200, mf)
        if p == "/icon.png":
            icon = os.path.join(os.path.dirname(os.path.abspath(__file__)), "icon-192.png")
            if os.path.isfile(icon):
                return self._text(200, open(icon, "rb").read(), "image/png")
            return self._text(404, b"", "image/png")
        if not self._auth():
            return self._json(401, {"error": "unauthorized (need ?token=)"})

        if p == "/api/sessions":
            return self._json(200, {"sessions": list_sessions(), "workspaces": WORKSPACES})
        if p == "/api/models":
            return self._json(200, {"models": list_gateway_models()})
        if p == "/api/suggest":
            sid = (parse_qs(u.query).get("sid") or [""])[0]
            txt = (parse_qs(u.query).get("text") or [""])[0]
            return self._json(200, {"suggestion": suggest_next_prompt(sid, txt)})
        if p.startswith("/api/sessions/") and p.endswith("/status"):
            sid = p[len("/api/sessions/"):-len("/status")]
            with RUNNING_LOCK:
                st = RUNNING.get(sid)
            if st is None:
                return self._json(200, {"running": False})
            return self._json(200, {"running": not st["done"], "started": st["started"],
                                    "text": st.get("text", ""), "result": st.get("result", ""),
                                    "error": st.get("error", "")})
        if p.startswith("/api/sessions/"):
            sid = p[len("/api/sessions/"):]
            rev = session_rev(sid)
            want_rev = (parse_qs(u.query).get("rev") or [""])[0]
            live0 = live_session(sid)
            live_busy0 = bool(live0 and live0.get("status") == "busy")
            if want_rev and want_rev == rev:
                with RUNNING_LOCK:
                    st = RUNNING.get(sid)
                return self._json(200, {"session_id": sid, "unchanged": True, "rev": rev,
                                        "running": bool(st and not st["done"]), "live_busy": live_busy0})
            hist, meta = load_history(sid)
            if meta is None:
                return self._json(404, {"error": "session not found"})
            with RUNNING_LOCK:
                st = RUNNING.get(sid)
            live = live_session(sid)
            return self._json(200, {
                "session_id": sid, "meta": meta, "history": hist, "rev": rev,
                "running": bool(st and not st["done"]),
                "live_busy": bool(live and live.get("status") == "busy"),
                "live_process": {"pid": live.get("pid"), "status": live.get("status")} if live else None,
            })
        if p == "/api/stream":
            sid = (parse_qs(u.query).get("sid") or [""])[0]
            return self._sse(sid)
        if p == "/api/health":
            return self._json(200, {"ok": True, "workspaces": WORKSPACES, "claude": shutil.which(CLAUDE_BIN) or CLAUDE_BIN})
        if p == "/api/file":
            fp = (parse_qs(u.query).get("path") or [""])[0]
            if not fp or not is_under_uploads(fp) or not os.path.isfile(fp):
                return self._json(404, {"error": "file not found"})
            ext = os.path.splitext(fp)[1].lower()
            ctype = {".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif",
                     ".webp": "image/webp", ".pdf": "application/pdf", ".txt": "text/plain; charset=utf-8"}.get(ext, "application/octet-stream")
            with open(fp, "rb") as f:
                return self._text(200, f.read(), ctype)
        return self._json(404, {"error": "not found"})

    def do_POST(self):
        if not self._auth():
            return self._json(401, {"error": "unauthorized"})
        u = urlparse(self.path)
        p = u.path
        if p == "/api/upload":
            qs = parse_qs(u.query)
            sid = (qs.get("sid") or [""])[0]
            name = (qs.get("name") or ["file"])[0]
            n = int(self.headers.get("Content-Length") or 0)
            if n <= 0:
                return self._json(400, {"error": "empty upload"})
            if n > 512 * 1024 * 1024:
                return self._json(413, {"error": "file too large (max 512 MiB)"})
            data = self.rfile.read(n)
            try:
                fp = save_upload(sid, name, data)
            except Exception as e:
                return self._json(500, {"error": str(e)})
            return self._json(200, {"path": fp, "name": os.path.basename(fp), "size": len(data)})
        body = self._body()
        if p == "/api/sessions/new":
            cwd = (body.get("cwd") or "").strip() or (WORKSPACES[0] if WORKSPACES else os.getcwd())
            if os.path.isdir(cwd) is False:
                return self._json(400, {"error": f"cwd not found: {cwd}"})
            sid = str(uuid.uuid4())
            title = (body.get("title") or "").strip()
            # create the session lazily: seed a first prompt that forges the title
            first = title or "新会话"
            files = [f for f in (body.get("files") or []) if isinstance(f, str) and f]
            prompt = compose_prompt(body.get("text") or "", files)
            if prompt:
                st, err = start_turn(sid, prompt, new_session=True, cwd=cwd)
                if err:
                    return self._json(409, {"error": err})
            return self._json(200, {"session_id": sid, "cwd": cwd, "started": bool(prompt)})
        if p.startswith("/api/sessions/") and p.endswith("/send"):
            sid = p[len("/api/sessions/"):-len("/send")]
            text = (body.get("text") or "").strip()
            files = [f for f in (body.get("files") or []) if isinstance(f, str) and f]
            if not text and not files:
                return self._json(400, {"error": "empty text"})
            prompt = compose_prompt(text, files)
            st, err = start_turn(sid, prompt, model=body.get("model") or None, effort=body.get("effort") or None)
            if err:
                return self._json(409, {"error": err})
            return self._json(200, {"ok": True})
        if p.startswith("/api/sessions/") and p.endswith("/stop"):
            sid = p[len("/api/sessions/"):-len("/stop")]
            with RUNNING_LOCK:
                st = RUNNING.get(sid)
            if not st or not st.get("proc"):
                return self._json(409, {"error": "not running"})
            try:
                st["proc"].terminate()
            except Exception as e:
                return self._json(500, {"error": str(e)})
            return self._json(200, {"ok": True})
        return self._json(404, {"error": "not found"})

    def _sse(self, sid: str):
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream; charset=utf-8")
        self.send_header("Cache-Control", "no-cache")
        self.send_header("X-Accel-Buffering", "no")
        self.end_headers()
        import queue as _q
        q: _q.Queue = _q.Queue()
        with _SUB_LOCK:
            _SUBSCRIBERS.setdefault(sid, []).append(q)
        with EVENTS_LOCK:
            EVENTS[sid] = []
        try:
            last = time.time()
            while True:
                try:
                    ev = q.get(timeout=15)
                    self.wfile.write(("data: " + json.dumps(ev, ensure_ascii=False) + "\n\n").encode())
                    self.wfile.flush()
                    last = time.time()
                except _q.Empty:
                    if time.time() - last > 15:
                        self.wfile.write(b": keepalive\n\n")
                        self.wfile.flush()
                        last = time.time()
        except (BrokenPipeError, ConnectionResetError, OSError):
            pass
        finally:
            with _SUB_LOCK:
                try:
                    _SUBSCRIBERS.get(sid, []).remove(q)
                except ValueError:
                    pass


def main():
    global ARGS, TOKEN, WORKSPACES, CLAUDE_BIN
    ap = argparse.ArgumentParser(description="gopro-bridge — web/phone UI for Claude Code sessions")
    ap.add_argument("--host", default="127.0.0.1")
    ap.add_argument("--port", type=int, default=8790)
    ap.add_argument("--token", default=os.environ.get("BRIDGE_TOKEN", ""))
    ap.add_argument("--workspace", action="append", default=[], help="workspace dir to expose (repeatable; default: current dir)")
    ap.add_argument("--claude", default=os.environ.get("CLAUDE_BIN", "claude"))
    ap.add_argument("--pipe-turn-timeout", type=float, default=3600.0,
                    help="seconds to wait for a pipe-delivered turn in a live interactive session")
    ap.add_argument("--verbose", action="store_true")
    ARGS = ap.parse_args()
    TOKEN = ARGS.token.strip()
    WORKSPACES = ARGS.workspace or [os.getcwd()]
    CLAUDE_BIN = ARGS.claude
    print(f"[bridge] http://{ARGS.host}:{ARGS.port} workspaces={WORKSPACES} claude={shutil.which(CLAUDE_BIN) or CLAUDE_BIN} token={'yes' if TOKEN else 'none'}", flush=True)
    srv = ThreadingHTTPServer((ARGS.host, ARGS.port), Handler)
    srv.daemon_threads = True
    try:
        srv.serve_forever()
    except KeyboardInterrupt:
        pass


if __name__ == "__main__":
    main()
