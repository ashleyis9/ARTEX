# GO PRO operator layer (gopro CLI + autopilot)

Files:
- `gopro` — stdlib-only Python operator CLI for the GO PRO HTTP API
- `autopilot.py` — unattended operator loop (auto-approve pending + scope, escalate ask_operator/pauses, auto-extend)
- `setup_vps_autopilot.sh` — one-shot VPS setup for `~/.gopro/config.json` and `gopro-autopilot.service`

Install on the GO PRO host:
```bash
install -m 0755 ops/gopro /usr/local/bin/gopro
install -m 0755 ops/autopilot.py /opt/gopro/autopilot.py
bash ops/setup_vps_autopilot.sh
gopro setup --url http://127.0.0.1:18080 --password 'GoPro12345678!'
```
On a laptop / Mac that drives the same instance:
```bash
install -m 0755 ops/gopro /usr/local/bin/gopro
gopro setup --url http://<vps-ip>:18088 --password 'GoPro12345678!'
gopro tasks && gopro wait <id>
```
