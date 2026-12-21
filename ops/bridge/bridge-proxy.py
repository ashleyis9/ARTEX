#!/usr/bin/env python3
"""bridge-proxy — expose the laptop's Claude Bridge (127.0.0.1:8790 on the laptop)
through the public GO PRO VPS so the phone can reach it from anywhere.

Runs on the VPS (no extra packages). The laptop keeps an OUTBOUND SSH tunnel:
    ssh -N -R 127.0.0.1:8790:127.0.0.1:8790 root@<vps> -p 22
(2255 is the VPS ssh port; see setup script) and this proxy listens on 0.0.0.0:8791
(with its own token gate, because the bridge itself has a token too).

    python3 bridge-proxy.py --listen 0.0.0.0:8791 --upstream http://127.0.0.1:8790 \
        --token BRIDGE_PUBLIC_TOKEN

It forwards all paths verbatim (HTML, JSON API, SSE streaming with unbuffered
chunks). Any request without ?token=<BRIDGE_PUBLIC_TOKEN> / X-Bridge-Token gets 401.
"""
import argparse, http.client, socket, sys, threading, time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import urlparse, urlunparse

ARGS = None

class Proxy(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    def log_message(self, fmt, *a):
        if ARGS.verbose: super().log_message(fmt, *a)

    def _auth_ok(self):
        if not ARGS.token: return True
        tok = self.headers.get("X-Bridge-Token") or ""
        if not tok:
            from urllib.parse import parse_qs
            tok = (parse_qs(urlparse(self.path).query).get("token") or [""])[0]
        return tok == ARGS.token

    def _forward(self):
        if not self._auth_ok():
            body = b'{"error":"unauthorized"}'
            self.send_response(401); self.send_header("Content-Type","application/json")
            self.send_header("Content-Length", str(len(body))); self.end_headers(); self.wfile.write(body); return
        up = urlparse(ARGS.upstream)
        conn = http.client.HTTPConnection(up.hostname, up.port or 80, timeout=ARGS.timeout)
        headers = {k: v for k, v in self.headers.items() if k.lower() not in ("host", "connection")}
        headers["Host"] = up.netloc
        try:
            conn.request(self.command, self.path, body=self._read_body(), headers=headers)
            resp = conn.getresponse()
            self.send_response(resp.status)
            for k, v in resp.getheaders():
                if k.lower() in ("transfer-encoding", "connection", "content-length"):
                    continue
                self.send_header(k, v)
            # stream (works for SSE and normal bodies alike)
            self.send_header("Connection", "close")
            self.end_headers()
            while True:
                chunk = resp.read(4096)
                if not chunk: break
                self.wfile.write(chunk); self.wfile.flush()
        except Exception as e:
            try:
                body = ('{"error":"upstream: %s"}' % str(e).replace('"', "'")).encode()
                self.send_response(502); self.send_header("Content-Type","application/json")
                self.send_header("Content-Length", str(len(body))); self.end_headers(); self.wfile.write(body)
            except Exception: pass
        finally:
            conn.close(); self.close_connection = True

    def _read_body(self):
        n = int(self.headers.get("Content-Length") or 0)
        return self.rfile.read(n) if n else None

    do_GET = do_POST = do_PUT = do_DELETE = do_PATCH = _forward

def main():
    global ARGS
    ap = argparse.ArgumentParser()
    ap.add_argument("--listen", default="0.0.0.0:8791")
    ap.add_argument("--upstream", default="http://127.0.0.1:8790")
    ap.add_argument("--token", default="")
    ap.add_argument("--timeout", type=int, default=3600)
    ap.add_argument("--verbose", action="store_true")
    ARGS = ap.parse_args()
    host, _, port = ARGS.listen.rpartition(":")
    srv = ThreadingHTTPServer((host or "0.0.0.0", int(port)), Proxy)
    srv.daemon_threads = True
    print(f"[bridge-proxy] {ARGS.listen} -> {ARGS.upstream}", flush=True)
    try: srv.serve_forever()
    except KeyboardInterrupt: pass

if __name__ == "__main__":
    main()
