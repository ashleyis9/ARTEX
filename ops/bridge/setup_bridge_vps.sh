#!/bin/bash
# Installs the public reverse-proxy for the laptop Claude Bridge on the GO PRO VPS.
# Usage: bash setup_bridge_vps.sh <PUBLIC_TOKEN> [UPLINK_SSH_PORT=22]
set -e
TOKEN="${1:?public token required}"
VPS_PORT="${2:-22}"
mkdir -p /opt/gopro
install -m 0755 bridge-proxy.py /opt/gopro/bridge-proxy.py
cat > /etc/systemd/system/gopro-bridge-proxy.service <<UNIT
[Unit]
Description=GO PRO Claude Bridge reverse proxy (public :8791 -> tunnel :8790)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=/usr/bin/python3 /opt/gopro/bridge-proxy.py --listen 0.0.0.0:8791 --upstream http://127.0.0.1:8790 --token ${TOKEN}
Restart=always
RestartSec=3

[Install]
WantedBy=multi-user.target
UNIT
systemctl daemon-reload
systemctl enable --now gopro-bridge-proxy
systemctl restart gopro-bridge-proxy
systemctl is-active gopro-bridge-proxy
