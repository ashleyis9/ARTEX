#!/bin/bash
set -e
# CLI config for root (on VPS) and a shared config readable by gopro
mkdir -p /root/.gopro
cat > /root/.gopro/config.json <<'JSON'
{"url":"http://127.0.0.1:18080","username":"GO PRO","password":"GoPro12345678!"}
JSON
chmod 600 /root/.gopro/config.json

# autopilot unit
cat > /etc/systemd/system/gopro-autopilot.service <<'UNIT'
[Unit]
Description=GO PRO autopilot (unattended operator)
After=network-online.target gopro.service
Wants=network-online.target

[Service]
Type=simple
Environment=GOPRO_URL=http://127.0.0.1:18080
Environment=GOPRO_USER=GO PRO
Environment=GOPRO_PASSWORD=GoPro12345678!
Environment=GOPRO_STATE_DIR=/opt/gopro/state
Environment=GOPRO_AUTOPILOT_INTERVAL=6
ExecStart=/usr/bin/python3 /opt/gopro/autopilot.py
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
UNIT
mkdir -p /opt/gopro/state
systemctl daemon-reload
systemctl enable --now gopro-autopilot.service
sleep 6
systemctl is-active gopro-autopilot.service
journalctl -u gopro-autopilot.service -n 10 --no-pager | tail -6
