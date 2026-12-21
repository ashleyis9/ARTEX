# Claude Bridge (web + phone UI for your Claude Code sessions)

Because Claude Code on this laptop uses the relay (`claude-code-router` on
127.0.0.1:3456), Claude's cloud/Remote Control is not available. This bridge
reuses the local `claude` CLI + `~/.claude/projects/*.jsonl` transcripts, so the
conversation is the SAME one you see in VS Code (shared transcript + session id).

## Components
- `gopro-bridge.py` — runs on the laptop (Windows/macOS/Linux, Python 3 stdlib only)
  - lists sessions of the configured workspace (`D:\Claude Local` by default)
  - shows history, sends a message by resuming the same session id
    (`claude -p --resume <sid> --output-format stream-json ...`)
  - SSE live output, mobile-first HTML + PWA manifest (Add to Home Screen on Android/iOS)
- `bridge-proxy.py` — runs on the GO PRO VPS, public `:8791` → laptop bridge via an
  outbound SSH reverse tunnel (`127.0.0.1:8790`). No inbound port on the laptop.
- `bridge-up.ps1` / `bridge-down.ps1` — Windows start/stop (keep-alive loop).
- `setup_bridge_vps.sh` — installs the VPS proxy systemd unit.

## Access
- Laptop:  http://127.0.0.1:8790/?token=<TOKEN>
- Phone/anywhere: http://77.216.191.158:8791/?token=<TOKEN>
  (Add to Home Screen → standalone PWA app)

## Current tokens (change if you like)
- Bridge + proxy token: `GoBridge2026Secret`
