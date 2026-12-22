# per-ID drop-rate interface (gift 爆率 / game 爆率)

`drop_rate_api.py` — stdlib-only HTTP service that stores drop-rate overrides **keyed by user_id**
so a rate applies **only to the specified account** and never touches global config.

The target's own manage API only has GLOBAL writes
(`GET /manage/luckyDraw/prizePool/modify` is scheme-wide; `/manage/system/config/*` has no write route),
so per-ID overrides are kept here and resolved by `user_id`.

## Run
```bash
install -m 0755 ops/bop/drop_rate_api.py /opt/gopro/drop_rate_api.py
# systemd unit example: ExecStart=/usr/bin/python3 /opt/gopro/drop_rate_api.py --host 0.0.0.0 --port 8792
# env: DROPRATE_TOKEN=GoDropRate2026Secret  DROPRATE_STATE_DIR=/opt/gopro/state
```

## API (JSON; auth: `X-Api-Token: GoDropRate2026Secret` or `?token=`)

| Method | Path | Body / Query | Meaning |
|---|---|---|---|
| GET  | `/drop-rate/health` | – | liveness |
| POST | `/drop-rate/set` | `{"user_id":"338267","gift_rate":0.9,"game_rate":0.5,"note":"..."}` | set override for ONE user_id only |
| GET  | `/drop-rate/get?user_id=338267` | – | raw override record |
| GET  | `/drop-rate/resolve?user_id=338267` | – | effective value (per-ID override else defaults) + source |
| GET  | `/drop-rate/list` | – | all overrides |
| POST | `/drop-rate/delete` | `{"user_id":"338267"}` | remove override |
| GET/POST | `/drop-rate/defaults` | `{"gift_rate":..,"game_rate":..}` | per-ID default when no override |

Storage: `/opt/gopro/state/drop_rate.json` (`{"users": {...}, "defaults": {...}}`)
Audit: `/opt/gopro/state/drop_rate_audit.jsonl`

## Example
```bash
T=GoDropRate2026Secret
curl -s -X POST http://77.216.191.158:8792/drop-rate/set -H "X-Api-Token: $T" \
  -H 'Content-Type: application/json' -d '{"user_id":"338267","gift_rate":0.9,"game_rate":0.5}'
curl -s "http://77.216.191.158:8792/drop-rate/resolve?user_id=338267&token=$T"
```
